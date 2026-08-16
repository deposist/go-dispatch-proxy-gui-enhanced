//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestResolvHijackRestoreRegularFile: a plain resolv.conf is backed up,
// replaced atomically, and the original content returns on restore.
func TestResolvHijackRestoreRegularFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "resolv.conf")
	original := "nameserver 192.168.1.1\nnameserver 192.168.1.2\n"
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}

	m := newResolvConfManager(path)
	if err := m.hijack(); err != nil {
		t.Fatalf("hijack: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "nameserver 127.0.0.1\n" {
		t.Fatalf("hijacked content = %q", got)
	}

	if err := m.restore(); err != nil {
		t.Fatalf("restore: %v", err)
	}
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Fatalf("restored content = %q, want original", got)
	}

	// Idempotent restore.
	if err := m.restore(); err != nil {
		t.Fatalf("second restore: %v", err)
	}
	got, _ = os.ReadFile(path)
	if string(got) != original {
		t.Fatalf("second restore changed content: %q", got)
	}
}

// TestResolvHijackSymlinkNotFollowed: a symlinked resolv.conf (e.g.
// systemd-resolved) is replaced as a link; the symlink and its target come
// back untouched on restore.
func TestResolvHijackSymlinkNotFollowed(t *testing.T) {
	dir := t.TempDir()
	// Simulate a systemd-resolved layout: symlink into a managed directory.
	stubDir := filepath.Join(dir, "systemd", "resolve")
	if err := os.MkdirAll(stubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(stubDir, "stub-resolv.conf")
	targetContent := "nameserver 10.0.0.53\n"
	if err := os.WriteFile(target, []byte(targetContent), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "resolv.conf")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}

	m := newResolvConfManager(path)
	if err := m.hijack(); err != nil {
		t.Fatalf("hijack: %v", err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		t.Fatal("hijack followed the symlink instead of replacing it")
	}
	// The target file must be untouched.
	tc, err := os.ReadFile(target)
	if err != nil || string(tc) != targetContent {
		t.Fatalf("symlink target modified: %q err=%v", tc, err)
	}
	if w := m.warning(); w == "" {
		t.Fatal("system-managed warning missing for symlink target outside known dirs is optional, but stub paths should warn")
	}

	if err := m.restore(); err != nil {
		t.Fatalf("restore: %v", err)
	}
	dest, err := os.Readlink(path)
	if err != nil {
		t.Fatalf("symlink not restored: %v", err)
	}
	if dest != target {
		t.Fatalf("symlink dest = %q, want %q", dest, target)
	}
	tc, err = os.ReadFile(path)
	if err != nil || string(tc) != targetContent {
		t.Fatalf("restored content = %q err=%v", tc, err)
	}
}

// TestResolvSystemManagedDetection verifies detection of systemd-resolved
// style symlink targets.
func TestResolvSystemManagedDetection(t *testing.T) {
	managed := []string{
		"/run/systemd/resolve/stub-resolv.conf",
		"../run/systemd/resolve/stub-resolv.conf",
		"/var/run/systemd/resolve/resolv.conf",
		"/run/NetworkManager/resolv.conf",
	}
	for _, dest := range managed {
		if !isSystemManagedResolvTarget(dest) {
			t.Errorf("%s not detected as system-managed", dest)
		}
	}
	if isSystemManagedResolvTarget("/etc/resolv.conf.d/custom") {
		t.Error("plain custom target wrongly flagged")
	}
}

// TestResolvMissingFileCreatedAndRemoved: when no resolv.conf exists, the
// hijack creates one and the restore removes it again.
func TestResolvMissingFileCreatedAndRemoved(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "resolv.conf")

	m := newResolvConfManager(path)
	if err := m.hijack(); err != nil {
		t.Fatalf("hijack: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("resolv.conf not created: %v", err)
	}
	if err := m.restore(); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("resolv.conf not removed: %v", err)
	}
}

// TestResolvHijackFailsCleanly: an unwritable location must fail without
// leaving partial state, and restore afterwards is a no-op.
func TestResolvHijackFailsCleanly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "resolv.conf")
	if err := os.WriteFile(path, []byte("nameserver 1.1.1.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Point the manager at a path whose parent is a file: rename into it
	// must fail.
	m := newResolvConfManager(filepath.Join(path, "sub", "resolv.conf"))
	if err := m.hijack(); err == nil {
		t.Fatal("hijack should fail under a file path")
	}
	// restore is a no-op after a failed hijack.
	if err := m.restore(); err != nil {
		t.Fatalf("restore after failed hijack: %v", err)
	}
}

// TestAtomicWriteFileReplacesAtomically verifies no temp litter remains
// after a successful write.
func TestAtomicWriteFileReplacesAtomically(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "resolv.conf")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteFile(path, []byte("new"), 0o644); err != nil {
		t.Fatalf("atomic write: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "new" {
		t.Fatalf("content = %q", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".resolv.conf.dispatch-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}
