package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"
)

// socks5 UDP ASSOCIATE client per RFC 1928. The association owns a TCP
// control connection plus a UDP socket; datagrams to and from the relay
// carry the SOCKS5 UDP request/reply header (RSV RSV FRAG ATYP DST.ADDR
// DST.PORT payload).

const (
	socks5FragNone = 0x00
)

// socks5UDPAssociation is one UDP ASSOCIATE session with a SOCKS5 server.
type socks5UDPAssociation struct {
	ctrl  net.Conn     // lifetime control connection; closing it ends the association
	conn  *net.UDPConn // local UDP socket talking to the relay
	relay *net.UDPAddr // relay endpoint (BND.ADDR:BND.PORT, with 0.0.0.0 resolved to the proxy address)
}

// socks5UDPAssociate negotiates a SOCKS5 UDP ASSOCIATE with the proxy at
// proxyAddr (no-auth) and returns the live association. The caller owns it
// and must Close it to release the control connection and the UDP socket.
func socks5UDPAssociate(proxyAddr string, timeout time.Duration) (*socks5UDPAssociation, error) {
	proxyHost, _, err := net.SplitHostPort(proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("socks5 udp: invalid proxy address %q: %w", proxyAddr, err)
	}

	ctrl, err := net.DialTimeout("tcp", proxyAddr, timeout)
	if err != nil {
		return nil, fmt.Errorf("socks5 udp: dial control: %w", err)
	}

	// Greeting: one method, NO AUTHENTICATION.
	if _, err := ctrl.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		ctrl.Close()
		return nil, fmt.Errorf("socks5 udp: write greeting: %w", err)
	}
	var greet [2]byte
	if _, err := io.ReadFull(ctrl, greet[:]); err != nil {
		ctrl.Close()
		return nil, fmt.Errorf("socks5 udp: read greeting reply: %w", err)
	}
	if greet[0] != 0x05 || greet[1] != 0x00 {
		ctrl.Close()
		return nil, fmt.Errorf("socks5 udp: proxy refused no-auth (reply %x)", greet)
	}

	// UDP ASSOCIATE request with DST.ADDR 0.0.0.0:0 (we send from an
	// ephemeral port; most servers ignore this field).
	req := []byte{0x05, CmdUDPAssociate, 0x00, AddrTypeIPv4, 0, 0, 0, 0, 0, 0}
	if _, err := ctrl.Write(req); err != nil {
		ctrl.Close()
		return nil, fmt.Errorf("socks5 udp: write request: %w", err)
	}

	bndHost, bndPort, err := readSocks5ReplyBound(ctrl)
	if err != nil {
		ctrl.Close()
		return nil, fmt.Errorf("socks5 udp: read reply: %w", err)
	}

	// Practical compatibility: many servers reply 0.0.0.0 (or ::) meaning
	// "same address as the TCP connection"; per RFC 1928 the client must
	// then use the address it connected to.
	relayHost := bndHost
	if ip := net.ParseIP(bndHost); ip == nil || ip.IsUnspecified() {
		relayHost = proxyHost
	}
	if bndPort == 0 {
		ctrl.Close()
		return nil, errors.New("socks5 udp: relay returned port 0")
	}
	relayAddr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(relayHost, strconv.Itoa(bndPort)))
	if err != nil {
		ctrl.Close()
		return nil, fmt.Errorf("socks5 udp: resolve relay: %w", err)
	}

	udpConn, err := net.ListenUDP("udp", nil)
	if err != nil {
		ctrl.Close()
		return nil, fmt.Errorf("socks5 udp: socket: %w", err)
	}

	return &socks5UDPAssociation{ctrl: ctrl, conn: udpConn, relay: relayAddr}, nil
}

// readSocks5ReplyBound reads a SOCKS5 command reply and returns BND.ADDR
// (as host string) and BND.PORT.
func readSocks5ReplyBound(conn net.Conn) (string, int, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return "", 0, err
	}
	if hdr[0] != 0x05 {
		return "", 0, fmt.Errorf("bad reply version 0x%02x", hdr[0])
	}
	if hdr[1] != 0x00 {
		return "", 0, fmt.Errorf("associate refused (code 0x%02x)", hdr[1])
	}

	var host string
	switch hdr[3] {
	case AddrTypeIPv4:
		b := make([]byte, 4)
		if _, err := io.ReadFull(conn, b); err != nil {
			return "", 0, err
		}
		host = net.IP(b).String()
	case AddrTypeDom:
		var n [1]byte
		if _, err := io.ReadFull(conn, n[:]); err != nil {
			return "", 0, err
		}
		b := make([]byte, n[0])
		if _, err := io.ReadFull(conn, b); err != nil {
			return "", 0, err
		}
		host = string(b)
	case AddrTypeIPv6:
		b := make([]byte, 16)
		if _, err := io.ReadFull(conn, b); err != nil {
			return "", 0, err
		}
		host = net.IP(b).String()
	default:
		return "", 0, fmt.Errorf("unknown address type 0x%02x", hdr[3])
	}

	var portBuf [2]byte
	if _, err := io.ReadFull(conn, portBuf[:]); err != nil {
		return "", 0, err
	}
	return host, int(binary.BigEndian.Uint16(portBuf[:])), nil
}

