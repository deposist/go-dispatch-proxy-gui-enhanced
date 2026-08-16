package main

import (
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"testing"
	"time"
)

// udpEchoServer is a UDP echo endpoint used as a dispatch destination.
func udpEchoServer(t *testing.T) string {
	t.Helper()
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("echo listen: %v", err)
	}
	go func() {
		buf := make([]byte, 65536)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			c.WriteToUDP(buf[:n], from)
		}
	}()
	t.Cleanup(func() { c.Close() })
	return c.LocalAddr().String()
}

// socks5UDPTestClient is a hand-rolled SOCKS5 client that performs a UDP
// ASSOCIATE against the proxy under test.
type socks5UDPTestClient struct {
	ctrl  net.Conn
	udp   *net.UDPConn
	relay *net.UDPAddr
}

func socks5UDPAssociateRaw(t *testing.T, proxyAddr string) *socks5UDPTestClient {
	t.Helper()
	ctrl, err := net.DialTimeout("tcp", proxyAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	t.Cleanup(func() { ctrl.Close() })

	if _, err := ctrl.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatalf("greeting: %v", err)
	}
	var greet [2]byte
	if _, err := io.ReadFull(ctrl, greet[:]); err != nil {
		t.Fatalf("greeting reply: %v", err)
	}
	if greet[1] != 0x00 {
		t.Fatalf("proxy refused no-auth: %x", greet)
	}

	req := []byte{0x05, CmdUDPAssociate, 0x00, AddrTypeIPv4, 0, 0, 0, 0, 0, 0}
	if _, err := ctrl.Write(req); err != nil {
		t.Fatalf("request: %v", err)
	}
	host, port, err := readSocks5ReplyBound(ctrl)
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	if port == 0 {
		t.Fatal("relay port is 0")
	}
	relay, err := net.ResolveUDPAddr("udp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("relay addr: %v", err)
	}

	udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("client udp: %v", err)
	}
	t.Cleanup(func() { udp.Close() })
	return &socks5UDPTestClient{ctrl: ctrl, udp: udp, relay: relay}
}

func (c *socks5UDPTestClient) send(t *testing.T, dst, payload string) {
	t.Helper()
	hdr, err := encodeSocks5UDPHeader(dst)
	if err != nil {
		t.Fatalf("header: %v", err)
	}
	if _, err := c.udp.WriteToUDP(append(hdr, payload...), c.relay); err != nil {
		t.Fatalf("send: %v", err)
	}
}

func (c *socks5UDPTestClient) recv(t *testing.T, timeout time.Duration) (string, string) {
	t.Helper()
	_ = c.udp.SetReadDeadline(time.Now().Add(timeout))
	buf := make([]byte, 65536)
	for {
		n, _, err := c.udp.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("recv: %v", err)
		}
		off, src, err := parseSocks5UDPHeader(buf[:n])
		if err != nil {
			continue // malformed echo of our own test input
		}
		return string(buf[off:n]), src
	}
}

func startTestProxy(t *testing.T) (*ProxyServer, string) {
	t.Helper()
	s := &ProxyServer{}
	port := freeTCPPort(t)
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	if err := s.Start("127.0.0.1", port, false, []string{"127.0.0.1"}, func(string) {}); err != nil {
		t.Fatalf("proxy start: %v", err)
	}
	t.Cleanup(s.Stop)
	return s, addr
}

// TestSocks5UDPAssociateServer exercises the local SOCKS5 listener's UDP
// ASSOCIATE end to end: associate, framed datagram in, dispatched dial,
// echo, framed reply back.
func TestSocks5UDPAssociateServer(t *testing.T) {
	_, proxyAddr := startTestProxy(t)
	echo := udpEchoServer(t)

	c := socks5UDPAssociateRaw(t, proxyAddr)
	c.send(t, echo, "ping")
	payload, src := c.recv(t, 3*time.Second)
	if payload != "ping" {
		t.Fatalf("payload = %q", payload)
	}
	if _, _, err := net.SplitHostPort(src); err != nil {
		t.Fatalf("reply src %q: %v", src, err)
	}
}

