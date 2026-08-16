package main

import (
	"fmt"
	"os/exec"
	"strings"
)

// routeManager configures host routing and DNS for the tunnel.
type routeManager interface {
	// Setup assigns the TUN address, brings the interface up, installs the
	// default route, and points system DNS at the loopback relay.
	Setup(tunName string) error
	// Restore removes the tunnel routes and restores DNS.
	Restore() error
}

func runCommand(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
