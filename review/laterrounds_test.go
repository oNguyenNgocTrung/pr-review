package review

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

// The hunt is not told the id of a Finding rechecked as fixed, so it may give the
// same problem another one. Every P2 in a file of that Finding is raised.
func TestLaterRoundRaisesAgainWhatItTookForFixed(t *testing.T) {
	for _, c := range []struct {
		name, id string
		prior    Place
		others   []Place
		held     bool
	}{
		{"same id", "back", Place{"lib/same.rb", 1}, nil, false},
		{"another id", "other-name", Place{"lib/same.rb", 1}, nil, false},
		{"another id, at another place", "other-name", Place{"app/a.rb", 1}, []Place{{"lib/same.rb", 1}}, false},
		{"another file", "other-name", Place{"app/a.rb", 1}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := secondRound(t)
			prior := priorFinding("back", "P2", 1)
			prior.Path, prior.Line, prior.Places = c.prior.Path, c.prior.Line, c.others
			e.cfg.Prior = []PriorFinding{prior}
			dir := setStages(t, huntOutcome(candidateAt(c.id, "P2", "lib/same.rb")), verdictOutcome(rated(c.id, "P2", "lib/same.rb")))
			setRechecks(t, dir, recheckOutcome(Recheck{Status: "fixed", Reason: "gone", Path: c.prior.Path, Line: 1,
				Evidence: []Evidence{{Path: "lib/same.rb", Line: 2, Quote: "puts 'same two'"}}}))
			res := replayed(t, e)
			open, held := c.id, ""
			if c.held {
				open, held = held, open
			}
			if idsOf(res.Open) != open || idsOf(res.HeldBack) != held || (len(res.Fixed) == 0) != (c.id == "back") {
				t.Errorf("Open, HeldBack, Fixed = %+v, %+v, %+v; want %q, %q", res.Open, res.HeldBack, res.Fixed, open, held)
			}
		})
	}
}

// severalPlaces is secondRound with a Candidate at lib/other.rb:1 that names
// these other places, and a verify call that confirms it at the places given.
func severalPlaces(t *testing.T, sev string, named, confirmedAt []Place) replayEnv {
	t.Helper()
	e := secondRound(t)
	c, v := candidateAt("twice", "P2", "lib/other.rb"), rated("twice", sev, "lib/other.rb")
	c.Places, v.Places = named, confirmedAt
	setStages(t, huntOutcome(c), verdictOutcome(v))
	return e
}

func TestFindingNamesItsOtherPlaces(t *testing.T) {
	e := severalPlaces(t, "P1", []Place{{"app/a.rb", 1}, {"app/a.rb", 2}, {"app/new.rb", 1}}, []Place{
		{"lib/other.rb", 1},       // its own place
		{"app/a.rb", 2},           //
		{"./app/a.rb", 2},         // the same again
		{"app/a.rb", 4},           // past its end
		{"app/a.rb", 0},           //
		{"app/none.rb", 1},        // no such file
		{"app", 1},                // a directory
		{"../../etc/hosts", 1},    //
		{".pr-review/pr.json", 1}, // not of the repository
		{"app/new.rb", 1},         //
	})
	res := replayed(t, e)
	if want := []Place{{"app/a.rb", 2}, {"app/new.rb", 1}}; len(res.Open) != 1 || !slices.Equal(res.Open[0].Places, want) {
		t.Fatalf("Open = %+v, want one with places %v", res.Open, want)
	}
	if want := "\n1. **P1** Problem twice (`lib/other.rb:1`)\n   Also at: `app/a.rb:2`, `app/new.rb:1`\n"; !strings.Contains(res.Review.Body, want) {
		t.Errorf("the Review lacks %q:\n%s", want, res.Review.Body)
	}
	if len(res.Review.Comments) != 1 {
		t.Fatalf("%d inline comments, want 1", len(res.Review.Comments))
	}
	c := res.Review.Comments[0]
	if want := "\n\n**Also at:**\n`app/a.rb:2`, `app/new.rb:1`\n\n"; c.Path != "lib/other.rb" || c.Line != 1 || !strings.Contains(c.Body, want) {
		t.Errorf("inline comment at %s:%d lacks %q:\n%s", c.Path, c.Line, want, c.Body)
	}
	// The verify call is told of the places the hunt found.
	if raw := readFile(t, filepath.Join(res.Context, "candidates", "1.json")); !strings.Contains(raw, `"places"`) {
		t.Errorf("the Candidate's file has no places: %s", raw)
	}
}

