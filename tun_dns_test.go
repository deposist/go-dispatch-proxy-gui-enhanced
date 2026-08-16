package main

import (
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func freeTCPPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// TestDNSRelayForwardsThroughDispatcher exercises the loopback DNS relay end to
// end: a query is answered by forwarding over TCP through the source-IP-bound
// dispatcher to a fake upstream resolver.
func TestDNSRelayForwardsThroughDispatcher(t *testing.T) {
	upstreamPort := freeTCPPort(t)
	relayPort := freeTCPPort(t)

	upstream := &dns.Server{
		Addr: net.JoinHostPort("127.0.0.2", strconv.Itoa(upstreamPort)),
		Net:  "tcp",
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
			m := new(dns.Msg)
			m.SetReply(r)
			m.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.ParseIP("1.2.3.4"),
			}}
			_ = w.WriteMsg(m)
		}),
	}
	upstreamReady := make(chan struct{})
	upstream.NotifyStartedFunc = func() { close(upstreamReady) }
	go func() { _ = upstream.ListenAndServe() }()
	defer func() { _ = upstream.Shutdown() }()
	select {
	case <-upstreamReady:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream DNS server did not start")
	}

	backends := parseLoadBalancers([]string{"127.0.0.2"}, false)
	d := NewDispatcher(backends)

	relay := newDNSRelay(d, nil, []string{net.JoinHostPort("127.0.0.2", strconv.Itoa(upstreamPort))})
	if err := relay.Start(net.JoinHostPort("127.0.0.1", strconv.Itoa(relayPort))); err != nil {
		t.Fatalf("relay start: %v", err)
	}
	defer relay.Stop()

	c := &dns.Client{Timeout: 5 * time.Second}
	m := new(dns.Msg)
	m.SetQuestion("example.com.", dns.TypeA)
	resp, _, err := c.Exchange(m, net.JoinHostPort("127.0.0.1", strconv.Itoa(relayPort)))
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if len(resp.Answer) != 1 {
		t.Fatalf("want 1 answer, got %d", len(resp.Answer))
	}
	a, ok := resp.Answer[0].(*dns.A)
	if !ok {
		t.Fatalf("answer is %T, want *dns.A", resp.Answer[0])
	}
	if a.A.String() != "1.2.3.4" {
		t.Fatalf("want 1.2.3.4, got %s", a.A)
	}
}
