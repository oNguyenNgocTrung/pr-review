package review

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/claude"
	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

// paths is a Progress that keeps every path it is told.
type paths struct{ got []string }

func (p *paths) PhaseStarted(Phase, int)                {}
func (p *paths) PhaseEnded(Phase, time.Duration, error) {}
func (p *paths) StageStarted(RunningStage)              {}
func (p *paths) StageEnded(RunningStage, StageEnd)      {}
func (p *paths) StageMoved(_ RunningStage, a Activity) {
	if a.Path != "" && !slices.Contains(p.got, a.Path) {
		p.got = append(p.got, a.Path)
	}
}

// A path through a link is told only when it stays in the Workspace.
func TestProgressIsToldNoPathThatLeadsOut(t *testing.T) {
	outside, ws := t.TempDir(), t.TempDir()
	for _, p := range []string{filepath.Join(outside, "key"), filepath.Join(ws, "a.rb")} {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, to := range map[string]string{"in.rb": "a.rb", "out": outside, "key": filepath.Join(outside, "key")} {
		if err := os.Symlink(to, filepath.Join(ws, name)); err != nil {
			t.Fatal(err)
		}
	}
	events := ""
	for _, path := range []string{"out/key", "key", "out", "$WORKSPACE/key", "in.rb", "$WORKSPACE/a.rb"} {
		events += `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t","name":"Read","input":{"file_path":"` + path + `"}}]}}` + "\n"
	}
	file := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(file, []byte(events), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKECLAUDE_EVENTS_FILE", file)
	told := &paths{}
	if _, _, err := runStage(context.Background(), claude.Runner{Bin: testutil.FakeClaude(t)}, stageCall{name: "hunt",
		transcript: filepath.Join(t.TempDir(), "t.jsonl"), spec: claude.Spec{Prompt: "x", Workspace: ws, Timeout: time.Minute},
		report: newStageReport(told, ws, RunningStage{Phase: PhaseHunt, N: 1, Total: 1})}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"in.rb", "a.rb"}; !slices.Equal(told.got, want) {
		t.Errorf("told the paths %q, want %q", told.got, want)
	}
}