func TestFindingNamesAtMostTenOtherPlaces(t *testing.T) {
	var many []Place
	for i := range 12 {
		many = append(many, Place{"lib/many.rb", i + 1})
	}
	e := severalPlaces(t, "P1", many, many)
	e.target.SHA = pushed(t, e.f, e.target.SHA, map[string]string{"lib/many.rb": strings.Repeat("puts 'one of many'\n", 12)})
	if res := replayed(t, e); len(res.Open) != 1 || !slices.Equal(res.Open[0].Places, many[:10]) {
		t.Errorf("Open = %+v, want one with the first 10 places", res.Open)
	}
}

// The claim may be wrong for the first place only: the Finding then goes to the
// place that the verify call names instead.
func TestFindingWhoseFirstPlaceFallsAway(t *testing.T) {
	e := severalPlaces(t, "P1", []Place{{"app/a.rb", 1}, {"app/a.rb", 2}}, []Place{{"app/a.rb", 2}})
	v := rated("twice", "P1", "app/a.rb")
	v.Path, v.Line, v.Places = "app/a.rb", 1, []Place{{"app/a.rb", 2}}
	setStages(t, huntOutcome(Candidate{ID: "twice", Severity: "P2", Title: "Problem twice", Path: "lib/other.rb", Line: 1,
		Claim: "claim", Places: []Place{{"app/a.rb", 1}, {"app/a.rb", 2}}}), verdictOutcome(v))
	res := replayed(t, e)
	if len(res.Open) != 1 || res.Open[0].Path != "app/a.rb" || res.Open[0].Line != 1 || !slices.Equal(res.Open[0].Places, []Place{{"app/a.rb", 2}}) {
		t.Errorf("Open = %+v, want it at app/a.rb:1 and :2", res.Open)
	}
}

// The verify call may correct the line of the place it names instead, or copy a
// line that the file does not have.
func TestFindingAtAnotherLineOfAPlaceNamed(t *testing.T) {
	for _, c := range []struct {
		name          string
		hunted, given int
	}{{"corrected", 3, 1}, {"past the end", 99, 99}} {
		t.Run(c.name, func(t *testing.T) {
			e := severalPlaces(t, "P1", nil, nil)
			cand, v := candidateAt("twice", "P1", "lib/other.rb"), rated("twice", "P1", "app/a.rb")
			cand.Places = []Place{{"app/a.rb", c.hunted}}
			v.Path, v.Line = "app/a.rb", c.given
			setStages(t, huntOutcome(cand), verdictOutcome(v))
			if res := replayed(t, e); len(res.Open) != 1 || res.Open[0].place() != (Place{"app/a.rb", 1}) || res.GateOpen {
				t.Errorf("Open = %+v, want it at app/a.rb:1", res.Open)
			}
		})
	}
}

