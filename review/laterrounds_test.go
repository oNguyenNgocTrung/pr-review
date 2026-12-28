package review

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// secondRound is a pull request that adds lib/same.rb and lib/other.rb and had
// its first Round at the fixture's head. Since then app/a.rb and lib/other.rb
// changed, and lib/same.rb did not. The Round to run is the second one.
func secondRound(t *testing.T) replayEnv {
	t.Helper()
	e := newReplayEnvWith(t, fixtureOpts{headExtra: map[string]string{
		"lib/same.rb":  "puts 'same one'\nputs 'same two'\n",
		"lib/other.rb": "puts 'other one'\n",
	}})
	first := e.f.Head
	e.target.SHA = pushed(t, e.f, first, map[string]string{
		"app/a.rb":     "puts 'a head'\nputs 'more'\nputs 'second'\n",
		"lib/other.rb": "puts 'other one'\nputs 'other two'\n",
	})
	e.cfg.Round = 2
	e.cfg.Last = LastRound{Commit: first, Base: "main"}
	return e
}

// pushed makes a commit on top of parent that writes files, pushes it to the
// repository of f as the branch pr, whatever that was, and returns it.
func pushed(t *testing.T, f fixture, parent string, files map[string]string) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "src")
	fixGit(t, filepath.Dir(src), "clone", "-q", f.Repo, src)
	fixGit(t, src, "checkout", "-q", "-B", "pr", parent)
	for rel, content := range files {
		writeFixtureFile(t, src, rel, content)
	}
	fixGit(t, src, "add", "-A", "app", "lib")
	fixGit(t, src, "commit", "-q", "-m", "push")
	fixGit(t, src, "push", "-q", "--force", "origin", "pr")
	return fixGit(t, src, "rev-parse", "HEAD")
}

// lineQuotes are the lines of the files of secondRound that the tests quote.
var lineQuotes = map[string]string{"app/a.rb": "puts 'a head'", "lib/same.rb": "puts 'same one'", "lib/other.rb": "puts 'other one'"}

// candidateAt is a Candidate at the first line of file.
func candidateAt(id, sev, file string) Candidate {
	c := candidate(id, sev)
	c.Path = file
	return c
}

// rated confirms a Candidate at the first line of file, with severity sev.
func rated(id, sev, file string) Verdict {
	v := confirmed(id, "")
	v.Severity, v.Evidence = sev, []Evidence{{Path: file, Line: 1, Quote: lineQuotes[file]}}
	return v
}

func replayed(t *testing.T, e replayEnv) ReplayResult {
	t.Helper()
	res, err := Replay(context.Background(), e.cfg, e.target)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	return res
}

func idsOf(fs []Finding) string { return strings.Join(findingIDs(fs), " ") }

func TestLaterRoundHoldsBackAP2InAnUnchangedFile(t *testing.T) {
	e := secondRound(t)
	setStages(t, huntOutcome(candidateAt("late", "P2", "lib/same.rb")), verdictOutcome(rated("late", "P2", "lib/same.rb")))
	res := replayed(t, e)

	if len(res.Open) != 0 || idsOf(res.HeldBack) != "late" || res.HeldBack[0].Problem != "problem text late" {
		t.Fatalf("Open, HeldBack = %+v, %+v; want late held back, whole", res.Open, res.HeldBack)
	}
	if res.Score != 5 || !res.GateOpen || len(res.Review.Comments) != 0 || len(res.Warnings) != 0 {
		t.Errorf("Score, GateOpen, Comments, Warnings = %d, %v, %+v, %q", res.Score, res.GateOpen, res.Review.Comments, res.Warnings)
	}
	body := res.Review.Body
	if !strings.HasPrefix(body, "## Confidence Score: 5/5\n\nNo blocking issue found. Held back: 1. ") {
		t.Errorf("verdict: %.200q", body)
	}
	findings, held := strings.Index(body, "## Findings\n\nNo findings.\n"), strings.Index(body, "<details><summary>Held back</summary>\n\n")
	if findings < 0 || held < findings || !strings.Contains(body, "\n- **P2** Problem late (`lib/same.rb:1`)\n\n</details>\n") {
		t.Errorf("no section Held back after the Findings:\n%s", body)
	}
	if saved, err := os.ReadFile(res.JSONOut); err != nil || !strings.Contains(string(saved), `"HeldBack"`) {
		t.Errorf("the saved result lacks HeldBack: %v", err)
	}
	if rec := NewRoundRecord(2, res); rec.Commit != e.target.SHA || rec.HeldBack != 1 || len(rec.Open) != 0 {
		t.Errorf("record = %+v, want the commit reviewed, 1 held back and nothing open", rec)
	}
}

// The severity that counts is that of the verify call, not the guess of the hunt.
func TestLaterRoundRaisesWhatTheCheckRatesHigher(t *testing.T) {
	for _, sev := range []string{"P1", "P0"} {
		t.Run(sev, func(t *testing.T) {
			e := secondRound(t)
			setStages(t, huntOutcome(candidateAt("late", "P2", "lib/same.rb")), verdictOutcome(rated("late", sev, "lib/same.rb")))
			res := replayed(t, e)
			if idsOf(res.Open) != "late" || len(res.HeldBack) != 0 || res.GateOpen || len(res.Review.Comments) != 1 {
				t.Errorf("Open, HeldBack, GateOpen, Comments = %+v, %+v, %v, %d; want it raised", res.Open, res.HeldBack, res.GateOpen, len(res.Review.Comments))
			}
		})
	}
}

