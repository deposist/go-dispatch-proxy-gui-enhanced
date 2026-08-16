package main

import (
	"fmt"
	"net"
	"strings"
	"sync"

	"golang.zx2c4.com/wireguard/tun"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"time"
)

const (
	tunDeviceName = "dispatch-tun"
	tunMTU        = 1500
	dnsListenAddr = "127.0.0.1:53"
)

// upstreamProxy is a SOCKS5 upstream (e.g. Karing in proxy-only mode). When
// set, all tunnel traffic except the VPN server itself is relayed through it,
// and only the VPN server connections are dispatched across the backends.
type upstreamProxy struct {
	addr string

	mu       sync.Mutex
	excludes []net.IPNet // destinations that bypass the proxy (VPN servers)
}

func (u *upstreamProxy) String() string { return u.addr }

// AddExclude registers a destination that must bypass the proxy (the VPN
// server endpoints themselves, so their transport can be dispatched).
func (u *upstreamProxy) AddExclude(ip net.IP) {
	if ip == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, n := range u.excludes {
		if n.IP.Equal(ip) {
			return
		}
	}
	u.excludes = append(u.excludes, net.IPNet{IP: ip, Mask: net.CIDRMask(32, 32)})
}

func (u *upstreamProxy) IsExcluded(ip net.IP) bool {
	if ip == nil {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, n := range u.excludes {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// TunServer owns the virtual interface, userspace stack, DNS relay, and host
// routing for the system-wide Tunnel mode.
type TunServer struct {
	mu      sync.Mutex
	running bool
	log     LoggerFunc

	dispatcher *Dispatcher
	health     *HealthMonitor
	dev        tun.Device
	stack      *stack.Stack
	nicID      tcpip.NICID
	dns        *dnsRelay
	routes     routeManager
	upstream   *upstreamProxy
}

// SetUpstream enables routing through a SOCKS5 upstream (e.g. Karing). An
// empty address disables it. Must be called before Start.
func (s *TunServer) SetUpstream(addr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	addr = strings.TrimSpace(addr)
	if addr == "" {
		s.upstream = nil
		return
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, "1080")
	}
	s.upstream = &upstreamProxy{addr: addr}
}

// ResolveAndExclude resolves comma-separated VPN server hostnames/IPs and
// registers them to bypass the SOCKS upstream. Called from the GUI before
// Start; no-op without an upstream.
func (s *TunServer) ResolveAndExclude(csv string) {
	s.mu.Lock()
	up := s.upstream
	s.mu.Unlock()
	if up == nil {
		return
	}
	for _, host := range strings.Split(csv, ",") {
		host = strings.TrimSpace(host)
		if host == "" {
			continue
		}
		if ip := net.ParseIP(host); ip != nil {
			up.AddExclude(ip)
			continue
		}
		ips, err := net.LookupIP(host)
		if err != nil {
			continue // resolution retried later on first connection
		}
		for _, ip := range ips {
			up.AddExclude(ip)
		}
	}
}

// resolveExcludes looks up the current addresses of the VPN server hosts
// through the DNS relay so their transport can bypass the SOCKS upstream and
// be dispatched across backends.
func (s *TunServer) resolveExcludes(hosts []string) {
	if s.upstream == nil || len(hosts) == 0 {
		return
	}
	for _, host := range hosts {
		if net.ParseIP(host) != nil {
			s.upstream.AddExclude(net.ParseIP(host))
			continue
		}
		ips, err := net.LookupIP(host)
		if err != nil {
			s.log(fmt.Sprintf("[WARN] resolve %s: %v", host, err))
			continue
		}
		for _, ip := range ips {
			s.upstream.AddExclude(ip)
		}
	}
}

// Start brings up the TUN interface, the userspace stack, the DNS relay, and
// the host routing that directs all IPv4 traffic into the tunnel.
func (s *TunServer) Start(backendsConf []string, logger LoggerFunc) error {
	return s.StartWithConfig(backendsConf, logger, nil)
}

// StartWithConfig is Start with explicit dispatch/health tuning. A nil cfg
// selects DefaultDispatchConfig.
func (s *TunServer) StartWithConfig(backendsConf []string, logger LoggerFunc, cfg *DispatchConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running {
		return fmt.Errorf("tunnel already running")
	}

	s.log = logger
	conf := DefaultDispatchConfig()
	if cfg != nil {
		conf = *cfg
	}
	backends := parseLoadBalancers(backendsConf, false)
	if len(backends) == 0 {
		return fmt.Errorf("no backends selected")
	}
	s.dispatcher = NewDispatcherWithConfig(backends, conf)
	if logger != nil {
		s.dispatcher.SetLogger(logger)
	}

	if err := ensureWintunDLL(); err != nil {
		return err
	}

	dev, err := tun.CreateTUN(tunDeviceName, tunMTU)
	if err != nil {
		return fmt.Errorf("create tun device: %w", err)
	}

	name, err := dev.Name()
	if err != nil {
		_ = dev.Close()
		return fmt.Errorf("get tun name: %w", err)
	}

	mtu, err := dev.MTU()
	if err != nil {
		_ = dev.Close()
		return fmt.Errorf("get tun mtu: %w", err)
	}

	st, nicID, err := createTunStack(dev, uint32(mtu), s.dispatcher, s.log, s.upstream)
	if err != nil {
		_ = dev.Close()
		return err
	}
	s.stack = st
	s.nicID = nicID

	// Start the DNS relay before routes point system DNS at it.
	s.dns = newDNSRelay(s.dispatcher, s.upstream, nil)
	if err := s.dns.Start(dnsListenAddr); err != nil {
		s.stack.Close()
		_ = dev.Close()
		return fmt.Errorf("start dns relay: %w", err)
	}

	// Install routes and system DNS. Setup rolls back its own routes and
	// resolv.conf changes on failure; Restore is idempotent, so calling it
	// again here is harmless belt-and-braces.
	s.routes = newRouteManager()
	if err := s.routes.Setup(name); err != nil {
		_ = s.routes.Restore()
		s.dns.Stop()
		s.stack.Close()
		_ = dev.Close()
		return fmt.Errorf("configure routes: %w", err)
	}

	s.running = true
	s.health = NewHealthMonitor(backends, conf.Health, logger)
	s.health.Start()

	mode := "direct"
	if s.upstream != nil {
		mode = "upstream " + s.upstream.String()
	}
	s.log(fmt.Sprintf("[INFO] Tunnel started on %s (%s, %s)", name, tunIP, mode))
	return nil
}

// Dispatcher returns the active dispatcher (nil when stopped). Safe to call
// from any goroutine.
func (s *TunServer) Dispatcher() *Dispatcher {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return nil
	}
	return s.dispatcher
}

// Stop removes the routes and DNS, then tears down the DNS relay, stack, and
// device. The device is closed first so the stack's reader goroutine unblocks.
// The stack wait is bounded: live forwarded connections may take a moment to
// drain, and the caller must not be blocked forever on them.
func (s *TunServer) Stop() {
	s.mu.Lock()

	if !s.running {
		s.mu.Unlock()
		return
	}
	s.running = false
	health := s.health
	s.mu.Unlock()

	if health != nil {
		health.Stop()
	}
	if s.routes != nil {
		if err := s.routes.Restore(); err != nil {
			s.log(fmt.Sprintf("[WARN] Tunnel route restore: %v", err))
		}
	}
	if s.dns != nil {
		s.dns.Stop()
	}
	if s.dev != nil {
		_ = s.dev.Close()
	}
	if s.stack != nil {
		s.stack.Close()
		done := make(chan struct{})
		go func() {
			s.stack.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			s.log("[WARN] Tunnel stack teardown timeout, continuing")
		}
	}
	s.log("[INFO] Tunnel stopped")
}
