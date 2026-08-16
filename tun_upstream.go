package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"
)

// socks5Dial connects to a SOCKS5 proxy at proxyAddr (no auth) and requests a
// connection to dst (host:port). The returned net.Conn is the relayed tunnel.
func socks5Dial(proxyAddr, dst string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(dst)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("socks5: invalid port %q", portStr)
	}

	conn, err := net.DialTimeout("tcp", proxyAddr, 10*time.Second)
	if err != nil {
		return nil, err
	}

	// Greeting: one method, NO AUTHENTICATION.
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		conn.Close()
		return nil, fmt.Errorf("socks5: write greeting: %w", err)
	}
	var greet [2]byte
	if _, err := io.ReadFull(conn, greet[:]); err != nil {
		conn.Close()
		return nil, fmt.Errorf("socks5: read greeting reply: %w", err)
	}
	if greet[0] != 0x05 || greet[1] != 0x00 {
		conn.Close()
		return nil, fmt.Errorf("socks5: proxy refused no-auth (reply %x)", greet)
	}

	// CONNECT request, IPv4 / IPv6 / domain destination.
	ip := net.ParseIP(host)
	var req []byte
	if v4 := ip.To4(); v4 != nil {
		req = []byte{0x05, 0x01, 0x00, 0x01, v4[0], v4[1], v4[2], v4[3]}
		req = binary.BigEndian.AppendUint16(req, uint16(port))
	} else if ip != nil {
		req = append([]byte{0x05, 0x01, 0x00, 0x04}, ip.To16()...)
		req = binary.BigEndian.AppendUint16(req, uint16(port))
	} else {
		if len(host) > 255 {
			conn.Close()
			return nil, fmt.Errorf("socks5: host too long")
		}
		req = append([]byte{0x05, 0x01, 0x00, 0x03, byte(len(host))}, host...)
		req = binary.BigEndian.AppendUint16(req, uint16(port))
	}
	if _, err := conn.Write(req); err != nil {
		conn.Close()
		return nil, fmt.Errorf("socks5: write request: %w", err)
	}

	// Reply: VER REP RSV ATYP, then bound address and port.
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		conn.Close()
		return nil, fmt.Errorf("socks5: read reply: %w", err)
	}
	if hdr[1] != 0x00 {
		conn.Close()
		return nil, fmt.Errorf("socks5: connect refused (code 0x%02x)", hdr[1])
	}
	switch hdr[3] {
	case 0x01:
		_, err = io.CopyN(io.Discard, conn, 4+2)
	case 0x03:
		var n [1]byte
		if _, err = io.ReadFull(conn, n[:]); err == nil {
			_, err = io.CopyN(io.Discard, conn, int64(n[0])+2)
		}
	case 0x04:
		_, err = io.CopyN(io.Discard, conn, 16+2)
	default:
		err = fmt.Errorf("socks5: unknown address type 0x%02x", hdr[3])
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("socks5: read bound address: %w", err)
	}
	return conn, nil
}
