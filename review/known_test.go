package review

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// knownTwice is the Finding "twice" of an earlier Round, at lib/same.rb:1 and
// app/a.rb:1.
func knownTwice(cfg *ReplayConfig, state, sev string) {
	knownAt(cfg, state, sev, "twice", Place{"lib/same.rb", 1}, Place{"app/a.rb", 1})
}

// knownAt makes the Finding id of an earlier Round the only one that is known.
func knownAt(cfg *ReplayConfig, state, sev, id string, first Place, others ...Place) {
	cfg.Prior, cfg.Withdrawn, cfg.Decisions = nil, nil, &Decisions{}
	alsoKnownAt(cfg, state, sev, id, first, others...)
}

func alsoKnownAt(cfg *ReplayConfig, state, sev, id string, first Place, others ...Place) {
	f := priorFinding(id, sev, first.Line)
	f.Path, f.Places = first.Path, others
	switch state {
	case "withdrawn":
		cfg.Withdrawn = append(cfg.Withdrawn, Settled{ID: id, Severity: sev, Title: f.Title, Path: f.Path, Line: f.Line, Places: others, Round: 1, Reason: "it is cached"})
	case "accepted":
		cfg.Decisions.Accepted = append(cfg.Decisions.Accepted, AcceptedFinding{Finding: f.Finding, Acceptance: Acceptance{Login: "octocat", Reason: "on purpose"}})
	default:
		cfg.Prior = append(cfg.Prior, f)
	}
}

