package main

import (
	"errors"
	"testing"
	"time"
)

// TestServiceStateStartSuccess walks Stopped -> Starting -> Running.
func TestServiceStateStartSuccess(t *testing.T) {
	var got []ServiceState
	c := newServiceController("proxy", func(s ServiceState, _ error) { got = append(got, s) })

	if !c.BeginStart() {
		t.Fatal("start refused from Stopped")
	}
	if c.State() != ServiceStarting {
		t.Fatalf("state = %s, want Starting", c.State())
	}
	c.StartSucceeded()
	if c.State() != ServiceRunning {
		t.Fatalf("state = %s, want Running", c.State())
	}
	if len(got) != 2 || got[0] != ServiceStarting || got[1] != ServiceRunning {
		t.Fatalf("transitions = %v", got)
	}
}

// TestServiceStateStartFailure verifies a failed start lands in Error with
// the cause.
func TestServiceStateStartFailure(t *testing.T) {
	boom := errors.New("no admin rights")
	c := newServiceController("tunnel", nil)
	c.BeginStart()
	c.StartFailed(boom)
	if c.State() != ServiceError {
		t.Fatalf("state = %s, want Error", c.State())
	}
	if !errors.Is(c.Err(), boom) {
		t.Fatalf("err = %v", c.Err())
	}
	// Error recovers into another Start attempt.
	if !c.BeginStart() {
		t.Fatal("start refused from Error")
	}
}

// TestServiceStateDuplicateStart verifies a second Start while Starting or
// Running cannot run the start function twice.
func TestServiceStateDuplicateStart(t *testing.T) {
	c := newServiceController("proxy", nil)
	c.BeginStart()
	if c.BeginStart() {
		t.Fatal("duplicate start accepted while Starting")
	}
	c.StartSucceeded()
	if c.BeginStart() {
		t.Fatal("duplicate start accepted while Running")
	}
}

// TestServiceStateStop verifies Running -> Stopping -> Stopped and that Stop
// is refused outside Running.
func TestServiceStateStop(t *testing.T) {
	c := newServiceController("proxy", nil)
	if c.BeginStop() {
		t.Fatal("stop accepted while Stopped")
	}
	c.BeginStart()
	if c.BeginStop() {
		t.Fatal("stop accepted while Starting")
	}
	c.StartSucceeded()
	if !c.BeginStop() {
		t.Fatal("stop refused while Running")
	}
	if c.State() != ServiceStopping {
		t.Fatalf("state = %s, want Stopping", c.State())
	}
	if c.BeginStart() {
		t.Fatal("start accepted while Stopping")
	}
	c.StopDone()
	if c.State() != ServiceStopped {
		t.Fatalf("state = %s, want Stopped", c.State())
	}
}

// TestServiceStateStopDuringTransition verifies a start that fails after
// BeginStop was attempted still ends in a clean state.
func TestServiceStateStopDuringTransition(t *testing.T) {
	c := newServiceController("tunnel", nil)
	c.BeginStart()
	// User closes the window mid-start: Reset must clear any state.
	c.Reset()
	if c.State() != ServiceStopped {
		t.Fatalf("state = %s, want Stopped", c.State())
	}
	if !c.BeginStart() {
		t.Fatal("start after reset refused")
	}
	c.StartFailed(errors.New("x"))
	c.StopDone() // stop after failed start -> Stopped
	if c.State() != ServiceStopped {
		t.Fatalf("state = %s, want Stopped", c.State())
	}
}

// TestServiceStateStartAfterStop verifies the full cycle repeats.
func TestServiceStateStartAfterStop(t *testing.T) {
	c := newServiceController("proxy", nil)
	for i := 0; i < 3; i++ {
		if !c.BeginStart() {
			t.Fatalf("cycle %d: start refused", i)
		}
		c.StartSucceeded()
		if !c.BeginStop() {
			t.Fatalf("cycle %d: stop refused", i)
		}
		c.StopDone()
		if c.State() != ServiceStopped {
			t.Fatalf("cycle %d: state = %s", i, c.State())
		}
	}
}

// TestRateMbpsNormal verifies plain rate computation.
func TestRateMbpsNormal(t *testing.T) {
	r := rateMbps(0, 1_000_000, time.Second) // 1 MB in 1s = 8 Mb/s
	if r < 7.99 || r > 8.01 {
		t.Fatalf("rate = %f, want ~8", r)
	}
}

// TestRateMbpsElapsedNotAssumed verifies the real elapsed time is used, not
// a fixed 1s.
func TestRateMbpsElapsedNotAssumed(t *testing.T) {
	r := rateMbps(0, 125_000, 2*time.Second)
	if r < 0.49 || r > 0.51 {
		t.Fatalf("rate = %f, want ~0.5", r)
	}
}

// TestRateMbpsCounterReset verifies a reset counter yields 0, not a giant
// unsigned-underflow speed.
func TestRateMbpsCounterReset(t *testing.T) {
	r := rateMbps(9_000_000_000, 100, time.Second)
	if r != 0 {
		t.Fatalf("rate after reset = %f, want 0", r)
	}
	if rateMbps(5, 5, 0) != 0 {
		t.Fatal("zero elapsed must yield 0")
	}
}

// TestMergeNICSelections verifies vanished NICs are dropped, new ones added,
// and survivors keep the user's settings.
func TestMergeNICSelections(t *testing.T) {
	saved := map[string]nicSelection{
		"10.0.0.2": {Checked: true, Weight: 3},
		"10.0.0.3": {Checked: true, Weight: 1},  // will vanish
		"10.0.0.4": {Checked: false, Weight: 2}, // survives
	}
	existing := []nicInfo{
		{ip: "10.0.0.2", name: "wifi"},
		{ip: "10.0.0.4", name: "eth"},
		{ip: "10.0.0.9", name: "usb0"}, // new
	}
	merged := mergeNICSelections(saved, existing)
	if _, ok := merged["10.0.0.3"]; ok {
		t.Fatal("vanished NIC still present")
	}
	if got := merged["10.0.0.2"]; !got.Checked || got.Weight != 3 {
		t.Fatalf("survivor settings lost: %+v", got)
	}
	if got := merged["10.0.0.9"]; got.Checked || got.Weight != 1 {
		t.Fatalf("new NIC defaults wrong: %+v", got)
	}
	if len(merged) != 3 {
		t.Fatalf("len = %d, want 3", len(merged))
	}
}

// TestSelectedBackendsFromNICs verifies backend spec formatting.
func TestSelectedBackendsFromNICs(t *testing.T) {
	sel := map[string]nicSelection{
		"10.0.0.2": {Checked: true, Weight: 4},
		"10.0.0.3": {Checked: true, Weight: 1},
		"10.0.0.4": {Checked: false, Weight: 9},
	}
	got := selectedBackendsFromNICs(sel)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	seen := map[string]bool{}
	for _, b := range got {
		seen[b] = true
	}
	if !seen["10.0.0.2@4"] || !seen["10.0.0.3"] {
		t.Fatalf("backends = %v", got)
	}
}

// TestHealthLabel verifies the GUI health text.
func TestHealthLabel(t *testing.T) {
	if got := healthLabel(HealthSnapshot{State: StateHealthy, RTTEWMA: 48 * time.Millisecond}); got != "Healthy · 48 ms" {
		t.Fatalf("label = %q", got)
	}
	if got := healthLabel(HealthSnapshot{State: StateDown, LastSuccess: time.Now().Add(-12 * time.Second)}); got == "Down" {
		t.Fatalf("label = %q, want last-success info", got)
	}
}
