package main

import (
	"math/big"
	"testing"
	"time"
)

// testBackends builds n backends with the given user weights. Addresses are
// TEST-NET placeholders: tests that really dial override netDial or use
// loopback addresses.
func testBackends(weights ...int) []*Backend {
	backends := make([]*Backend, len(weights))
	for i, w := range weights {
		backends[i] = &Backend{
			Address:         "192.0.2.10:0",
			Interface:       "test" + string(rune('a'+i)),
			IfIndex:         0,
			ContentionRatio: w,
			probeable:       false,
		}
	}
	return backends
}

// TestDispatcherWeightedSelection verifies the manual weighted round robin:
// with weights 3:1 the first backend is selected three times out of four.
func TestDispatcherWeightedSelection(t *testing.T) {
	d := NewDispatcher(testBackends(3, 1))
	counts := map[string]int{}
	for i := 0; i < 400; i++ {
		lb, idx := d.Next()
		if lb == nil {
			t.Fatal("no backend returned")
		}
		if idx < 0 || idx > 1 {
			t.Fatalf("unexpected index %d", idx)
		}
		counts[lb.Interface]++
	}
	first, second := counts["testa"], counts["testb"]
	if first != 300 || second != 100 {
		t.Fatalf("weighted selection broken: got %d:%d, want 300:100", first, second)
	}
}

// TestDispatcherSkipsDownBackend verifies the circuit breaker: a down backend
// receives no new connections while a healthy one is available.
func TestDispatcherSkipsDownBackend(t *testing.T) {
	backends := testBackends(1, 1)
	d := NewDispatcher(backends)
	cfg := DefaultDispatchConfig().Health
	for i := 0; i < cfg.DownAfter; i++ {
		backends[1].health.reportFailure(&cfg)
	}
	if backends[1].health.State() != StateDown {
		t.Fatalf("backend should be DOWN, got %s", backends[1].health.State())
	}
	for i := 0; i < 50; i++ {
		lb, _ := d.Next()
		if lb == nil {
			t.Fatal("no backend returned")
		}
		if lb == backends[1] {
			t.Fatal("down backend was selected")
		}
	}
}

// TestDispatcherAllDownFallsBack verifies that when every circuit is open the
// dispatcher still returns a backend instead of refusing to dial.
func TestDispatcherAllDownFallsBack(t *testing.T) {
	backends := testBackends(1, 1)
	d := NewDispatcher(backends)
	cfg := DefaultDispatchConfig().Health
	for _, b := range backends {
		for i := 0; i < cfg.DownAfter; i++ {
			b.health.reportFailure(&cfg)
		}
	}
	lb, _ := d.Next()
	if lb == nil {
		t.Fatal("dispatcher returned nil with all backends down")
	}
}

// TestDispatcherRecovery verifies DOWN -> RECOVERING -> HEALTHY: the backend
// rejoins selection only after enough consecutive successes.
func TestDispatcherRecovery(t *testing.T) {
	backends := testBackends(1, 1)
	d := NewDispatcher(backends)
	cfg := DefaultDispatchConfig().Health
	for i := 0; i < cfg.DownAfter; i++ {
		backends[0].health.reportFailure(&cfg)
	}
	if backends[0].health.State() != StateDown {
		t.Fatalf("want DOWN, got %s", backends[0].health.State())
	}

	backends[0].health.reportSuccess(time.Millisecond, &cfg)
	if backends[0].health.State() != StateRecovering {
		t.Fatalf("want RECOVERING after one success, got %s", backends[0].health.State())
	}

	backends[0].health.reportSuccess(time.Millisecond, &cfg)
	if backends[0].health.State() != StateHealthy {
		t.Fatalf("want HEALTHY after recovery threshold, got %s", backends[0].health.State())
	}

	// Rejoined: it must be selectable again.
	seen := false
	for i := 0; i < 50; i++ {
		if lb, _ := d.Next(); lb == backends[0] {
			seen = true
			break
		}
	}
	if !seen {
		t.Fatal("recovered backend never selected")
	}
}

