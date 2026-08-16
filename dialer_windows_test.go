//go:build windows

package main

import (
	"encoding/binary"
	"net"
	"testing"
	"time"
)

// TestIPUnicastIfOptionValue verifies the IP_UNICAST_IF socket option value
// encoding: the interface index in network (big-endian) byte order, per the
// Windows documentation. A wrong byte order here silently binds sockets to
// interface 16777216 instead of interface 1.
func TestIPUnicastIfOptionValue(t *testing.T) {
	v := ipUnicastIfOptionValue(1)
	if v != [4]byte{0, 0, 0, 1} {
		t.Fatalf("value for index 1 = %v, want 00 00 00 01", v)
	}
	v = ipUnicastIfOptionValue(0x11223344)
	if binary.BigEndian.Uint32(v[:]) != 0x11223344 {
		t.Fatalf("roundtrip failed: %v", v)
	}
}

// TestForceInterfaceZeroIndex verifies a zero (unknown) interface index is a
// no-op, so sockets without a resolved NIC still dial with just the source
// address binding.
func TestForceInterfaceZeroIndex(t *testing.T) {
	// Without a real socket we can only exercise the guard; a nil RawConn
	// is never passed because the function returns before using it.
	if err := forceInterface(nil, "tcp4", 0); err != nil {
		t.Fatalf("zero index must be a no-op, got %v", err)
	}
}

// TestLocalAddrForFamily verifies source address selection per network.
func TestLocalAddrForFamily(t *testing.T) {
	lb := &Backend{Address: "192.0.2.10:0", Address6: "[2001:db8::10]:0", probeable: true}
	a4, err := localAddrFor(lb, "tcp4")
	if err != nil {
		t.Fatal(err)
	}
	if got := a4.String(); got != "192.0.2.10:0" {
		t.Fatalf("tcp4 local = %s", got)
	}
	a6, err := localAddrFor(lb, "udp6")
	if err != nil {
		t.Fatal(err)
	}
	if got := a6.String(); got != "[2001:db8::10]:0" {
		t.Fatalf("udp6 local = %s", got)
	}

	noV6 := &Backend{Address: "192.0.2.10:0", probeable: true}
	if _, err := localAddrFor(noV6, "tcp6"); err == nil {
		t.Fatal("expected error for missing IPv6 source")
	}

	// Forward-mode targets are remote hosts: nothing to bind.
	fwd := &Backend{Address: "203.0.113.5:9930"}
	a, err := localAddrFor(fwd, "tcp4")
	if err != nil || a != nil {
		t.Fatalf("forward-mode local addr = %v, %v; want nil, nil", a, err)
	}
}

// TestDialTargetFamilySelection verifies the address family routing rules.
func TestDialTargetFamilySelection(t *testing.T) {
	lb := &Backend{Address: "192.0.2.10:0"}
	if _, err := dialTarget(nil, lb, net.JoinHostPort("2001:db8::1", "443"), time.Second); err == nil {
		t.Fatal("IPv6 destination must fail clearly without an IPv6 source")
	} else if got := err.Error(); len(got) == 0 || !contains(got, "IPv6") {
		t.Fatalf("error should mention IPv6, got: %v", err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
