package review

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func cand(id, sev string) Candidate {
	return Candidate{ID: id, Severity: sev, Kind: "bug", Title: "title " + id, Path: "app/" + id + ".rb", Line: 3, Claim: "claim " + id}
}

func TestOrder(t *testing.T) {
	sevs := []string{"P2", "P1", "P9", "P0", "P2", "P1", "P0", "P2", "P1", "P2", "P0", "P1", "P2", "P2"}
	var in []Candidate
	for i, s := range sevs {
		in = append(in, cand(fmt.Sprintf("c%02d", i), s))
	}
	orig := slices.Clone(in)
	verify, over := Order(in, MaxCandidates)
	if len(verify) != 12 || len(over) != 2 {
		t.Fatalf("len(verify), len(over) = %d, %d; want 12, 2", len(verify), len(over))
	}
	var got []string
	for _, c := range append(slices.Clone(verify), over...) {
		got = append(got, c.ID)
	}
	want := []string{
		"c03", "c06", "c10", // P0 in input order
		"c01", "c05", "c08", "c11", // P1
		"c00", "c04", "c07", "c09", "c12", // P2
		"c13", // P2, over the cap
		"c02", // unknown severity last
	}
	if !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(in, orig) {
		t.Error("Order changed its input")
	}
	if v, o := Order(in[:3], MaxCandidates); len(v) != 3 || len(o) != 0 {
		t.Errorf("under the cap: %d, %d", len(v), len(o))
	}
	if v, o := Order(nil, MaxCandidates); len(v) != 0 || len(o) != 0 {
		t.Errorf("nil: %v, %v", v, o)
	}
}

func confirmedVerdict() Verdict {
	return Verdict{Verdict: "confirmed", Reason: "true", Problem: "p", Breaks: "b", Fix: "f", Reach: "POST /x",
		Evidence: []Evidence{{Path: "app/a.rb", Line: 2, Quote: "the quoted line"}}}
}

// assembleRows is one Candidate per row of the Assemble table, plus one over
// the cap.
func assembleRows() (h Hunt, verify []Candidate, verdicts []Verdict, errs []error, over []Candidate) {
	h = Hunt{Summary: "sum", Diagram: "graph TD", PreExisting: []PreExisting{{Title: "old"}}}
	verify = []Candidate{cand("conf", "P1"), cand("ref", "P2"), cand("unv", "P0"), cand("err", "P1"), cand("odd", "P2"), cand("bare", "P1"), cand("meh", "P1"), cand("nit", "P2")}
	verdicts = []Verdict{
		confirmedVerdict(),
		{Verdict: "refuted", Reason: "guarded at app/b.rb:4"},
		{Verdict: "unverifiable", Reason: "depends on the billing service"},
		{},
		{Verdict: "probably"},
		{Verdict: "refuted", Reason: "  "},
		{Verdict: "confirmed", Reason: "true", Severity: "none", SeverityReason: "only the README is stale"},
		{Verdict: "confirmed", Reason: "true", Severity: "none", SeverityReason: "a one-day slack on a soft cap"},
	}
	errs = []error{nil, nil, nil, errors.New("claude timed out"), nil, nil, nil, nil}
	over = []Candidate{cand("late", "P2")}
	return
}

