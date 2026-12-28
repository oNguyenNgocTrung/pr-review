package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
	"github.com/oNguyenNgocTrung/pr-review/review"
)

// pushElsewhere pushes a commit that leaves app/a.rb as it is.
func (f *pullRequest7) pushElsewhere(t *testing.T) {
	t.Helper()
	f.pushChange(t, func(src string) {
		file := filepath.Join(src, "app", "b.rb")
		text, _ := os.ReadFile(file) // absent the first time
		if err := os.WriteFile(file, append(text, "puts 'elsewhere'\n"...), 0o644); err != nil {
			t.Fatal(err)
		}
	})
}

// posts runs the command with -post, and returns what it printed, the Review it
// posted and how many Findings it rechecked.
func (f *pullRequest7) posts(t *testing.T) (out, posted string, rechecked int) {
	t.Helper()
	before := 0
	if len(f.reviews()) > 0 {
		before = len(testutil.ReadCalls(t, f.record))
	}
	code, out := command("run", pr7URL, "-quiet", "-post")
	if code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	for _, c := range testutil.ReadCalls(t, f.record)[before:] {
		rechecked += rechecks(c.Args)
	}
	return out, last(f.reviews()), rechecked
}

// What a Round held back is not known to the next one, which raises it once its
// file changes.
func TestHeldBackFindingIsRaisedOnceItsFileChanges(t *testing.T) {
	f := discussed(t)
	f.hunts(t, nil)
	out, _, _ := f.posts(t)
	wants(t, "output 1", out, "\nheld back 0 small findings")

	f.pushElsewhere(t)
	f.hunts(t, []problem{{"no-newline", "P2", "No newline", 1}})
	out, posted, _ := f.posts(t)
	wants(t, "output 2", out, "\nheld back 1 small findings", "\nfindings  0 open")
	wants(t, "Review 2", posted, "Held back: 1.", "- **P2** No newline (`app/a.rb:1`)")
	if len(f.inline) != 0 {
		t.Errorf("inline comments %q, want none", f.inline)
	}

	f.push(t) // app/a.rb
	out, posted, rechecked := f.posts(t)
	wants(t, "output 3", out, "\nheld back 0 small findings", "\nfindings  1 open")
	wants(t, "Review 3", posted, "1. **P2** No newline (`app/a.rb:1`)")
	lacks(t, "Review 3", posted, "Held back", "open since")
	if rechecked != 0 || len(f.inline) != 1 {
		t.Errorf("%d rechecks, %d inline comments; want none and one", rechecked, len(f.inline))
	}
}

// A record written before a Round recorded its commit is read, and the next Round
// holds nothing back.
func TestRecordFromBeforeHeldBack(t *testing.T) {
	f := discussed(t)
	f.push(t) // app/a.rb has a second line now
	f.hunts(t, []problem{{"wrong-page", "P1", "Wrong page", 1}})
	f.posts(t)
	files, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".pr-review", "out", "*-r1.posted.json"))
	if len(files) != 1 {
		t.Fatalf("%q, want one record", files)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(readFile(t, files[0])), &v); err != nil {
		t.Fatal(err)
	}
	record := v["record"].(map[string]any)
	if record["commit"] == nil {
		t.Errorf("the record has no commit: %v", record)
	}
	delete(record, "commit")
	delete(record, "held_back")
	delete(record["open"].([]any)[0].(map[string]any), "places")
	b, _ := json.Marshal(v)
	if err := os.WriteFile(files[0], b, 0o644); err != nil {
		t.Fatal(err)
	}

	f.pushElsewhere(t)
	f.hunts(t, []problem{{"no-newline", "P2", "No newline", 2}}, rechecked("open", "still"))
	out, posted, rechecks := f.posts(t)
	wants(t, "Review 2", posted, "Wrong page (`app/a.rb:1`) (open since round 1)", "2. **P2** No newline")
	wants(t, "output 2", out, "\nheld back 0 small findings")
	if rechecks != 1 || strings.Contains(out, "\nwarning") {
		t.Errorf("%d rechecks, want 1 and no warning:\n%s", rechecks, out)
	}
}

// The built command posts two Rounds; the second holds back a P2 in the file that
// did not change.
func TestHeldBackAgainstTheFakes(t *testing.T) {
	dir := t.TempDir()
	startFakes(t, dir, &strings.Builder{})
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "pull-request", "app", name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	post := func() string {
		t.Helper()
		code, out := wrapped(t, dir, "run", pr7URL, "-post")
		if code != 0 {
			t.Fatalf("code %d:\n%s", code, out)
		}
		return out
	}
	write("quiet.rb", "puts 'quiet page'\nputs 'quiet foot'\n")
	post()

	write("b.rb", "puts 'page b'\n")
	places := []review.Place{{Path: "app/quiet.rb", Line: 2}}
	writeAnswer(t, filepath.Join(dir, "answers"), "hunt.json", review.Hunt{Language: "English", Summary: "Prints pages.",
		Candidates: []review.Candidate{{ID: "no-title", Severity: "P2", Kind: "bug", Title: "No title", Path: "app/quiet.rb", Line: 1, Claim: "claim", Places: places}}})
	writeAnswer(t, filepath.Join(dir, "answers"), "verify-1.json", review.Verdict{Verdict: "confirmed", Severity: "P2", Reason: "r", Problem: "It has no title.",
		Breaks: "Readers miss it.", Fix: "Add one.", Reach: "GET /", Evidence: []review.Evidence{{Path: "app/quiet.rb", Line: 1, Quote: "puts 'quiet page'"}},
		Path: "app/quiet.rb", Line: 1, Places: places})
	out := post()
	wants(t, "output 2", out, "\nfindings  1 open (P0 0, P1 1, P2 0)", "\nheld back 1 small findings in files unchanged since the last posted round\n",
		"\nposted    round 2 as me: ")
	posted := readFile(t, filepath.Join(dir, "posted", "review-2.md"))
	wants(t, "Review 2", posted, "Merge Gate closed: 0 P0, 1 P1 open. Held back: 1.", "<details><summary>Held back</summary>",
		"\n- **P2** No title (`app/quiet.rb:1`)\n  Also at: `app/quiet.rb:2`\n")
	lacks(t, "Review 2", posted, "---- inline comment")
}