// Every way a Candidate can meet a Finding that is known already, up to what is
// raised. The Finding is a P2 and each way is tried with three severities: the
// hunt and the check both call it a P2, only the hunt calls it a P1, both do. Each
// also with a new place in another file beside it.
func TestCandidateThatMeetsAKnownFinding(t *testing.T) {
	const raised, known = "raised", "known"
	always, worse := [3]string{raised, raised, raised}, [3]string{known, known, raised}
	first, second := Place{"lib/same.rb", 1}, Place{"app/a.rb", 1}
	moved, elsewhere, nowhere := Place{"lib/same.rb", 2}, Place{"lib/other.rb", 1}, Place{"lib/none.rb", 1}
	// Where the Findings are that are known: twice, or twice in files that are gone
	// now, or twice and beside it twice.2 in lib/other.rb.
	const here, gone, beside2 = "here", "in files that are gone", "beside twice.2"
	e := secondRound(t)
	e.cfg.Last = LastRound{} // nothing is held back: that is not the matter here
	for _, c := range []struct {
		state, where, id string
		at               Place
		want             [3]string
	}{
		{"open", here, "other", first, worse},
		{"open", here, "other", second, worse},
		{"open", here, "other", moved, always},
		{"open", here, "other", elsewhere, always},
		{"open", here, "other", nowhere, always},

		{"open", here, "twice", first, worse},
		{"open", here, "twice", second, worse},
		{"open", here, "twice", moved, worse},
		{"open", here, "twice", elsewhere, always},
		{"open", here, "twice", nowhere, worse},
		{"open", gone, "twice", elsewhere, worse},
		{"open", beside2, "twice", elsewhere, worse},

		{"withdrawn", here, "other", first, always},
		{"withdrawn", here, "twice", first, worse},
		{"withdrawn", here, "twice", second, worse},
		{"withdrawn", here, "twice", moved, worse},
		{"withdrawn", here, "twice", elsewhere, always},
		{"withdrawn", here, "twice", nowhere, worse},
		{"withdrawn", gone, "twice", elsewhere, worse},
		{"withdrawn", beside2, "twice", elsewhere, worse},

		{"accepted", here, "other", first, always},
		{"accepted", here, "twice", first, worse},
		{"accepted", here, "twice", second, worse},
		{"accepted", here, "twice", moved, worse},
		{"accepted", here, "twice", elsewhere, always},
		{"accepted", here, "twice", nowhere, worse},
		{"accepted", gone, "twice", elsewhere, worse},
		{"accepted", beside2, "twice", elsewhere, worse},
	} {
		for i, s := range [][2]string{{"P2", "P2"}, {"P1", "P2"}, {"P1", "P1"}} {
			for _, beside := range []bool{false, true} {
				if beside && c.at == elsewhere {
					continue // the same again
				}
				t.Run(fmt.Sprintf("%s %s, id %s at %s:%d, hunt %s, check %s, a new place beside it: %v", c.state, c.where, c.id, filepath.Base(c.at.Path), c.at.Line, s[0], s[1], beside), func(t *testing.T) {
					line, knownAs := "Problem twice (`lib/same.rb:1`)", "twice"
					if c.where == gone {
						knownAt(&e.cfg, c.state, "P2", "twice", Place{"lib/before.rb", 1}, Place{"app/before.rb", 1})
						line = "Problem twice (`lib/before.rb:1`)"
					} else {
						knownTwice(&e.cfg, c.state, "P2")
					}
					if c.where == beside2 {
						alsoKnownAt(&e.cfg, c.state, "P2", "twice.2", Place{"lib/other.rb", 2})
						line, knownAs = "Problem twice.2 (`lib/other.rb:2`)", "twice.2"
					}
					reason := map[string]string{"open": "already open as " + knownAs, "withdrawn": "withdrawn in round 1: it is cached",
						"accepted": "a person left it as is; not more severe than " + knownAs + " (P2)"}[c.state]
					// The quote is of the place itself or, when that is in no file, of
					// one that is not known.
					quoted := c.at.Path
					if c.at == nowhere {
						quoted = elsewhere.Path
					}
					cand, v := candidateAt(c.id, s[0], c.at.Path), rated(c.id, s[1], quoted)
					cand.Line, v.Path, v.Line = c.at.Line, c.at.Path, c.at.Line
					if beside {
						cand.Places, v.Places = []Place{elsewhere}, []Place{elsewhere}
					}
					setStages(t, huntOutcome(cand), verdictOutcome(v)) // the rechecks fail, so what is open stays as it is
					res := replayed(t, e)

					var at []Place
					for _, f := range res.Open {
						if !slices.ContainsFunc(e.cfg.Prior, func(p PriorFinding) bool { return p.ID == f.ID }) {
							at = append(at, f.allPlaces()...)
							if f.Severity != s[1] {
								t.Errorf("raised as %s", f.Severity)
							}
						}
					}
					var want []Place
					if beside {
						want = append(want, elsewhere)
					}
					if c.want[i] == raised && !(beside && c.at == nowhere) {
						want = append(want, c.at)
					}
					byPlace := func(a, b Place) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) }
					slices.SortFunc(at, byPlace)
					slices.SortFunc(want, byPlace)
					if !slices.Equal(at, want) {
						t.Errorf("raised at %v, want %v; Rejected = %+v", at, want, res.Data.Rejected)
					}
					if len(want) > 0 {
						return
					}
					// What is not raised is counted once, and the Review has the line of
					// the known Finding. Only a withdrawn one was listed in its own Round.
					if len(res.Data.Rejected) != 1 || res.Data.Rejected[0].Reason != reason {
						t.Errorf("Rejected = %+v, want one: %s", res.Data.Rejected, reason)
					}
					if strings.Contains(res.Review.Body, line) != (c.state != "withdrawn") {
						t.Errorf("want the line %q unless it is withdrawn:\n%s", line, res.Review.Body)
					}
				})
			}
		}
	}
}

// A Finding withdrawn at several places is kept with all of them.
func TestWithdrawnFindingKeepsItsPlaces(t *testing.T) {
	e := secondRound(t)
	knownTwice(&e.cfg, "open", "P1")
	setRechecks(t, setStages(t, huntOutcome(candidateAt("twice", "P1", "app/a.rb")), verdictOutcome(rated("twice", "P1", "app/a.rb"))),
		recheckOutcome(Recheck{Status: "withdrawn", Reason: "it is cached", Path: "lib/same.rb", Line: 1,
			Evidence: []Evidence{{Path: "lib/same.rb", Line: 1, Quote: "puts 'same one'"}}}))
	res := replayed(t, e)
	if len(res.Open) != 0 || len(res.Data.Rejected) != 1 {
		t.Errorf("Open, Rejected = %+v, %+v; want it known as withdrawn", res.Open, res.Data.Rejected)
	}
	if raw := readFile(t, filepath.Join(res.Context, "prior.json")); !strings.Contains(raw, `"app/a.rb"`) {
		t.Errorf("the hunt is not told of the other place: %s", raw)
	}
}

