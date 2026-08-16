//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const resolvConfPath = "/etc/resolv.conf"

type linuxRouteManager struct {
	tunName string
	resolv  *resolvConfManager
}

func newRouteManager() routeManager {
	return &linuxRouteManager{resolv: newResolvConfManager(resolvConfPath)}
}

func (m *linuxRouteManager) Setup(tunName string) error {
	m.tunName = tunName

	if err := runCommand("ip", "addr", "add", tunIP+"/24", "dev", tunName); err != nil {
		return fmt.Errorf("set tun address: %w", err)
	}
	if err := m.setupRoutes(); err != nil {
		m.rollbackRoutes()
		return err
	}
	if err := m.resolv.hijack(); err != nil {
		// DNS hijacking failure must never leave the routes in place when
		// the tunnel cannot be used.
		m.rollbackRoutes()
		return fmt.Errorf("configure dns: %w", err)
	}
	if warn := m.resolv.warning(); warn != "" {
		// Best-effort notice for system-managed setups; the tunnel works.
		fmt.Printf("[WARN] %s\n", warn)
	}
	return nil
}

func (m *linuxRouteManager) setupRoutes() error {
	if err := runCommand("ip", "link", "set", m.tunName, "up"); err != nil {
		return fmt.Errorf("set tun up: %w", err)
	}
	// Two /1 routes cover the whole IPv4 space and are more specific than
	// any default route, so they always win regardless of metric.
	if err := runCommand("ip", "route", "add", "0.0.0.0/1", "dev", m.tunName); err != nil {
		return fmt.Errorf("add 0.0.0.0/1 route: %w", err)
	}
	if err := runCommand("ip", "route", "add", "128.0.0.0/1", "dev", m.tunName); err != nil {
		return fmt.Errorf("add 128.0.0.0/1 route: %w", err)
	}
	return nil
}

func (m *linuxRouteManager) rollbackRoutes() {
	if m.tunName == "" {
		return
	}
	_ = runCommand("ip", "route", "del", "0.0.0.0/1", "dev", m.tunName)
	_ = runCommand("ip", "route", "del", "128.0.0.0/1", "dev", m.tunName)
}

func (m *linuxRouteManager) Restore() error {
	m.rollbackRoutes()
	_ = runCommand("ip", "link", "set", m.tunName, "down")
	if err := m.resolv.restore(); err != nil {
		return fmt.Errorf("restore resolv.conf: %w", err)
	}
	return nil
}

// resolvConfManager points system DNS at the loopback relay and restores the
// previous state afterwards. It is crash-safety oriented: the previous state
// is snapshotted before anything changes, the new file is written atomically
// (temp file + rename in the same directory), symlinks are replaced as links
// (never followed), and restore is idempotent.
type resolvConfManager struct {
	path string

	wasSymlink    bool
	symlinkDest   string
	hadFile       bool
	origContent   []byte
	hijacked      bool
	systemManaged bool
}

func newResolvConfManager(path string) *resolvConfManager {
	return &resolvConfManager{path: path}
}

// hijack replaces resolv.conf with a nameserver pointing at the loopback
// relay. System-managed resolv.conf (systemd-resolved stub, NetworkManager
// symlink) is detected and reported through warning() for the caller to log.
func (m *resolvConfManager) hijack() error {
	if m.hijacked {
		return nil
	}

	fi, err := os.Lstat(m.path)
	switch {
	case err == nil && fi.Mode()&os.ModeSymlink != 0:
		dest, lerr := os.Readlink(m.path)
		if lerr != nil {
			return fmt.Errorf("readlink %s: %w", m.path, lerr)
		}
		m.wasSymlink = true
		m.symlinkDest = dest
		m.hadFile = true
		m.systemManaged = isSystemManagedResolvTarget(dest)
	case err == nil:
		content, rerr := os.ReadFile(m.path)
		if rerr != nil {
			return fmt.Errorf("read %s: %w", m.path, rerr)
		}
		m.hadFile = true
		m.origContent = content
	case errors.Is(err, os.ErrNotExist):
		m.hadFile = false
	default:
		return fmt.Errorf("stat %s: %w", m.path, err)
	}

	if err := atomicWriteFile(m.path, []byte("nameserver 127.0.0.1\n"), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", m.path, err)
	}
	m.hijacked = true
	return nil
}

// warning returns a notice for system-managed resolv.conf setups, empty
// otherwise.
func (m *resolvConfManager) warning() string {
	if m.hijacked && m.systemManaged {
		return fmt.Sprintf("%s is system-managed (symlink to %s); it was replaced atomically and will be restored on stop", m.path, m.symlinkDest)
	}
	return ""
}

// restore puts the original resolv.conf back. Idempotent.
func (m *resolvConfManager) restore() error {
	if !m.hijacked {
		return nil
	}
	m.hijacked = false

	if m.wasSymlink {
		if err := os.Remove(m.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", m.path, err)
		}
		if err := os.Symlink(m.symlinkDest, m.path); err != nil {
			return fmt.Errorf("restore symlink %s -> %s: %w", m.path, m.symlinkDest, err)
		}
		return nil
	}
	if m.hadFile {
		return atomicWriteFile(m.path, m.origContent, 0o644)
	}
	if err := os.Remove(m.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", m.path, err)
	}
	return nil
}

// atomicWriteFile writes data to path via a temp file in the same directory
// followed by rename, so readers never observe a partial file and a crash
// cannot leave an empty resolv.conf behind.
func atomicWriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".dispatch-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		if tmpName != "" {
			os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	tmpName = "" // renamed; nothing to clean up
	return nil
}

// isSystemManagedResolvTarget reports whether a resolv.conf symlink target
// belongs to a known system resolver manager.
func isSystemManagedResolvTarget(dest string) bool {
	managed := []string{
		"/run/systemd/resolve/",
		"/run/NetworkManager/",
		"/var/run/systemd/resolve/",
		"/usr/lib/systemd/",
		"/lib/systemd/",
	}
	for _, prefix := range managed {
		if strings.HasPrefix(dest, prefix) {
			return true
		}
	}
	// Relative links like "../run/systemd/resolve/stub-resolv.conf".
	return strings.Contains(dest, "systemd/resolve") || strings.Contains(dest, "NetworkManager")
}