// A first place that is not a line of the repository falls away as another does.
func TestFindingWhoseFirstPlaceIsNotInTheRepository(t *testing.T) {
	for _, first := range []Place{{"app/none.rb", 1}, {"lib/other.rb", 99}, {".pr-review/pr.json", 1}, {"../outside.rb", 1}} {
		t.Run(first.Path, func(t *testing.T) {
			e := secondRound(t)
			c, v := candidateAt("twice", "P1", first.Path), rated("twice", "P1", "app/a.rb")
			c.Line, c.Places, v.Places = first.Line, []Place{{"app/no.rb", 1}, {"app/a.rb", 1}, {"app/a.rb", 2}}, []Place{{"app/no.rb", 1}, {"app/a.rb", 1}, {"app/a.rb", 2}}
			v.Path, v.Line = c.Path, c.Line
			setStages(t, huntOutcome(c), verdictOutcome(v))
			res := replayed(t, e)
			if len(res.Open) != 1 || res.Open[0].place() != (Place{"app/a.rb", 1}) || !slices.Equal(res.Open[0].Places, []Place{{"app/a.rb", 2}}) ||
				res.GateOpen || len(res.Review.Comments) != 1 {
				t.Errorf("Open, GateOpen, Comments = %+v, %v, %d; want it at app/a.rb:1 and :2", res.Open, res.GateOpen, len(res.Review.Comments))
			}
			if n := len(res.Warnings); n == 0 || !strings.HasSuffix(res.Warnings[n-1], "using \"app/a.rb\" line 1, another of its places") {
				t.Errorf("Warnings = %q, want one that says where the Finding is now", res.Warnings)
			}
		})
	}
}

func TestOpenFindingWhoseFirstFileIsGone(t *testing.T) {
	e := openTwice(t)
	e.cfg.Prior[0].Path = "lib/gone.rb"
	setStages(t, huntOutcome()) // the recheck fails
	if res := replayed(t, e); len(res.Open) != 1 || res.Open[0].place() != (Place{"app/a.rb", 1}) || !slices.Equal(res.Open[0].Places, []Place{{"app/a.rb", 2}}) {
		t.Errorf("Open = %+v, want it at app/a.rb:1 and :2", res.Open)
	}
}

// What a submodule holds is not part of the change, but the same mistake in the
// repository is.
func TestFindingWhoseFirstPlaceIsInASubmodule(t *testing.T) {
	root := t.TempDir()
	sub := buildSubRepo(t, root, "o/server.git", subFiles, nil)
	e := newReplayEnvWith(t, fixtureOpts{root: root, gitlinks: map[string]string{"server": sub},
		headExtra: map[string]string{".gitmodules": serverGitmodules}})
	e.cfg.Allow = Allow{"o/r", "o/server"}
	c, v := candidateAt("twice", "P1", "server/api/server.rb"), rated("twice", "P1", "app/a.rb")
	c.Places, v.Places = []Place{{"app/a.rb", 1}}, []Place{{"app/a.rb", 1}}
	v.Path, v.Line = c.Path, c.Line
	inside, vInside := c, v
	inside.ID, inside.Places, vInside.Places = "inside", []Place{{"server/api/server.rb", 2}}, []Place{{"server/api/server.rb", 2}}
	setStages(t, huntOutcome(c, inside), verdictOutcome(v), verdictOutcome(vInside))
	res := replayed(t, e)
	if len(res.Open) != 1 || res.Open[0].place() != (Place{"app/a.rb", 1}) || len(res.Open[0].Places) != 0 || res.GateOpen {
		t.Errorf("Open, GateOpen = %+v, %v; want it at app/a.rb:1 and the Merge Gate closed", res.Open, res.GateOpen)
	}
	if want := "which is not part of this change\n  Also at: `server/api/server.rb:2`"; strings.Count(res.Review.Body, "which is not part of this change") != 1 || !strings.Contains(res.Review.Body, want) {
		t.Errorf("want only the other one to need a human check, at both places:\n%s", res.Review.Body)
	}
}

