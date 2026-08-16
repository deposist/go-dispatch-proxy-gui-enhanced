//go:build windows

package main

import (
	"encoding/binary"
	"math/big"
	"net"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// ipUnicastIf (IP_UNICAST_IF = 31) forces a socket's outgoing unicast packets
// to egress a specific interface, overriding the routing table. It is the
// Windows equivalent of SO_BINDTODEVICE and bypasses the TUN /1 routes.
// The option value is the interface index in network byte order.
const ipUnicastIf = 31

func DialBackend(d *Dispatcher, remoteAddr string) (net.Conn, *Backend, int, error) {
	failed := big.NewInt(0)
	var lastLB *Backend
	var lastIdx int
	var lastErr error

	for attempts := 0; attempts < len(d.backends); attempts++ {
		lb, idx := d.Next()
		if lb == nil || failed.Bit(idx) == 1 {
			lb, idx = d.GetNextFailed(failed)
		}
		if lb == nil {
			break
		}

		conn, err := dialBackendOnce(lb, remoteAddr)
		if err == nil {
			return conn, lb, idx, nil
		}

		lastLB = lb
		lastIdx = idx
		lastErr = err
		failed.SetBit(failed, idx, 1)
	}

	return nil, lastLB, lastIdx, lastErr
}

func DialBackendUDP(d *Dispatcher, remoteAddr string) (net.Conn, *Backend, int, error) {
	failed := big.NewInt(0)
	var lastLB *Backend
	var lastIdx int
	var lastErr error

	for range len(d.backends) {
		lb, idx := d.Next()
		if lb == nil || failed.Bit(idx) == 1 {
			lb, idx = d.GetNextFailed(failed)
		}
		if lb == nil {
			break
		}

		conn, err := dialBackendUDPOnce(lb, remoteAddr)
		if err == nil {
			return conn, lb, idx, nil
		}

		lastLB = lb
		lastIdx = idx
		lastErr = err
		failed.SetBit(failed, idx, 1)
	}

	return nil, lastLB, lastIdx, lastErr
}

func dialBackendOnce(lb *Backend, remoteAddr string) (net.Conn, error) {
	localAddr, err := net.ResolveTCPAddr("tcp4", lb.Address)
	if err != nil {
		return nil, err
	}

	dialer := net.Dialer{
		LocalAddr: localAddr,
		Timeout:   10 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			return forceInterface(c, uint32(lb.IfIndex))
		},
	}
	return dialer.Dial("tcp4", remoteAddr)
}

func dialBackendUDPOnce(lb *Backend, remoteAddr string) (net.Conn, error) {
	localAddr, err := net.ResolveUDPAddr("udp4", lb.Address)
	if err != nil {
		return nil, err
	}

	dialer := net.Dialer{
		LocalAddr: localAddr,
		Timeout:   10 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			return forceInterface(c, uint32(lb.IfIndex))
		},
	}
	return dialer.Dial("udp4", remoteAddr)
}

// forceInterface binds the socket to the given interface via IP_UNICAST_IF so
// its traffic egresses that interface even when the TUN /1 routes capture the
// rest of the system.
func forceInterface(c syscall.RawConn, ifIdx uint32) error {
	if ifIdx == 0 {
		return nil
	}
	var serr error
	err := c.Control(func(fd uintptr) {
		// IP_UNICAST_IF expects the interface index in network byte order.
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], ifIdx)
		serr = windows.Setsockopt(
			windows.Handle(fd),
			windows.IPPROTO_IP,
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
