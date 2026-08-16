//go:build !linux && !windows

package main

import (
	"context"
	"net"
	"time"
)

// bindDial dials addr from the backend's local source address. Windows and
// Linux pin the socket to the interface with IP_UNICAST_IF / SO_BINDTODEVICE
// respectively; other platforms rely on source-IP binding alone.
func bindDial(ctx context.Context, lb *Backend, network, addr string, timeout time.Duration) (net.Conn, error) {
	localAddr, err := localAddrFor(lb, network)
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{
		LocalAddr: localAddr,
		Timeout:   timeout,
	}
	return dialer.DialContext(ctx, network, addr)
}