// Whatever keeps a Candidate from being confirmed, a human must check all its places.
func TestNeedsAHumanCheckNamesEveryPlace(t *testing.T) {
	places := []Place{{"app/a.rb", 1}, {"app/a.rb", 2}}
	const also = "\n  Also at: `app/a.rb:1`, `app/a.rb:2`"
	noQuote, elsewhere := rated("twice", "P1", "lib/other.rb"), rated("twice", "P1", "lib/other.rb")
	noQuote.Places, noQuote.Evidence = places, []Evidence{{Path: "app/a.rb", Line: 1, Quote: "not in the file"}}
	elsewhere.Severity = "none"
	for name, verdicts := range map[string][]any{
		"unverifiable":        {verdictOutcome(Verdict{Verdict: "unverifiable", Reason: "depends on the server", Severity: "none"})},
		"failed call":         nil,
		"evidence gate":       {verdictOutcome(noQuote)},
		"not worth reporting": {verdictOutcome(elsewhere)},
	} {
		t.Run(name, func(t *testing.T) {
			e := secondRound(t)
			c := candidateAt("twice", "P1", "lib/other.rb")
			c.Places = places
			setStages(t, huntOutcome(c), verdicts...)
			if res := replayed(t, e); len(res.Open) != 0 || strings.Count(res.Review.Body, also) != 1 {
				t.Errorf("Open = %+v; the Review lacks %q:\n%s", res.Open, also, res.Review.Body)
			}
		})
	}
	t.Run("over the limit", func(t *testing.T) {
		e := secondRound(t)
		var cs []Candidate
		for i := range MaxCandidates + 1 {
			cs = append(cs, candidateAt(fmt.Sprintf("n%d", i), "P1", "lib/other.rb"))
		}
		cs[MaxCandidates].Places = places
		setStages(t, huntOutcome(cs...))
		if res := replayed(t, e); strings.Count(res.Review.Body, also) != 1 {
			t.Errorf("the Review lacks %q:\n%s", also, res.Review.Body)
		}
	})
	t.Run("context", func(t *testing.T) {
		_, moved := contextFindings([]Finding{{ID: "a", Severity: "P1", Path: "server/x.rb", Places: places}}, []Submodule{{Path: "server", Loaded: true}}, nil)
		if len(moved) != 1 || !slices.Equal(moved[0].Places, places) {
			t.Errorf("moved = %+v, want its places", moved)
		}
	})
}

func TestFindingWithOneChangedFileIsNotHeldBack(t *testing.T) {
	for _, c := range []struct {
		other      Place
		open, held string
	}{
		{Place{"app/a.rb", 1}, "twice", ""},
		{Place{"lib/same.rb", 2}, "", "twice"},
	} {
		t.Run(c.other.Path, func(t *testing.T) {
			e := secondRound(t)
			cand, v := candidateAt("twice", "P2", "lib/same.rb"), rated("twice", "P2", "lib/same.rb")
			cand.Places, v.Places = []Place{c.other}, []Place{c.other}
			setStages(t, huntOutcome(cand), verdictOutcome(v))
			res := replayed(t, e)
			if idsOf(res.Open) != c.open || idsOf(res.HeldBack) != c.held {
				t.Errorf("Open, HeldBack = %+v, %+v; want %q, %q", res.Open, res.HeldBack, c.open, c.held)
			}
			if also := "\n  Also at: `lib/same.rb:2`\n"; c.held != "" && !strings.Contains(res.Review.Body, also) {
				t.Errorf("Held back lacks %q:\n%s", also, res.Review.Body)
			}
		})
	}
}

// openTwice is a P1 open since Round 1 at lib/same.rb:1, app/a.rb:1 and app/a.rb:2.
func openTwice(t *testing.T) replayEnv {
	t.Helper()
	e := secondRound(t)
	prior := priorFinding("twice", "P1", 1)
	prior.Path, prior.Places = "lib/same.rb", []Place{{"app/a.rb", 1}, {"app/a.rb", 2}}
	e.cfg.Prior = []PriorFinding{prior}
	return e
}