// encodeSocks5UDPHeader builds the 10+ byte SOCKS5 UDP datagram header for
// dst ("host:port"; host may be an IPv4/IPv6 literal or a domain).
func encodeSocks5UDPHeader(dst string) ([]byte, error) {
	host, portStr, err := net.SplitHostPort(dst)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("socks5 udp: invalid port %q", portStr)
	}

	var hdr []byte
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			hdr = append([]byte{0x00, 0x00, socks5FragNone, AddrTypeIPv4}, v4...)
		} else {
			hdr = append([]byte{0x00, 0x00, socks5FragNone, AddrTypeIPv6}, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			return nil, errors.New("socks5 udp: host too long")
		}
		hdr = append([]byte{0x00, 0x00, socks5FragNone, AddrTypeDom, byte(len(host))}, host...)
	}
	return binary.BigEndian.AppendUint16(hdr, uint16(port)), nil
}

// parseSocks5UDPHeader parses a received SOCKS5 UDP datagram. It returns the
// payload start offset, the source host:port, and an error for malformed
// datagrams or unsupported fragmentation (FRAG != 0).
func parseSocks5UDPHeader(buf []byte) (int, string, error) {
	if len(buf) < 4 {
		return 0, "", errors.New("socks5 udp: datagram too short")
	}
	if buf[0] != 0x00 || buf[1] != 0x00 {
		return 0, "", errors.New("socks5 udp: nonzero RSV in datagram")
	}
	if buf[2] != socks5FragNone {
		return 0, "", errors.New("socks5 udp: fragmented datagrams are not supported")
	}

	var host string
	off := 4
	switch buf[3] {
	case AddrTypeIPv4:
		if len(buf) < off+4+2 {
			return 0, "", errors.New("socks5 udp: truncated IPv4 datagram")
		}
		host = net.IP(buf[off : off+4]).String()
		off += 4
	case AddrTypeDom:
		if len(buf) < off+1 {
			return 0, "", errors.New("socks5 udp: truncated domain datagram")
		}
		n := int(buf[off])
		off++
		if len(buf) < off+n+2 {
			return 0, "", errors.New("socks5 udp: truncated domain datagram")
		}
		host = string(buf[off : off+n])
		off += n
	case AddrTypeIPv6:
		if len(buf) < off+16+2 {
			return 0, "", errors.New("socks5 udp: truncated IPv6 datagram")
		}
		host = net.IP(buf[off : off+16]).String()
		off += 16
	default:
		return 0, "", fmt.Errorf("socks5 udp: unknown address type 0x%02x", buf[3])
	}

	port := int(binary.BigEndian.Uint16(buf[off : off+2]))
	off += 2
	return off, net.JoinHostPort(host, strconv.Itoa(port)), nil
}

// SendTo wraps payload in a SOCKS5 UDP header addressed to dst (fixed per
// association when used from the TUN forwarder) and sends it to the relay.
func (a *socks5UDPAssociation) SendTo(dst string, payload []byte) error {
	hdr, err := encodeSocks5UDPHeader(dst)
	if err != nil {
		return err
	}
	buf := append(hdr, payload...)
	_, err = a.conn.WriteToUDP(buf, a.relay)
	return err
}

// Read receives one datagram from the relay, strips and validates its SOCKS5
// UDP header, copies the payload to the front of buf, and returns the source
// host:port. Datagrams from other sources and malformed or fragmented ones
// are dropped with a nil error, so the caller keeps reading.
func (a *socks5UDPAssociation) Read(buf []byte) (int, string, error) {
	for {
		n, from, err := a.conn.ReadFromUDP(buf)
		if err != nil {
			return 0, "", err
		}
		// Accept replies from the relay IP; some servers answer from a
		// port other than the advertised one.
		if from == nil || !sameIP(from.IP, a.relay.IP) {
			continue
		}
		off, src, err := parseSocks5UDPHeader(buf[:n])
		if err != nil {
			continue
		}
		copy(buf, buf[off:n])
		return n - off, src, nil
	}
}

// SetReadDeadline arms the idle deadline on the UDP socket.
func (a *socks5UDPAssociation) SetReadDeadline(t time.Time) error {
	return a.conn.SetReadDeadline(t)
}

// Closed reports whether the control connection has been shut down by the
// server (association terminated).
func (a *socks5UDPAssociation) watchCtrl(onDown func()) {
	go func() {
		buf := make([]byte, 512)
		for {
			if _, err := a.ctrl.Read(buf); err != nil {
				onDown()
				return
			}
			// Data on the control connection is unexpected; per RFC the
			// server may only close it.
		}
	}()
}

// Close tears the association down: the UDP socket first, then the control
// connection, which tells the server to release the relay.
func (a *socks5UDPAssociation) Close() {
	if a.conn != nil {
		_ = a.conn.Close()
	}
	if a.ctrl != nil {
		_ = a.ctrl.Close()
	}
}

func sameIP(a, b net.IP) bool {
	return a != nil && b != nil && a.Equal(b)
}
