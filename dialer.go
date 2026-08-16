package main

import (
	"context"
	"fmt"
	"math/big"
	"net"
	"sort"
	"strings"
	"time"
)

// DialBackend dials remoteAddr through one of the dispatcher's backends and
// returns the established connection together with the backend that carried
// it. Backends with an open circuit breaker are not selected. Depending on
// the configuration it uses staggered connection racing (Happy-Eyeballs
// style, but between WAN interfaces) or plain sequential failover.
func DialBackend(d *Dispatcher, remoteAddr string) (net.Conn, *Backend, int, error) {
	cfg := d.Config()
	if cfg.RaceEnabled {
		return raceDial(d, remoteAddr, cfg)
	}
	return sequentialDial(d, remoteAddr, cfg)
}

// netDial indirects dialTarget so tests can substitute deterministic fake
// dials (hangs, refusals, delays) without real networks.
var netDial = dialTarget

// sequentialDial tries backends one after another, skipping down ones, and
// feeds every attempt outcome into the backend health statistics.
func sequentialDial(d *Dispatcher, remoteAddr string, cfg DispatchConfig) (net.Conn, *Backend, int, error) {
	dialFn := netDial // capture once: late attempt goroutines must not race reassignment
	failed := big.NewInt(0)
	var lastLB *Backend
	var lastIdx int
	var lastErr error

	for attempts := 0; attempts < len(d.backends); attempts++ {
		lb, idx := d.Next()
		if lb == nil || failed.Bit(idx) == 1 {
			lb, idx = d.GetNextFailed(failed)
		}
		if lb == nil {
			break
		}

		start := time.Now()
		conn, err := dialFn(context.Background(), lb, remoteAddr, cfg.DialTimeout)
		if err == nil {
			lb.health.reportSuccess(time.Since(start), &cfg.Health)
			return conn, lb, idx, nil
		}

		lb.health.reportFailure(&cfg.Health)
		d.logf("[dial] backend %s failed: %v", lb.displayName(), err)
		lastLB = lb
		lastIdx = idx
		lastErr = err
		failed.SetBit(failed, idx, 1)
	}

	return nil, lastLB, lastIdx, lastErr
}

// raceDial starts dials on the ordered backends with a stagger of
// cfg.RaceDelay. The first successful connection wins; all competing
// attempts are cancelled. Losing attempts unblock through their context, so
// no goroutine or socket outlives the call.
func raceDial(d *Dispatcher, remoteAddr string, cfg DispatchConfig) (net.Conn, *Backend, int, error) {
	order := d.raceOrder()
	if len(order) == 0 {
		return nil, nil, -1, fmt.Errorf("no backends available")
	}

	ctx, cancel := context.WithTimeout(context.Background(), cfg.DialTimeout)
	defer cancel()
	attemptCtx, attemptCancel := context.WithCancel(ctx)
	defer attemptCancel()
	dialFn := netDial // capture once: late attempt goroutines must not race reassignment

	type attemptResult struct {
		conn    net.Conn
		idx     int
		err     error
		elapsed time.Duration
	}
	// The buffer holds one result per attempt, so attempt goroutines never
	// block on send even after raceDial returns.
	results := make(chan attemptResult, len(order))

	// Scheduler: launch attempt 0 immediately, then every RaceDelay — but
	// only while nobody has won (attemptCtx is cancelled on the first
	// success, which also aborts in-flight losers).
	go func() {
		for i, idx := range order {
			if i > 0 {
				timer := time.NewTimer(cfg.RaceDelay)
				select {
				case <-timer.C:
				case <-attemptCtx.Done():
					timer.Stop()
					return
				}
				// A winner may have been chosen while the timer ran.
				select {
				case <-attemptCtx.Done():
					return
				default:
				}
				d.logf("[dial] racing fallback started on %s", d.backends[idx].displayName())
			}
			go func(idx int) {
				start := time.Now()
				conn, err := dialFn(attemptCtx, d.backends[idx], remoteAddr, cfg.DialTimeout)
				results <- attemptResult{conn: conn, idx: idx, err: err, elapsed: time.Since(start)}
			}(idx)
		}
	}()

	var lastErr error
	for finished := 0; finished < len(order); {
		select {
		case <-ctx.Done():
			attemptCancel()
			if lastErr == nil {
				lastErr = ctx.Err()
			}
			return nil, nil, -1, lastErr
		case r := <-results:
			finished++
			b := d.backends[r.idx]
			if r.err == nil {
				b.health.reportSuccess(r.elapsed, &cfg.Health)
				attemptCancel()
				d.logf("[dial] %s won race in %d ms", b.displayName(), r.elapsed.Milliseconds())
				return r.conn, b, r.idx, nil
			}
			b.health.reportFailure(&cfg.Health)
			d.logf("[dial] backend %s failed: %v", b.displayName(), r.err)
			lastErr = r.err
		}
	}
	return nil, nil, -1, lastErr
}

