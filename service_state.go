package main

import (
	"fmt"
	"sync"
)

// ServiceState is the explicit lifecycle state of a GUI-controlled service
// (Proxy or Tunnel). It replaces inferring state from a bare running flag.
type ServiceState int

const (
	ServiceStopped ServiceState = iota
	ServiceStarting
	ServiceRunning
	ServiceStopping
	ServiceError
)

func (s ServiceState) String() string {
	switch s {
	case ServiceStopped:
		return "Stopped"
	case ServiceStarting:
		return "Starting"
	case ServiceRunning:
		return "Running"
	case ServiceStopping:
		return "Stopping"
	case ServiceError:
		return "Error"
	default:
		return "Unknown"
	}
}

// serviceController is the thread-safe state machine shared between the GUI
// thread and background start/stop goroutines. The GUI renders from
// onChange, which is always invoked outside the internal lock.
type serviceController struct {
	mu       sync.Mutex
	state    ServiceState
	lastErr  error
	name     string
	onChange func(ServiceState, error)
}

func newServiceController(name string, onChange func(ServiceState, error)) *serviceController {
	return &serviceController{name: name, onChange: onChange, state: ServiceStopped}
}

// State returns the current state.
func (c *serviceController) State() ServiceState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Err returns the last start error (nil after a successful start).
func (c *serviceController) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

// BeginStart attempts the Stopped/Error -> Starting transition. It returns
// false (and changes nothing) when a start is already in progress or the
// service is running, which makes duplicate Starts impossible.
func (c *serviceController) BeginStart() bool {
	c.mu.Lock()
	switch c.state {
	case ServiceStarting, ServiceRunning, ServiceStopping:
		c.mu.Unlock()
		return false
	}
	c.state = ServiceStarting
	c.lastErr = nil
	c.mu.Unlock()
	c.notify()
	return true
}

// StartSucceeded completes Starting -> Running.
func (c *serviceController) StartSucceeded() {
	c.mu.Lock()
	if c.state != ServiceStarting {
		c.mu.Unlock()
		return
	}
	c.state = ServiceRunning
	c.mu.Unlock()
	c.notify()
}

// StartFailed completes Starting -> Error with the cause.
func (c *serviceController) StartFailed(err error) {
	c.mu.Lock()
	if c.state != ServiceStarting {
		c.mu.Unlock()
		return
	}
	c.state = ServiceError
	c.lastErr = err
	c.mu.Unlock()
	c.notify()
}

// BeginStop attempts Running -> Stopping. Returns false when the service is
// not running, which keeps Stop from racing a start in transition.
func (c *serviceController) BeginStop() bool {
	c.mu.Lock()
	if c.state != ServiceRunning {
		c.mu.Unlock()
		return false
	}
	c.state = ServiceStopping
	c.mu.Unlock()
	c.notify()
	return true
}

// StopDone completes Stopping -> Stopped (and also accepts Error -> Stopped
// so a failed start can be reset).
func (c *serviceController) StopDone() {
	c.mu.Lock()
	switch c.state {
	case ServiceStopping, ServiceError:
	default:
		c.mu.Unlock()
		return
	}
	c.state = ServiceStopped
	c.mu.Unlock()
	c.notify()
}

// Reset forces the state to Stopped; used when the window closes or a
// background stop finished without going through BeginStop.
func (c *serviceController) Reset() {
	c.mu.Lock()
	c.state = ServiceStopped
	c.mu.Unlock()
	c.notify()
}

func (c *serviceController) notify() {
	c.mu.Lock()
	state, err, fn := c.state, c.lastErr, c.onChange
	c.mu.Unlock()
	if fn != nil {
		fn(state, err)
	}
}

// describe renders a status line for the GUI.
func (c *serviceController) describe() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch c.state {
	case ServiceError:
		if c.lastErr != nil {
			return fmt.Sprintf("%s: Error (%v)", c.name, c.lastErr)
		}
		return c.name + ": Error"
	default:
		return c.name + ": " + c.state.String()
	}
}
