package main

import (
	"context"
	"errors"
	"net"
	"runtime"
	"testing"
	"time"
)

// fakeDial replaces netDial in tests. behaviors maps backend interface names
// to a function returning a fake connection or error.
type fakeConn struct{ net.Conn }

func withFakeDial(t *testing.T, fn func(ctx context.Context, lb *Backend, addr string, timeout time.Duration) (net.Conn, error)) {
	t.Helper()
	old := netDial
	netDial = fn
	t.Cleanup(func() { netDial = old })
}

func hangDial(ctx context.Context, lb *Backend, addr string, timeout time.Duration) (net.Conn, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestRaceFirstBackendFastWins: when the first backend answers immediately no
// fallback attempt is ever started.
func TestRaceFirstBackendFastWins(t *testing.T) {
	backends := testBackends(1, 1)
	cfg := DefaultDispatchConfig()
	cfg.RaceDelay = 150 * time.Millisecond
	cfg.DialTimeout = 2 * time.Second
	d := NewDispatcherWithConfig(backends, cfg)

	started := map[string]int{}
	withFakeDial(t, func(ctx context.Context, lb *Backend, addr string, timeout time.Duration) (net.Conn, error) {
		started[lb.Interface]++
		return &fakeConn{}, nil
	})

	start := time.Now()
	conn, lb, _, err := DialBackend(d, "192.0.2.1:80")
	if err != nil || conn == nil {
		t.Fatalf("dial failed: %v", err)
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("fast first backend should win immediately, took %s", time.Since(start))
	}
	if started["testb"] != 0 {
		t.Fatalf("fallback started unnecessarily: %v", started)
	}
	if lb != backends[0] && lb != backends[1] {
		t.Fatal("unknown winner")
	}
}

// TestRaceSlowFirstSecondWins: the first backend hangs; after the race delay
// the second starts and wins.
func TestRaceSlowFirstSecondWins(t *testing.T) {
	backends := testBackends(1, 1)
	cfg := DefaultDispatchConfig()
	cfg.RaceDelay = 80 * time.Millisecond
	cfg.DialTimeout = 2 * time.Second
	d := NewDispatcherWithConfig(backends, cfg)

	withFakeDial(t, func(ctx context.Context, lb *Backend, addr string, timeout time.Duration) (net.Conn, error) {
		if lb.Interface == "testa" {
			return hangDial(ctx, lb, addr, timeout)
		}
		return &fakeConn{}, nil
	})

	start := time.Now()
	conn, lb, _, err := DialBackend(d, "192.0.2.1:80")
	if err != nil || conn == nil {
		t.Fatalf("dial failed: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < cfg.RaceDelay {
		t.Fatalf("second backend won before race delay: %s", elapsed)
	}
	if elapsed > cfg.RaceDelay+800*time.Millisecond {
		t.Fatalf("second backend too slow to win: %s", elapsed)
	}
	if lb.Interface != "testb" {
		t.Fatalf("winner = %s, want testb", lb.Interface)
	}
}

// TestRaceLosingAttemptsAreCancelled: after a winner is chosen the hanging
// first attempt must observe context cancellation.
func TestRaceLosingAttemptsAreCancelled(t *testing.T) {
	backends := testBackends(1, 1)
	cfg := DefaultDispatchConfig()
	cfg.RaceDelay = 40 * time.Millisecond
	cfg.DialTimeout = 2 * time.Second
	d := NewDispatcherWithConfig(backends, cfg)

	cancelled := make(chan struct{})
	withFakeDial(t, func(ctx context.Context, lb *Backend, addr string, timeout time.Duration) (net.Conn, error) {
		if lb.Interface == "testa" {
			defer close(cancelled)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &fakeConn{}, nil
	})

	if _, _, _, err := DialBackend(d, "192.0.2.1:80"); err != nil {
		t.Fatalf("dial failed: %v", err)
	}
	select {
	case <-cancelled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("losing attempt was not cancelled")
	}
}

// TestRaceOverallTimeout: when everything hangs the dial gives up at
// DialTimeout instead of blocking forever.
func TestRaceOverallTimeout(t *testing.T) {
	backends := testBackends(1, 1)
	cfg := DefaultDispatchConfig()
	cfg.RaceDelay = 30 * time.Millisecond
	cfg.DialTimeout = 250 * time.Millisecond
	d := NewDispatcherWithConfig(backends, cfg)

	withFakeDial(t, hangDial)
	start := time.Now()
	conn, _, _, err := DialBackend(d, "192.0.2.1:80")
	if err == nil || conn != nil {
		t.Fatal("expected timeout error")
	}
	if time.Since(start) > cfg.DialTimeout+800*time.Millisecond {
		t.Fatalf("timeout not respected: %s", time.Since(start))
	}
}

// TestRaceContextCancellation verifies an external cancellation aborts the
// race promptly. It uses a parent context through sequentialDial's context.
func TestRaceAllFailReturnsLastError(t *testing.T) {
	backends := testBackends(1, 1)
	cfg := DefaultDispatchConfig()
	cfg.RaceDelay = 20 * time.Millisecond
	cfg.DialTimeout = 1 * time.Second
	d := NewDispatcherWithConfig(backends, cfg)

	sentinel := errors.New("connection refused")
	withFakeDial(t, func(ctx context.Context, lb *Backend, addr string, timeout time.Duration) (net.Conn, error) {
		return nil, sentinel
	})
	_, _, _, err := DialBackend(d, "192.0.2.1:80")
	if !errors.Is(err, sentinel) {
		t.Fatalf("want sentinel error, got %v", err)
	}
}

// TestRaceNoGoroutineLeak verifies staggered racing leaves no goroutines
// behind once the winner is returned and losers were cancelled.
func TestRaceNoGoroutineLeak(t *testing.T) {
	backends := testBackends(1, 1, 1)
	cfg := DefaultDispatchConfig()
	cfg.RaceDelay = 20 * time.Millisecond
	cfg.DialTimeout = 1 * time.Second
	d := NewDispatcherWithConfig(backends, cfg)

	withFakeDial(t, func(ctx context.Context, lb *Backend, addr string, timeout time.Duration) (net.Conn, error) {
		if lb.Interface == "testa" {
			return hangDial(ctx, lb, addr, timeout)
		}
		return &fakeConn{}, nil
	})

	before := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		if _, _, _, err := DialBackend(d, "192.0.2.1:80"); err != nil {
			t.Fatalf("dial %d failed: %v", i, err)
		}
	}
	// Let cancelled losers finish their return path.
	time.Sleep(100 * time.Millisecond)
	after := runtime.NumGoroutine()
	if after > before+5 {
		t.Fatalf("goroutine leak: before=%d after=%d", before, after)
	}
}

// TestSequentialDialFailoverAndAccounting verifies the non-racing path skips
// a failing backend, tries the next, and feeds health statistics.
func TestSequentialDialFailoverAndAccounting(t *testing.T) {
	backends := testBackends(1, 1)
	cfg := DefaultDispatchConfig()
	cfg.RaceEnabled = false
	cfg.DialTimeout = 1 * time.Second
	d := NewDispatcherWithConfig(backends, cfg)

	withFakeDial(t, func(ctx context.Context, lb *Backend, addr string, timeout time.Duration) (net.Conn, error) {
		if lb.Interface == "testa" {
			return nil, errors.New("iface down")
		}
		return &fakeConn{}, nil
	})

	conn, lb, _, err := DialBackend(d, "192.0.2.1:80")
	if err != nil || conn == nil {
		t.Fatalf("dial failed: %v", err)
	}
	if lb.Interface != "testb" {
		t.Fatalf("winner = %s, want testb", lb.Interface)
	}
	if got := backends[0].health.Snapshot().ConsecFailures; got != 1 {
		t.Fatalf("failure not recorded: %d", got)
	}
	if got := backends[1].health.Snapshot().ConsecSuccesses; got != 1 {
		t.Fatalf("success not recorded: %d", got)
	}
}

// TestDialDownBackendNotSelectedFirst: after enough failures a backend is not
// attempted at all, not even first with an error.
func TestDialDownBackendNotSelectedFirst(t *testing.T) {
	backends := testBackends(1, 1)
	cfg := DefaultDispatchConfig()
	cfg.RaceEnabled = false
	d := NewDispatcherWithConfig(backends, cfg)

	attempts := map[string]int{}
	withFakeDial(t, func(ctx context.Context, lb *Backend, addr string, timeout time.Duration) (net.Conn, error) {
		attempts[lb.Interface]++
		return nil, errors.New("dead")
	})
	// Drain: fail everything so both open their breakers.
	for i := 0; i < 6; i++ {
		DialBackend(d, "192.0.2.1:80")
	}
	hcfg := cfg.Health
	for i := 0; i < hcfg.DownAfter; i++ {
		backends[0].health.reportFailure(&hcfg)
	}
	if !backends[0].health.IsDown() {
		t.Fatal("breaker not open")
	}

	attempts = map[string]int{}
	withFakeDial(t, func(ctx context.Context, lb *Backend, addr string, timeout time.Duration) (net.Conn, error) {
		attempts[lb.Interface]++
		return &fakeConn{}, nil
	})
	conn, lb, _, err := DialBackend(d, "192.0.2.1:80")
	if err != nil || conn == nil {
		t.Fatalf("dial failed: %v", err)
	}
	if attempts["testa"] != 0 {
		t.Fatal("down backend was attempted")
	}
	if lb != backends[1] {
		t.Fatal("healthy backend not used")
	}
}
