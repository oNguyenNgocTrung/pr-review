package claude

import (
	"encoding/json"
	"time"
)

// DefaultPausePercent is the default of USAGE_PAUSE_PERCENT.
const DefaultPausePercent = 95.0

// staleReset is how long to wait when the reset time Claude gave has passed.
const staleReset = 5 * time.Minute

// usage is what one rate_limit_event says about the Claude usage limits.
type usage struct {
	rejected bool      // Claude refused to go on
	high     bool      // a limit reached the pause threshold
	overage  bool      // extra usage (paid usage credits) covers the run
	until    time.Time // when the limit that matters resets
}

// parseUsage reads a rate_limit_event. ok is false for any other event.
// pausePercent 0 turns high and overage off.
//
// A window whose reset time has passed says nothing about the limit now.
func parseUsage(line []byte, pausePercent float64, now time.Time) (u usage, ok bool) {
	var ev struct {
		Type string `json:"type"`
		Info struct {
			Status         string `json:"status"`
			ResetsAt       int64  `json:"resetsAt"`
			IsUsingOverage bool   `json:"isUsingOverage"`
			Windows        map[string]struct {
				Utilization float64 `json:"utilization"`
				ResetsAt    int64   `json:"resetsAt"`
			} `json:"unifiedWindows"`
		} `json:"rate_limit_info"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "rate_limit_event" {
		return usage{}, false
	}
	info := ev.Info
	u.rejected = info.Status != "" && info.Status != "allowed" && info.Status != "allowed_warning"
	if pausePercent > 0 {
		u.overage = info.IsUsingOverage
		for _, w := range info.Windows {
			reset := time.Unix(w.ResetsAt, 0)
			if w.Utilization < pausePercent/100 || !reset.After(now) {
				continue
			}
			u.high = true
			if reset.After(u.until) {
				u.until = reset
			}
		}
	}
	// Claude's own reset time counts too when it refused, or when no window
	// reached the threshold.
	if u.rejected || u.until.IsZero() {
		reset := time.Unix(info.ResetsAt, 0)
		if info.ResetsAt == 0 {
			reset = now.Add(time.Hour)
		} else if !reset.After(now) {
			reset = now.Add(staleReset)
		}
		if reset.After(u.until) {
			u.until = reset
		}
	}
	return u, true
}
