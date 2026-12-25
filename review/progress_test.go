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

// activities is a Progress that keeps each Activity it is told that names a
// tool, once when it is told the same several times in a row.
type activities struct{ got []Activity }

func (p *activities) PhaseStarted(Phase, int)                {}
func (p *activities) PhaseEnded(Phase, time.Duration, error) {}
func (p *activities) StageStarted(RunningStage)              {}
func (p *activities) StageEnded(RunningStage, StageEnd)      {}
func (p *activities) StageMoved(_ RunningStage, a Activity) {
	if a.Tool != "" && (len(p.got) == 0 || p.got[len(p.got)-1] != a) {
		p.got = append(p.got, a)
	}
}

// told runs a Stage in the Workspace ws in which Claude calls tools, each an
// element of a message, and returns what a Progress is told of them.
func told(t *testing.T, ws string, tools ...string) []Activity {
	t.Helper()
	events := ""
	for _, tool := range tools {
		events += `{"type":"assistant","message":{"content":[` + tool + `]}}` + "\n"
	}
	file := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(file, []byte(events), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKECLAUDE_EVENTS_FILE", file)
	p := &activities{}
	if _, _, err := runStage(context.Background(), claude.Runner{Bin: testutil.FakeClaude(t)}, stageCall{name: "hunt",
		transcript: filepath.Join(t.TempDir(), "t.jsonl"), spec: claude.Spec{Prompt: "x", Workspace: ws, Timeout: time.Minute},
		report: newStageReport(p, ws, RunningStage{Phase: PhaseHunt, N: 1, Total: 1})}); err != nil {
		t.Fatal(err)
	}
	return p.got
}

// The texts of an Activity can be shown as they are.
func TestActivityIsPrintable(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "a\x1b[2J\r\n.rb"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got := told(t, ws, `{"type":"tool_use","name":"Re\u001b[2J\r\n\u202ead"}`,
		`{"type":"tool_use","name":"Read","input":{"file_path":"a\u001b[2J\r\n.rb"}}`)
	if want := []Activity{{Turns: 2, Tool: "Re?[2J???ad"}, {Turns: 3, Tool: "Read", Path: "a?[2J??.rb"}}; !slices.Equal(got, want) {
		t.Errorf("told %#v, want %#v", got, want)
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
	var tools, got []string
	for _, path := range []string{"out/key", "key", "out", "$WORKSPACE/key", "in.rb", "$WORKSPACE/a.rb"} {
		tools = append(tools, `{"type":"tool_use","id":"t","name":"Read","input":{"file_path":"`+path+`"}}`)
	}
	for _, a := range told(t, ws, tools...) {
		if a.Path != "" {
			got = append(got, a.Path)
		}
	}
	if want := []string{"in.rb", "a.rb"}; !slices.Equal(got, want) {
		t.Errorf("told the paths %q, want %q", got, want)
	}
}
