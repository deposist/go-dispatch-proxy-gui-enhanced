package main

import (
	"fmt"
	"io"
	"math/big"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LoggerFunc definisce come inviare i log alla GUI
type LoggerFunc func(string)

// DispatchConfig groups the tunables of the dispatcher, health monitor, and
// race dialer. The zero value means "defaults"; use DefaultDispatchConfig.
type DispatchConfig struct {
	// Smart enables adaptive balancing: the user weight is scaled at
	// runtime by backend health, failure rate, and dial latency. When
	// disabled the dispatcher is a plain weighted round robin.
	Smart bool
	// RaceEnabled enables staggered connection racing (Happy-Eyeballs
	// style failover between backends).
	RaceEnabled bool
	// RaceDelay is the stagger between consecutive race attempts.
	RaceDelay time.Duration
	// DialTimeout is the overall timeout for one dispatched dial.
	DialTimeout time.Duration
	// Health configures the active TCP health monitor.
	Health HealthConfig
}

// DefaultDispatchConfig returns the defaults used when no configuration is
// supplied: health monitoring and racing on, plain weighted round robin
// (Smart off) so behavior stays predictable out of the box.
func DefaultDispatchConfig() DispatchConfig {
	return DispatchConfig{
		Smart:       false,
		RaceEnabled: true,
		RaceDelay:   300 * time.Millisecond,
		DialTimeout: 10 * time.Second,
		Health:      DefaultHealthConfig(),
	}
}

// ProxyServer gestisce lo stato del server
type ProxyServer struct {
	listener    net.Listener
	running     bool
	stopChan    chan struct{}
	dispatcher  *Dispatcher
	log         LoggerFunc
	mu          sync.Mutex
	activeConns sync.WaitGroup
	health      *HealthMonitor
}

// Backend rappresenta un'interfaccia di uscita
type Backend struct {
	Address         string // IPv4 source address (host:0) used for binding
	Address6        string // IPv6 source address (host:0); empty when the NIC has none
	Interface       string
	IfIndex         int // OS interface index; 0 = unknown
	ContentionRatio int // user weight from the "@weight" suffix
	// swWeight is the smooth weighted round robin accumulator; it must
	// only be touched while holding the dispatcher lock.
	swWeight int

	// probeable marks backends that are local NIC addresses; the health
	// monitor probes only those (forward-mode targets are remote hosts).
	probeable bool

	health BackendHealth
}

// displayName returns a human readable backend name for logs and the GUI.
func (b *Backend) displayName() string {
	if b.Interface != "" {
		return fmt.Sprintf("%s (%s)", b.Address, b.Interface)
	}
	return b.Address
}

// Dispatcher gestisce il round-robin pesato
type Dispatcher struct {
	backends []*Backend
	mu       sync.Mutex
	index    int
	cfg      DispatchConfig
	log      LoggerFunc
}

// SetLogger attaches a diagnostic logger for dial/health events.
func (d *Dispatcher) SetLogger(log LoggerFunc) {
	d.mu.Lock()
	d.log = log
	d.mu.Unlock()
}

// logf logs a dial/racing diagnostic when a logger is attached. Never called
// while holding d.mu.
func (d *Dispatcher) logf(format string, args ...any) {
	d.mu.Lock()
	log := d.log
	d.mu.Unlock()
	if log != nil {
		log(fmt.Sprintf(format, args...))
	}
}

func NewDispatcher(backends []*Backend) *Dispatcher {
	return NewDispatcherWithConfig(backends, DefaultDispatchConfig())
}

// NewDispatcherWithConfig builds a dispatcher with explicit tuning.
func NewDispatcherWithConfig(backends []*Backend, cfg DispatchConfig) *Dispatcher {
	cfg.fillDefaults()
	return &Dispatcher{backends: backends, index: 0, cfg: cfg}
}

func (c *DispatchConfig) fillDefaults() {
	if c.RaceDelay <= 0 {
		c.RaceDelay = 300 * time.Millisecond
	}
	if c.DialTimeout <= 0 {
		c.DialTimeout = 10 * time.Second
	}
	if c.Health.Interval <= 0 {
		c.Health.Interval = DefaultHealthConfig().Interval
	}
	if c.Health.Timeout <= 0 {
		c.Health.Timeout = DefaultHealthConfig().Timeout
	}
	if c.Health.DegradeAfter <= 0 {
		c.Health.DegradeAfter = DefaultHealthConfig().DegradeAfter
	}
	if c.Health.DownAfter <= 0 {
		c.Health.DownAfter = DefaultHealthConfig().DownAfter
	}
	if c.Health.RecoverAfter <= 0 {
		c.Health.RecoverAfter = DefaultHealthConfig().RecoverAfter
	}
	if len(c.Health.Targets) == 0 {
		c.Health.Targets = DefaultHealthConfig().Targets
	}
}

// Config returns a copy of the dispatcher configuration.
func (d *Dispatcher) Config() DispatchConfig {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg
}

// effectiveWeight returns the runtime selection weight of the backend: the
// user weight, optionally scaled by the health factor in Smart mode.
func (b *Backend) effectiveWeight(smart bool) int {
	w := b.ContentionRatio
	if w < 1 {
		w = 1
	}
	if smart {
		f := b.health.factor()
		ew := int(float64(w)*f + 0.5)
		if ew < 1 {
			ew = 1
		}
		return ew
	}
	return w
}

// eligible reports whether the backend may receive new connections.
func (b *Backend) eligible() bool {
	return b.health.State() != StateDown
}

// pickWeighted performs one smooth weighted round robin step over the
// candidate list and returns the chosen original index.
// candidates holds indices into d.backends. When every backend is down the
// caller passes the full list so dispatching degrades instead of stopping.
func (d *Dispatcher) pickWeighted(candidates []int) int {
	total := 0
	best := -1
	for _, i := range candidates {
		b := d.backends[i]
		w := b.effectiveWeight(d.cfg.Smart)
		b.swWeight += w
		total += w
		if best == -1 || b.swWeight > d.backends[best].swWeight {
			best = i
		}
	}
	if best == -1 {
		return -1
	}
	d.backends[best].swWeight -= total
	return best
}

// eligibleIndices returns the indices of backends allowed to take new
// connections. If none qualifies (all circuits open), it returns every index:
// still trying beats refusing to dial, and the health monitor keeps probing.
func (d *Dispatcher) eligibleIndices() []int {
	var up []int
	for i, b := range d.backends {
		if b.eligible() {
			up = append(up, i)
		}
	}
	if len(up) == 0 {
		for i := range d.backends {
			up = append(up, i)
		}
	}
	return up
}

// Next selects the next backend for a new connection. Backends with an open
// circuit breaker are skipped; the user weight still rules the distribution,
// optionally scaled by health in Smart mode.
func (d *Dispatcher) Next() (*Backend, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.backends) == 0 {
		return nil, -1
	}
	idx := d.pickWeighted(d.eligibleIndices())
	if idx < 0 {
		return nil, -1
	}
	return d.backends[idx], idx
}