func TestAssemble(t *testing.T) {
	h, verify, verdicts, errs, over := assembleRows()
	d := Assemble(h, verify, verdicts, errs, over)

	if d.Summary != "sum" || d.Diagram != "graph TD" || len(d.PreExisting) != 1 {
		t.Errorf("hunt fields not carried: %+v", d)
	}
	if len(d.Findings) != 1 {
		t.Fatalf("Findings = %+v, want 1", d.Findings)
	}
	f, c, v := d.Findings[0], verify[0], verdicts[0]
	want := Finding{ID: c.ID, Severity: c.Severity, Kind: c.Kind, Title: c.Title, Path: c.Path, Line: c.Line,
		Problem: v.Problem, Breaks: v.Breaks, Fix: v.Fix, Reach: v.Reach, Evidence: v.Evidence}
	if !reflect.DeepEqual(f, want) {
		t.Errorf("Finding = %+v, want %+v", f, want)
	}
	wantRej := []Rejected{
		{ID: "ref", Severity: "P2", Title: "title ref", Path: "app/ref.rb", Line: 3, Reason: "guarded at app/b.rb:4"},
		{ID: "nit", Severity: "P2", Title: "title nit", Path: "app/nit.rb", Line: 3, Reason: "confirmed but not worth reporting: a one-day slack on a soft cap"},
	}
	if !reflect.DeepEqual(d.Rejected, wantRej) {
		t.Errorf("Rejected = %+v, want %+v", d.Rejected, wantRej)
	}
	wantReason := map[string]string{
		"unv":  "depends on the billing service",
		"err":  "verification failed: claude timed out",
		"odd":  "verification returned an unknown verdict",
		"bare": "refuted without a reason",
		"meh":  "the check judged this not worth reporting: only the README is stale",
		"late": "not verified: more than 12 candidates",
	}
	if len(d.Unverified) != len(wantReason) {
		t.Fatalf("Unverified = %+v, want %d", d.Unverified, len(wantReason))
	}
	for _, u := range d.Unverified {
		w, ok := wantReason[u.ID]
		if !ok {
			t.Errorf("unexpected Unverified %+v", u)
			continue
		}
		if u.Reason != w {
			t.Errorf("%s: Reason = %q, want %q", u.ID, u.Reason, w)
		}
		c := cand(u.ID, u.Severity)
		if u.Title != c.Title || u.Path != c.Path || u.Line != c.Line || u.Claim != c.Claim {
			t.Errorf("%s: Candidate fields not carried: %+v", u.ID, u)
		}
	}
	if d.Unverified[0].Severity != "P0" {
		t.Errorf("Unverified[0] = %+v, want the unverifiable P0", d.Unverified[0])
	}
}

func TestAssembleNothingLost(t *testing.T) {
	h, verify, verdicts, errs, over := assembleRows()
	n := len(verify)
	// Every subset of the rows, each with and without the Candidate over the cap.
	for mask := 0; mask < 1<<n; mask++ {
		for _, withOver := range []bool{false, true} {
			var v []Candidate
			var vd []Verdict
			var e []error
			for i := 0; i < n; i++ {
				if mask&(1<<i) != 0 {
					v, vd, e = append(v, verify[i]), append(vd, verdicts[i]), append(e, errs[i])
				}
			}
			var o []Candidate
			if withOver {
				o = over
			}
			d := Assemble(h, v, vd, e, o)
			if got, want := len(d.Findings)+len(d.Rejected)+len(d.Unverified), len(v)+len(o); got != want {
				t.Errorf("mask %b over %v: %d out, %d in", mask, withOver, got, want)
			}
		}
	}
}

func TestAssembleFixesIDs(t *testing.T) {
	a, b, c := cand("", "P1"), cand("dup", "P1"), cand("dup", "P1")
	d := Assemble(Hunt{}, []Candidate{a, b, c}, []Verdict{confirmedVerdict(), confirmedVerdict(), confirmedVerdict()}, make([]error, 3), []Candidate{cand("dup", "P2")})
	var ids []string
	for _, f := range d.Findings {
		ids = append(ids, f.ID)
	}
	if want := []string{"c1", "dup", "c3"}; !slices.Equal(ids, want) {
		t.Errorf("Finding ids = %v, want %v", ids, want)
	}
	if len(d.Unverified) != 1 || d.Unverified[0].ID != "c4" {
		t.Errorf("Unverified = %+v, want id c4", d.Unverified)
	}
	// A Candidate already named "c2" does not collide with the id given to the second.
	d = Assemble(Hunt{}, nil, nil, nil, []Candidate{cand("c2", "P1"), cand("", "P1")})
	if len(d.Unverified) != 2 || d.Unverified[0].ID != "c2" || d.Unverified[1].ID != "c2-2" {
		t.Errorf("Unverified = %+v, want ids c2, c2-2", d.Unverified)
	}
}

func TestHuntSchemaMatchesHunt(t *testing.T) {
	top, keys := schemaProps(t, HuntSchema(), "hunt")
	candidates := child(t, child(t, top, "candidates"), "items")
	_, candidateKeys := schemaProps(t, candidates, "candidates.items")
	preExisting := child(t, child(t, top, "pre_existing"), "items")
	_, preExistingKeys := schemaProps(t, preExisting, "pre_existing.items")
	for _, c := range []struct {
		name   string
		schema map[string]any
		keys   []string
		of     any
	}{
		{"hunt", HuntSchema(), keys, Hunt{}},
		{"candidate", candidates, candidateKeys, Candidate{}},
		{"pre_existing", preExisting, preExistingKeys, PreExisting{}},
	} {
		want := jsonKeys(reflect.TypeOf(c.of))
		if !slices.Equal(c.keys, want) {
			t.Errorf("%s keys = %v, want %v", c.name, c.keys, want)
		}
		required, _ := c.schema["required"].([]any)
		for _, k := range want {
			if !slices.Contains(required, any(k)) {
				t.Errorf("%s: %s is not required", c.name, k)
			}
		}
	}
	// The schema goes into argv as JSON: it must marshal.
	if _, err := json.Marshal(HuntSchema()); err != nil {
		t.Fatal(err)
	}
}

