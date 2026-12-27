package review

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// numbered is a file of n lines, each "<word> line <number>".
func numbered(word string, n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "%s line %d\n", word, i)
	}
	return b.String()
}

// lineCase is a Candidate confirmed with quotes of the lines at of its file.
type lineCase struct {
	id, path string
	line     int
	quotes   []Evidence
	want     int
	inline   bool
	warning  string // "" when the line is left alone
}

func quote(path, word string, line int) Evidence {
	return Evidence{Path: path, Line: line, Quote: fmt.Sprintf("%s line %d", word, line)}
}

// A hunt that gives a patch position as the line of a Finding does
// not get it past the end of the source file.
func TestReplayLineNotInFile(t *testing.T) {
	const setup, long = "scripts/setup.sh", "lib/long.rb"
	changed := strings.Replace(numbered("long", 60), "long line 30\n", "long line 30 changed\n", 1)
	e := newReplayEnvWith(t, fixtureOpts{
		baseExtra: map[string]string{long: numbered("long", 60)},
		headExtra: map[string]string{long: changed, setup: numbered("setup", 96)},
	})
	misplaced := quote(setup, "setup", 80)
	misplaced.Line = 344
	cases := []lineCase{
		{"new-file", setup, 340, []Evidence{quote(setup, "setup", 76), quote(setup, "setup", 54)}, 76, true,
			`finding "new-file": line 340 is not in "scripts/setup.sh" (96 lines): using line 76, from its evidence`},
		{"last-line", setup, 96, []Evidence{quote(setup, "setup", 54)}, 96, true, ""},
		{"one-past", setup, 97, []Evidence{quote(setup, "setup", 60)}, 60, true,
			`finding "one-past": line 97 is not in "scripts/setup.sh" (96 lines): using line 60, from its evidence`},
		{"bad-evidence-line", setup, 341, []Evidence{misplaced, quote(setup, "setup", 81)}, 81, true,
			`finding "bad-evidence-line": line 341 is not in "scripts/setup.sh" (96 lines): using line 81, from its evidence`},
		{"diff-first", long, 400, []Evidence{quote(long, "long", 3), quote(setup, "setup", 5), quote(long, "long", 30)}, 30, true,
			`finding "diff-first": line 400 is not in "lib/long.rb" (60 lines): using line 30, from its evidence`},
		{"outside-diff", long, 401, []Evidence{quote(long, "long", 3), quote(long, "long", 4)}, 3, false,
			`finding "outside-diff": line 401 is not in "lib/long.rb" (60 lines): using line 3, from its evidence`},
		{"other-file", setup, 342, []Evidence{quote(long, "long", 30)}, 342, false,
			`finding "other-file": line 342 is not in "scripts/setup.sh" (96 lines): kept as given, its evidence has no line there`},
		{"deleted-file", "app/old.rb", 1, []Evidence{quote(long, "long", 31)}, 1, false,
			`finding "deleted-file": line 1 is not in "app/old.rb" (no such file in the Workspace): kept as given, its evidence has no line there`},
	}
	checkLineCases(t, e, cases)
}

