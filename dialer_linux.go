//go:build linux

package main

import (
	"context"
	"net"
	"syscall"
	"time"
)

// bindDial dials addr through the backend's interface: the socket is bound
// to the backend's local source address and to the device with
// SO_BINDTODEVICE, which works for both IPv4 and IPv6.
func bindDial(ctx context.Context, lb *Backend, network, addr string, timeout time.Duration) (net.Conn, error) {
	localAddr, err := localAddrFor(lb, network)
	if err != nil {
		return nil, err
	}

	dialer := net.Dialer{
		LocalAddr: localAddr,
		Timeout:   timeout,
		Control: func(network, address string, c syscall.RawConn) error {
			return c.Control(func(fd uintptr) {
				if lb.Interface != "" {
					syscall.BindToDevice(int(fd), lb.Interface)
				}
			})
		},
	}
	return dialer.DialContext(ctx, network, addr)
}
