package review

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func fileDiff(path string, hunks, linesPerHunk int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\nindex 111..222 100644\n--- a/%s\n+++ b/%s\n", path, path, path, path)
	for h := 0; h < hunks; h++ {
		fmt.Fprintf(&b, "@@ -%d,0 +%d,%d @@\n", h*100+1, h*100+1, linesPerHunk)
		for l := 0; l < linesPerHunk; l++ {
			fmt.Fprintf(&b, "+%s hunk %d line %d\n", path, h, l)
		}
	}
	return b.String()
}

// bodyLines are the lines of the parts without the repeated headers.
func bodyLines(groups []diffChunkGroup) []string {
	var out []string
	for _, g := range groups {
		for _, l := range strings.Split(strings.TrimSuffix(string(g.text), "\n"), "\n") {
			if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") || strings.HasPrefix(l, "@@") {
				out = append(out, l)
			}
		}
	}
	return out
}

func TestSplitDiffKeepsEveryLineOnce(t *testing.T) {
	diff := fileDiff("a.go", 2, 5) + fileDiff("big.go", 6, 40) + fileDiff("one_hunk.go", 1, 300) + fileDiff("z.go", 1, 3)
	groups := splitDiff([]byte(diff), 4000, 50, nil)
	var want []string
	for _, l := range strings.Split(strings.TrimSuffix(diff, "\n"), "\n") {
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") || strings.HasPrefix(l, "@@") {
			want = append(want, l)
		}
	}
	if got := bodyLines(groups); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines differ: got %d, want %d", len(got), len(want))
	}
	for i, g := range groups {
		if n := bytes.Count(g.text, []byte("\n")); n != g.lines || n > 50 || len(g.text) > 4000 {
			t.Errorf("part %d: %d lines (recorded %d), %d bytes", i, n, g.lines, len(g.text))
		}
		if len(g.paths) == 0 {
			t.Errorf("part %d names no path", i)
		}
	}
	// A cut file's later pieces repeat its header.
	n := 0
	for _, g := range groups {
		if bytes.Contains(g.text, []byte("+++ b/one_hunk.go\n(continued)\n")) {
			n++
		}
	}
	if n < 5 {
		t.Errorf("one_hunk.go: %d continued pieces, want at least 5", n)
	}
}

func TestSplitDiffSmallDiffIsOnePart(t *testing.T) {
	diff := fileDiff("a.go", 1, 3) + fileDiff("b.go", 1, 3)
	groups := splitDiff([]byte(diff), maxPartBytes, maxPartLines, nil)
	if len(groups) != 1 || string(groups[0].text) != diff || strings.Join(groups[0].paths, ",") != "a.go,b.go" {
		t.Fatalf("got %d parts, paths %v", len(groups), groups[0].paths)
	}
	if got := splitDiff([]byte(diff), maxPartBytes, maxPartLines, map[string]bool{"a.go": true}); len(got) != 1 || strings.Join(got[0].paths, ",") != "b.go" {
		t.Fatalf("skip a.go: %d parts", len(got))
	}
	if got := splitDiff(nil, maxPartBytes, maxPartLines, nil); len(got) != 0 {
		t.Fatalf("empty diff: %d parts", len(got))
	}
}

func TestSplitDiffLongLineAndPaths(t *testing.T) {
	long := "diff --git a/min.js b/min.js\n--- a/min.js\n+++ b/min.js\n@@ -1 +1 @@\n+" + strings.Repeat("Q", 9000) + "\n+tail\n"
	deleted := "diff --git a/old name.rb b/old name.rb\ndeleted file mode 100644\n--- a/old name.rb\t\n+++ /dev/null\n@@ -1 +0,0 @@\n-gone\n"
	renamed := "diff --git a/p.go b/q.go\nsimilarity index 100%\nrename from p.go\nrename to q.go\n"
	groups := splitDiff([]byte(long+deleted+renamed), 4000, 50, nil)
	var paths []string
	total := 0
	for _, g := range groups {
		paths = append(paths, g.paths...)
		total += strings.Count(string(g.text), "Q")
	}
	if total != 9000 {
		t.Errorf("long line: %d of 9000 bytes kept", total)
	}
	if got := strings.Join(paths, "|"); !strings.Contains(got, "old name.rb") || !strings.Contains(got, "q.go") || !strings.Contains(got, "min.js") {
		t.Errorf("paths = %q", got)
	}
}

func TestPartReads(t *testing.T) {
	ws := t.TempDir()
	parts := []DiffPart{{File: "diff/001.patch", Lines: 100}, {File: "diff/002.patch", Lines: 100}, {File: "diff/003.patch", Lines: 100}, {File: "diff/004.patch", Lines: 100}}
	p := newPartReads(ws, parts)
	abs := func(n int) string { return filepath.Join(ws, ContextDir, "diff", fmt.Sprintf("%03d.patch", n)) }
	use := func(id, path string, extra string) {
		p.observe(json.RawMessage(fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"text","text":"x"},{"type":"tool_use","id":%q,"name":"Read","input":{"file_path":%q%s}}]}}`, id, path, extra)))
	}
	result := func(id string, isErr bool) {
		p.observe(json.RawMessage(fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":%q,"is_error":%v,"content":"..."}]}}`, id, isErr)))
	}
	use("a", abs(1), "")
	result("a", false)
	use("b", abs(2), `,"limit":20`) // a peek is not a read
	result("b", false)
	use("c", abs(3), "")
	result("c", true)                                                 // refused
	use("d", ".pr-review/diff/004.patch", `,"offset":1,"limit":2000`) // relative to the Workspace
	result("d", false)
	use("e", filepath.Join(ws, ContextDir, "diff.patch"), "")
	result("e", false)
	p.observe(json.RawMessage(`{"type":"user","message":{"content":"plain"}}`))
	p.observe(json.RawMessage(`not json`))
	if got := fmt.Sprint(p.unread()); got != "[1 2]" {
		t.Fatalf("unread = %s, want [1 2]", got)
	}
}

func TestUnreadPartsLine(t *testing.T) {
	if got := unreadPartsLine(nil, 3); got != "" {
		t.Fatalf("got %q", got)
	}
	got := unreadPartsLine([]DiffPart{{File: "diff/002.patch", Paths: []string{"a.go", "b.go"}}, {File: "diff/003.patch", Paths: []string{"b.go"}}}, 3)
	want := "\n- Diff not read by the reviewer (2 of 3 parts, 2 files): `a.go`, `b.go`"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