// The hunt reads the diff as parts, and may give a patch position as
// a line. When that position is a line of the Finding's file, that is the line
// used, unless the Finding quotes other lines of the file and not that one.
func TestReplayLineIsPatchPosition(t *testing.T) {
	const setup, keep, replaced = "scripts/setup.sh", "src/keep.txt", "src/replaced.txt"
	// Four removed lines before each kept one: a hunk of 1200 lines, cut into
	// three parts.
	var before strings.Builder
	for i := 1; i <= 240; i++ {
		fmt.Fprintf(&before, "gone %d a\ngone %d b\ngone %d c\ngone %d d\nkeep line %d\n", i, i, i, i, i)
	}
	e := newReplayEnvWith(t, fixtureOpts{
		baseExtra: map[string]string{keep: before.String(), replaced: numbered("before", 700)},
		headOnly: map[string]string{
			"app/filler.txt": numbered("filler", 252), // its section is 258 lines
			setup:            numbered("setup", 96),
			keep:             numbered("keep", 240),
			replaced:         numbered("after", 500),
		},
	})
	moved := func(id, path string, given, lines, used int, from string) string {
		return fmt.Sprintf("finding %q: line %d is not in %q (%d lines): using line %d, from its %s", id, given, path, lines, used, from)
	}
	const patch, evidence = "patch position", "evidence"
	at := func(id, path, word string, given, lines, used int, from string, quoted ...int) lineCase {
		c := lineCase{id, path, given, nil, used, true, moved(id, path, given, lines, used, from)}
		for _, n := range quoted {
			c.quotes = append(c.quotes, quote(path, word, n))
		}
		return c
	}
	res := checkLineCases(t, e, []lineCase{
		at("first-real", setup, "setup", 340, 96, 76, patch, 54, 55, 62, 76, 84),
		at("second-real", setup, "setup", 350, 96, 86, patch, 60, 61, 62, 86),
		{"no-evidence-there", setup, 341, []Evidence{quote(keep, "keep", 5)}, 77, true, moved("no-evidence-there", setup, 341, 96, 77, patch)},
		at("hunk-header", setup, "setup", 264, 96, 55, evidence, 55),
		at("file-header", setup, "setup", 260, 96, 56, evidence, 56),
		at("other-section", setup, "setup", 200, 96, 57, evidence, 57),
		at("past-every-part", setup, "setup", 5000, 96, 58, evidence, 58),
		at("not-quoted", setup, "setup", 342, 96, 61, evidence, 61, 63), // the patch shows line 78
		at("removed-line", keep, "keep", 301, 240, 7, evidence, 7),
		at("parts-disagree", keep, "keep", 300, 240, 8, evidence, 8),
		at("cut-hunk", replaced, "after", 550, 500, 440, patch, 9, 440),
	})

	// The positions above are what the parts really hold.
	line := func(part, n int) string {
		lines := strings.Split(string(splitDiff([]byte(readFile(t, res.Context+"/diff.patch")), maxPartBytes, maxPartLines, nil)[part].text), "\n")
		return lines[n-1]
	}
	for _, c := range []struct {
		part, n int
		want    string
	}{
		{0, 259, "diff --git a/scripts/setup.sh b/scripts/setup.sh"}, {0, 264, "@@ -0,0 +1,96 @@"}, {0, 340, "+setup line 76"}, {0, 342, "+setup line 78"},
		{0, 200, "+filler line 194"}, {1, 300, " keep line 59"}, {2, 300, " keep line 178"}, {1, 301, "-gone 60 a"},
		{2, 301, "-gone 179 a"}, {5, 550, "+after line 440"},
	} {
		if got := line(c.part, c.n); got != c.want {
			t.Errorf("part %d, line %d = %q, want %q", c.part+1, c.n, got, c.want)
		}
	}
}

// checkLineCases runs a Round whose hunt gives cases and checks where the
// Review puts each, and every warning.
func checkLineCases(t *testing.T, e replayEnv, cases []lineCase) ReplayResult {
	t.Helper()
	var cands []Candidate
	var verdicts []any
	for _, c := range cases {
		x := candidate(c.id, "P1")
		x.Path, x.Line = c.path, c.line
		cands = append(cands, x)
		v := confirmed(c.id, "")
		v.Severity, v.Evidence = "P1", c.quotes
		verdicts = append(verdicts, verdictOutcome(v))
	}
	setStages(t, huntOutcome(cands...), verdicts...)
	res, err := Replay(context.Background(), e.cfg, e.target)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}

	var warnings []string
	for _, c := range cases {
		if c.warning != "" {
			warnings = append(warnings, c.warning)
		}
		at := fmt.Sprintf("Problem %s (`%s:%d`", c.id, c.path, c.want)
		if !c.inline {
			at += ", outside the diff"
		}
		if !strings.Contains(res.Review.Body, at+")") {
			t.Errorf("%s: the Review lacks %q:\n%s", c.id, at+")", res.Review.Body)
		}
		inline := slices.ContainsFunc(res.Review.Comments, func(i Inline) bool {
			return i.Path == c.path && i.Line == c.want && strings.Contains(i.Body, "problem text "+c.id)
		})
		if inline != c.inline {
			t.Errorf("%s: inline at line %d = %v, want %v", c.id, c.want, inline, c.inline)
		}
		if i := slices.IndexFunc(res.Open, func(f Finding) bool { return f.ID == c.id }); i < 0 || res.Open[i].Line != c.want {
			t.Errorf("%s: not open at line %d: %+v", c.id, c.want, res.Open)
		}
	}
	got := slices.Clone(res.Warnings)
	slices.Sort(got)
	slices.Sort(warnings)
	if !slices.Equal(got, warnings) {
		t.Errorf("Warnings =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(warnings, "\n"))
	}
	return res
}

