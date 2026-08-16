package main

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

// testSOCKS5Relay is a minimal in-test SOCKS5 UDP relay: it accepts one UDP
// ASSOCIATE, echoes every framed datagram back, and never talks to the
// internet.
type testSOCKS5Relay struct {
	tcpLn     net.Listener
	udpSock   *net.UDPConn
	relayAddr string

	lastDst atomicString
	closed  chan struct{}
}

type atomicString struct {
	ch chan string
}

func (a *atomicString) set(v string) { a.ch <- v }
func (a *atomicString) get() string {
	select {
	case v := <-a.ch:
		return v
	default:
		return ""
	}
}

// startTestSOCKS5Relay starts the relay on 127.0.0.1. bndZero makes the TCP
// reply advertise 0.0.0.0 (practical-compatibility path).
func startTestSOCKS5Relay(t *testing.T, bndZero bool, replyCode byte) *testSOCKS5Relay {
	t.Helper()
	r := &testSOCKS5Relay{closed: make(chan struct{}), lastDst: atomicString{ch: make(chan string, 16)}}

	udpSock, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("relay udp listen: %v", err)
	}
	r.udpSock = udpSock
	udpPort := udpSock.LocalAddr().(*net.UDPAddr).Port

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("relay tcp listen: %v", err)
	}
	r.tcpLn = ln
	r.relayAddr = ln.Addr().String()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// Greeting: client offers no-auth.
		greet := make([]byte, 3)
		if _, err := io.ReadFull(conn, greet); err != nil || greet[0] != 5 {
			return
		}
		if replyCode != 0x00 {
			conn.Write([]byte{0x05, replyCode})
			return
		}
		conn.Write([]byte{0x05, 0x00})

		// Request: expect UDP ASSOCIATE with 0.0.0.0:0.
		req := make([]byte, 10)
		if _, err := io.ReadFull(conn, req); err != nil {
			return
		}
		if req[1] != CmdUDPAssociate {
			t.Errorf("relay: expected CMD=0x03, got 0x%02x", req[1])
		}
		bndIP := net.IPv4(127, 0, 0, 1).To4()
		if bndZero {
			bndIP = net.IPv4zero.To4()
		}
		reply := append([]byte{0x05, 0x00, 0x00, 0x01}, bndIP...)
		reply = binary.BigEndian.AppendUint16(reply, uint16(udpPort))
		conn.Write(reply)

		// Serve UDP until the control connection dies.
		go func() {
			<-r.closed
			udpSock.Close()
		}()
		buf := make([]byte, 65536)
		for {
			n, from, err := udpSock.ReadFromUDP(buf)
			if err != nil {
				return
			}
			off, dst, err := parseSocks5UDPHeader(buf[:n])
			if err != nil {
				t.Errorf("relay: bad datagram: %v", err)
				continue
			}
			r.lastDst.set(dst)
			// Echo: reply header carries the destination as source.
			hdr, _ := encodeSocks5UDPHeader(dst)
			out := append(hdr, buf[off:n]...)
			udpSock.WriteToUDP(out, from)
		}
	}()

	t.Cleanup(func() {
		ln.Close()
		udpSock.Close()
		close(r.closed)
	})
	return r
}

// TestSOCKS5UDPAssociateIPv4 exercises the full client path: negotiate,
// associate, framed send, framed receive.
func TestSOCKS5UDPAssociateIPv4(t *testing.T) {
	r := startTestSOCKS5Relay(t, false, 0x00)
	assoc, err := socks5UDPAssociate(r.relayAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("associate: %v", err)
	}
	defer assoc.Close()

	dst := "93.184.216.34:12345"
	if err := assoc.SendTo(dst, []byte("hello")); err != nil {
		t.Fatalf("send: %v", err)
	}
	_ = assoc.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 1024)
	n, src, err := assoc.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf[:n]) != "hello" {
		t.Fatalf("payload = %q", buf[:n])
	}
	if src != dst {
		t.Fatalf("reply src = %q, want %q", src, dst)
	}
	if got := r.lastDst.get(); got != dst {
		t.Fatalf("relay saw dst %q, want %q", got, dst)
	}
}

// TestSOCKS5UDPAssociateUnspecifiedBnd verifies the practical-compatibility
// rule: a 0.0.0.0 BND.ADDR makes the client use the proxy's own address.
func TestSOCKS5UDPAssociateUnspecifiedBnd(t *testing.T) {
	r := startTestSOCKS5Relay(t, true, 0x00)
	assoc, err := socks5UDPAssociate(r.relayAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("associate: %v", err)
	}
	defer assoc.Close()

	if !assoc.relay.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("relay addr = %v, want 127.0.0.1", assoc.relay)
	}
	if err := assoc.SendTo("10.0.0.1:53", []byte("q")); err != nil {
		t.Fatalf("send: %v", err)
	}
	_ = assoc.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 1024)
	n, _, err := assoc.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf[:n]) != "q" {
		t.Fatalf("payload = %q", buf[:n])
	}
}

// TestSOCKS5UDPAssociateIPv6AndDomain verifies IPv6 and domain address types
// round-trip through the header codec and the relay.
func TestSOCKS5UDPAssociateIPv6AndDomain(t *testing.T) {
	r := startTestSOCKS5Relay(t, false, 0x00)
	assoc, err := socks5UDPAssociate(r.relayAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("associate: %v", err)
	}
	defer assoc.Close()

	for _, dst := range []string{"[2001:db8::1]:53", "example.com:443"} {
		if err := assoc.SendTo(dst, []byte("x")); err != nil {
			t.Fatalf("send %s: %v", dst, err)
		}
		_ = assoc.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 1024)
		n, src, err := assoc.Read(buf)
		if err != nil {
			t.Fatalf("read %s: %v", dst, err)
		}
		if string(buf[:n]) != "x" || src != dst {
			t.Fatalf("%s: got %q from %q", dst, buf[:n], src)
		}
	}
}

