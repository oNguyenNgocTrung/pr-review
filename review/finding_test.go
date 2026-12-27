package review

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func gateRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := "class A\n    user.update!(role:   params[:role])\nend\n"
	if err := os.WriteFile(filepath.Join(root, "app", "a.rb"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func ok() Finding {
	return Finding{ID: "role-mass-assign", Severity: "P1", Kind: "bug", Title: "t", Path: "app/a.rb", Line: 1,
		Problem: "p", Breaks: "b", Fix: "f", Reach: "POST /users -> UsersController#update",
		Evidence: []Evidence{{Path: "app/a.rb", Line: 1, Quote: "user.update!(role: params[:role])"}}}
}

func TestGateKeeps(t *testing.T) {
	root := gateRoot(t)
	kept, dropped := Gate(Data{Findings: []Finding{ok()}}, root)
	if len(kept) != 1 || len(dropped) != 0 {
		t.Fatalf("kept=%d dropped=%+v, want 1 kept and none dropped", len(kept), dropped)
	}
	if kept[0].ID != "role-mass-assign" {
		t.Errorf("kept the wrong finding: %+v", kept[0])
	}
}

func TestGateDrops(t *testing.T) {
	cases := map[string]struct {
		mutate func(*Finding)
		want   string
	}{
		"no evidence":            {func(f *Finding) { f.Evidence = nil }, "no evidence"},
		"empty breaks":           {func(f *Finding) { f.Breaks = " " }, "empty breaks"},
		"empty reach":            {func(f *Finding) { f.Reach = "" }, "empty reach"},
		"bad severity":           {func(f *Finding) { f.Severity = "critical" }, "bad severity"},
		"quote too short":        {func(f *Finding) { f.Evidence[0].Quote = "role:" }, "quote too short"},
		"quote not in file":      {func(f *Finding) { f.Evidence[0].Quote = "user.destroy!(everything)" }, "quote not found in app/a.rb"},
		"evidence file missing":  {func(f *Finding) { f.Evidence[0].Path = "app/nope.rb" }, "evidence file missing: app/nope.rb"},
		"evidence path escapes":  {func(f *Finding) { f.Evidence[0].Path = "../../etc/hosts" }, "evidence path escapes the workspace: ../../etc/hosts"},
		"evidence path absolute": {func(f *Finding) { f.Evidence[0].Path = "/etc/hosts" }, "evidence path escapes the workspace: /etc/hosts"},
		"finding path escapes":   {func(f *Finding) { f.Path = "../x" }, "finding path escapes the workspace: ../x"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root := gateRoot(t)
			f := ok()
			c.mutate(&f)
			kept, dropped := Gate(Data{Findings: []Finding{f}}, root)
			if len(kept) != 0 {
				t.Fatalf("kept = %+v, want none", kept)
			}
			if len(dropped) != 1 {
				t.Fatalf("dropped = %+v, want exactly 1", dropped)
			}
			if want := "evidence gate: " + c.want; !strings.HasPrefix(dropped[0].Reason, want) {
				t.Errorf("reason = %q, want it to start with %q", dropped[0].Reason, want)
			}
			u := dropped[0]
			if u.ID != f.ID || u.Severity != f.Severity || u.Title != f.Title || u.Path != f.Path || u.Line != f.Line || u.Claim != f.Problem {
				t.Errorf("Unverified does not carry the Finding's fields: %+v", u)
			}
		})
	}
}

// Context files (pr.json holds the PR body, diff.patch removed lines) and the
// git directory are not repository code: a quote from them proves nothing.
func TestGateDropsNonCodePaths(t *testing.T) {
	root := gateRoot(t)
	for _, rel := range []string{".pr-review/pr.json", ".pr-review/diff.patch", ".git/HEAD"} {
		writeFixtureFile(t, root, rel, "user.update!(role: params[:role])\n")
	}
	cases := map[string]struct {
		mutate func(*Finding)
		want   string
	}{
		"evidence in pr.json":    {func(f *Finding) { f.Evidence[0].Path = ".pr-review/pr.json" }, "evidence path is not repository code: .pr-review/pr.json"},
		"evidence in diff.patch": {func(f *Finding) { f.Evidence[0].Path = ".pr-review/diff.patch" }, "evidence path is not repository code: .pr-review/diff.patch"},
		"evidence in .git":       {func(f *Finding) { f.Evidence[0].Path = ".git/HEAD" }, "evidence path is not repository code: .git/HEAD"},
		"evidence case variant":  {func(f *Finding) { f.Evidence[0].Path = ".PR-Review/pr.json" }, "evidence path is not repository code: .PR-Review/pr.json"},
		"second evidence in context": {func(f *Finding) {
			f.Evidence = append(f.Evidence, Evidence{Path: ".pr-review/pr.json", Line: 1, Quote: "user.update!(role: params[:role])"})
		}, "evidence path is not repository code: .pr-review/pr.json"},
		"evidence via ./":         {func(f *Finding) { f.Evidence[0].Path = "./.pr-review/pr.json" }, "evidence path is not repository code: ./.pr-review/pr.json"},
		"evidence via dot-dot":    {func(f *Finding) { f.Evidence[0].Path = "app/../.git/HEAD" }, "evidence path is not repository code: app/../.git/HEAD"},
		"finding path in context": {func(f *Finding) { f.Path = ".pr-review/diff.patch" }, "finding path is not repository code: .pr-review/diff.patch"},
		"finding path in .git":    {func(f *Finding) { f.Path = ".GIT/config" }, "finding path is not repository code: .GIT/config"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := ok()
			c.mutate(&f)
			kept, dropped := Gate(Data{Findings: []Finding{f}}, root)
			if len(kept) != 0 || len(dropped) != 1 {
				t.Fatalf("kept=%+v dropped=%+v, want 1 dropped", kept, dropped)
			}
			if want := "evidence gate: " + c.want; dropped[0].Reason != want {
				t.Errorf("reason = %q, want %q", dropped[0].Reason, want)
			}
		})
	}
	// A path that only starts with the same letters is repository code.
	writeFixtureFile(t, root, ".pr-reviewer/a.rb", "user.update!(role: params[:role])\n")
	f := ok()
	f.Path, f.Evidence[0].Path = ".pr-reviewer/a.rb", ".pr-reviewer/a.rb"
	if kept, dropped := Gate(Data{Findings: []Finding{f}}, root); len(kept) != 1 {
		t.Errorf(".pr-reviewer/a.rb dropped: %+v", dropped)
	}
}

