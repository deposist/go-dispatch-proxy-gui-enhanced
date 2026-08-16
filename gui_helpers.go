package main

// Pure, GUI-independent helpers for the desktop app: NIC list merging,
// speed-rate computation with counter-reset protection, and health text
// rendering. They live here so they can be unit tested without Fyne.

import (
	"fmt"
	"time"
)

// nicSelection is the persisted per-interface user choice.
type nicSelection struct {
	Checked bool
	Weight  int
}

// nicInfo is one candidate interface listed by the GUI.
type nicInfo struct {
	ip, name string
}

// mergeNICSelections reconciles the saved per-interface settings with the
// interfaces that actually exist right now: vanished interfaces (unplugged
// USB modems, forgotten Wi-Fi) are dropped, brand-new ones get defaults,
// surviving ones keep the user's checkbox and weight. The returned map is
// the new source of truth for both the GUI and Start.
func mergeNICSelections(saved map[string]nicSelection, existing []nicInfo) map[string]nicSelection {
	merged := make(map[string]nicSelection, len(existing))
	for _, nic := range existing {
		if old, ok := saved[nic.ip]; ok {
			w := old.Weight
			if w < 1 {
				w = 1
			}
			merged[nic.ip] = nicSelection{Checked: old.Checked, Weight: w}
		} else {
			merged[nic.ip] = nicSelection{Checked: false, Weight: 1}
		}
	}
	return merged
}

// selectedBackendsFromNICs turns the current selections into dispatcher
// backend specs ("ip" or "ip@weight").
func selectedBackendsFromNICs(selections map[string]nicSelection) []string {
	var out []string
	for ip, sel := range selections {
		if !sel.Checked {
			continue
		}
		if sel.Weight > 1 {
			out = append(out, fmt.Sprintf("%s@%d", ip, sel.Weight))
		} else {
			out = append(out, ip)
		}
	}
	return out
}

// rateMbps computes a megabits-per-second rate from two monotonic counter
// samples. A counter reset (NIC reconnect, interface replacement, counter
// rollover) yields 0 instead of an unsigned-underflow spike of ~2^64.
func rateMbps(prev, cur uint64, elapsed time.Duration) float64 {
	if cur < prev {
		return 0 // counter reset: new baseline starts this tick
	}
	if elapsed <= 0 {
		return 0
	}
	return float64(cur-prev) * 8 / 1_000_000 / elapsed.Seconds()
}

// healthLabel renders the per-interface health summary for the GUI.
func healthLabel(s HealthSnapshot) string {
	switch s.State {
	case StateHealthy:
		if s.RTTEWMA > 0 {
			return fmt.Sprintf("Healthy · %d ms", s.RTTEWMA.Milliseconds())
		}
		return "Healthy"
	case StateDegraded:
		return fmt.Sprintf("Degraded · %d ms", s.RTTEWMA.Milliseconds())
	case StateRecovering:
		return "Recovering"
	case StateDown:
		if !s.LastSuccess.IsZero() {
			ago := time.Since(s.LastSuccess).Truncate(time.Second)
			return fmt.Sprintf("Down · last ok %s ago", ago)
		}
		return "Down"
	default:
		return ""
	}
}
