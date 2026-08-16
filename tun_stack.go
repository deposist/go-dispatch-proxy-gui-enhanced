package main

import (
	"fmt"
	"net"
	"strconv"
	"time"

	"golang.zx2c4.com/wireguard/tun"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// tunIP is the address assigned to the virtual interface on the host side.
// It is routed to by the /1 routes and is not owned by the stack (promiscuous
// + spoofing mode accept packets to any destination).
const tunIP = "198.18.0.1"

// createTunStack builds the userspace IPv4/TCP/UDP/ICMP stack over the TUN
// device and installs TCP and UDP forwarders. Without an upstream, each
// connection is dispatched directly through the backends; with an upstream,
// everything except excluded (VPN server) destinations is relayed through the
// SOCKS5 proxy, and only the excluded traffic is dispatched.
func createTunStack(dev tun.Device, mtu uint32, d *Dispatcher, log LoggerFunc, up *upstreamProxy) (*stack.Stack, tcpip.NICID, error) {
	s := stack.New(stack.Options{
		NetworkProtocols: []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{
			tcp.NewProtocol,
			udp.NewProtocol,
			icmp.NewProtocol4,
		},
	})

	nicID := s.NextNICID()

	// Transport handlers MUST be installed before the NIC is created,
	// otherwise the NIC may dispatch packets before the handlers are ready.
	tcpFwd := tcp.NewForwarder(s, 0, 1024, func(r *tcp.ForwarderRequest) {
		handleTCP(d, log, up, r)
	})
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpFwd.HandlePacket)

	udpFwd := udp.NewForwarder(s, func(r *udp.ForwarderRequest) bool {
		return handleUDP(d, log, up, r)
	})
	s.SetTransportProtocolHandler(udp.ProtocolNumber, udpFwd.HandlePacket)

	ep := newTunEndpoint(dev, mtu)
	if err := s.CreateNIC(nicID, ep); err != nil {
		return nil, 0, fmt.Errorf("create NIC: %s", err)
	}

	// Accept packets addressed to any destination (the stack acts as a
	// gateway for the host), and allow responses from any source address.
	if err := s.SetPromiscuousMode(nicID, true); err != nil {
		return nil, 0, fmt.Errorf("set promiscuous mode: %s", err)
	}
	if err := s.SetSpoofing(nicID, true); err != nil {
		return nil, 0, fmt.Errorf("set spoofing: %s", err)
	}

	// /1 routes are handled on the host side; inside the stack a default
	// route lets the forwarders see traffic to every IPv4 destination.
	s.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: nicID}})

	return s, nicID, nil
}

// upstreamDial connects to dst: through the SOCKS5 upstream when one is set
// (and dst is not an excluded VPN-server address), otherwise dispatched
// directly across the backends. It returns the relayed connection plus the
// backend that carried it (nil when the upstream was used).
func upstreamDial(d *Dispatcher, log LoggerFunc, up *upstreamProxy, dst string) (net.Conn, *Backend, int, error) {
	if up != nil && !up.IsExcluded(net.ParseIP(hostOnly(dst))) {
		conn, err := socks5Dial(up.addr, dst)
		if err != nil {
			log(fmt.Sprintf("[TUN] upstream dial %s failed: %v", dst, err))
			return nil, nil, -1, err
		}
		return conn, nil, -1, nil
	}
	conn, lb, idx, err := DialBackend(d, dst)
	if err != nil {
		log(fmt.Sprintf("[TUN] TCP dial %s failed: %v", dst, err))
	}
	return conn, lb, idx, err
}

func hostOnly(dst string) string {
	host, _, err := net.SplitHostPort(dst)
	if err != nil {
		return dst
	}
	return host
}

// handleTCP runs on the TCP forwarder's goroutine. It completes the handshake
// with the client, dials the real destination (direct or via the upstream),
// and relays bytes bidirectionally.
func handleTCP(d *Dispatcher, log LoggerFunc, up *upstreamProxy, r *tcp.ForwarderRequest) {
	id := r.ID()
	dst := joinAddr(id.LocalAddress, id.LocalPort)

	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		r.Complete(true)
		return
	}
	r.Complete(false)

	remote, lb, _, dialErr := upstreamDial(d, log, up, dst)
	if dialErr != nil {
		ep.Close()
		return
	}

	local := gonet.NewTCPConn(&wq, ep)
	if lb != nil {
		log(fmt.Sprintf("[TUN] TCP %s -> %s (via %s)", id.RemoteAddress, dst, lb.Address))
	} else {
		log(fmt.Sprintf("[TUN] TCP %s -> %s (via upstream)", id.RemoteAddress, dst))
	}
	pipe(local, remote)
}

