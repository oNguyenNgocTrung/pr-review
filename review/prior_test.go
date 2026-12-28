package review

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// The quote gateRoot's app/a.rb holds, and one it does not.
const (
	quoteHere    = "user.update!(role: params[:role])"
	quoteMissing = "user.update!(admin: true) # nowhere"
)

func prior(id, sev, path string, line int) PriorFinding {
	return PriorFinding{Finding: rf(id, sev, path, line)}
}

func recheck(status, quote string) Recheck {
	return Recheck{Status: status, Reason: "reason " + status, Path: "app/a.rb", Line: 2,
		Evidence: []Evidence{{Path: "app/a.rb", Line: 2, Quote: quote}}}
}

func ids(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.ID)
	}
	return out
}

func TestCarryFixedNeedsQuote(t *testing.T) {
	root := gateRoot(t)
	p := []PriorFinding{prior("a", "P1", "app/a.rb", 2)}

	open, fixed, withdrawn, notes := Carry(p, []Recheck{recheck("fixed", quoteHere)}, []error{nil}, root, 3)
	if len(open) != 0 || len(withdrawn) != 0 || len(notes) != 0 || len(fixed) != 1 {
		t.Fatalf("open %v, fixed %v, withdrawn %v, notes %v", open, fixed, withdrawn, notes)
	}
	want := Settled{ID: "a", Severity: "P1", Title: "title a", Path: "app/a.rb", Line: 2, FirstRound: 2, Round: 3, Reason: "reason fixed"}
	if fixed[0] != want {
		t.Errorf("fixed = %+v, want %+v", fixed[0], want)
	}

	open, fixed, _, notes = Carry(p, []Recheck{recheck("fixed", quoteMissing)}, []error{nil}, root, 3)
	if len(fixed) != 0 || slices.Compare(ids(open), []string{"a"}) != 0 {
		t.Fatalf("open %v, fixed %v", open, fixed)
	}
	if want := []string{"a: recheck said fixed without a quote that exists in the code; kept open"}; !slices.Equal(notes, want) {
		t.Errorf("notes = %q, want %q", notes, want)
	}

	// No evidence at all is no quote either.
	a := recheck("fixed", quoteHere)
	a.Evidence = nil
	if open, fixed, _, notes := Carry(p, []Recheck{a}, nil, root, 3); len(open) != 1 || len(fixed) != 0 || len(notes) != 1 {
		t.Errorf("no evidence: open %v, fixed %v, notes %v", open, fixed, notes)
	}
}

func TestCarryWithdrawnNeedsQuote(t *testing.T) {
	root := gateRoot(t)
	p := prior("a", "P0", "app/a.rb", 2)
	p.FirstRound = 1
	p.Replies = []Reply{{Author: "dev", Body: "This is wrong, withdraw it.", At: time.Unix(1, 0)}}
	ps := []PriorFinding{p}

	open, fixed, withdrawn, notes := Carry(ps, []Recheck{recheck("withdrawn", quoteHere)}, []error{nil}, root, 3)
	if len(open) != 0 || len(fixed) != 0 || len(notes) != 0 || len(withdrawn) != 1 {
		t.Fatalf("open %v, fixed %v, withdrawn %v, notes %v", open, fixed, withdrawn, notes)
	}
	if w := withdrawn[0]; w.ID != "a" || w.FirstRound != 1 || w.Round != 3 || w.Reason != "reason withdrawn" {
		t.Errorf("withdrawn = %+v", w)
	}

	// The Reply alone settles nothing.
	open, _, withdrawn, notes = Carry(ps, []Recheck{recheck("withdrawn", quoteMissing)}, []error{nil}, root, 3)
	if len(withdrawn) != 0 || slices.Compare(ids(open), []string{"a"}) != 0 {
		t.Fatalf("open %v, withdrawn %v", open, withdrawn)
	}
	if want := []string{"a: recheck said withdrawn without a quote that exists in the code; kept open"}; !slices.Equal(notes, want) {
		t.Errorf("notes = %q", notes)
	}
	if open[0].FirstRound != 1 {
		t.Errorf("FirstRound = %d, want 1 kept", open[0].FirstRound)
	}
}