func TestLaterRoundRaisesAP2InAChangedFile(t *testing.T) {
	e := secondRound(t)
	setStages(t, huntOutcome(candidateAt("fresh", "P2", "lib/other.rb")), verdictOutcome(rated("fresh", "P2", "lib/other.rb")))
	res := replayed(t, e)
	if idsOf(res.Open) != "fresh" || len(res.HeldBack) != 0 || len(res.Review.Comments) != 1 {
		t.Errorf("Open, HeldBack, Comments = %+v, %+v, %d; want it raised", res.Open, res.HeldBack, len(res.Review.Comments))
	}
	if strings.Contains(res.Review.Body, "Held back") {
		t.Errorf("the Review speaks of Held back:\n%s", res.Review.Body)
	}
}

func TestFirstRoundHoldsNothingBack(t *testing.T) {
	e := secondRound(t)
	e.cfg.Round = 1 // even when it is told of an earlier commit
	setStages(t, huntOutcome(candidateAt("small", "P2", "lib/same.rb")), verdictOutcome(rated("small", "P2", "lib/same.rb")))
	if res := replayed(t, e); idsOf(res.Open) != "small" || len(res.HeldBack) != 0 {
		t.Errorf("Open, HeldBack = %+v, %+v; want it raised", res.Open, res.HeldBack)
	}
}

func TestLaterRoundWithoutAComparisonHoldsNothingBack(t *testing.T) {
	unknown := strings.Repeat("f", 40)
	for name, c := range map[string]struct {
		last    func(first string) LastRound
		warning string
	}{
		"commit not recorded":  {func(string) LastRound { return LastRound{Base: "main"} }, ""},
		"other base branch":    {func(first string) LastRound { return LastRound{Commit: first, Base: "release"} }, ""},
		"commit not to be had": {func(string) LastRound { return LastRound{Commit: unknown, Base: "main"} }, "nothing is held back: the commit of the last round, fffffff, cannot be compared: "},
	} {
		t.Run(name, func(t *testing.T) {
			e := secondRound(t)
			e.cfg.Last = c.last(e.f.Head)
			setStages(t, huntOutcome(candidateAt("late", "P2", "lib/same.rb")), verdictOutcome(rated("late", "P2", "lib/same.rb")))
			res := replayed(t, e)
			if idsOf(res.Open) != "late" || len(res.HeldBack) != 0 {
				t.Errorf("Open, HeldBack = %+v, %+v; want it raised", res.Open, res.HeldBack)
			}
			if c.warning == "" && len(res.Warnings) != 0 || c.warning != "" && (len(res.Warnings) != 1 ||
				!strings.HasPrefix(res.Warnings[0], c.warning) || strings.Contains(res.Warnings[0], "\n") || strings.Contains(res.Warnings[0], e.cfg.MirrorDir)) {
				t.Errorf("Warnings = %q, want %q", res.Warnings, c.warning)
			}
		})
	}
}

// After a force push the last commit is not among the ancestors of the new one.
// What counts is what the files hold.
func TestLaterRoundComparesARewrittenBranchByContent(t *testing.T) {
	e := secondRound(t)
	e.target.SHA = pushed(t, e.f, e.f.Base, map[string]string{
		"app/a.rb":     "puts 'a head'\n",
		"lib/same.rb":  "puts 'same one'\nputs 'same two'\n",
		"lib/other.rb": "puts 'other one'\nputs 'rewritten'\n",
	})
	setStages(t, huntOutcome(candidateAt("late", "P2", "lib/same.rb"), candidateAt("fresh", "P2", "lib/other.rb")),
		verdictOutcome(rated("late", "P2", "lib/same.rb")), verdictOutcome(rated("fresh", "P2", "lib/other.rb")))
	if res := replayed(t, e); idsOf(res.Open) != "fresh" || idsOf(res.HeldBack) != "late" {
		t.Errorf("Open, HeldBack = %+v, %+v; want fresh and late", res.Open, res.HeldBack)
	}
}

func TestLaterRoundRaisesAgainWhatItTookForFixed(t *testing.T) {
	e := secondRound(t)
	prior := priorFinding("back", "P2", 1)
	prior.Path = "lib/same.rb"
	e.cfg.Prior = []PriorFinding{prior}
	dir := setStages(t, huntOutcome(candidateAt("back", "P2", "lib/same.rb")), verdictOutcome(rated("back", "P2", "lib/same.rb")))
	setRechecks(t, dir, recheckOutcome(Recheck{Status: "fixed", Reason: "gone", Path: "lib/same.rb", Line: 1,
		Evidence: []Evidence{{Path: "lib/same.rb", Line: 2, Quote: "puts 'same two'"}}}))
	if res := replayed(t, e); idsOf(res.Open) != "back" || len(res.HeldBack) != 0 || len(res.Fixed) != 0 {
		t.Errorf("Open, HeldBack, Fixed = %+v, %+v, %+v; want it open again", res.Open, res.HeldBack, res.Fixed)
	}
}
