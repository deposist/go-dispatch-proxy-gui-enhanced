//go:build linux

package main

import (
	"math/big"
	"net"
	"syscall"
	"time"
)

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

func dialBackendOnce(lb *Backend, remoteAddr string) (net.Conn, error) {
	localAddr, err := net.ResolveTCPAddr("tcp4", lb.Address)
	if err != nil {
		return nil, err
	}

	dialer := net.Dialer{
		LocalAddr: localAddr,
		Timeout:   10 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			return c.Control(func(fd uintptr) {
				if lb.Interface != "" {
					syscall.BindToDevice(int(fd), lb.Interface)
				}
			})
		},
	}
	return dialer.Dial("tcp4", remoteAddr)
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

func dialBackendUDPOnce(lb *Backend, remoteAddr string) (net.Conn, error) {
	localAddr, err := net.ResolveUDPAddr("udp4", lb.Address)
	if err != nil {
		return nil, err
	}

	dialer := net.Dialer{
		LocalAddr: localAddr,
		Timeout:   10 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			return c.Control(func(fd uintptr) {
				if lb.Interface != "" {
					syscall.BindToDevice(int(fd), lb.Interface)
				}
			})
		},
	}
	return dialer.Dial("udp4", remoteAddr)
}
