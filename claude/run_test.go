package claude_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/claude"
	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

// Each way a call can end sets its own fields of the Result and no Outcome,
// except an answered call.
func TestRunEndings(t *testing.T) {
	for _, tc := range []struct {
		mode string
		ok   func(claude.Result) bool
	}{
		{"success", func(r claude.Result) bool {
			return r.Err == nil && !r.IsError && r.Outcome != nil && r.Outcome.Status == "success"
		}},
		{"fail", func(r claude.Result) bool {
			return r.Err == nil && r.Outcome != nil && r.Outcome.Status == "failure" && r.Outcome.Error.Code == "NOT_FOUND"
		}},
		{"is-error", func(r claude.Result) bool { return r.IsError && r.Outcome == nil }},
		{"crash", func(r claude.Result) bool {
			return r.ExitCode == 1 && r.Err != nil && strings.Contains(r.Err.Error(), "boom") && r.Outcome == nil
		}},
		{"limit", func(r claude.Result) bool { return r.LimitedUntil != nil && !r.UsageStopped && r.Outcome == nil }},
		{"sleep:30s", func(r claude.Result) bool { return r.TimedOut && !r.Canceled && r.Outcome == nil }},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			timeout := 10 * time.Second
			if strings.HasPrefix(tc.mode, "sleep:") {
				timeout = 500 * time.Millisecond
			}
			start := time.Now()
			res := claude.Runner{Bin: testutil.FakeClaude(t)}.Run(context.Background(),
				claude.Spec{Prompt: "/fake " + tc.mode, Workspace: t.TempDir(), Timeout: timeout}, nil)
			if !tc.ok(res) {
				t.Errorf("result = %+v", res)
			}
			if d := time.Since(start); d > 20*time.Second {
				t.Errorf("took %s", d)
			}
		})
	}
}

func TestRunHidesVariables(t *testing.T) {
	t.Setenv("CLAUDE_TEST_SECRET", "s3")
	t.Setenv("CLAUDE_TEST_KEPT", "k")
	bin, record := testutil.FakeClaudeRecording(t)
	res := claude.Runner{Bin: bin, HideEnv: []string{"CLAUDE_TEST_SECRET"}}.Run(context.Background(),
		claude.Spec{Prompt: "hello", Workspace: t.TempDir(), Timeout: 10 * time.Second}, nil)
	if res.Err != nil || res.Outcome == nil {
		t.Fatalf("result = %+v", res)
	}
	calls := testutil.ReadCalls(t, record)
	if len(calls) != 1 {
		t.Fatalf("%d calls, want 1", len(calls))
	}
	if env := calls[0].Env; slices.Contains(env, "CLAUDE_TEST_SECRET=s3") || !slices.Contains(env, "CLAUDE_TEST_KEPT=k") {
		t.Errorf("environment = %q", env)
	}
}
