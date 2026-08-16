package main

import (
	"encoding/binary"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"
)

// SOCKS5 UDP ASSOCIATE server side (RFC 1928) for the local proxy listener.
// One association = one ephemeral UDP socket plus the TCP control
// connection; when the control connection closes, the association and all
// its per-destination sessions are torn down.

// udpAssocIdleTimeout closes an association after this much inactivity.
const udpAssocIdleTimeout = 90 * time.Second

type udpSession struct {
	remote    net.Conn // connected UDP socket dispatched through a backend
	lastSeen  time.Time
	closeOnce sync.Once
}

func (s *udpSession) close() {
	s.closeOnce.Do(func() { s.remote.Close() })
}

// handleSocks5UDPAssociate implements CMD=0x03. The client then sends
// SOCKS5-framed datagrams to the advertised UDP endpoint; each datagram is
// dispatched through the backends like any other connection.
func (s *ProxyServer) handleSocks5UDPAssociate(conn net.Conn, requestedDest string) {
	clientAddr, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		writeSocks5UDPReply(conn, socks5GeneralFailure, nil, 0)
		return
	}

	// RFC 1928: DST.PORT of the request is the port the client expects to
	// send UDP from. When it is 0 (common), the port is learned from the
	// first datagram that arrives from the client's IP.
	announcedPort := 0
	if _, portStr, err := net.SplitHostPort(requestedDest); err == nil {
		if p, err := strconv.Atoi(portStr); err == nil {
			announcedPort = p
		}
	}

	// Bind the relay endpoint on the same IP the client used for the
	// control connection, so the reply address is valid from its point of
	// view even when the listener is 0.0.0.0.
	var replyIP net.IP
	if tcpLocal, ok := conn.LocalAddr().(*net.TCPAddr); ok && tcpLocal.IP.To4() != nil {
		replyIP = tcpLocal.IP.To4()
	}
	bindIP := replyIP
	if bindIP == nil {
		bindIP = net.IPv4zero
	}
	udpSock, err := net.ListenUDP("udp", &net.UDPAddr{IP: bindIP})
	if err != nil {
		s.log(fmt.Sprintf("[WARN] SOCKS5 UDP associate listen: %v", err))
		writeSocks5UDPReply(conn, socks5GeneralFailure, nil, 0)
		return
	}
	relayPort := udpSock.LocalAddr().(*net.UDPAddr).Port

	writeSocks5UDPReply(conn, socks5Success, replyIP, uint16(relayPort))
	s.log(fmt.Sprintf("[DEBUG] SOCKS5 UDP associate from %s relay %s:%d", clientAddr, replyIP, relayPort))

	a := &udpAssoc{
		proxy:      s,
		conn:       conn,
		udpSock:    udpSock,
		client:     clientAddr,
		clientPort: announcedPort,
		sessions:   make(map[string]*udpSession),
	}
	a.run()
}

// writeSocks5UDPReply sends a SOCKS5 reply carrying BND.ADDR/BND.PORT.
func writeSocks5UDPReply(conn net.Conn, status byte, bnd net.IP, port uint16) {
	if bnd == nil {
		bnd = net.IPv4zero
	}
	if v4 := bnd.To4(); v4 != nil {
		reply := append([]byte{SocksVersion5, status, 0, AddrTypeIPv4}, v4...)
		reply = binary.BigEndian.AppendUint16(reply, port)
		conn.Write(reply)
		return
	}
	reply := append([]byte{SocksVersion5, status, 0, AddrTypeIPv6}, bnd.To16()...)
	reply = binary.BigEndian.AppendUint16(reply, port)
	conn.Write(reply)
}

type udpAssoc struct {
	proxy   *ProxyServer
	conn    net.Conn
	udpSock *net.UDPConn
	client  *net.TCPAddr

	// clientPort is the UDP port the client sends from: announced in the
	// association request, or learned from the first datagram. Guarded by
	// mu (readers in replyPump, writer in the run loop).
	mu         sync.Mutex
	clientPort int
	sessions   map[string]*udpSession
	closed     bool
}

// clientUDPAddr returns the endpoint replies are sent to, learning the port
// from the given source when it was not announced.
func (a *udpAssoc) clientUDPAddr(from *net.UDPAddr) *net.UDPAddr {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.clientPort == 0 && from != nil && from.Port != 0 {
		a.clientPort = from.Port
	}
	return &net.UDPAddr{IP: a.client.IP, Port: a.clientPort}
}

// sourcePortAllowed validates the sender's UDP port once the client port is
// known (announced or learned).
func (a *udpAssoc) sourcePortAllowed(from *net.UDPAddr) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.clientPort == 0 {
		return true // not learned yet; the next line learns it
	}
	return from.Port == a.clientPort
}

func (a *udpAssoc) learnClientPort(from *net.UDPAddr) {
	a.mu.Lock()
	if a.clientPort == 0 && from != nil {
		a.clientPort = from.Port
	}
	a.mu.Unlock()
}