func TestCarryOpenMovesLocation(t *testing.T) {
	root := gateRoot(t)
	p := []PriorFinding{prior("a", "P1", "app/old.rb", 9)}

	open, _, _, notes := Carry(p, []Recheck{recheck("open", quoteHere)}, []error{nil}, root, 2)
	if len(open) != 1 || len(notes) != 0 {
		t.Fatalf("open %v, notes %v", open, notes)
	}
	f := open[0]
	if f.Path != "app/a.rb" || f.Line != 2 || len(f.Evidence) != 1 || f.Evidence[0].Quote != quoteHere {
		t.Errorf("moved = %+v", f)
	}
	if f.Title != "title a" || f.Problem != "problem a" || f.Severity != "P1" {
		t.Errorf("other fields changed: %+v", f)
	}

	// Evidence that fails the gate leaves the Finding where it was.
	open, _, _, _ = Carry(p, []Recheck{recheck("open", quoteMissing)}, []error{nil}, root, 2)
	if f := open[0]; f.Path != "app/old.rb" || f.Line != 9 || f.Evidence[0].Quote != "q := 1 + 2" {
		t.Errorf("not moved = %+v", f)
	}
	// So does a path outside repository code.
	a := recheck("open", quoteHere)
	a.Path = ContextDir + "/pr.json"
	open, _, _, _ = Carry(p, []Recheck{a}, []error{nil}, root, 2)
	if f := open[0]; f.Path != "app/old.rb" {
		t.Errorf("moved to %s", f.Path)
	}
}

// A short quote beside a real one does not hold a moved Finding at its old
// place.
func TestCarryOpenShortQuotes(t *testing.T) {
	root := gateRoot(t)
	p := []PriorFinding{prior("a", "P1", "app/old.rb", 9)}
	short := Evidence{Path: "app/a.rb", Line: 3, Quote: "end"}

	a := recheck("open", quoteHere)
	valid := a.Evidence[0]
	a.Evidence = []Evidence{short, valid}
	open, _, _, notes := Carry(p, []Recheck{a}, []error{nil}, root, 2)
	if len(open) != 1 || len(notes) != 0 {
		t.Fatalf("open %v, notes %v", open, notes)
	}
	if f := open[0]; f.Path != "app/a.rb" || f.Line != 2 || !slices.Equal(f.Evidence, []Evidence{valid}) {
		t.Errorf("open = %+v, want it at app/a.rb:2 with only the valid quote", f)
	}
	if !slices.Equal(a.Evidence, []Evidence{short, valid}) {
		t.Errorf("the answer's Evidence was changed: %+v", a.Evidence)
	}

	for name, evidence := range map[string][]Evidence{
		"only short":        {short, short},
		"short not in file": {valid, {Path: "app/a.rb", Line: 3, Quote: "fi"}},
		"long not in file":  {valid, short, {Path: "app/a.rb", Line: 2, Quote: quoteMissing}},
	} {
		a.Evidence = evidence
		open, _, _, notes := Carry(p, []Recheck{a}, []error{nil}, root, 2)
		if len(open) != 1 || len(notes) != 0 {
			t.Fatalf("%s: open %v, notes %v", name, open, notes)
		}
		if f := open[0]; f.Path != "app/old.rb" || f.Line != 9 || !slices.Equal(f.Evidence, p[0].Evidence) {
			t.Errorf("%s: open = %+v, want it as it was", name, f)
		}
	}
}

// Short quotes alone settle nothing.
func TestCarrySettlesNothingOnShortQuotes(t *testing.T) {
	root := gateRoot(t)
	p := []PriorFinding{prior("a", "P1", "app/a.rb", 2)}
	for _, status := range []string{"fixed", "withdrawn"} {
		a := recheck(status, "end")
		a.Evidence = append(a.Evidence, Evidence{Path: "app/a.rb", Line: 1, Quote: "class A"})
		open, fixed, withdrawn, notes := Carry(p, []Recheck{a}, []error{nil}, root, 2)
		if len(open) != 1 || len(fixed) != 0 || len(withdrawn) != 0 {
			t.Fatalf("%s: open %v, fixed %v, withdrawn %v", status, open, fixed, withdrawn)
		}
		if want := []string{"a: recheck said " + status + " without a quote that exists in the code; kept open"}; !slices.Equal(notes, want) {
			t.Errorf("notes = %q, want %q", notes, want)
		}
	}
}

func TestCarryErrorKeepsOpen(t *testing.T) {
	root := gateRoot(t)
	p := []PriorFinding{prior("a", "P1", "app/a.rb", 2), prior("b", "P2", "app/a.rb", 3)}
	answers := []Recheck{recheck("fixed", quoteHere), {Status: "maybe"}}
	open, fixed, _, notes := Carry(p, answers, []error{errors.New("boom"), nil}, root, 2)
	if len(fixed) != 0 || slices.Compare(ids(open), []string{"a", "b"}) != 0 {
		t.Fatalf("open %v, fixed %v", ids(open), fixed)
	}
	if len(notes) != 2 || !strings.HasPrefix(notes[0], "a: ") || !strings.Contains(notes[0], "boom") || !strings.HasPrefix(notes[1], "b: ") {
		t.Errorf("notes = %q", notes)
	}
}

