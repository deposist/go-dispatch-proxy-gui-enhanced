//go:build windows

package main

import (
	"fmt"
	"net"
	"strings"
)

type windowsRouteManager struct {
	tunName string
}

func newRouteManager() routeManager {
	return &windowsRouteManager{}
}

func (m *windowsRouteManager) Setup(tunName string) error {
	m.tunName = tunName

	// Assign the TUN address.
	if err := runCommand("netsh", "interface", "ip", "set", "address",
		"name="+tunName, "static", tunIP, "255.255.255.0"); err != nil {
		return fmt.Errorf("set tun address: %w", err)
	}

	// Lower the interface metric (best effort).
	_ = runCommand("netsh", "interface", "ipv4", "set", "interface", tunName, "metric=1")

	// Resolve the TUN interface index so routes are pinned to it explicitly.
	ifIdx, err := m.tunInterfaceIndex()
	if err != nil {
		return err
	}

	// Two /1 routes cover the whole IPv4 space and are more specific than
	// any physical default route, so they always win regardless of metric
	// (the standard VPN route-override trick).
	if err := runCommand("route", "add", "0.0.0.0", "mask", "128.0.0.0", tunIP,
		"metric", "1", "IF", fmt.Sprint(ifIdx)); err != nil {
		return fmt.Errorf("add 0.0.0.0/1 route (if=%d): %w", ifIdx, err)
	}
	if err := runCommand("route", "add", "128.0.0.0", "mask", "128.0.0.0", tunIP,
		"metric", "1", "IF", fmt.Sprint(ifIdx)); err != nil {
		return fmt.Errorf("add 128.0.0.0/1 route (if=%d): %w", ifIdx, err)
	}

	// Point system DNS at the loopback relay.
	if err := runCommand("netsh", "interface", "ip", "set", "dns",
		"name="+tunName, "static", "127.0.0.1"); err != nil {
		return fmt.Errorf("set dns: %w", err)
	}

	return nil
}

func (m *windowsRouteManager) Restore() error {
	_ = runCommand("route", "delete", "0.0.0.0", "mask", "128.0.0.0")
	_ = runCommand("route", "delete", "128.0.0.0", "mask", "128.0.0.0")
	_ = runCommand("netsh", "interface", "ip", "set", "dns", "name="+m.tunName, "dhcp")
	return nil
}

// tunInterfaceIndex resolves the TUN adapter's interface index by its IP.
func (m *windowsRouteManager) tunInterfaceIndex() (int, error) {
	ip := net.ParseIP(tunIP)
	if ip == nil {
		return 0, fmt.Errorf("invalid tun ip %q", tunIP)
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return 0, err
	}
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			if ipnet, ok := addr.(*net.IPNet); ok && ipnet.IP.Equal(ip) {
				return iface.Index, nil
			}
		}
	}
	return 0, fmt.Errorf("tun interface with ip %s not found (have: %s)",
		tunIP, interfaceSummary(ifaces))
}

func interfaceSummary(ifaces []net.Interface) string {
	var parts []string
	for _, iface := range ifaces {
		addrs, _ := iface.Addrs()
		var ips []string
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok {
				ips = append(ips, ipnet.IP.String())
			}
		}
		parts = append(parts, fmt.Sprintf("%s#%d[%s]", iface.Name, iface.Index, strings.Join(ips, ",")))
	}
	return strings.Join(parts, " ")
}
