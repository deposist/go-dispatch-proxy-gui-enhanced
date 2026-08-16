package main

import (
	"net"
	"strconv"
	"testing"
	"time"
)

func hcfg() HealthConfig { return DefaultDispatchConfig().Health }

// TestCircuitBreakerThresholds verifies HEALTHY -> DEGRADED -> DOWN happens
// only after the configured consecutive failures.
func TestCircuitBreakerThresholds(t *testing.T) {
	cfg := hcfg() // DegradeAfter=2, DownAfter=3
	h := &BackendHealth{}

	h.reportFailure(&cfg)
	if h.State() != StateHealthy {
		t.Fatalf("one failure must not degrade, got %s", h.State())
	}
	h.reportFailure(&cfg)
	if h.State() != StateDegraded {
		t.Fatalf("want DEGRADED after 2 failures, got %s", h.State())
	}
	h.reportFailure(&cfg)
	if h.State() != StateDown {
		t.Fatalf("want DOWN after 3 failures, got %s", h.State())
	}
}

// TestSingleFailureDoesNotKillBackend verifies flapping protection: a single
// lost probe leaves the backend healthy.
func TestSingleFailureDoesNotKillBackend(t *testing.T) {
	cfg := hcfg()
	h := &BackendHealth{}
	h.reportFailure(&cfg)
	if h.State() != StateHealthy {
		t.Fatalf("single failure changed state to %s", h.State())
	}
}

// TestRecoveryNeedsMultipleSuccesses verifies a down backend does not jump
// straight back to healthy after one good probe.
func TestRecoveryNeedsMultipleSuccesses(t *testing.T) {
	cfg := hcfg() // RecoverAfter=2
	h := &BackendHealth{}
	for i := 0; i < cfg.DownAfter; i++ {
		h.reportFailure(&cfg)
	}

	h.reportSuccess(10*time.Millisecond, &cfg)
	if h.State() != StateRecovering {
		t.Fatalf("want RECOVERING after one success, got %s", h.State())
	}
	if h.IsDown() {
		t.Fatal("recovering backend still reported down")
	}

	h.reportSuccess(10*time.Millisecond, &cfg)
	if h.State() != StateHealthy {
		t.Fatalf("want HEALTHY after second success, got %s", h.State())
	}
}

// TestFailureDuringRecoveryReopensBreaker verifies a flapping link is sent
// straight back DOWN instead of oscillating.
func TestFailureDuringRecoveryReopensBreaker(t *testing.T) {
	cfg := hcfg()
	h := &BackendHealth{}
	for i := 0; i < cfg.DownAfter; i++ {
		h.reportFailure(&cfg)
	}
	h.reportSuccess(time.Millisecond, &cfg)
	if h.State() != StateRecovering {
		t.Fatalf("want RECOVERING, got %s", h.State())
	}
	h.reportFailure(&cfg)
	if h.State() != StateDown {
		t.Fatalf("failure during recovery must reopen breaker, got %s", h.State())
	}
}

// TestRTTEWMAUpdates verifies the smoothed RTT moves toward observed values.
func TestRTTEWMAUpdates(t *testing.T) {
	cfg := hcfg()
	h := &BackendHealth{}
	for i := 0; i < 20; i++ {
		h.reportSuccess(100*time.Millisecond, &cfg)
	}
	snap := h.Snapshot()
	if snap.RTTEWMA < 50*time.Millisecond || snap.RTTEWMA > 150*time.Millisecond {
		t.Fatalf("RTT EWMA not converged: %s", snap.RTTEWMA)
	}
}

// TestFactorPenalizesBadLinks verifies the smart-mode weight factor shrinks
// for degraded and slow links but stays 1.0 for a healthy fast one.
func TestFactorPenalizesBadLinks(t *testing.T) {
	cfg := hcfg()
	good := &BackendHealth{}
	if f := good.factor(); f != 1.0 {
		t.Fatalf("healthy factor = %f, want 1.0", f)
	}

	bad := &BackendHealth{}
	bad.reportFailure(&cfg)
	bad.reportFailure(&cfg)
	if f := bad.factor(); f >= 1.0 {
		t.Fatalf("degraded factor = %f, want < 1", f)
	}

	slow := &BackendHealth{}
	for i := 0; i < 20; i++ {
		slow.reportSuccess(2*time.Second, &cfg)
	}
	if f := slow.factor(); f >= 1.0 {
		t.Fatalf("slow link factor = %f, want < 1", f)
	}
}

// TestHealthMonitorProbesAndDetectsOutage is an integration test: a real TCP
// listener is probed through the bound dialer; when the listener closes, the
// breaker opens, and when it returns, the backend recovers.
func TestHealthMonitorProbesAndDetectsOutage(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("loopback listen unavailable: %v", err)
	}
	target := l.Addr().String()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	backends := parseLoadBalancers([]string{"127.0.0.1"}, false)
	if len(backends) != 1 {
		t.Fatalf("want 1 backend, got %d", len(backends))
	}
	b := backends[0]

	cfg := HealthConfig{
		Enabled:      true,
		Interval:     30 * time.Millisecond,
		Timeout:      500 * time.Millisecond,
		DegradeAfter: 2,
		DownAfter:    2,
		RecoverAfter: 2,
		Targets:      []string{target},
	}
	m := NewHealthMonitor(backends, cfg, nil)
	m.Start()
	defer m.Stop()

	waitFor := func(cond func() bool, what string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s (state %s)", what, b.health.State())
	}

	waitFor(func() bool { return b.health.Snapshot().RTTEWMA > 0 }, "successful probe")

	// Kill the listener: probes must fail and open the breaker.
	l.Close()
	waitFor(func() bool { return b.health.State() == StateDown }, "DOWN after outage")

	// Bring it back: the monitor keeps probing down backends and recovers.
	l2, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(l.Addr().(*net.TCPAddr).Port))
	if err != nil {
		t.Skipf("relisten unavailable: %v", err)
	}
	go func() {
		for {
			c, err := l2.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	defer l2.Close()
	waitFor(func() bool { return b.health.State() == StateHealthy }, "HEALTHY after recovery")
}

// TestHealthMonitorStopIsIdempotent verifies repeated Stop calls do not hang
// or panic across restarts.
func TestHealthMonitorStopIsIdempotent(t *testing.T) {
	backends := parseLoadBalancers([]string{"127.0.0.1"}, false)
	cfg := DefaultDispatchConfig().Health
	cfg.Interval = 10 * time.Millisecond
	m := NewHealthMonitor(backends, cfg, nil)
	m.Start()
	m.Stop()
	m.Stop() // idempotent
	m.Start()
	m.Stop()
	m.Stop()
}