func TestCarryNotRecheckedKeepsOpen(t *testing.T) {
	root := gateRoot(t)
	p := []PriorFinding{prior("a", "P0", "app/a.rb", 2), prior("b", "P1", "app/a.rb", 3)}
	open, fixed, _, notes := Carry(p, []Recheck{recheck("fixed", quoteHere)}, []error{nil}, root, 2)
	if slices.Compare(ids(open), []string{"b"}) != 0 || len(fixed) != 1 {
		t.Fatalf("open %v, fixed %v", ids(open), fixed)
	}
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "b: ") {
		t.Errorf("notes = %q", notes)
	}
}

func TestCarrySetsFirstRound(t *testing.T) {
	root := gateRoot(t)
	a, b := prior("a", "P1", "app/a.rb", 2), prior("b", "P1", "app/a.rb", 3)
	b.FirstRound = 1
	open, _, _, _ := Carry([]PriorFinding{a, b}, nil, nil, root, 4)
	if len(open) != 2 || open[0].FirstRound != 3 || open[1].FirstRound != 1 {
		t.Errorf("open = %+v", open)
	}
}

func TestCarryOrder(t *testing.T) {
	root := gateRoot(t)
	p := []PriorFinding{
		prior("p2", "P2", "a.rb", 1), prior("p1b", "P1", "b.rb", 1), prior("p1a2", "P1", "a.rb", 9),
		prior("p0", "P0", "z.rb", 1), prior("p1a1", "P1", "a.rb", 2),
	}
	open, _, _, _ := Carry(p, nil, nil, root, 2)
	if got, want := ids(open), []string{"p0", "p1a1", "p1a2", "p1b", "p2"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestDropKnown(t *testing.T) {
	p := []PriorFinding{prior("open-1", "P1", "app/a.rb", 10)}
	withdrawn := []Settled{{ID: "gone", Severity: "P1", Path: "app/b.rb", Line: 1, Round: 2, Reason: "the caller checks it"}}
	c := []Candidate{
		{ID: "open-1", Severity: "P1", Title: "same id", Path: "app/a.rb", Line: 1},
		{ID: "open-1", Severity: "P1", Title: "same id, other file", Path: "lib/x.rb", Line: 1},
		{ID: "gone", Severity: "P1", Title: "withdrawn id", Path: "app/b.rb", Line: 9},
		{ID: "gone", Severity: "P1", Title: "withdrawn id, other file", Path: "lib/y.rb", Line: 1},
		{ID: "new-1", Severity: "P2", Title: "same place", Path: "app/a.rb", Line: 10},
		{ID: "new-2", Severity: "P2", Title: "other line", Path: "app/a.rb", Line: 11},
	}
	kept, dropped := DropKnown(c, p, withdrawn)
	if len(kept) != 3 || kept[0].Path != "lib/x.rb" || kept[1].Path != "lib/y.rb" || kept[2].ID != "new-2" {
		t.Errorf("kept = %+v", kept)
	}
	want := []Rejected{
		{ID: "open-1", Severity: "P1", Title: "same id", Path: "app/a.rb", Line: 1, Reason: "already open as open-1"},
		{ID: "gone", Severity: "P1", Title: "withdrawn id", Path: "app/b.rb", Line: 9, Reason: "withdrawn in round 2: the caller checks it"},
		{ID: "new-1", Severity: "P2", Title: "same place", Path: "app/a.rb", Line: 10, Reason: "already open as open-1"},
	}
	if !reflect.DeepEqual(dropped, want) {
		t.Errorf("dropped = %+v\nwant %+v", dropped, want)
	}
}

func TestThreads(t *testing.T) {
	marker := func(id string) string { return "**P1 · x**\n\n<!-- pr-review:finding id=" + id + " -->\n" }
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	comments := []ThreadComment{
		{ID: 1, ReviewID: 100, Author: "bot", Body: marker("a"), At: base},
		{ID: 2, ReviewID: 100, Author: "bot", Body: marker("b"), At: base},
		{ID: 3, ReviewID: 999, Author: "other-bot", Body: marker("a"), At: base}, // not one of ours
		// Newest of all: kept, it would be a's last Reply.
		{ID: 4, ReviewID: 500, InReplyTo: 3, Author: "dev", Body: "ignored", At: base.Add(time.Hour)},
		{ID: 5, ReviewID: 501, InReplyTo: 2, Author: "dev", Body: strings.Repeat("é", 2500), At: base.Add(time.Minute)},
	}
	for i := range 12 { // 12 replies on a, newest first in the list
		comments = append(comments, ThreadComment{ID: int64(100 + i), ReviewID: 600, InReplyTo: 1, Author: "dev",
			Body: fmt.Sprintf("reply %d", i), At: base.Add(time.Duration(20-i) * time.Minute)})
	}
	p := []PriorFinding{prior("a", "P1", "app/a.rb", 1), prior("b", "P1", "app/a.rb", 2), prior("c", "P2", "app/a.rb", 3)}
	got := Threads(p, comments, []int64{100})
	if len(p[0].Replies) != 0 {
		t.Errorf("input changed")
	}
	a := got[0].Replies
	if len(a) != maxReplies {
		t.Fatalf("a has %d replies", len(a))
	}
	// Newest last; the two oldest (reply 11 and 10) are gone, and the reply
	// to the other bot's comment is not among them.
	for _, r := range a {
		if r.Body == "ignored" {
			t.Errorf("a has the reply to another bot's comment: %+v", a)
		}
	}
	for i, r := range a {
		if want := fmt.Sprintf("reply %d", 9-i); r.Body != want || r.Author != "dev" {
			t.Errorf("a[%d] = %+v, want %s", i, r, want)
		}
	}
	b := got[1].Replies
	if len(b) != 1 || utf8.RuneCountInString(b[0].Body) != maxReplyChars || !utf8.ValidString(b[0].Body) {
		t.Errorf("b = %d replies, %d chars", len(b), utf8.RuneCountInString(b[0].Body))
	}
	if len(got[2].Replies) != 0 {
		t.Errorf("c = %+v", got[2].Replies)
	}
}

func TestThreadsMatchesCleanedID(t *testing.T) {
	comments := []ThreadComment{
		{ID: 1, ReviewID: 7, Body: "<!-- pr-review:finding id=" + cleanID("a b/c") + " -->\n"},
		{ID: 2, InReplyTo: 1, Author: "dev", Body: "done"},
	}
	got := Threads([]PriorFinding{prior("a b/c", "P1", "x.rb", 1)}, comments, []int64{7})
	if len(got[0].Replies) != 1 {
		t.Errorf("replies = %+v", got[0].Replies)
	}
}

func TestRecheckSchemaMatchesRecheck(t *testing.T) {
	top, keys := schemaProps(t, RecheckSchema(), "recheck")
	if want := jsonKeys(reflect.TypeOf(Recheck{})); !slices.Equal(keys, want) {
		t.Errorf("recheck keys = %v, want %v", keys, want)
	}
	_, keys = schemaProps(t, child(t, child(t, top, "evidence"), "items"), "evidence.items")
	if want := jsonKeys(reflect.TypeOf(Evidence{})); !slices.Equal(keys, want) {
		t.Errorf("evidence keys = %v, want %v", keys, want)
	}
	enum, _ := child(t, top, "status")["enum"].([]any)
	if got := fmt.Sprint(enum); got != "[open fixed withdrawn]" {
		t.Errorf("status enum = %s", got)
	}
	required, _ := RecheckSchema()["required"].([]any)
	for _, k := range jsonKeys(reflect.TypeOf(Recheck{})) {
		if !slices.Contains(required, any(k)) {
			t.Errorf("%s is not required", k)
		}
	}
	if _, err := json.Marshal(RecheckSchema()); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeRecheckRejectsMissingStatus(t *testing.T) {
	r, err := DecodeRecheck(json.RawMessage(`{"status":"fixed","reason":"r","path":"a.rb","line":3,"evidence":[{"path":"a.rb","line":3,"quote":"x := 1"}]}`))
	if err != nil || r.Status != "fixed" || r.Line != 3 || len(r.Evidence) != 1 {
		t.Fatalf("decoded = %+v, %v", r, err)
	}
	for _, raw := range []string{``, `null`, `[]`, `"open"`, `{}`, `{"status":""}`, `{"status":"  ","reason":"r"}`, `{"reason":"r"}`} {
		if r, err := DecodeRecheck(json.RawMessage(raw)); err == nil {
			t.Errorf("DecodeRecheck(%q) = %+v, want an error", raw, r)
		}
	}
}