// The id of a Finding just fixed is not one to give to a new Finding.
func TestNewFindingDoesNotTakeTheIDOfAFixedOne(t *testing.T) {
	e := secondRound(t)
	knownAt(&e.cfg, "withdrawn", "P1", "twice", Place{"lib/same.rb", 1})
	alsoKnownAt(&e.cfg, "open", "P1", "twice.2", Place{"app/a.rb", 1})
	setRechecks(t, setStages(t, huntOutcome(candidateAt("twice", "P1", "lib/other.rb")), verdictOutcome(rated("twice", "P1", "lib/other.rb"))),
		recheckOutcome(Recheck{Status: "fixed", Reason: "gone", Path: "app/a.rb", Line: 1,
			Evidence: []Evidence{{Path: "app/a.rb", Line: 1, Quote: "puts 'a head'"}}}))
	if res := replayed(t, e); idsOf(res.Open) != "twice.3" || len(res.Fixed) != 1 || res.Fixed[0].ID != "twice.2" {
		t.Errorf("Open, Fixed = %+v, %+v; want twice.3 open and twice.2 fixed", res.Open, res.Fixed)
	}
}

// A place may only turn out to be known once the check has named the right line.
func TestFindingMovedToAKnownPlaceIsNotRaisedAgain(t *testing.T) {
	quoteSame := []Evidence{{Path: "lib/same.rb", Line: 1, Quote: "puts 'same one'"}}
	for _, c := range []struct {
		name, id string
		hunted   []Place
		answered []Place
		want     []Place
	}{
		{"a line past the end", "twice", []Place{{"lib/same.rb", 1}, {"lib/same.rb", 99}}, []Place{{"lib/same.rb", 99}}, nil},
		{"the first place", "other", []Place{{"lib/other.rb", 1}, {"lib/same.rb", 2}}, []Place{{"lib/same.rb", 1}}, nil},
		{"another place", "other", []Place{{"lib/other.rb", 1}, {"lib/same.rb", 2}}, []Place{{"lib/other.rb", 1}, {"lib/same.rb", 1}}, []Place{{"lib/other.rb", 1}}},
		{"the first of two", "other", []Place{{"lib/same.rb", 2}, {"lib/other.rb", 1}}, []Place{{"lib/same.rb", 1}, {"lib/other.rb", 1}}, []Place{{"lib/same.rb", 2}, {"lib/other.rb", 1}}},
		// Repeats and places in no file are not new ones.
		{"beside no file", "twice", []Place{{"lib/same.rb", 1}, {"app/none.rb", 1}}, []Place{{"app/none.rb", 1}}, nil},
		{"beside itself", "twice", []Place{{"lib/same.rb", 2}, {"./lib/same.rb", 2}}, []Place{{"lib/same.rb", 2}}, nil},
		{"another line beside the known one", "twice", []Place{{"lib/same.rb", 1}, {"lib/same.rb", 2}}, []Place{{"lib/same.rb", 2}}, []Place{{"lib/same.rb", 2}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := secondRound(t)
			knownTwice(&e.cfg, "open", "P1")
			cand, v := candidateAt(c.id, "P1", c.hunted[0].Path), rated(c.id, "P1", "lib/same.rb")
			cand.Line, cand.Places = c.hunted[0].Line, c.hunted[1:]
			v.Path, v.Line, v.Places = c.answered[0].Path, c.answered[0].Line, c.answered[1:]
			setRechecks(t, setStages(t, huntOutcome(cand), verdictOutcome(v)), recheckOutcome(Recheck{Status: "open", Reason: "still",
				Path: "lib/same.rb", Line: 1, Places: []Place{{"app/a.rb", 1}}, Evidence: quoteSame}))
			res := replayed(t, e)
			var at []Place
			for _, f := range res.Open {
				if f.ID != "twice" {
					at = f.allPlaces()
				}
			}
			if !slices.Equal(at, c.want) {
				t.Errorf("raised at %v, want %v", at, c.want)
			}
			if c.want == nil && (len(res.Data.Rejected) != 1 || res.Data.Rejected[0].Reason != "already open as twice") {
				t.Errorf("Rejected = %+v, want one that is already open", res.Data.Rejected)
			}
		})
	}
}

