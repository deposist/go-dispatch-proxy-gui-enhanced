package main

import (
	"fmt"
	"net"
	"time"

	"github.com/miekg/dns"
)

// dnsRelay answers DNS queries on the loopback interface and forwards them to
// upstream resolvers. With a SOCKS5 upstream set, queries travel through the
// proxy so resolution happens on the VPN side; otherwise they are dispatched
// across the selected NICs.
type dnsRelay struct {
	dispatcher *Dispatcher
	upstream   *upstreamProxy // may be nil
	resolvers  []string       // host:port
	udp        *dns.Server
	tcp        *dns.Server
}

func newDNSRelay(d *Dispatcher, up *upstreamProxy, resolvers []string) *dnsRelay {
	if len(resolvers) == 0 {
		resolvers = []string{"1.1.1.1:53", "8.8.8.8:53"}
	}
	return &dnsRelay{dispatcher: d, upstream: up, resolvers: resolvers}
}

func (r *dnsRelay) Start(addr string) error {
	mux := dns.NewServeMux()
	mux.HandleFunc(".", r.handle)

	r.udp = &dns.Server{Addr: addr, Net: "udp", Handler: mux}
	r.tcp = &dns.Server{Addr: addr, Net: "tcp", Handler: mux}

	ready := make(chan struct{}, 2)
	fail := make(chan error, 2)
	for _, srv := range []*dns.Server{r.udp, r.tcp} {
		srv.NotifyStartedFunc = func() { ready <- struct{}{} }
	}

	go func() {
		if err := r.udp.ListenAndServe(); err != nil {
			fail <- err
		}
	}()
	go func() {
		if err := r.tcp.ListenAndServe(); err != nil {
			fail <- err
		}
	}()

	started := 0
	for started < 2 {
		select {
		case <-ready:
			started++
		case err := <-fail:
			r.Stop() // do not leak the server that did start
			return fmt.Errorf("dns listen: %w", err)
		case <-time.After(2 * time.Second):
			r.Stop()
			return fmt.Errorf("dns listen: startup timeout")
		}
	}
	return nil
}

func (r *dnsRelay) Stop() {
	if r.udp != nil {
		_ = r.udp.Shutdown()
	}
	if r.tcp != nil {
		_ = r.tcp.Shutdown()
	}
}

func (r *dnsRelay) handle(w dns.ResponseWriter, req *dns.Msg) {
	resp := r.forward(req)
	_ = w.WriteMsg(resp)
}

func (r *dnsRelay) forward(req *dns.Msg) *dns.Msg {
	for _, resolver := range r.resolvers {
		resp, err := r.exchange(req, resolver)
		if err == nil {
			resp.Id = req.Id
			return resp
		}
	}

	resp := new(dns.Msg)
	resp.SetRcode(req, dns.RcodeServerFailure)
	return resp
}

// exchange forwards a query to one resolver over TCP: through the SOCKS5
// upstream when set, otherwise dispatched across the backends. TCP avoids UDP
// truncation and lets remote DNS work through the proxy.
func (r *dnsRelay) exchange(req *dns.Msg, resolver string) (*dns.Msg, error) {
	var conn net.Conn
	var err error
	if r.upstream != nil {
		conn, err = socks5Dial(r.upstream.addr, resolver)
	} else {
		conn, _, _, err = DialBackend(r.dispatcher, resolver)
	}
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	dnsConn := &dns.Conn{Conn: conn}
	_ = dnsConn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := dnsConn.WriteMsg(req); err != nil {
		return nil, err
	}
	return dnsConn.ReadMsg()
}
