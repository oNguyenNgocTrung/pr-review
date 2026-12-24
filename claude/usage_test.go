package claude_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/claude"
	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

// runUsage runs the fake with the usage steps and returns the times
// OnUsageHigh was given.
func runUsage(t *testing.T, steps string, percent float64, stopIfHigh bool) (claude.Result, []time.Time) {
	t.Helper()
	var mu sync.Mutex
	var highs []time.Time
	r := claude.Runner{Bin: testutil.FakeClaude(t), PausePercent: percent, OnUsageHigh: func(until time.Time) {
		mu.Lock()
		defer mu.Unlock()
		highs = append(highs, until)
	}}
	res := r.Run(context.Background(), claude.Spec{Prompt: "/fake usage:" + steps,
		Workspace: t.TempDir(), Timeout: 10 * time.Second, StopIfUsageHigh: stopIfHigh}, nil)
	return res, highs
}

// near reports whether got is about d from now.
func near(got time.Time, d time.Duration) bool {
	diff := time.Until(got) - d
	return diff > -time.Minute && diff < time.Minute
}

func TestUsageThreshold(t *testing.T) {
	const hour, day = time.Hour, 24 * time.Hour
	for _, tc := range []struct {
		name       string
		steps      string
		percent    float64
		stopIfHigh bool
		stopped    bool
		until      time.Duration // of the first OnUsageHigh; 0: never called
	}{
		{"below", "0.94,0.5", 95, true, false, 0},
		{"at the threshold from the start", "0.95,0.5", 95, true, true, hour},
		{"weekly from the start", "0.1,0.97", 95, true, true, day},
		{"both: the later reset", "0.99,0.97", 95, true, true, day},
		{"from the start, not asked to stop", "0.97,0.5", 95, false, false, hour},
		{"reached on the way: runs to the end", "0.94,0.5;0.96,0.5", 95, true, false, hour},
		{"extra usage on the way", "0.94,0.5;1,0.5,overage", 95, true, true, hour},
		{"extra usage, not asked to stop", "1,0.5,overage", 95, false, true, hour},
		{"extra usage with the plan limit rejected", "1,0.5,rejected-overage", 95, false, true, hour},
		{"rejected, the weekly limit resets later", "1,0.97,rejected-overage", 95, false, true, day},
		{"extra usage without a window over the threshold", "0.2,0.2,overage", 95, false, true, hour},
		{"off", "1,1,overage", 0, true, false, 0},
		{"another threshold", "0.81,0.5", 80, true, true, hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, highs := runUsage(t, tc.steps, tc.percent, tc.stopIfHigh)
			if res.UsageStopped != tc.stopped || (res.LimitedUntil != nil) != tc.stopped || res.Err != nil {
				t.Fatalf("result = %+v, want stopped %v", res, tc.stopped)
			}
			if tc.stopped == (res.Outcome != nil) {
				t.Errorf("Outcome = %+v with stopped %v", res.Outcome, tc.stopped)
			}
			if tc.until == 0 {
				if len(highs) != 0 {
					t.Errorf("OnUsageHigh called: %v", highs)
				}
				return
			}
			if len(highs) == 0 || !near(highs[0], tc.until) {
				t.Fatalf("OnUsageHigh = %v, want about %v from now", highs, tc.until)
			}
			if tc.stopped && !near(*res.LimitedUntil, tc.until) {
				t.Errorf("LimitedUntil = %v, want about %v from now", res.LimitedUntil, tc.until)
			}
		})
	}
}