// A recheck answer, and a Finding an earlier Round posted, are held to the
// same rule.
func TestReplayCarriedLineNotInFile(t *testing.T) {
	const setup = "scripts/setup.sh"
	e := newReplayEnvWith(t, fixtureOpts{headOnly: map[string]string{
		"app/filler.txt": numbered("filler", 252), setup: numbered("setup", 96)}})
	finding := func(id string, line int, evidence ...Evidence) PriorFinding {
		return PriorFinding{Finding: Finding{ID: id, Severity: "P1", Kind: "bug", Title: "Problem " + id, Path: setup, Line: line,
			Problem: "p", Breaks: "b", Fix: "f", Reach: "r", Evidence: evidence, FirstRound: 1}}
	}
	e.cfg.Round = 2
	// In this Round's patch 340 and 350 are lines 76 and 86, but a carried
	// Finding's number may come from an earlier Round's patch.
	e.cfg.Prior = []PriorFinding{
		finding("answered", 10, quote(setup, "setup", 10)),
		finding("not-rechecked", 350, Evidence{Path: setup, Line: 12, Quote: "a line since removed"}, quote(setup, "setup", 80)),
	}
	dir := setStages(t, huntOutcome())
	setRechecks(t, dir, recheckOutcome(Recheck{Status: "open", Reason: "still there", Path: setup, Line: 340,
		Evidence: []Evidence{quote(setup, "setup", 70)}}))
	res, err := Replay(context.Background(), e.cfg, e.target)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	for id, line := range map[string]int{"answered": 70, "not-rechecked": 80} {
		if want := fmt.Sprintf("Problem %s (`%s:%d`) (open since round 1)", id, setup, line); !strings.Contains(res.Review.Body, want) {
			t.Errorf("the Review lacks %q:\n%s", want, res.Review.Body)
		}
	}
	if len(res.Warnings) != 2 {
		t.Errorf("Warnings = %q, want one for each Finding", res.Warnings)
	}
	if prior := readFile(t, res.Context+"/prior.json"); strings.Contains(prior, "340") || strings.Contains(prior, "350") {
		t.Errorf("the hunt was given a line that is not in the file:\n%s", prior)
	}
}

// A quote too short to prove anything does not take a Finding with a real one
// out of the Review, and is not shown as its evidence.
func TestReplayShortQuoteSetAside(t *testing.T) {
	const path = "app/job.rb"
	e := newReplayEnvWith(t, fixtureOpts{headOnly: map[string]string{path: "def run\n  retry_forever(job)\nend\n"}})
	valid := Evidence{Path: path, Line: 2, Quote: "retry_forever(job)"}
	short := Evidence{Path: path, Line: 3, Quote: "end"}
	var cands []Candidate
	var verdicts []any
	for _, c := range []struct {
		id       string
		evidence []Evidence
	}{{"short-last", []Evidence{valid, short}}, {"short-first", []Evidence{short, valid}}} {
		x := candidate(c.id, "P1")
		x.Path, x.Line = path, 2
		cands = append(cands, x)
		v := confirmed(c.id, "")
		v.Severity, v.Evidence = "P1", c.evidence
		verdicts = append(verdicts, verdictOutcome(v))
	}
	setStages(t, huntOutcome(cands...), verdicts...)
	res, err := Replay(context.Background(), e.cfg, e.target)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if len(res.Unverified) != 0 || strings.Contains(res.Review.Body, "Needs a human check") {
		t.Errorf("Unverified = %+v, want none; the Review:\n%s", res.Unverified, res.Review.Body)
	}
	if len(res.Open) != 2 || len(res.Review.Comments) != 2 {
		t.Fatalf("%d open Findings and %d inline comments, want 2 of each", len(res.Open), len(res.Review.Comments))
	}
	for _, f := range res.Open {
		if !slices.Equal(f.Evidence, []Evidence{valid}) {
			t.Errorf("%s: evidence = %+v, want only the valid quote", f.ID, f.Evidence)
		}
		if want := fmt.Sprintf("Problem %s (`%s:2`)", f.ID, path); !strings.Contains(res.Review.Body, want) {
			t.Errorf("the Review lacks %q:\n%s", want, res.Review.Body)
		}
	}
	for _, c := range res.Review.Comments {
		if !strings.Contains(c.Body, valid.Quote) || strings.Contains(c.Body, "\nend\n") {
			t.Errorf("the evidence shown is not the valid quote only:\n%s", c.Body)
		}
	}
}