// TestSmartModeKeepsUserWeight verifies Smart mode: the user weight still
// rules the ratio, and an unhealthy backend loses share but not presence.
func TestSmartModeKeepsUserWeight(t *testing.T) {
	backends := testBackends(4, 4)
	cfg := DefaultDispatchConfig()
	cfg.Smart = true
	d := NewDispatcherWithConfig(backends, cfg)

	counts := map[string]int{}
	for i := 0; i < 400; i++ {
		lb, _ := d.Next()
		counts[lb.Interface]++
	}
	// Both healthy: 50:50 as with manual mode.
	if counts["testa"] != 200 || counts["testb"] != 200 {
		t.Fatalf("smart mode broke healthy balance: %d:%d", counts["testa"], counts["testb"])
	}

	// Degrade one: effective weight drops from 4 to ~1, so the healthy one
	// takes about 4 out of 5 selections.
	hcfg := cfg.Health
	for i := 0; i < hcfg.DegradeAfter; i++ {
		backends[1].health.reportFailure(&hcfg)
	}
	if backends[1].health.State() != StateDegraded {
		t.Fatalf("want DEGRADED, got %s", backends[1].health.State())
	}
	counts = map[string]int{}
	for i := 0; i < 400; i++ {
		lb, _ := d.Next()
		counts[lb.Interface]++
	}
	healthy, degraded := counts["testa"], counts["testb"]
	if healthy < 280 || degraded > 120 {
		t.Fatalf("smart mode did not shift load away from degraded backend: %d:%d", healthy, degraded)
	}
	// User weight must still matter: with 4:4 and one degraded the ratio is
	// about 4:1, not 0:1 - the degraded link keeps a reduced share.
	if degraded == 0 {
		t.Fatal("degraded backend fully excluded in smart mode")
	}
}

// TestManualModeIgnoresHealthFactor verifies adaptive scoring does not leak
// into the default Manual mode.
func TestManualModeIgnoresHealthFactor(t *testing.T) {
	backends := testBackends(2, 2)
	d := NewDispatcher(backends) // manual (default)
	hcfg := DefaultDispatchConfig().Health
	for i := 0; i < hcfg.DegradeAfter; i++ {
		backends[1].health.reportFailure(&hcfg)
	}
	counts := map[string]int{}
	for i := 0; i < 200; i++ {
		lb, _ := d.Next()
		counts[lb.Interface]++
	}
	if counts["testa"] != 100 || counts["testb"] != 100 {
		t.Fatalf("manual mode affected by health: %d:%d", counts["testa"], counts["testb"])
	}
}

// TestRecoveringBackendReducedShare verifies a recovering backend is used,
// but less than a healthy one.
func TestRecoveringBackendReducedShare(t *testing.T) {
	backends := testBackends(2, 2)
	cfg := DefaultDispatchConfig()
	cfg.Smart = true
	d := NewDispatcherWithConfig(backends, cfg)
	hcfg := cfg.Health

	for i := 0; i < hcfg.DownAfter; i++ {
		backends[0].health.reportFailure(&hcfg)
	}
	backends[0].health.reportSuccess(time.Millisecond, &hcfg) // -> RECOVERING
	if backends[0].health.State() != StateRecovering {
		t.Fatalf("want RECOVERING, got %s", backends[0].health.State())
	}

	counts := map[string]int{}
	for i := 0; i < 300; i++ {
		lb, _ := d.Next()
		counts[lb.Interface]++
	}
	if counts["testa"] == 0 {
		t.Fatal("recovering backend excluded")
	}
	if counts["testa"] >= counts["testb"] {
		t.Fatalf("recovering backend should have reduced share: %d >= %d", counts["testa"], counts["testb"])
	}
}

// TestGetNextFailedSkipsDown verifies failover candidates exclude down
// backends while alternatives exist.
func TestGetNextFailedSkipsDown(t *testing.T) {
	backends := testBackends(1, 1)
	d := NewDispatcher(backends)
	hcfg := DefaultDispatchConfig().Health
	for i := 0; i < hcfg.DownAfter; i++ {
		backends[1].health.reportFailure(&hcfg)
	}
	lb, _ := d.GetNextFailed(big.NewInt(0))
	if lb == backends[1] {
		t.Fatal("down backend returned by GetNextFailed")
	}
}
