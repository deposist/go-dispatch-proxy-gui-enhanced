package main

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// BackendState is the health state of an outgoing backend (NIC) as tracked by
// the health monitor and the circuit breaker.
type BackendState int

const (
	// StateHealthy means the backend recently completed connections and
	// probes successfully and participates fully in dispatching.
	StateHealthy BackendState = iota
	// StateDegraded means the backend showed a few consecutive failures; it
	// still participates but with reduced weight.
	StateDegraded
	// StateDown means the circuit breaker opened: consecutive failures
	// reached DownAfter. The backend is excluded from new connections until
	// it recovers.
	StateDown
	// StateRecovering means a down backend started answering probes again;
	// it must pass RecoverAfter successes before becoming healthy.
	StateRecovering
)

func (s BackendState) String() string {
	switch s {
	case StateHealthy:
		return "HEALTHY"
	case StateDegraded:
		return "DEGRADED"
	case StateDown:
		return "DOWN"
	case StateRecovering:
		return "RECOVERING"
	default:
		return "UNKNOWN"
	}
}

// HealthConfig configures the per-backend health monitor.
type HealthConfig struct {
	// Enabled turns active TCP probing on. Health statistics from real
	// user dials are collected regardless.
	Enabled bool
	// Interval between probe rounds.
	Interval time.Duration
	// Timeout for a single probe TCP connect.
	Timeout time.Duration
	// DegradeAfter consecutive failures demote HEALTHY -> DEGRADED.
	DegradeAfter int
	// DownAfter consecutive failures open the circuit breaker (DEGRADED ->
	// DOWN).
	DownAfter int
	// RecoverAfter consecutive successes promote RECOVERING -> HEALTHY.
	RecoverAfter int
	// Targets are TCP probe endpoints ("host:port"). One target per probe
	// round; the next target is tried when the first fails, so a single
	// dead probe server does not mark a link down.
	Targets []string
}

// DefaultHealthConfig returns conservative defaults: a probe every 3 seconds,
// 1.5 second timeout, DOWN after 3 consecutive failures, recovery after 2
// consecutive successes. This avoids flapping on single packet loss.
func DefaultHealthConfig() HealthConfig {
	return HealthConfig{
		Enabled:      true,
		Interval:     3 * time.Second,
		Timeout:      1500 * time.Millisecond,
		DegradeAfter: 2,
		DownAfter:    3,
		RecoverAfter: 2,
		Targets:      []string{"1.1.1.1:80", "8.8.8.8:53"},
	}
}

// ewmaAlpha is the smoothing factor for exponentially weighted moving
// averages kept per backend.
const ewmaAlpha = 0.3

// BackendHealth holds the runtime health metrics of one backend. All fields
// are guarded by mu; activeConns is atomic.
type BackendHealth struct {
	mu                sync.Mutex
	state             BackendState
	consecFailures    int
	consecSuccesses   int
	lastSuccess       time.Time
	lastFailure       time.Time
	lastProbe         time.Time
	rttEWMA           time.Duration
	failureEWMA       float64 // 0..1, exponentially smoothed failure rate
	probeTargetCursor int

	activeConns atomic.Int64

	// onTransition, when non-nil, is called (outside the lock) on every
	// state change with the old and new state.
	onTransition func(from, to BackendState)
}

// HealthSnapshot is a point-in-time copy of the health metrics for display
// and tests.
type HealthSnapshot struct {
	State           BackendState
	ConsecFailures  int
	ConsecSuccesses int
	LastSuccess     time.Time
	LastFailure     time.Time
	RTTEWMA         time.Duration
	FailureEWMA     float64
	ActiveConns     int64
}

// Snapshot returns a copy of the current metrics.
func (h *BackendHealth) Snapshot() HealthSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return HealthSnapshot{
		State:           h.state,
		ConsecFailures:  h.consecFailures,
		ConsecSuccesses: h.consecSuccesses,
		LastSuccess:     h.lastSuccess,
		LastFailure:     h.lastFailure,
		RTTEWMA:         h.rttEWMA,
		FailureEWMA:     h.failureEWMA,
		ActiveConns:     h.activeConns.Load(),
	}
}

// State returns the current circuit-breaker state.
func (h *BackendHealth) State() BackendState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.state
}

// IsDown reports whether the circuit breaker is open for this backend.
func (h *BackendHealth) IsDown() bool {
	return h.State() == StateDown
}

// reportSuccess records a successful dial or probe with the given RTT and
// applies the recovery state machine.
func (h *BackendHealth) reportSuccess(rtt time.Duration, cfg *HealthConfig) {
	h.mu.Lock()
	now := time.Now()
	h.consecSuccesses++
	h.consecFailures = 0
	h.lastSuccess = now
	h.failureEWMA = h.failureEWMA * (1 - ewmaAlpha)
	if rtt > 0 {
		if h.rttEWMA == 0 {
			h.rttEWMA = rtt
		} else {
			h.rttEWMA = h.rttEWMA + time.Duration(ewmaAlpha*float64(rtt-h.rttEWMA))
		}
	}

	from := h.state
	switch h.state {
	case StateDown:
		h.state = StateRecovering
	case StateRecovering:
		if h.consecSuccesses >= cfg.RecoverAfter {
			h.state = StateHealthy
		}
	case StateDegraded:
		h.state = StateHealthy
	}
	to := h.state
	transition := from != to
	h.mu.Unlock()

	if transition && h.onTransition != nil {
		h.onTransition(from, to)
	}
}

