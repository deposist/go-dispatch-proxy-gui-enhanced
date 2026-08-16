//go:build windows

package main

import (
	"context"
	"encoding/binary"
	"net"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// ipUnicastIf (IP_UNICAST_IF = 31) forces a socket's outgoing unicast packets
// to egress a specific interface, overriding the routing table. It is the
// Windows equivalent of SO_BINDTODEVICE and bypasses the TUN /1 routes.
// The option value is the interface index in network byte order. The same
// option number on IPPROTO_IPV6 (IPV6_UNICAST_IF) applies to IPv6 sockets.
const ipUnicastIf = 31

// bindDial dials addr through the backend's interface: the socket is bound
// to the backend's local source address and pinned to the interface with
// IP_UNICAST_IF / IPV6_UNICAST_IF.
func bindDial(ctx context.Context, lb *Backend, network, addr string, timeout time.Duration) (net.Conn, error) {
	localAddr, err := localAddrFor(lb, network)
	if err != nil {
		return nil, err
	}

	dialer := net.Dialer{
		LocalAddr: localAddr,
		Timeout:   timeout,
		Control: func(network, address string, c syscall.RawConn) error {
			return forceInterface(c, network, uint32(lb.IfIndex))
		},
	}
	return dialer.DialContext(ctx, network, addr)
}

// forceInterface binds the socket to the given interface via IP_UNICAST_IF
// (IPv4) or IPV6_UNICAST_IF (IPv6) so its traffic egresses that interface
// even when the TUN /1 routes capture the rest of the system.
func forceInterface(c syscall.RawConn, network string, ifIdx uint32) error {
	if ifIdx == 0 {
		return nil
	}
	var serr error
	err := c.Control(func(fd uintptr) {
		// Both options expect the interface index in network byte order.
		b := ipUnicastIfOptionValue(ifIdx)
		var proto int32 = windows.IPPROTO_IP
		if network == "tcp6" || network == "udp6" {
			proto = windows.IPPROTO_IPV6
		}
		serr = windows.Setsockopt(
			windows.Handle(fd),
			proto,
			ipUnicastIf,
			&b[0],
			4,
		)
	})
	if err != nil {
		return err
	}
	return serr
}

// ipUnicastIfOptionValue returns the 4-byte network-byte-order value of the
// IP_UNICAST_IF / IPV6_UNICAST_IF socket option for the given interface
// index. Exposed for unit tests.
func ipUnicastIfOptionValue(ifIdx uint32) [4]byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], ifIdx)
	return b
}
