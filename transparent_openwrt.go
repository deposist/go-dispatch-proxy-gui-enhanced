//go:build openwrt && linux

package main

import (
	"fmt"
	"net"
	"syscall"
	"unsafe"
)

const soOriginalDst = 80

// OpenWrt transparent mode is TCP-only by design. UDP transparent forwarding
// would need its own subsystem: a second nft REDIRECT rule for UDP, a UDP
// listener that retrieves SO_ORIGINAL_DST per datagram (the TCP getsockopt
// trick does not apply the same way), per-flow conntrack-aware timeouts for
// DNS/QUIC, and TPROXY for un-NATed local traffic. The clean extension point
// is a StartTransparentUDP alongside StartTransparent below, mirroring the
// per-destination session handling of the SOCKS5 UDP relay in
// socks_udp_server.go. Do not bolt UDP onto handleTransparent.

func (s *ProxyServer) StartTransparent(lhost string, lport int, backendsConf []string, logger LoggerFunc) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running {
		return fmt.Errorf("server already running")
	}

	s.log = logger
	backends := parseLoadBalancers(backendsConf, false)
	if len(backends) == 0 {
		return fmt.Errorf("no backends selected")
	}

	s.dispatcher = NewDispatcher(backends)
	bindAddr := fmt.Sprintf("%s:%d", lhost, lport)
	l, err := net.Listen("tcp4", bindAddr)
	if err != nil {
		return err
	}

	s.listener = l
	s.running = true
	s.stopChan = make(chan struct{})
	s.log(fmt.Sprintf("[INFO] Server started on %s (Mode: Transparent TCP)", bindAddr))

	go s.acceptTransparentLoop()
	return nil
}

func (s *ProxyServer) acceptTransparentLoop() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			select {
			case <-s.stopChan:
				return
			default:
				s.log(fmt.Sprintf("[ERR] Accept: %v", err))
				continue
			}
		}

		s.activeConns.Add(1)
		go func(c net.Conn) {
			defer s.activeConns.Done()
			defer c.Close()
			s.handleTransparent(c)
		}(conn)
	}
}

func (s *ProxyServer) handleTransparent(conn net.Conn) {
	dest, err := originalDestination(conn)
	if err != nil {
		s.log(fmt.Sprintf("[WARN] Transparent original destination failed from %s: %v", conn.RemoteAddr(), err))
		return
	}

	remote, lb, idx, err := DialBackend(s.dispatcher, dest)
	if err != nil {
		s.log(fmt.Sprintf("[WARN] Transparent connect fail %s: %v", dest, err))
		return
	}

	s.log(fmt.Sprintf("[DEBUG] Transparent %s -> %s (via %s LB:%d)", conn.RemoteAddr(), dest, lb.Address, idx))
	pipe(conn, remote)
}

func originalDestination(conn net.Conn) (string, error) {
	tcpConn, ok := conn.(*net.TCPConn)
	if !ok {
		return "", fmt.Errorf("connection is not TCP")
	}

	rawConn, err := tcpConn.SyscallConn()
	if err != nil {
		return "", err
	}

	var sockaddr *syscall.RawSockaddrInet4
	var sockErr error
	controlErr := rawConn.Control(func(fd uintptr) {
		size := uint32(syscall.SizeofSockaddrInet4)
		raw := syscall.RawSockaddrInet4{}
		_, _, errno := syscall.Syscall6(
			syscall.SYS_GETSOCKOPT,
			fd,
			uintptr(syscall.SOL_IP),
			uintptr(soOriginalDst),
			uintptr(unsafe.Pointer(&raw)),
			uintptr(unsafe.Pointer(&size)),
			0,
		)
		if errno != 0 {
			sockErr = errno
			return
		}
		sockaddr = &raw
	})
	if controlErr != nil {
		return "", controlErr
	}
	if sockErr != nil {
		return "", sockErr
	}
	if sockaddr == nil {
		return "", fmt.Errorf("empty original destination")
	}

	ip := net.IPv4(sockaddr.Addr[0], sockaddr.Addr[1], sockaddr.Addr[2], sockaddr.Addr[3])
	port := (sockaddr.Port << 8) | (sockaddr.Port >> 8)
	return net.JoinHostPort(ip.String(), fmt.Sprintf("%d", port)), nil
}
