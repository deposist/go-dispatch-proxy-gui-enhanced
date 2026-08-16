//go:build !windows && !linux

package main

import "errors"

type unsupportedRouteManager struct{}

func newRouteManager() routeManager {
	return &unsupportedRouteManager{}
}

func (m *unsupportedRouteManager) Setup(string) error {
	return errors.New("tunnel mode is not supported on this platform")
}

func (m *unsupportedRouteManager) Restore() error {
	return nil
}
