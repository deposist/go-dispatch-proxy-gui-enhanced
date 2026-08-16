package main

import (
	"io"
	"net"
	"strconv"
	"testing"
	"time"
)

// TestForwardModeRelaysToTarget verifies Forward mode end to end: accepted
// connections are relayed to the configured host:port backend targets.
// Regression test: the target used to be (wrongly) bound as the local source
// address, which made every dial fail.
func TestForwardModeRelaysToTarget(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				io.Copy(c, c)
			}(c)
		}
	}()
	target := net.JoinHostPort("127.0.0.1", strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))

	proxyPort := freeTCPPort(t)
	s := &ProxyServer{}
	if err := s.Start("127.0.0.1", proxyPort, true, []string{target}, func(string) {}); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer s.Stop()

	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(proxyPort)), 3*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf[:n]) != "ping" {
		t.Fatalf("echo = %q", buf[:n])
	}
}