// handleUDP creates the session endpoint synchronously (so subsequent
// datagrams of the same flow are delivered to it), then dials and relays in
// the background. Without an upstream, datagrams are relayed through a
// connected UDP socket dispatched across the backends. With an upstream, a
// proper RFC 1928 UDP ASSOCIATE carries the datagrams through the SOCKS5
// relay.
func handleUDP(d *Dispatcher, log LoggerFunc, up *upstreamProxy, r *udp.ForwarderRequest) bool {
	id := r.ID()

	// Broadcast/multicast discovery (NetBIOS 137, mDNS, SSDP, ...) has no
	// unicast destination to forward to; drop it silently.
	if isBroadcastOrMulticast(id.LocalAddress) {
		return true
	}

	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		return false
	}
	local := gonet.NewUDPConn(&wq, ep)

	dst := joinAddr(id.LocalAddress, id.LocalPort)
	go func() {
		defer local.Close()

		if up != nil && !up.IsExcluded(net.ParseIP(hostOnly(dst))) {
			relayUDPUpstream(log, local, up.addr, dst)
			return
		}

		remote, lb, _, dialErr := DialBackendUDP(d, dst)
		if dialErr != nil {
			log(fmt.Sprintf("[TUN] UDP dial %s failed: %v", dst, dialErr))
			return
		}
		defer remote.Close()

		if lb != nil {
			log(fmt.Sprintf("[TUN] UDP %s -> %s (via %s)", id.RemoteAddress, dst, lb.Address))
		}
		pipe(local, remote)
	}()
	return true
}

// udpIdleTimeout closes a forwarded UDP flow (and its SOCKS5 association)
// after this much inactivity.
const udpIdleTimeout = 60 * time.Second

// relayUDPUpstream carries one UDP flow through a SOCKS5 UDP ASSOCIATE:
// datagrams from the TUN are wrapped with the SOCKS5 UDP header and sent to
// the relay endpoint; replies are unwrapped and written back. The TCP control
// connection owns the association lifetime and is closed on teardown.
func relayUDPUpstream(log LoggerFunc, local *gonet.UDPConn, proxyAddr, dst string) {
	assoc, err := socks5UDPAssociate(proxyAddr, 10*time.Second)
	if err != nil {
		log(fmt.Sprintf("[TUN] upstream udp associate %s failed: %v", dst, err))
		return
	}
	defer assoc.Close()

	// Terminate the association when the proxy closes the control
	// connection.
	assoc.watchCtrl(func() { local.Close() })

	finished := make(chan struct{}, 2)
	shutdown := func() {
		local.Close()
		assoc.Close()
	}

	// Client -> relay.
	go func() {
		defer func() { finished <- struct{}{} }()
		buf := make([]byte, 64*1024)
		for {
			n, err := local.Read(buf)
			if err != nil {
				shutdown()
				return
			}
			if err := assoc.SendTo(dst, buf[:n]); err != nil {
				shutdown()
				return
			}
		}
	}()

	// Relay -> client.
	go func() {
		defer func() { finished <- struct{}{} }()
		buf := make([]byte, 64*1024)
		for {
			_ = assoc.SetReadDeadline(time.Now().Add(udpIdleTimeout))
			n, _, err := assoc.Read(buf)
			if err != nil {
				shutdown()
				return
			}
			if _, err := local.Write(buf[:n]); err != nil {
				shutdown()
				return
			}
		}
	}()

	<-finished
}

func joinAddr(addr tcpip.Address, port uint16) string {
	return net.JoinHostPort(net.IP(addr.AsSlice()).String(), strconv.Itoa(int(port)))
}

// isBroadcastOrMulticast reports whether addr is a broadcast or multicast
// destination that must not be forwarded as a unicast connection.
func isBroadcastOrMulticast(addr tcpip.Address) bool {
	b := addr.AsSlice()
	if len(b) != 4 {
		return false
	}
	// Multicast 224.0.0.0/4.
	if b[0] >= 224 && b[0] <= 239 {
		return true
	}
	// Limited broadcast 255.255.255.255.
	if b[0] == 255 && b[1] == 255 && b[2] == 255 && b[3] == 255 {
		return true
	}
	// Broadcast of the TUN subnet 198.18.0.0/24.
	if b[0] == 198 && b[1] == 18 && b[2] == 0 && b[3] == 255 {
		return true
	}
	return false
}