// Beside a real quote, one that is too short is set aside, but only when it
// has no other fault.
func TestGateShortQuotes(t *testing.T) {
	root := gateRoot(t)
	writeFixtureFile(t, root, ".git/HEAD", "end\n")
	at := func(path, quote string) Evidence { return Evidence{Path: path, Line: 3, Quote: quote} }
	valid, short := ok().Evidence[0], at("app/a.rb", "end")
	cases := map[string]struct {
		evidence []Evidence
		want     string // the reason; "" when the Finding is kept
	}{
		"one short":              {[]Evidence{short}, "quote too short"},
		"several short":          {[]Evidence{short, at("app/a.rb", "class A"), at("app/a.rb", "")}, "quote too short"},
		"8 characters":           {[]Evidence{at("app/a.rb", "(role: pa")}, ""},
		"7 characters":           {[]Evidence{at("app/a.rb", "(role: p")}, "quote too short"},
		"short not in file":      {[]Evidence{valid, at("app/a.rb", "fi")}, "quote not found in app/a.rb"},
		"short, file missing":    {[]Evidence{valid, at("app/nope.rb", "end")}, "evidence file missing: app/nope.rb"},
		"short, outside":         {[]Evidence{valid, at("../a.rb", "end")}, "evidence path escapes the workspace: ../a.rb"},
		"short, not code":        {[]Evidence{valid, at(".git/HEAD", "end")}, "evidence path is not repository code: .git/HEAD"},
		"empty, file missing":    {[]Evidence{valid, at("app/nope.rb", "")}, "evidence file missing: app/nope.rb"},
		"long not in file":       {[]Evidence{valid, short, at("app/a.rb", quoteMissing)}, "quote not found in app/a.rb"},
		"only short, one absent": {[]Evidence{short, at("app/a.rb", "fi")}, "quote not found in app/a.rb"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := ok()
			f.Evidence = c.evidence
			kept, dropped := Gate(Data{Findings: []Finding{f}}, root)
			if c.want == "" {
				if len(kept) != 1 || len(dropped) != 0 {
					t.Fatalf("kept=%+v dropped=%+v, want it kept", kept, dropped)
				}
				return
			}
			if len(kept) != 0 || len(dropped) != 1 {
				t.Fatalf("kept=%+v dropped=%+v, want it dropped", kept, dropped)
			}
			if want := "evidence gate: " + c.want; dropped[0].Reason != want {
				t.Errorf("reason = %q, want %q", dropped[0].Reason, want)
			}
		})
	}
}