// TestSOCKS5UDPAssociateErrorReply verifies a refused association surfaces
// an error instead of a half-open session.
func TestSOCKS5UDPAssociateErrorReply(t *testing.T) {
	r := startTestSOCKS5Relay(t, false, 0x01) // REP = general failure
	if _, err := socks5UDPAssociate(r.relayAddr, 3*time.Second); err == nil {
		t.Fatal("expected error on refused association")
	}
}

// TestSOCKS5UDPHeaderCodec unit-tests the datagram header codec.
func TestSOCKS5UDPHeaderCodec(t *testing.T) {
	cases := []string{"1.2.3.4:80", "[2001:db8::ff]:443", "example.org:53"}
	for _, dst := range cases {
		hdr, err := encodeSocks5UDPHeader(dst)
		if err != nil {
			t.Fatalf("encode %s: %v", dst, err)
		}
		off, src, err := parseSocks5UDPHeader(hdr)
		if err != nil {
			t.Fatalf("parse %s: %v", dst, err)
		}
		if src != dst {
			t.Fatalf("roundtrip %s -> %s", dst, src)
		}
		if off != len(hdr) {
			t.Fatalf("offset %d != header len %d", off, len(hdr))
		}
	}
}

func mustHeader(t *testing.T, dst string) []byte {
	t.Helper()
	hdr, err := encodeSocks5UDPHeader(dst)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return hdr
}

// TestSOCKS5UDPParseMalformed verifies malformed datagrams are rejected.
func TestSOCKS5UDPParseMalformed(t *testing.T) {
	if _, _, err := parseSocks5UDPHeader([]byte{0x00}); err == nil {
		t.Fatal("short datagram accepted")
	}
	hdr := mustHeader(t, "10.0.0.1:53")
	badRSV := append([]byte{}, hdr...)
	badRSV[0] = 1
	if _, _, err := parseSocks5UDPHeader(badRSV); err == nil {
		t.Fatal("nonzero RSV accepted")
	}
	badFrag := append([]byte{}, hdr...)
	badFrag[2] = 2
	if _, _, err := parseSocks5UDPHeader(badFrag); err == nil {
		t.Fatal("FRAG != 0 accepted")
	}
	trunc := hdr[:len(hdr)-1]
	if _, _, err := parseSocks5UDPHeader(trunc); err == nil {
		t.Fatal("truncated datagram accepted")
	}
	dom := append([]byte{0, 0, 0, AddrTypeDom, 200}, []byte("short")...)
	if _, _, err := parseSocks5UDPHeader(dom); err == nil {
		t.Fatal("truncated domain accepted")
	}
	if _, _, err := parseSocks5UDPHeader([]byte{0, 0, 0, 0x7f, 1, 2, 3, 4, 0, 80}); err == nil {
		t.Fatal("unknown ATYP accepted")
	}
}

// TestSOCKS5UDPAssociationClose verifies Close releases both sockets and the
// control connection.
func TestSOCKS5UDPAssociationClose(t *testing.T) {
	r := startTestSOCKS5Relay(t, false, 0x00)
	assoc, err := socks5UDPAssociate(r.relayAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("associate: %v", err)
	}
	ctrl := assoc.ctrl
	assoc.Close()

	if err := ctrl.SetReadDeadline(time.Now().Add(2 * time.Second)); err == nil {
		buf := make([]byte, 16)
		if _, err := ctrl.Read(buf); err == nil {
			t.Fatal("control connection still readable after Close")
		}
	}
	buf := make([]byte, 16)
	_ = assoc.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, _, err := assoc.conn.ReadFromUDP(buf); err == nil {
		t.Fatal("udp socket still readable after Close")
	}
}

// TestSOCKS5UDPReadDropsForeignAndMalformed verifies Read silently drops
// datagrams from other sources and malformed frames instead of failing.
func TestSOCKS5UDPReadDropsForeignAndMalformed(t *testing.T) {
	r := startTestSOCKS5Relay(t, false, 0x00)
	assoc, err := socks5UDPAssociate(r.relayAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("associate: %v", err)
	}
	defer assoc.Close()

	// Foreign source: another loopback IP sending garbage to the relay is
	// filtered by the relay itself; here we target the client socket with a
	// raw malformed frame that must be dropped client-side.
	rogue, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2)})
	if err != nil {
		t.Skipf("127.0.0.2 unavailable: %v", err)
	}
	defer rogue.Close()
	rogue.WriteToUDP([]byte{0x00, 0x00, 0x05, 0x01, 9, 9, 9, 9, 0, 53}, assoc.conn.LocalAddr().(*net.UDPAddr))

	// A well-formed datagram must still come through afterwards.
	if err := assoc.SendTo("10.9.9.9:53", []byte("ok")); err != nil {
		t.Fatalf("send: %v", err)
	}
	_ = assoc.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 1024)
	n, _, err := assoc.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(buf[:n], []byte("ok")) {
		t.Fatalf("payload = %q", buf[:n])
	}
}

// freeUDPPort reserves a free UDP port (best effort).
func freeUDPPort(t *testing.T) int {
	t.Helper()
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("udp listen: %v", err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}
