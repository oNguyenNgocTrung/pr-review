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

// A hunt that gives a position in a patch file as the line of a Finding does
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
}

// A recheck answer, and a Finding an earlier Round posted, are held to the
// same rule.
func TestReplayCarriedLineNotInFile(t *testing.T) {
	const setup = "scripts/setup.sh"
	e := newReplayEnvWith(t, fixtureOpts{headExtra: map[string]string{setup: numbered("setup", 96)}})
	finding := func(id string, line int, evidence ...Evidence) PriorFinding {
		return PriorFinding{Finding: Finding{ID: id, Severity: "P1", Kind: "bug", Title: "Problem " + id, Path: setup, Line: line,
			Problem: "p", Breaks: "b", Fix: "f", Reach: "r", Evidence: evidence, FirstRound: 1}}
	}
	e.cfg.Round = 2
	e.cfg.Prior = []PriorFinding{
		finding("answered", 10, quote(setup, "setup", 10)),
		finding("not-rechecked", 350, Evidence{Path: setup, Line: 12, Quote: "a line since removed"}, quote(setup, "setup", 86)),
	}
	dir := setStages(t, huntOutcome())
	setRechecks(t, dir, recheckOutcome(Recheck{Status: "open", Reason: "still there", Path: setup, Line: 340,
		Evidence: []Evidence{quote(setup, "setup", 76)}}))
	res, err := Replay(context.Background(), e.cfg, e.target)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	for id, line := range map[string]int{"answered": 76, "not-rechecked": 86} {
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