// A guess of the hunt is not a problem to look at when the check finds nothing
// worth reporting at a known place.
func TestKnownPlaceNotWorthReporting(t *testing.T) {
	e := secondRound(t)
	knownTwice(&e.cfg, "accepted", "P2")
	setStages(t, huntOutcome(candidateAt("twice", "P1", "lib/same.rb")), verdictOutcome(rated("twice", "none", "lib/same.rb")))
	if res := replayed(t, e); len(res.Open) != 0 || len(res.Data.Rejected) != 1 || strings.Contains(res.Review.Body, "human check") {
		t.Errorf("Open, Rejected = %+v, %+v; want it rejected", res.Open, res.Data.Rejected)
	}
}

// What was raised under an id made from that of another Finding is that Finding
// in the next Rounds, also when the hunt gives it the old id again.
func TestCandidateWithTheIDAnotherWasMadeFrom(t *testing.T) {
	e := secondRound(t)
	knownTwice(&e.cfg, "withdrawn", "P1")
	e.cfg.Decisions = &Decisions{Accepted: []AcceptedFinding{{Finding: Finding{ID: "twice.2", Severity: "P1", Title: "T", Path: "lib/other.rb", Line: 2},
		Acceptance: Acceptance{Login: "octocat", Reason: "on purpose"}}}}
	setStages(t, huntOutcome(candidateAt("twice", "P1", "lib/other.rb")), verdictOutcome(rated("twice", "P1", "lib/other.rb")))
	if res := replayed(t, e); len(res.Open) != 0 || len(res.Data.Rejected) != 1 || !strings.Contains(res.Data.Rejected[0].Reason, "not more severe than twice.2 (P1)") {
		t.Errorf("Open, Rejected = %+v, %+v; want it known as twice.2", res.Open, res.Data.Rejected)
	}
}

// The id of a Finding just fixed is free again: what has it is that Finding found
// again, not another one whose id was made from it.
func TestFixedFindingFoundAgainBesideOneMadeFromItsID(t *testing.T) {
	e := secondRound(t)
	knownTwice(&e.cfg, "open", "P1")
	e.cfg.Prior[0].Places = nil
	other := priorFinding("twice.2", "P1", 1)
	other.Path, other.Line = "lib/same.rb", 2
	e.cfg.Prior = append(e.cfg.Prior, other)
	quote := []Evidence{{Path: "lib/same.rb", Line: 2, Quote: "puts 'same two'"}}
	setRechecks(t, setStages(t, huntOutcome(candidateAt("twice", "P1", "lib/same.rb")), verdictOutcome(rated("twice", "P1", "lib/same.rb"))),
		recheckOutcome(Recheck{Status: "fixed", Reason: "gone", Path: "lib/same.rb", Line: 1, Evidence: quote}),
		recheckOutcome(Recheck{Status: "open", Reason: "still", Path: "lib/same.rb", Line: 2, Evidence: quote}))
	if res := replayed(t, e); idsOf(res.Open) != "twice twice.2" {
		t.Errorf("Open, Rejected = %+v, %+v; want both", res.Open, res.Data.Rejected)
	}
}

// A path is text from outside, also that of the place moved to.
func TestMovedWarningIsOneLine(t *testing.T) {
	name := "app/e\x1b[31mvil\nx.rb"
	fs := []Finding{{ID: "x", Path: "app/none.rb", Line: 1, Places: []Place{{name, 1}}}}
	_, warnings := goodPlaceFirst(fs, func(p Place) bool { return p.Path == name })
	if len(warnings) != 1 || strings.ContainsAny(warnings[0], "\x1b\n") {
		t.Errorf("warnings = %q, want one without control characters", warnings)
	}
}