// GetNextFailed returns the next backend not marked in failedIndices and not
// down, for failover after a failed attempt.
func (d *Dispatcher) GetNextFailed(failedIndices *big.Int) (*Backend, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var candidates []int
	var desperate []int
	for i := 0; i < len(d.backends); i++ {
		idx := (d.index + i) % len(d.backends)
		if failedIndices.Bit(idx) == 1 {
			continue
		}
		if d.backends[idx].eligible() {
			candidates = append(candidates, idx)
		} else {
			desperate = append(desperate, idx)
		}
	}
	if len(candidates) == 0 {
		candidates = desperate
	}
	if len(candidates) == 0 {
		return nil, -1
	}
	chosen := candidates[0]
	d.index = (chosen + 1) % len(d.backends)
	return d.backends[chosen], chosen
}

// raceOrder returns backend indices suitable for staggered connection
// racing: the primary selection first, then the remaining eligible backends.
// Down backends are only included when nothing else is left.
func (d *Dispatcher) raceOrder() []int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.backends) == 0 {
		return nil
	}
	primary := d.pickWeighted(d.eligibleIndices())
	if primary < 0 {
		return nil
	}
	order := []int{primary}
	used := map[int]bool{primary: true}

	var rest []int
	for i := range d.backends {
		if !used[i] && d.backends[i].eligible() {
			rest = append(rest, i)
		}
	}
	// Prefer healthier links first: healthy, then recovering, then degraded.
	sortByHealthState(d.backends, rest)
	order = append(order, rest...)
	return order
}

// Dispatcher returns the active dispatcher (nil when stopped). Safe to call
// from any goroutine.
func (s *ProxyServer) Dispatcher() *Dispatcher {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return nil
	}
	return s.dispatcher
}

// HealthSnapshotByIP maps each backend's IPv4 source address (the NIC IP the
// GUI lists) to its current health snapshot.
func (d *Dispatcher) HealthSnapshotByIP() map[string]HealthSnapshot {
	d.mu.Lock()
	backends := append([]*Backend(nil), d.backends...)
	d.mu.Unlock()

	out := make(map[string]HealthSnapshot, len(backends))
	for _, b := range backends {
		host, _, err := net.SplitHostPort(b.Address)
		if err != nil {
			continue
		}
		out[host] = b.health.Snapshot()
	}
	return out
}

// Start avvia il proxy
func (s *ProxyServer) Start(lhost string, lport int, tunnelMode bool, backendsConf []string, logger LoggerFunc) error {
	return s.StartWithConfig(lhost, lport, tunnelMode, backendsConf, logger, nil)
}