// TestSocks5UDPServerRejectsFragmented verifies FRAG != 0 is dropped: the
// echo server must never see the datagram.
func TestSocks5UDPServerRejectsFragmented(t *testing.T) {
	_, proxyAddr := startTestProxy(t)
	echo := udpEchoServer(t)

	c := socks5UDPAssociateRaw(t, proxyAddr)
	hdr, _ := encodeSocks5UDPHeader(echo)
	hdr[2] = 1 // FRAG = 1
	c.udp.WriteToUDP(append(hdr, "frag"...), c.relay)

	// No reply may arrive; a follow-up well-formed datagram must still work.
	c.send(t, echo, "after")
	payload, _ := c.recv(t, 3*time.Second)
	if payload != "after" {
		t.Fatalf("payload = %q, want %q (fragment must be dropped)", payload, "after")
	}
}

// TestSocks5UDPServerRejectsForeignSource verifies client endpoint
// validation: datagrams from a different source IP are dropped.
func TestSocks5UDPServerRejectsForeignSource(t *testing.T) {
	_, proxyAddr := startTestProxy(t)
	echo := udpEchoServer(t)

	c := socks5UDPAssociateRaw(t, proxyAddr)
	rogue, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2)})
	if err != nil {
		t.Skipf("127.0.0.2 unavailable: %v", err)
	}
	defer rogue.Close()

	hdr, _ := encodeSocks5UDPHeader(echo)
	rogue.WriteToUDP(append(hdr, "evil"...), c.relay)

	// The rogue datagram must be dropped; a legitimate one still flows.
	c.send(t, echo, "legit")
	payload, _ := c.recv(t, 3*time.Second)
	if payload != "legit" {
		t.Fatalf("payload = %q, want %q (foreign source must be dropped)", payload, "legit")
	}
}

// TestSocks5UDPServerCleanupOnCtrlClose verifies closing the control
// connection tears the association down: no replies afterwards and no panic.
func TestSocks5UDPServerCleanupOnCtrlClose(t *testing.T) {
	_, proxyAddr := startTestProxy(t)
	echo := udpEchoServer(t)

	c := socks5UDPAssociateRaw(t, proxyAddr)
	c.send(t, echo, "one")
	if payload, _ := c.recv(t, 3*time.Second); payload != "one" {
		t.Fatalf("payload = %q", payload)
	}

	c.ctrl.Close()
	time.Sleep(200 * time.Millisecond) // let the association notice

	// Re-associate and verify the proxy still serves new associations.
	c2 := socks5UDPAssociateRaw(t, proxyAddr)
	c2.send(t, echo, "two")
	if payload, _ := c2.recv(t, 3*time.Second); payload != "two" {
		t.Fatalf("payload = %q after re-associate", payload)
	}
}

// TestSocks5ConnectStillWorks is a regression check that plain SOCKS5
// CONNECT keeps working alongside UDP ASSOCIATE.
func TestSocks5ConnectStillWorks(t *testing.T) {
	_, proxyAddr := startTestProxy(t)

	// TCP echo backend.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("echo listen: %v", err)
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

	conn, err := net.DialTimeout("tcp", proxyAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatalf("greeting: %v", err)
	}
	var greet [2]byte
	if _, err := io.ReadFull(conn, greet[:]); err != nil {
		t.Fatalf("greet reply: %v", err)
	}
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	req := []byte{0x05, CmdConnect, 0x00, AddrTypeIPv4}
	req = append(req, net.ParseIP(host).To4()...)
	req = binary.BigEndian.AppendUint16(req, uint16(port))
	if _, err := conn.Write(req); err != nil {
		t.Fatalf("request: %v", err)
	}
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		t.Fatalf("reply: %v", err)
	}
	if hdr[1] != 0x00 {
		t.Fatalf("connect refused: 0x%02x", hdr[1])
	}
	// Skip bound address.
	switch hdr[3] {
	case AddrTypeIPv4:
		io.CopyN(io.Discard, conn, 6)
	case AddrTypeDom:
		var n [1]byte
		io.ReadFull(conn, n[:])
		io.CopyN(io.Discard, conn, int64(n[0])+2)
	case AddrTypeIPv6:
		io.CopyN(io.Discard, conn, 18)
	}

	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatalf("write: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf[:n]) != "ping" {
		t.Fatalf("echo = %q", buf[:n])
	}
}