func TestRecheckOfAFindingWithSeveralPlaces(t *testing.T) {
	quote := []Evidence{{Path: "app/a.rb", Line: 2, Quote: "puts 'more'"}}
	t.Run("one is left", func(t *testing.T) {
		e := openTwice(t)
		setRechecks(t, setStages(t, huntOutcome()), recheckOutcome(Recheck{Status: "open", Reason: "one is left",
			Path: "app/a.rb", Line: 2, Places: []Place{}, Evidence: quote}))
		res := replayed(t, e)
		if len(res.Open) != 1 || res.Open[0].Path != "app/a.rb" || res.Open[0].Line != 2 || len(res.Open[0].Places) != 0 || res.GateOpen {
			t.Errorf("Open = %+v, want it at app/a.rb:2 only", res.Open)
		}
		if raw := readFile(t, filepath.Join(res.Context, "prior", "0.json")); !strings.Contains(raw, `"places"`) {
			t.Errorf("the recheck call was not told of the places: %s", raw)
		}
	})
	t.Run("two are left", func(t *testing.T) {
		e := openTwice(t)
		setRechecks(t, setStages(t, huntOutcome()), recheckOutcome(Recheck{Status: "open", Reason: "two are left",
			Path: "lib/same.rb", Line: 1, Places: []Place{{"app/a.rb", 2}, {"app/a.rb", 99}},
			Evidence: []Evidence{{Path: "lib/same.rb", Line: 1, Quote: "puts 'same one'"}}}))
		res := replayed(t, e)
		if len(res.Open) != 1 || res.Open[0].Path != "lib/same.rb" || !slices.Equal(res.Open[0].Places, []Place{{"app/a.rb", 2}}) {
			t.Errorf("Open = %+v, want it at lib/same.rb:1 and app/a.rb:2", res.Open)
		}
		if want := "(`lib/same.rb:1`) (open since round 1)\n   Also at: `app/a.rb:2`\n"; !strings.Contains(res.Review.Body, want) {
			t.Errorf("the Review lacks %q:\n%s", want, res.Review.Body)
		}
	})
	t.Run("none is left", func(t *testing.T) {
		e := openTwice(t)
		setRechecks(t, setStages(t, huntOutcome()), recheckOutcome(Recheck{Status: "fixed", Reason: "all fixed",
			Path: "lib/same.rb", Line: 1, Places: []Place{}, Evidence: quote}))
		if res := replayed(t, e); len(res.Open) != 0 || len(res.Fixed) != 1 || !res.GateOpen {
			t.Errorf("Open, Fixed = %+v, %+v; want it fixed", res.Open, res.Fixed)
		}
	})
	t.Run("not answered", func(t *testing.T) {
		e := openTwice(t)
		setStages(t, huntOutcome()) // the call fails
		if res := replayed(t, e); len(res.Open) != 1 || len(res.Open[0].Places) != 2 {
			t.Errorf("Open = %+v, want it as it was", res.Open)
		}
	})
}

func TestCandidateAtAPlaceOfAnOpenFindingIsKnown(t *testing.T) {
	e := openTwice(t)
	known, fresh := candidateAt("other-name", "P1", "app/a.rb"), candidateAt("fresh", "P1", "lib/other.rb")
	known.Line, fresh.Places = 2, []Place{{"app/a.rb", 1}, {"app/new.rb", 1}}
	v := rated("fresh", "P1", "lib/other.rb")
	v.Places = fresh.Places[1:]
	setRechecks(t, setStages(t, huntOutcome(known, fresh), verdictOutcome(v)), recheckOutcome(Recheck{Status: "open", Reason: "still",
		Path: "lib/same.rb", Line: 1, Places: []Place{{"app/a.rb", 1}, {"app/a.rb", 2}},
		Evidence: []Evidence{{Path: "lib/same.rb", Line: 1, Quote: "puts 'same one'"}}}))
	res := replayed(t, e)
	if len(res.Data.Rejected) != 1 || res.Data.Rejected[0].ID != "other-name" || res.Data.Rejected[0].Reason != "already open as twice" {
		t.Errorf("Rejected = %+v, want other-name as already open", res.Data.Rejected)
	}
	if idsOf(res.Open) != "fresh twice" {
		t.Errorf("Open = %+v, want fresh and twice", res.Open)
	}
	// A place that an open Finding has is not one of another Candidate too.
	if raw := readFile(t, filepath.Join(res.Context, "candidates", "1.json")); strings.Contains(raw, "app/a.rb") || !strings.Contains(raw, "app/new.rb") {
		t.Errorf("the Candidate fresh = %s, want it without app/a.rb:1", raw)
	}
}