// reportFailure records a failed dial or probe and applies the breaker state
// machine.
func (h *BackendHealth) reportFailure(cfg *HealthConfig) {
	h.mu.Lock()
	now := time.Now()
	h.consecFailures++
	h.consecSuccesses = 0
	h.lastFailure = now
	h.failureEWMA = h.failureEWMA*(1-ewmaAlpha) + ewmaAlpha

	from := h.state
	switch h.state {
	case StateHealthy:
		if h.consecFailures >= cfg.DownAfter {
			h.state = StateDown
		} else if h.consecFailures >= cfg.DegradeAfter {
			h.state = StateDegraded
		}
	case StateDegraded:
		if h.consecFailures >= cfg.DownAfter {
			h.state = StateDown
		}
	case StateRecovering:
		// A failure during recovery sends the backend straight back down;
		// links that only half-work must not flap in and out.
		h.state = StateDown
	}
	to := h.state
	transition := from != to
	h.mu.Unlock()

	if transition && h.onTransition != nil {
		h.onTransition(from, to)
	}
}

// factor returns the multiplicative weight factor this backend's user weight
// is scaled by in Smart mode. It is 1.0 for a fully healthy backend and
// shrinks for degraded, slow, or unreliable links. It deliberately does not
// chase the lowest ping: only clearly bad RTT is penalized.
func (h *BackendHealth) factor() float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	f := 1.0
	switch h.state {
	case StateRecovering:
		f = 0.5
	case StateDegraded:
		f = 0.25
	case StateDown:
		f = 0.1
	case StateHealthy:
		f = 1.0
	}
	if h.rttEWMA > 800*time.Millisecond {
		f *= 0.5
	}
	if h.failureEWMA > 0.3 {
		penalty := 1 - h.failureEWMA*0.75
		if penalty < 0.1 {
			penalty = 0.1
		}
		f *= penalty
	}
	return f
}

// probeTargets returns the probe target list rotated by the internal cursor
// so consecutive rounds hit different servers first.
func (h *BackendHealth) probeTargets(targets []string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(targets) == 0 {
		return nil
	}
	cur := h.probeTargetCursor % len(targets)
	h.probeTargetCursor++
	out := make([]string, 0, len(targets))
	out = append(out, targets[cur])
	out = append(out, targets[:cur]...)
	out = append(out, targets[cur+1:]...)
	return out
}

// noteProbe stamps the last probe time.
func (h *BackendHealth) noteProbe() {
	h.mu.Lock()
	h.lastProbe = time.Now()
	h.mu.Unlock()
}

// HealthMonitor probes every probeable backend through its bound interface
// and feeds the results into the backend health statistics.
type HealthMonitor struct {
	mu       sync.Mutex
	backends []*Backend
	cfg      HealthConfig
	log      LoggerFunc
	stop     chan struct{}
	done     chan struct{}
	running  bool
}

// NewHealthMonitor creates a monitor for the given backends. Backends whose
// probeable flag is false (forward-mode remote targets) are skipped.
func NewHealthMonitor(backends []*Backend, cfg HealthConfig, log LoggerFunc) *HealthMonitor {
	probeable := make([]*Backend, 0, len(backends))
	for _, b := range backends {
		if b.probeable {
			b.health.setTransitionHook(func(from, to BackendState) {
				if log != nil {
					log(fmt.Sprintf("[health] %s transitioned %s -> %s", b.displayName(), from, to))
				}
			})
			probeable = append(probeable, b)
		}
	}
	return &HealthMonitor{backends: probeable, cfg: cfg, log: log}
}

func (h *BackendHealth) setTransitionHook(fn func(from, to BackendState)) {
	h.mu.Lock()
	h.onTransition = fn
	h.mu.Unlock()
}

// Start begins the probe loop. Idempotent.
func (m *HealthMonitor) Start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running || !m.cfg.Enabled || len(m.backends) == 0 {
		return
	}
	m.running = true
	m.stop = make(chan struct{})
	m.done = make(chan struct{})
	go m.loop()
}

// Stop halts the probe loop and waits for it. Idempotent.
func (m *HealthMonitor) Stop() {
	m.mu.Lock()
	if !m.running {
		m.mu.Unlock()
		return
	}
	m.running = false
	stop, done := m.stop, m.done
	m.mu.Unlock()
	close(stop)
	<-done
}

func (m *HealthMonitor) loop() {
	defer close(m.done)
	ticker := time.NewTicker(m.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			m.probeRound()
		case <-m.stop:
			return
		}
	}
}

// probeRound probes every backend in parallel but waits for the whole round,
// so a slow round skips ticks instead of piling up goroutines.
func (m *HealthMonitor) probeRound() {
	var wg sync.WaitGroup
	for _, b := range m.backends {
		wg.Add(1)
		go func(b *Backend) {
			defer wg.Done()
			m.probeBackend(b)
		}(b)
	}
	wg.Wait()
}

// probeBackend performs one TCP-connect probe through the backend's bound
// interface. It tries the next configured target only when the current one
// fails, so one dead probe server cannot mark the link down.
func (m *HealthMonitor) probeBackend(b *Backend) {
	targets := b.health.probeTargets(m.cfg.Targets)
	b.health.noteProbe()
	for _, target := range targets {
		start := time.Now()
		conn, err := bindDial(context.Background(), b, "tcp4", target, m.cfg.Timeout)
		elapsed := time.Since(start)
		if err == nil {
			// A bare TCP connect transmits no data; close quietly.
			_ = conn.Close()
			b.health.reportSuccess(elapsed, &m.cfg)
			return
		}
	}
	b.health.reportFailure(&m.cfg)
}