// DialBackendUDP dials a connected UDP socket through one of the backends.
// A successful UDP socket bind says nothing about internet reachability, so
// success is deliberately not reported to the health statistics; real socket
// errors (e.g. the interface disappeared) are.
func DialBackendUDP(d *Dispatcher, remoteAddr string) (net.Conn, *Backend, int, error) {
	cfg := d.Config()
	failed := big.NewInt(0)
	var lastLB *Backend
	var lastIdx int
	var lastErr error

	for attempts := 0; attempts < len(d.backends); attempts++ {
		lb, idx := d.Next()
		if lb == nil || failed.Bit(idx) == 1 {
			lb, idx = d.GetNextFailed(failed)
		}
		if lb == nil {
			break
		}

		conn, err := dialUDPTarget(lb, remoteAddr, cfg.DialTimeout)
		if err == nil {
			return conn, lb, idx, nil
		}

		lb.health.reportFailure(&cfg.Health)
		lastLB = lb
		lastIdx = idx
		lastErr = err
		failed.SetBit(failed, idx, 1)
	}

	return nil, lastLB, lastIdx, lastErr
}

// dialTarget dials a TCP destination through the backend, choosing the
// address family from the destination: IPv4 literals use tcp4 with the
// backend's IPv4 source; IPv6 literals use tcp6 with the backend's IPv6
// source (a clear error is returned when the NIC has no IPv6 address);
// hostnames stay on tcp4 so the NIC binding keeps working.
func dialTarget(ctx context.Context, lb *Backend, remoteAddr string, timeout time.Duration) (net.Conn, error) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		if lb.Address6 == "" {
			return nil, fmt.Errorf("backend %s has no IPv6 address; cannot dial IPv6 destination %s", lb.displayName(), host)
		}
		return bindDial(ctx, lb, "tcp6", remoteAddr, timeout)
	}
	return bindDial(ctx, lb, "tcp4", remoteAddr, timeout)
}

// dialUDPTarget is dialTarget for connected UDP sockets.
func dialUDPTarget(lb *Backend, remoteAddr string, timeout time.Duration) (net.Conn, error) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		if lb.Address6 == "" {
			return nil, fmt.Errorf("backend %s has no IPv6 address; cannot dial IPv6 destination %s", lb.displayName(), host)
		}
		return bindDial(context.Background(), lb, "udp6", remoteAddr, timeout)
	}
	return bindDial(context.Background(), lb, "udp4", remoteAddr, timeout)
}

// localAddrFor resolves the source address a backend binds for the given
// network ("tcp4", "tcp6", "udp4", "udp6"). It returns nil for forward-mode
// backends: their Address is a remote target, not a local NIC address, so
// there is nothing to bind and the OS picks the source.
func localAddrFor(lb *Backend, network string) (net.Addr, error) {
	if !lb.probeable {
		return nil, nil
	}
	addr := lb.Address
	if strings.HasSuffix(network, "6") {
		addr = lb.Address6
		if addr == "" {
			return nil, fmt.Errorf("backend %s has no IPv6 source address", lb.displayName())
		}
	}
	switch {
	case strings.HasPrefix(network, "tcp"):
		return net.ResolveTCPAddr(network, addr)
	default:
		return net.ResolveUDPAddr(network, addr)
	}
}

// healthRank orders backend states for racing priority: healthy links race
// first, recovering and degraded ones later.
func healthRank(s BackendState) int {
	switch s {
	case StateHealthy:
		return 0
	case StateRecovering:
		return 1
	case StateDegraded:
		return 2
	default:
		return 3
	}
}

func sortByHealthState(backends []*Backend, idxs []int) {
	state := func(i int) BackendState { return backends[idxs[i]].health.State() }
	sort.SliceStable(idxs, func(i, j int) bool { return healthRank(state(i)) < healthRank(state(j)) })
}