func TestVerifySchemaMatchesVerdict(t *testing.T) {
	top, keys := schemaProps(t, VerifySchema(), "verify")
	if want := jsonKeys(reflect.TypeOf(Verdict{})); !slices.Equal(keys, want) {
		t.Errorf("verdict keys = %v, want %v", keys, want)
	}
	_, keys = schemaProps(t, child(t, child(t, top, "evidence"), "items"), "evidence.items")
	if want := jsonKeys(reflect.TypeOf(Evidence{})); !slices.Equal(keys, want) {
		t.Errorf("evidence keys = %v, want %v", keys, want)
	}
	enum, _ := child(t, top, "verdict")["enum"].([]any)
	if got := fmt.Sprint(enum); got != "[confirmed refuted unverifiable]" {
		t.Errorf("verdict enum = %s", got)
	}
	enum, _ = child(t, top, "severity")["enum"].([]any)
	if got := fmt.Sprint(enum); got != "[P0 P1 P2 none]" {
		t.Errorf("severity enum = %s", got)
	}
	required, _ := VerifySchema()["required"].([]any)
	for _, k := range jsonKeys(reflect.TypeOf(Verdict{})) {
		if !slices.Contains(required, any(k)) {
			t.Errorf("%s is not required", k)
		}
	}
	// The schema goes into argv as JSON: it must marshal.
	if _, err := json.Marshal(VerifySchema()); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeHunt(t *testing.T) {
	h, err := DecodeHunt(json.RawMessage(`{"summary":"s","diagram":"","candidates":[{"id":"x","severity":"P0","kind":"bug","title":"t","path":"a.rb","line":4,"claim":"c"}],"pre_existing":[{"title":"o","note":"n"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := Candidate{ID: "x", Severity: "P0", Kind: "bug", Title: "t", Path: "a.rb", Line: 4, Claim: "c"}
	if h.Summary != "s" || len(h.Candidates) != 1 || !reflect.DeepEqual(h.Candidates[0], want) || len(h.PreExisting) != 1 {
		t.Errorf("decoded = %+v", h)
	}
	h, err = DecodeHunt(json.RawMessage(`{"summary":"x","diagram":"","candidates":[],"pre_existing":[]}`))
	if err != nil || h.Summary != "x" || len(h.Candidates) != 0 {
		t.Errorf("empty candidates = %+v, %v; want a clean Hunt and no error", h, err)
	}
	// A missing data, or one without candidates or summary, is an error, never
	// an empty Hunt.
	for raw, want := range map[string]string{
		``:                                  "no data",
		`null`:                              "no data",
		`"text"`:                            "no data",
		`[]`:                                "no data",
		`{}`:                                "lacked candidates",
		`{"summary":"s"}`:                   "lacked candidates",
		`{"summary":"s","candidates":null}`: "lacked candidates",
		`{"summary":"s","candidates":{}}`:   "lacked candidates",
		`{"candidates":[]}`:                 "lacked summary",
	} {
		if h, err := DecodeHunt(json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("DecodeHunt(%q) = %+v, %v; want an error with %q", raw, h, err, want)
		}
	}
	if _, err := DecodeHunt(json.RawMessage(`{"candidates":`)); err == nil {
		t.Error("broken JSON: want error")
	}
}

func TestAssembleIDsDistinctInMarker(t *testing.T) {
	d := Assemble(Hunt{}, nil, nil, nil, []Candidate{cand("a b", "P1"), cand("a_b", "P1"), cand("a/b", "P1")})
	if len(d.Unverified) != 3 {
		t.Fatalf("Unverified = %+v", d.Unverified)
	}
	seen := map[string]bool{}
	for _, u := range d.Unverified {
		if m := cleanID(u.ID); seen[m] {
			t.Errorf("ids %+v clash once cleaned for the marker (%q)", d.Unverified, m)
		} else {
			seen[m] = true
		}
	}
	if d.Unverified[0].ID != "a b" || d.Unverified[1].ID != "c2" || d.Unverified[2].ID != "c3" {
		t.Errorf("ids = %q, %q, %q; want a b, c2, c3", d.Unverified[0].ID, d.Unverified[1].ID, d.Unverified[2].ID)
	}
}

func TestAssembleUnverifiableWithoutReason(t *testing.T) {
	d := Assemble(Hunt{}, []Candidate{cand("u", "P1")}, []Verdict{{Verdict: "unverifiable", Reason: " \n"}}, make([]error, 1), nil)
	if len(d.Unverified) != 1 || d.Unverified[0].Reason != "unverifiable without a reason" {
		t.Errorf("Unverified = %+v, want reason \"unverifiable without a reason\"", d.Unverified)
	}
}

// severityVerdict is a confirmed Verdict with the verifier's severity.
func severityVerdict(sev, reason string) Verdict {
	v := confirmedVerdict()
	v.Severity, v.SeverityReason = sev, reason
	return v
}

func TestAssembleVerifierSetsSeverity(t *testing.T) {
	for _, tc := range []struct {
		name, candSev, verdictSev, want string
	}{
		{"downgrade", "P1", "P2", "P2"},
		{"upgrade", "P2", "P0", "P0"},
		{"keep P1", "P1", "P1", "P1"},
		{"no answer keeps the candidate's", "P1", "", "P1"},
		{"unknown answer keeps the candidate's", "P2", "critical", "P2"},
		{"wrong-case None keeps the candidate's", "P1", "None", "P1"},
		{"wrong-case NONE keeps the candidate's", "P2", "NONE", "P2"},
		{"a valid answer rescues an invalid guess", "P9", "P1", "P1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Assemble(Hunt{}, []Candidate{cand("x", tc.candSev)}, []Verdict{severityVerdict(tc.verdictSev, "why")}, make([]error, 1), nil)
			if len(d.Findings) != 1 || len(d.Rejected) != 0 || len(d.Unverified) != 0 {
				t.Fatalf("Data = %+v, want one Finding", d)
			}
			if got := d.Findings[0].Severity; got != tc.want {
				t.Errorf("Severity = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAssembleNotWorthReporting(t *testing.T) {
	for reason, want := range map[string]string{
		"the behaviour is intended (see the test)": "confirmed but not worth reporting: the behaviour is intended (see the test)",
		"":    "confirmed but not worth reporting",
		" \n": "confirmed but not worth reporting",
	} {
		d := Assemble(Hunt{}, []Candidate{cand("x", "P2")}, []Verdict{severityVerdict("none", reason)}, make([]error, 1), nil)
		if len(d.Findings) != 0 || len(d.Unverified) != 0 {
			t.Errorf("reason %q: Findings, Unverified = %+v, %+v; want none", reason, d.Findings, d.Unverified)
		}
		wantRej := []Rejected{{ID: "x", Severity: "P2", Title: "title x", Path: "app/x.rb", Line: 3, Reason: want}}
		if !reflect.DeepEqual(d.Rejected, wantRej) {
			t.Errorf("reason %q: Rejected = %+v, want %+v", reason, d.Rejected, wantRej)
		}
	}
}

func TestAssembleUnverifiableKeepsCandidateSeverity(t *testing.T) {
	d := Assemble(Hunt{}, []Candidate{cand("u", "P1")}, []Verdict{{Verdict: "unverifiable", Reason: "needs the API", Severity: "none"}}, make([]error, 1), nil)
	if len(d.Unverified) != 1 || d.Unverified[0].Severity != "P1" {
		t.Errorf("Unverified = %+v, want the Candidate's P1", d.Unverified)
	}
}

// A P0 or P1 Candidate the check judges not worth reporting is never dropped
// silently: it needs a human check, at the Candidate's own severity.
func TestAssembleNotWorthReportingHighSeverity(t *testing.T) {
	for _, tc := range []struct{ sev, reason, want string }{
		{"P0", "the maintainer kept this on purpose", "the check judged this not worth reporting: the maintainer kept this on purpose"},
		{"P1", " ", "the check judged this not worth reporting"},
	} {
		d := Assemble(Hunt{}, []Candidate{cand("x", tc.sev)}, []Verdict{severityVerdict("none", tc.reason)}, make([]error, 1), nil)
		if len(d.Findings) != 0 || len(d.Rejected) != 0 {
			t.Errorf("%s: Findings, Rejected = %+v, %+v; want none", tc.sev, d.Findings, d.Rejected)
		}
		want := []Unverified{{ID: "x", Severity: tc.sev, Title: "title x", Path: "app/x.rb", Line: 3, Claim: "claim x", Reason: tc.want}}
		if !reflect.DeepEqual(d.Unverified, want) {
			t.Errorf("%s: Unverified = %+v, want %+v", tc.sev, d.Unverified, want)
		}
	}
}

func TestAssembleRefutedKeepsIDAndSeverity(t *testing.T) {
	d := Assemble(Hunt{}, []Candidate{cand("r", "P0")}, []Verdict{{Verdict: "refuted", Reason: "guarded"}}, make([]error, 1), nil)
	want := []Rejected{{ID: "r", Severity: "P0", Title: "title r", Path: "app/r.rb", Line: 3, Reason: "guarded"}}
	if !reflect.DeepEqual(d.Rejected, want) {
		t.Errorf("Rejected = %+v, want %+v", d.Rejected, want)
	}
}

func TestSeverityChanges(t *testing.T) {
	verify := []Candidate{cand("down", "P1"), cand("same", "P2"), cand("drop", "P0"), cand("old", "P1"),
		cand("ref", "P1"), cand("err", "P1"), cand("", "P9")}
	verdicts := []Verdict{
		severityVerdict("P2", "hand-run script"),
		severityVerdict("P2", "small"),
		severityVerdict("none", "intended"),
		severityVerdict("", ""),
		{Verdict: "refuted", Reason: "no", Severity: "none"},
		severityVerdict("P2", "x"),
		severityVerdict("P1", ""),
	}
	errs := []error{nil, nil, nil, nil, nil, errors.New("boom"), nil}
	got := SeverityChanges(verify, verdicts, errs)
	want := []SeverityChange{
		{ID: "down", From: "P1", To: "P2", Reason: "hand-run script"},
		{ID: "drop", From: "P0", To: "none", Reason: "intended"},
		{ID: "c7", From: "P9", To: "P1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SeverityChanges = %+v, want %+v", got, want)
	}
}

func TestMadeFrom(t *testing.T) {
	long := strings.Repeat("x", 70)
	for _, c := range []struct {
		id, base string
		want     bool
	}{
		{"input.2", "input", true}, {"input.2.2", "input", true}, {"in put.3", "in_put", true}, {long[:62] + ".2", long, true},
		{"input", "input", false}, {"input-2", "input", false}, {"input.x", "input", false}, {"input2.2", "input", false}, {long[:61] + ".2", long, false},
	} {
		if got := madeFrom(c.id, c.base); got != c.want {
			t.Errorf("madeFrom(%q, %q) = %v", c.id, c.base, got)
		}
	}
}

func TestUniqueIDsCapped(t *testing.T) {
	long := strings.Repeat("x", 12000)
	// Ids of other Findings are taken; that of a fixed one is only for a
	// Candidate that has it itself.
	got := uniqueIDs([]Candidate{{ID: "a b"}, {ID: "gone"}, {}, {}, {}, {ID: long}}, []string{"a_b", "a_b.2", "c3", long[:64]}, []Settled{{ID: "c4"}, {ID: "gone"}})
	if want := []string{"a b.3", "gone", "c3-2", "c4-2", "c5", long[:62] + ".2"}; !slices.Equal(got, want) {
		t.Errorf("ids = %q, want %q", got, want)
	}
	ids := uniqueIDs([]Candidate{{ID: long}, {ID: long[:64] + "y"}, {ID: "short"}, {ID: strings.Repeat("é", 70)}}, nil, nil)
	if ids[0] != long[:64] {
		t.Errorf("id 1 = %q (%d chars), want the first 64 characters", ids[0][:min(len(ids[0]), 70)], len(ids[0]))
	}
	if ids[1] != "c2" {
		t.Errorf("id 2 = %q, want c2: its first 64 characters clash with id 1", ids[1])
	}
	if ids[2] != "short" {
		t.Errorf("id 3 = %q", ids[2])
	}
	if ids[3] != strings.Repeat("é", 64) {
		t.Errorf("id 4 = %q, want 64 characters cut on a character boundary", ids[3])
	}
}