// run pumps datagrams until the client closes the control connection, the
// association idles out, or the proxy stops.
func (a *udpAssoc) run() {
	defer a.closeAll()

	// Terminate on control-connection shutdown (client close, proxy stop).
	ctrlDown := make(chan struct{})
	go func() {
		defer close(ctrlDown)
		buf := make([]byte, 512)
		for {
			if _, err := a.conn.Read(buf); err != nil {
				return
			}
		}
	}()

	// Periodic sweep of idle per-destination sessions.
	sweep := time.NewTicker(udpAssocIdleTimeout / 3)
	defer sweep.Stop()

	buf := make([]byte, 64*1024)
	for {
		_ = a.udpSock.SetReadDeadline(time.Now().Add(udpAssocIdleTimeout))
		// Exactly one reader goroutine is alive at a time, and it owns buf
		// until its result is consumed below.
		type udpRead struct {
			n    int
			from *net.UDPAddr
		}
		reads := make(chan udpRead, 1)
		go func() {
			n, from, err := a.udpSock.ReadFromUDP(buf)
			if err != nil {
				n = 0
			}
			reads <- udpRead{n: n, from: from}
		}()

		var r udpRead
		select {
		case r = <-reads:
		case <-ctrlDown:
			_ = a.udpSock.SetReadDeadline(time.Now())
			<-reads
			return
		case <-sweep.C:
			a.sweepIdle()
			// Keep the same pending read: spawning a second reader here
			// would race on buf.
			r = <-reads
		}
		if r.n == 0 {
			return // idle timeout or socket closed
		}
		from := r.from

		// Client endpoint validation: only the association owner (same IP,
		// announced or learned source port) may send.
		if from == nil || !from.IP.Equal(a.client.IP) {
			a.proxy.log(fmt.Sprintf("[WARN] SOCKS5 UDP datagram from unexpected source %v dropped", from))
			continue
		}
		if !a.sourcePortAllowed(from) {
			continue
		}
		a.learnClientPort(from)

		hdrLen, dst, perr := parseSocks5UDPHeader(buf[:r.n])
		if perr != nil {
			// Malformed or fragmented (FRAG != 0): drop silently per RFC.
			a.proxy.log(fmt.Sprintf("[DEBUG] SOCKS5 UDP drop: %v", perr))
			continue
		}
		a.forward(from, dst, buf[hdrLen:r.n])
	}
}

// sweepIdle closes per-destination sessions that have not been used for a
// while; the association itself stays up.
func (a *udpAssoc) sweepIdle() {
	cutoff := time.Now().Add(-udpAssocIdleTimeout)
	a.mu.Lock()
	var stale []string
	for dst, sess := range a.sessions {
		if sess.lastSeen.Before(cutoff) {
			stale = append(stale, dst)
		}
	}
	a.mu.Unlock()
	for _, dst := range stale {
		a.closeSession(dst)
	}
}

// forward sends one client datagram to dst through the dispatched backends,
// reusing the per-destination session.
func (a *udpAssoc) forward(client *net.UDPAddr, dst string, payload []byte) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	sess := a.sessions[dst]
	if sess == nil {
		remote, _, _, err := DialBackendUDP(a.proxy.dispatcher, dst)
		if err != nil {
			a.mu.Unlock()
			a.proxy.log(fmt.Sprintf("[WARN] SOCKS5 UDP dial %s: %v", dst, err))
			return
		}
		sess = &udpSession{remote: remote}
		a.sessions[dst] = sess
		go a.replyPump(sess, dst)
	}
	sess.lastSeen = time.Now()
	a.mu.Unlock()

	if _, err := sess.remote.Write(payload); err != nil {
		a.closeSession(dst)
	}
}

// replyPump relays responses of one destination back to the client with the
// SOCKS5 UDP header.
func (a *udpAssoc) replyPump(sess *udpSession, dst string) {
	buf := make([]byte, 64*1024)
	for {
		_ = sess.remote.SetReadDeadline(time.Now().Add(udpAssocIdleTimeout))
		n, err := sess.remote.Read(buf)
		if err != nil {
			a.closeSession(dst)
			return
		}
		sess.lastSeen = time.Now()

		peer := dst
		if remoteAddr := sess.remote.RemoteAddr(); remoteAddr != nil {
			peer = remoteAddr.String()
		}
		hdr, herr := encodeSocks5UDPHeader(peer)
		if herr != nil {
			continue
		}
		out := append(hdr, buf[:n]...)
		if _, werr := a.udpSock.WriteToUDP(out, a.clientUDPAddr(nil)); werr != nil {
			a.closeSession(dst)
			return
		}
	}
}

func (a *udpAssoc) closeSession(dst string) {
	a.mu.Lock()
	sess := a.sessions[dst]
	delete(a.sessions, dst)
	a.mu.Unlock()
	if sess != nil {
		sess.close()
	}
}

func (a *udpAssoc) closeAll() {
	a.mu.Lock()
	a.closed = true
	sessions := a.sessions
	a.sessions = make(map[string]*udpSession)
	a.mu.Unlock()

	for _, sess := range sessions {
		sess.close()
	}
	_ = a.udpSock.Close()
	_ = a.conn.Close()
}
