//go:build windows

package main

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed wintun.dll
var wintunDLL []byte

// ensureWintunDLL extracts the embedded Wintun driver next to the executable
// so that the wintun package's loader (which searches the application
// directory) can find it.
func ensureWintunDLL() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dllPath := filepath.Join(filepath.Dir(exe), "wintun.dll")

	if _, err := os.Stat(dllPath); err == nil {
		return nil // already present
	}
	if err := os.WriteFile(dllPath, wintunDLL, 0o644); err != nil {
		return fmt.Errorf("write wintun.dll: %w", err)
	}
	return nil
}