// The recheck does not look for new places of a known mistake, so those that the
// hunt names go to the verify call as a Candidate of their own.
func TestCandidateWithANewPlaceOfAKnownMistake(t *testing.T) {
	var many []Place
	for i := range 11 {
		many = append(many, Place{"lib/many.rb", i + 1})
	}
	for _, c := range []struct {
		name, id, want string
		first          Place
		others         []Place
	}{
		{"same id", "twice", "twice.2", Place{"lib/many.rb", 1}, []Place{{"lib/many.rb", 2}, {"lib/other.rb", 1}}},
		{"same first place", "other-name", "other-name", Place{"lib/many.rb", 1}, []Place{{"lib/other.rb", 1}}},
		{"same id, the new place first", "twice", "twice.2", Place{"lib/other.rb", 1}, []Place{{"lib/many.rb", 1}}},
		{"after more places than one Finding names", "twice", "twice.2", many[0], append(slices.Clone(many[1:]), Place{"lib/other.rb", 1})},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := secondRound(t)
			e.target.SHA = pushed(t, e.f, e.target.SHA, map[string]string{"lib/many.rb": strings.Repeat("puts 'one of many'\n", 11)})
			prior := priorFinding("twice", "P1", 1)
			prior.Path, prior.Places = "lib/many.rb", many[1:]
			e.cfg.Prior = []PriorFinding{prior}
			cand, v := candidateAt(c.id, "P1", c.first.Path), rated(c.id, "P1", "lib/other.rb")
			cand.Line, cand.Places = c.first.Line, c.others
			v.Path, v.Line = "lib/other.rb", 1
			setRechecks(t, setStages(t, huntOutcome(cand), verdictOutcome(v)), recheckOutcome(Recheck{Status: "open", Reason: "still",
				Path: "lib/many.rb", Line: 1, Places: many[1:], Evidence: []Evidence{{Path: "lib/many.rb", Line: 1, Quote: "puts 'one of many'"}}}))
			res := replayed(t, e)
			if idsOf(res.Open) != "twice "+c.want || res.GateOpen || len(res.Data.Rejected) != 0 {
				t.Fatalf("Open, GateOpen, Rejected = %+v, %v, %+v; want %s raised and the Merge Gate closed", res.Open, res.GateOpen, res.Data.Rejected, c.want)
			}
			if f := res.Open[1]; f.Severity != "P1" || f.place() != (Place{"lib/other.rb", 1}) || len(f.Places) != 0 {
				t.Errorf("Open[1] = %+v, want a P1 at lib/other.rb:1 only", f)
			}
			if raw := readFile(t, filepath.Join(res.Context, "candidates", "1.json")); strings.Contains(raw, "many.rb") {
				t.Errorf("the verify call is told of a place that is open already: %s", raw)
			}
		})
	}
}

func TestReviewSuggestsToReconsiderTheApproach(t *testing.T) {
	const sentence = "Step back and reconsider the approach"
	for _, c := range []struct {
		round int
		sev   string
		want  bool
	}{{3, "P1", true}, {2, "P1", false}, {3, "P2", false}} {
		t.Run(fmt.Sprintf("round %d with a %s", c.round, c.sev), func(t *testing.T) {
			e := newReplayEnv(t)
			e.cfg.Round, e.cfg.Prior = c.round, []PriorFinding{priorFinding("left", c.sev, 1)}
			setRechecks(t, setStages(t, huntOutcome()), stillOpen)
			res := replayed(t, e)
			if idsOf(res.Open) != "left" || strings.Contains(res.Review.Body, sentence) != c.want {
				t.Errorf("Open = %+v; the sentence is wanted: %v:\n%s", res.Open, c.want, res.Review.Body)
			}
		})
	}
}