// The quote of the Finding's own line may be the one set aside.
func TestGateShortQuoteOfOwnLine(t *testing.T) {
	f := ok()
	f.Line = 3
	valid := Evidence{Path: "app/a.rb", Line: 2, Quote: quoteHere}
	f.Evidence = []Evidence{{Path: "app/a.rb", Line: 3, Quote: "end"}, valid}
	given := slices.Clone(f.Evidence)
	kept, dropped := Gate(Data{Findings: []Finding{f}}, gateRoot(t))
	if len(kept) != 1 || len(dropped) != 0 {
		t.Fatalf("kept=%+v dropped=%+v, want it kept", kept, dropped)
	}
	if kept[0].Line != 3 || !slices.Equal(kept[0].Evidence, []Evidence{valid}) {
		t.Errorf("kept = %+v, want line 3 with only the valid quote", kept[0])
	}
	if !slices.Equal(f.Evidence, given) {
		t.Errorf("the Evidence given was changed: %+v", f.Evidence)
	}
}

func TestGateDropsEmptyID(t *testing.T) {
	root := gateRoot(t)
	a, b := ok(), ok()
	a.ID, b.ID = "", "  "
	b.Path = "app/b.rb"
	kept, dropped := Gate(Data{Findings: []Finding{a, b}}, root)
	if len(kept) != 0 || len(dropped) != 2 {
		t.Fatalf("kept=%+v dropped=%+v, want both dropped", kept, dropped)
	}
	for _, d := range dropped {
		if d.Reason != "evidence gate: empty id" {
			t.Errorf("reason = %q, want \"evidence gate: empty id\" (before the duplicate check)", d.Reason)
		}
	}
}

func TestGateDropsLargeEvidenceFile(t *testing.T) {
	root := gateRoot(t)
	big := strings.Repeat("x", 2*1024*1024+1)
	if err := os.WriteFile(filepath.Join(root, "app", "big.rb"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	f := ok()
	f.Evidence[0].Path = "app/big.rb"
	kept, dropped := Gate(Data{Findings: []Finding{f}}, root)
	if len(kept) != 0 || len(dropped) != 1 || dropped[0].Reason != "evidence gate: evidence file too large: app/big.rb" {
		t.Fatalf("kept=%v dropped=%+v", kept, dropped)
	}
}

func TestGateSymlinkEscape(t *testing.T) {
	root := gateRoot(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "hosts"), []byte("127.0.0.1 localhost.example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	f := ok()
	f.Evidence[0] = Evidence{Path: "link/hosts", Line: 1, Quote: "127.0.0.1 localhost.example"}
	kept, dropped := Gate(Data{Findings: []Finding{f}}, root)
	if len(kept) != 0 || len(dropped) != 1 {
		t.Fatalf("kept=%v dropped=%+v", kept, dropped)
	}
	if dropped[0].Reason != "evidence gate: evidence path escapes the workspace: link/hosts" {
		t.Errorf("reason = %q", dropped[0].Reason)
	}
}

func TestGateDedupAndOrder(t *testing.T) {
	root := gateRoot(t)
	mk := func(id, sev, path string, line int) Finding {
		f := ok()
		f.ID, f.Severity, f.Path, f.Line = id, sev, path, line
		return f
	}
	d := Data{
		Findings: []Finding{
			mk("c", "P2", "b.rb", 5),
			mk("a", "P0", "z.rb", 1),
			mk("b", "P1", "a.rb", 9),
			mk("a", "P0", "y.rb", 2),
		},
		Rejected: []Rejected{{Title: "agent's own", Reason: "x"}},
	}
	kept, dropped := Gate(d, root)
	if len(kept) != 3 {
		t.Fatalf("kept = %+v", kept)
	}
	want := []string{"z.rb:1", "a.rb:9", "b.rb:5"}
	for i, k := range kept {
		if got := k.Path + ":" + strconv.Itoa(k.Line); got != want[i] {
			t.Errorf("kept[%d] = %s, want %s", i, got, want[i])
		}
	}
	if len(dropped) != 1 || dropped[0].Reason != "evidence gate: duplicate id" || dropped[0].Path != "y.rb" {
		t.Fatalf("dropped = %+v, want one duplicate id (d.Rejected and d.Unverified must not be merged)", dropped)
	}
}

func TestDecode(t *testing.T) {
	d, err := Decode(json.RawMessage(`{"summary":"s","findings":[{"id":"x","severity":"P0","evidence":[{"path":"a","line":2,"quote":"q"}]}],"pre_existing":[{"title":"t","note":"n"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if d.Summary != "s" || len(d.Findings) != 1 || d.Findings[0].Evidence[0].Line != 2 || len(d.PreExisting) != 1 {
		t.Errorf("decoded = %+v", d)
	}
	for _, raw := range []string{`null`, `{}`} {
		d, err := Decode(json.RawMessage(raw))
		if err != nil || len(d.Findings) != 0 || d.Summary != "" {
			t.Errorf("Decode(%s) = %+v, %v; want empty and no error", raw, d, err)
		}
	}
	if _, err := Decode(json.RawMessage(`{"findings":`)); err == nil {
		t.Error("broken JSON: want error")
	}
}
