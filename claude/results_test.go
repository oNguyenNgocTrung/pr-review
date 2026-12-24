package claude_test

import (
	"context"
	"testing"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/claude"
	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

func runMode(t *testing.T, mode string) claude.Result {
	t.Helper()
	return claude.Runner{Bin: testutil.FakeClaude(t)}.Run(context.Background(),
		claude.Spec{Prompt: "/fake " + mode, Workspace: t.TempDir(), Timeout: 10 * time.Second}, nil)
}

// The agent may answer, then answer again once its subagents finish: the
// last result is the run's result, as a whole.
func TestRunLastResultWins(t *testing.T) {
	res := runMode(t, "two-results")
	if res.Err != nil || res.IsError {
		t.Fatalf("result = %+v", res)
	}
	if res.Outcome == nil || res.Outcome.Summary != "second" {
		t.Fatalf("Outcome = %+v, want the second result's", res.Outcome)
	}
	if want := `{"status":"success","summary":"second"}`; string(res.OutcomeRaw) != want {
		t.Errorf("OutcomeRaw = %s, want %s", res.OutcomeRaw, want)
	}
	// duration_ms and num_turns are per result; total_cost_usd is cumulative.
	if res.DurationMS != 120 {
		t.Errorf("DurationMS = %d, want 120 (100 + 20)", res.DurationMS)
	}
	if res.NumTurns != 33 {
		t.Errorf("NumTurns = %d, want 33 (30 + 3)", res.NumTurns)
	}
	if res.CostUSD != 1.5 {
		t.Errorf("CostUSD = %v, want 1.5 (the last, cumulative)", res.CostUSD)
	}
}

// A later error result must not keep the earlier, premature Outcome.
func TestRunLaterErrorResultDropsEarlierOutcome(t *testing.T) {
	res := runMode(t, "two-results-error")
	if !res.IsError {
		t.Errorf("IsError = false, want true")
	}
	if res.Outcome != nil || res.OutcomeRaw != nil {
		t.Errorf("Outcome = %+v, OutcomeRaw = %s; want none", res.Outcome, res.OutcomeRaw)
	}
	if res.ResultText != "API Error: overloaded" {
		t.Errorf("ResultText = %q", res.ResultText)
	}
}