// The Held back are left out before any Finding, last first, and counted.
func TestRenderCutsHeldBackBeforeAnyFinding(t *testing.T) {
	in := RenderInput{Target: renderTgt, Round: 2, Data: Data{Summary: "S."}}
	for i := range 100 {
		f := rf(fmt.Sprintf("open%d", i), "P2", "lib/b.rb", i+1) // outside the diff: with its details
		f.Problem = strings.Repeat("p", 380)
		held := rf(fmt.Sprintf("held%d", i), "P2", "lib/h.rb", i+1)
		held.Title = strings.Repeat("h", 280)
		in.Open, in.HeldBack = append(in.Open, f), append(in.HeldBack, held)
	}
	body := Render(in).Body
	shown := strings.Count(body, "\n- **P2** hhh")
	if len(body) > maxBodyBytes || shown == 0 || shown == 100 || !strings.Contains(body, "(`lib/h.rb:1`)") {
		t.Fatalf("%d bytes, %d Held back lines; want the first ones", len(body), shown)
	}
	if n := strings.Count(body, "   **Problem:** ppp"); n != 100 {
		t.Errorf("%d Findings with their details, want all 100", n)
	}
	for _, want := range []string{" Held back: 100.", fmt.Sprintf("Truncated: %d items not shown.", 100-shown)} {
		if !strings.Contains(body, want) {
			t.Errorf("the body lacks %q", want)
		}
	}
	for i := range in.Open {
		in.Open[i].Problem = strings.Repeat("p", 700)
	}
	if body = Render(in).Body; strings.Contains(body, "<details>") || !strings.Contains(body, "\n100. **P2** title open99") {
		t.Errorf("want no section Held back, and every Finding's line: %.400s", body)
	}
}

// A title is text of Claude: nothing in it ends the folded section.
func TestRenderHeldBackIsInert(t *testing.T) {
	f := rf("x", "P2", "a.rb", 1)
	f.Title = "</details> <!-- pr-review:v1 --> @octocat\n# big"
	f.Places = []Place{{"b`c.rb", 2}}
	body := Render(RenderInput{Target: renderTgt, Round: 2, HeldBack: []Finding{f}}).Body
	want := "\n- **P2** &lt;/details> &lt;!-- pr-review:v1 --&gt; @\u200boctocat # big (`a.rb:1`)\n  Also at: `b'c.rb:2`\n\n</details>\n"
	if !strings.Contains(body, want) {
		t.Errorf("the body lacks %q:\n%s", want, body)
	}
}

// GitHub may refuse the inline comments: the Review is then rendered again from
// the result, with what was held back.
func TestFoldedReviewListsHeldBack(t *testing.T) {
	res := ReplayResult{HeldBack: []Finding{rf("late", "P2", "a.rb", 1)}, GateOpen: true}
	body := FoldedReview(renderTgt, 2, res, false, nil).Body
	for _, want := range []string{" Held back: 1.", "\n- **P2** title late (`a.rb:1`)\n\n</details>\n"} {
		if !strings.Contains(body, want) {
			t.Errorf("the body lacks %q:\n%s", want, body)
		}
	}
}

func TestPromptsTellAboutPlaces(t *testing.T) {
	for name, wants := range map[string][]string{
		"SKILL.md": {"The same mistake with the same fix is one candidate that names every place you found, at most 10 beside the first",
			"search for the same one elsewhere before you list it", "Different mistakes that only look alike, or that need different fixes, are separate candidates.",
			"A place in a file that no entry of the same mistake names is new: report it as a candidate of its own, with a new id.",
			"But when none of the files an entry names is there any more, one may have been renamed: the same mistake in another file is then that finding, so do not report it again.",
			"In a file an entry names, its line may only have moved: that is the same finding"},
		"verify.md": {"check the claim at its own `path` and `line` and at each of them", "`places` are the other places of the candidate where the claim is true",
			"they are that place instead, with the right line", "Never leave out a place in silence where the claim is true",
			"When it is true at none and you cannot decide for one, the verdict is `unverifiable`", "makes the claim false, at every place when the candidate has `places`", "the severity is that of the worst place"},
		"recheck.md": {"it is `fixed` only when none has the problem any more", "the others that still have it as `places`",
			"it is `withdrawn` only when the finding was wrong at every place"},
	} {
		text := builtinPrompt(t, name)
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
}
