package review

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/claude"
	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

// longAgo sets the modification time of dir well past MinSweepAge.
func longAgo(t *testing.T, dir string) {
	t.Helper()
	old := time.Now().Add(-5 * time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
}

// sweptNow runs the sweep at the smallest age it accepts and says whether it
// took the Workspace ws.
func sweptNow(t *testing.T, ws string) bool {
	t.Helper()
	if _, err := SweepWorkspaces(filepath.Dir(ws), MinSweepAge, time.Now()); err != nil {
		t.Fatal(err)
	}
	return !exists(ws)
}

// A Workspace is in use for as long as the Round makes calls, however long
// ago Prepare wrote it: every call that starts keeps it from the sweep.
func TestSweepLeavesTheWorkspaceOfACall(t *testing.T) {
	ws := filepath.Join(t.TempDir(), Target{Owner: "o", Repo: "r", Number: 7, SHA: renderSHA}.Key(1)+"-1764633600000000000")
	writeFixtureFile(t, ws, "app/a.rb", "x")
	longAgo(t, ws)
	_, _, err := runStage(context.Background(), claude.Runner{Bin: testutil.FakeClaude(t)}, stageCall{name: "verify-one",
		transcript: filepath.Join(t.TempDir(), "t.jsonl"),
		spec:       claude.Spec{Prompt: "Verify", Workspace: ws, Timeout: time.Minute, Restricted: true}})
	if err != nil {
		t.Fatal(err)
	}
	if sweptNow(t, ws) {
		t.Fatal("the Workspace was removed under a call")
	}
	// Without a call it is a leftover.
	longAgo(t, ws)
	if !sweptNow(t, ws) {
		t.Error("an old Workspace was left")
	}
}

// The smallest age the sweep accepts is above what one call can take.
func TestMinSweepAgeIsAboveOneCall(t *testing.T) {
	for name, d := range map[string]time.Duration{"hunt": HuntTimeout, "verify and recheck": verifyTimeout} {
		if MinSweepAge < d+15*time.Minute {
			t.Errorf("MinSweepAge %s is too close to the %s call's %s", MinSweepAge, name, d)
		}
	}
}

// Prepare writes the Workspace, then loads companions and submodules over the
// network one by one: each that starts keeps it from the sweep too.
func TestSweepLeavesTheWorkspaceOfALoad(t *testing.T) {
	cf := buildCompFixture(t, fixtureOpts{}, "companions:\n  - repo: o/server\n    path: a\n  - repo: o/server\n    path: b\n")
	in := fixtureInput(cf.fixture, syncMirror(t, cf.fixture))
	in.Allow = Allow{"o/r", "o/server"}
	ws := filepath.Join(t.TempDir(), in.Target.Key(1)+"-1764633600000000000")
	loads := 0
	in.Companion = func(context.Context, string, string, time.Time) (string, string, func(context.Context, []string) error, error) {
		loads++
		if fi, err := os.Stat(ws); err != nil || time.Since(fi.ModTime()) > MinSweepAge {
			t.Errorf("load %d: the Workspace is old enough to be swept (%v)", loads, err)
		}
		longAgo(t, ws) // the load took hours
		return "", "", nil, errors.New("no answer")
	}
	if _, err := Prepare(context.Background(), ws, in); err != nil || loads != 2 {
		t.Fatalf("%d loads, %v; want 2", loads, err)
	}
}