// StartWithConfig is Start with explicit dispatch/health tuning. A nil cfg
// selects DefaultDispatchConfig.
func (s *ProxyServer) StartWithConfig(lhost string, lport int, tunnelMode bool, backendsConf []string, logger LoggerFunc, cfg *DispatchConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running {
		return fmt.Errorf("server already running")
	}

	s.log = logger
	conf := DefaultDispatchConfig()
	if cfg != nil {
		conf = *cfg
	}
	backends := parseLoadBalancers(backendsConf, tunnelMode)
	if len(backends) == 0 {
		return fmt.Errorf("no backends selected")
	}

	s.dispatcher = NewDispatcherWithConfig(backends, conf)
	if logger != nil {
		s.dispatcher.SetLogger(logger)
	}
	bindAddr := fmt.Sprintf("%s:%d", lhost, lport)
	l, err := net.Listen("tcp4", bindAddr)
	if err != nil {
		return err
	}

	s.listener = l
	s.running = true
	s.stopChan = make(chan struct{})

	s.health = NewHealthMonitor(backends, conf.Health, logger)
	s.health.Start()

	if tunnelMode {
		s.log(fmt.Sprintf("[INFO] Server started on %s (Mode: Tunnel)", bindAddr))
	} else {
		s.log(fmt.Sprintf("[INFO] Server started on %s (Protocols: HTTP, SOCKS5, SOCKS4/SOCKS4a)", bindAddr))
	}

	go s.acceptLoop(tunnelMode)
	return nil
}

func (s *ProxyServer) Stop() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	s.running = false
	close(s.stopChan)
	if s.listener != nil {
		s.listener.Close()
	}
	health := s.health
	s.mu.Unlock()

	if health != nil {
		health.Stop()
	}
	if s.log != nil {
		s.log("[INFO] Server stopped, waiting for connections to drain...")
	}
	// Bound the drain wait: live proxied connections may outlive a Stop
	// request, but the caller must not hang forever on them.
	drained := make(chan struct{})
	go func() {
		s.activeConns.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(3 * time.Second):
		if s.log != nil {
			s.log("[WARN] Drain timeout, connections still active")
		}
	}
}

func (s *ProxyServer) acceptLoop(tunnel bool) {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			select {
			case <-s.stopChan:
				return // Stop normale
			default:
				s.log(fmt.Sprintf("[ERR] Accept: %v", err))
				continue
			}
		}

		s.activeConns.Add(1)
		go func(c net.Conn) {
			defer s.activeConns.Done()
			if tunnel {
				s.handleTunnel(c)
			} else {
				s.handleProxy(c)
			}
		}(conn)
	}
}

func parseLoadBalancers(args []string, isTunnel bool) []*Backend {
	list := make([]*Backend, 0, len(args))
	for _, arg := range args {
		parts := strings.Split(arg, "@")
		addrPart := parts[0]
		ratio := 1
		if len(parts) > 1 {
			if r, err := strconv.Atoi(parts[1]); err == nil && r > 0 {
				ratio = r
			}
		}

		var fullAddr, iface string
		var ifIndex int
		var addr6 string
		probeable := false
		if isTunnel {
			host, portStr, _ := net.SplitHostPort(addrPart)
			p, _ := strconv.Atoi(portStr)
			fullAddr = net.JoinHostPort(host, strconv.Itoa(p))
		} else {
			ip := net.ParseIP(addrPart)
			if ip == nil || ip.To4() == nil {
				continue
			}
			fullAddr = net.JoinHostPort(addrPart, "0")
			iface, ifIndex, addr6 = getInterfaceFromIP(addrPart)
			probeable = true
		}

		list = append(list, &Backend{
			Address:         fullAddr,
			Address6:        addr6,
			Interface:       iface,
			IfIndex:         ifIndex,
			ContentionRatio: ratio,
			probeable:       probeable,
		})

	}
	return list
}

// getInterfaceFromIP returns the interface name, OS interface index, and
// global IPv6 address (if any) of the interface that owns the given IPv4
// address.
func getInterfaceFromIP(ip string) (string, int, string) {
	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		found := false
		var addr6 string
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			if ipnet.IP.String() == ip {
				found = true
				continue
			}
			// Remember a global (non-link-local) IPv6 address for
			// IPv6 destinations; link-local needs a scope id and is
			// not usable as a plain bound source.
			if v6 := ipnet.IP.To16(); v6 != nil && ipnet.IP.To4() == nil {
				if !v6.IsLinkLocalUnicast() && !v6.IsLinkLocalMulticast() && addr6 == "" {
					addr6 = net.JoinHostPort(v6.String(), "0")
				}
			}
		}
		if found {
			return iface.Name, iface.Index, addr6
		}
	}
	return "", 0, ""
}

type closeWriter interface {
	CloseWrite() error
}

// pipe relays bytes bidirectionally. When either direction finishes, both
// connections are closed, so teardown (e.g. the stack aborting a gVisor
// endpoint) cannot leave the relay blocked on the other, still-open socket.
func pipe(local, remote net.Conn) {
	done := make(chan struct{}, 2)
	relay := func(dst, src net.Conn) {
		io.Copy(dst, src)
		if c, ok := dst.(closeWriter); ok {
			_ = c.CloseWrite()
		}
		done <- struct{}{}
	}
	go relay(local, remote)
	go relay(remote, local)
	<-done
	local.Close()
	remote.Close()
}
