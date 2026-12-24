package claude

import (
	"fmt"
	"testing"
	"time"
)

func TestParseUsageIgnoresAPassedWindow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	line := fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":%d,
		"unifiedWindows":{"five_hour":{"utilization":0.99,"resetsAt":%d}}}}`, now.Unix()-5, now.Unix()-5)
	if u, ok := parseUsage([]byte(line), 95, now); !ok || u.high {
		t.Errorf("usage = %+v, %v: a window that has reset says nothing", u, ok)
	}
}

// A pause that is already over would let a run start again at once, forever.
func TestParseUsageNeverEndsInThePast(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, state := range []string{`"status":"rejected"`, `"status":"allowed","isUsingOverage":true`} {
		line := fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{%s,"resetsAt":%d}}`, state, now.Unix()-60)
		if u, ok := parseUsage([]byte(line), 95, now); !ok || !u.until.Equal(now.Add(staleReset)) {
			t.Errorf("%s: until = %v, want %v", state, u.until, now.Add(staleReset))
		}
	}
}

func TestParseUsageWithoutWindows(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	u, ok := parseUsage([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"}}`), 95, now)
	if !ok || !u.rejected || u.high || !u.until.Equal(now.Add(time.Hour)) {
		t.Errorf("usage = %+v, %v", u, ok)
	}
	if _, ok := parseUsage([]byte(`{"type":"result"}`), 95, now); ok {
		t.Error("a result event was read as usage")
	}
}
