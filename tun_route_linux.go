//go:build linux

package main

import (
	"fmt"
	"os"
)

const resolvConfPath = "/etc/resolv.conf"

type linuxRouteManager struct {
	tunName     string
	savedResolv []byte
	hadResolv   bool
}

func newRouteManager() routeManager {
	return &linuxRouteManager{}
}

func (m *linuxRouteManager) Setup(tunName string) error {
	m.tunName = tunName

	if err := runCommand("ip", "addr", "add", tunIP+"/24", "dev", tunName); err != nil {
		return fmt.Errorf("set tun address: %w", err)
	}
	if err := runCommand("ip", "link", "set", tunName, "up"); err != nil {
		return fmt.Errorf("set tun up: %w", err)
	}

	// Two /1 routes cover the whole IPv4 space and are more specific than
	// any default route, so they always win regardless of metric.
	if err := runCommand("ip", "route", "add", "0.0.0.0/1", "dev", tunName); err != nil {
		return fmt.Errorf("add 0.0.0.0/1 route: %w", err)
	}
	if err := runCommand("ip", "route", "add", "128.0.0.0/1", "dev", tunName); err != nil {
		return fmt.Errorf("add 128.0.0.0/1 route: %w", err)
	}

	// Backup and rewrite resolv.conf. systemd-resolved setups that manage
	// resolv.conf are not handled here; the write is best-effort.
	if b, err := os.ReadFile(resolvConfPath); err == nil {
		m.savedResolv = b
		m.hadResolv = true
	}
	if err := os.WriteFile(resolvConfPath, []byte("nameserver 127.0.0.1\n"), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", resolvConfPath, err)
	}

	return nil
}

func (m *linuxRouteManager) Restore() error {
	_ = runCommand("ip", "route", "del", "0.0.0.0/1", "dev", m.tunName)
	_ = runCommand("ip", "route", "del", "128.0.0.0/1", "dev", m.tunName)
	_ = runCommand("ip", "link", "set", m.tunName, "down")
	if m.hadResolv {
		_ = os.WriteFile(resolvConfPath, m.savedResolv, 0o644)
	}
	return nil
}
