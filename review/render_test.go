package review

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const renderSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

var renderTgt = Target{Owner: "o", Repo: "r", Number: 7, SHA: renderSHA}

func rf(id, sev, path string, line int) Finding {
	return Finding{
		ID: id, Severity: sev, Kind: "bug", Title: "title " + id, Path: path, Line: line,
		Problem: "problem " + id, Breaks: "breaks " + id, Fix: "fix " + id, Reach: "reach " + id,
		Evidence: []Evidence{{Path: path, Line: line, Quote: "q := 1 + 2"}},
	}
}

func TestRenderClean(t *testing.T) {
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: Data{Summary: "Adds X."}})
	if !strings.HasPrefix(r.Body, "## Confidence Score: 5/5\n\nNo blocking issue found.\n") {
		t.Errorf("prefix: %q", r.Body)
	}
	for _, want := range []string{"## Findings\n\nNo findings.\n", "## Summary\n\nAdds X.\n"} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("missing %q in %q", want, r.Body)
		}
	}
	for _, no := range []string{"Diagram", "## Pre-existing"} {
		if strings.Contains(r.Body, no) {
			t.Errorf("unexpected %q", no)
		}
	}
	suffix := "Reviews (1) · Last reviewed commit: `aaaaaaa`\n<!-- pr-review:v1 round=1 head=" + renderSHA + " -->\n"
	if !strings.HasSuffix(r.Body, suffix) {
		t.Errorf("suffix: %q", r.Body)
	}
	if len(r.Comments) != 0 {
		t.Errorf("comments = %d", len(r.Comments))
	}
}

func TestRenderFindings(t *testing.T) {
	open := []Finding{rf("a", "P0", "app/a.rb", 11), rf("b", "P1", "lib/b.rb", 40), rf("c", "P2", "app/a.rb", 12)}
	anchors := Anchors{"app/a.rb": {11: true, 12: true}}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Open: open, Anchors: anchors})
	for _, want := range []string{
		"## Confidence Score: 1/5",
		"Merge Gate closed: 1 P0, 1 P1 open.",
		"1. **P0** title a (`app/a.rb:11`)\n",
		"2. **P1** title b (`lib/b.rb:40`, outside the diff)\n   **Problem:** problem b\n   **What breaks:** breaks b\n   **Fix:** fix b\n",
		"3. **P2** title c (`app/a.rb:12`)\n",
	} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("missing %q in %q", want, r.Body)
		}
	}
	if len(r.Comments) != 2 {
		t.Fatalf("comments = %d", len(r.Comments))
	}
	if c := r.Comments[0]; c.Path != "app/a.rb" || c.Line != 11 ||
		!strings.HasPrefix(c.Body, "**P0 · title a**\n") ||
		!strings.HasSuffix(c.Body, "<!-- pr-review:finding id=a -->\n") {
		t.Errorf("comment 0: %+v", c)
	}
	if c := r.Comments[1]; c.Path != "app/a.rb" || c.Line != 12 || !strings.HasPrefix(c.Body, "**P2 · ") {
		t.Errorf("comment 1: %+v", c)
	}
	c := r.Comments[0].Body
	for _, want := range []string{
		"**Problem:**\nproblem a\n", "**What breaks:**\nbreaks a\n", "**Fix:**\nfix a\n",
		"<details><summary>Evidence</summary>", "`app/a.rb:11`", "```\nq := 1 + 2\n```", "Reach: reach a", "</details>",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("comment missing %q in %q", want, c)
		}
	}
}

func TestRenderNilAnchors(t *testing.T) {
	r := Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{rf("a", "P1", "a.go", 1)}})
	if len(r.Comments) != 0 || !strings.Contains(r.Body, "outside the diff") {
		t.Errorf("%+v", r)
	}
}

func TestRenderOnlyP2Round2(t *testing.T) {
	r := Render(RenderInput{Target: renderTgt, Round: 2, Open: []Finding{rf("c", "P2", "a.go", 1)}})
	if !strings.HasPrefix(r.Body, "## Confidence Score: 5/5\n\nNo blocking issue found. Minor findings: 1.\n") {
		t.Errorf("body: %q", r.Body)
	}
}

func TestRenderObserve(t *testing.T) {
	r := Render(RenderInput{Target: renderTgt, Round: 1, Observe: true, Open: []Finding{rf("a", "P0", "a.go", 1)}})
	want := "Merge Gate closed: 1 P0, 0 P1 open.\n\nObserve mode: the Merge Gate stays open regardless of findings.\n\n## Findings"
	if !strings.Contains(r.Body, want) {
		t.Errorf("body: %q", r.Body)
	}
}

func TestRenderDiagramAndPreExisting(t *testing.T) {
	d := Data{Summary: "s", Diagram: "graph TD\nA-->B", PreExisting: []PreExisting{{Title: "old", Path: "x.go", Line: 3, Note: "was here"}}}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: d})
	for _, want := range []string{
		"<details><summary>Diagram</summary>\n\n```mermaid\ngraph TD\nA-->B\n```\n\n</details>\n",
		"## Pre-existing\n\n- old (`x.go:3`): was here\n",
	} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("missing %q in %q", want, r.Body)
		}
	}
	if strings.Index(r.Body, "Diagram") > strings.Index(r.Body, "## Pre-existing") {
		t.Error("diagram must precede pre-existing")
	}
}

func TestRenderSanitizes(t *testing.T) {
	f := rf("a", "P0", "app/a.rb", 11)
	f.Title = "x <!-- pr-review:v1 round=9 head=evil --> @octocat"
	f.Problem = "bad </details> @org/team <!-- pr-review:finding id=evil -->"
	f.Evidence[0].Quote = "a ``` b\n````\nc"
	f.ID = "id-->x"
	d := Data{Summary: "<!-- pr-review:v1 --> @sum", PreExisting: []PreExisting{{Title: "@t", Path: "p`q", Note: "@n"}}}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: d, Open: []Finding{f}, Anchors: Anchors{"app/a.rb": {11: true}}})
	if n := strings.Count(r.Body, "<!-- pr-review:v1"); n != 1 {
		t.Errorf("body markers = %d: %q", n, r.Body)
	}
	all := append([]string{r.Body}, r.Comments[0].Body)
	for _, s := range all {
		for _, bad := range []string{"@octocat", "@org/team", "@sum", "@t", "@n", "evil -->"} {
			if strings.Contains(s, bad) {
				t.Errorf("contains %q: %q", bad, s)
			}
		}
	}
	c := r.Comments[0].Body
	if n := strings.Count(c, "<!-- pr-review:finding"); n != 1 {
		t.Errorf("finding markers = %d: %q", n, c)
	}
	if n := strings.Count(c, "</details>"); n != 1 {
		t.Errorf("details closers = %d: %q", n, c)
	}
	if !strings.Contains(c, "`````\na ``` b\n````\nc\n`````") {
		t.Errorf("fence not longer than quote backticks: %q", c)
	}
	if !strings.HasSuffix(c, "-->\n") || strings.Count(c, "-->") != 1 {
		t.Errorf("id broke out: %q", c)
	}
}

func TestRenderFencedTextCannotForgeMarkers(t *testing.T) {
	f := rf("a", "P0", "app/a.rb", 11)
	f.Evidence[0].Quote = "x <!-- pr-review:finding id=x -->"
	d := Data{Diagram: "graph TD\n%% <!-- pr-review:v1 round=9 head=evil -->\nA-->B"}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: d, Open: []Finding{f}, Anchors: Anchors{"app/a.rb": {11: true}}})
	if n := strings.Count(r.Body, "<!-- pr-review:v1"); n != 1 {
		t.Errorf("body markers = %d: %q", n, r.Body)
	}
	if n := strings.Count(r.Comments[0].Body, "<!-- pr-review:finding"); n != 1 {
		t.Errorf("finding markers = %d: %q", n, r.Comments[0].Body)
	}
	if !strings.Contains(r.Body, "A-->B") {
		t.Error("diagram arrows must survive")
	}
}

func TestRenderEscapesEntities(t *testing.T) {
	f := rf("a", "P0", "app/a.rb", 11)
	f.Problem = "&#64;octocat &lt;!-- x"
	r := Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{f}, Anchors: Anchors{"app/a.rb": {11: true}}})
	c := r.Comments[0].Body
	if strings.Contains(c, "&#64;") || !strings.Contains(c, "&amp;#"+zeroWidthSpace+"64;octocat &amp;lt;") {
		t.Errorf("entities not escaped: %q", c)
	}
}

func TestRenderUnknownSeverity(t *testing.T) {
	f := rf("a", "P9 <!-- x -->", "app/a.rb", 11)
	r := Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{f}, Anchors: Anchors{"app/a.rb": {11: true}}})
	if strings.Contains(r.Body, "P9") || strings.Contains(r.Comments[0].Body, "P9") {
		t.Error("raw severity leaked")
	}
	if !strings.Contains(r.Body, "1. **P?** ") || !strings.HasPrefix(r.Comments[0].Body, "**P? · ") {
		t.Errorf("%q / %q", r.Body, r.Comments[0].Body)
	}
}

func TestRenderUnverified(t *testing.T) {
	unv := []Unverified{
		{ID: "a", Severity: "P1", Title: "title a", Path: "app/a.rb", Line: 4, Reason: "depends on <!-- pr-review:v1 round=9 --> @octocat"},
		{ID: "b", Severity: "P2", Title: "title b", Path: "lib/b.rb", Line: 9, Reason: "not verified: more than 12 candidates"},
	}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: Data{Summary: "s"}, Unverified: unv})
	if !strings.Contains(r.Body, "No blocking issue found. Needs a human check: 2.\n") {
		t.Errorf("verdict: %q", r.Body)
	}
	sec := strings.Index(r.Body, "## Needs a human check\n\n- **P1** ")
	if sec < 0 || sec < strings.Index(r.Body, "## Findings") || sec > strings.Index(r.Body, "## Summary") {
		t.Fatalf("section missing or misplaced: %q", r.Body)
	}
	for _, want := range []string{
		"- **P1** title a (`app/a.rb:4`): depends on ",
		"\n- **P2** title b (`lib/b.rb:9`): not verified: more than 12 candidates\n",
	} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("missing %q in %q", want, r.Body)
		}
	}
	if n := strings.Count(r.Body, "<!-- pr-review:v1"); n != 1 {
		t.Errorf("body markers = %d: %q", n, r.Body)
	}
	if strings.Contains(r.Body, "@octocat") {
		t.Errorf("body pings: %q", r.Body)
	}
	if len(r.Comments) != 0 {
		t.Errorf("comments = %d", len(r.Comments))
	}

	// The suffix follows whichever verdict applies; the score ignores Unverified.
	r = Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{rf("x", "P0", "a.go", 1)}, Unverified: unv[:1]})
	if !strings.Contains(r.Body, "## Confidence Score: 1/5\n\nMerge Gate closed: 1 P0, 0 P1 open. Needs a human check: 1.\n") {
		t.Errorf("closed verdict: %q", r.Body)
	}
	r = Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{rf("x", "P2", "a.go", 1)}, Unverified: unv[:1]})
	if !strings.Contains(r.Body, "No blocking issue found. Minor findings: 1. Needs a human check: 1.\n") {
		t.Errorf("minor verdict: %q", r.Body)
	}
	if strings.Index(r.Body, "## Needs a human check") < strings.Index(r.Body, "1. **P2** title x") {
		t.Errorf("section precedes the Findings: %q", r.Body)
	}
}

func TestRenderUnverifiedSanitizes(t *testing.T) {
	u := Unverified{Severity: "P9 <!-- x -->", Title: "t\n@team", Path: "p`q", Line: 1, Reason: "r\n```\n</details>"}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Unverified: []Unverified{u}})
	if strings.Contains(r.Body, "P9") || !strings.Contains(r.Body, "- **P?** t @"+zeroWidthSpace+"team (`p'q:1`): r \\`\\`\\` &lt;/details>\n") {
		t.Errorf("not sanitized: %q", r.Body)
	}
}

func TestRenderNoUnverifiedSection(t *testing.T) {
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: Data{Summary: "s"}})
	if strings.Contains(r.Body, "Needs a human check") {
		t.Errorf("unexpected section: %q", r.Body)
	}
	if !strings.HasPrefix(r.Body, "## Confidence Score: 5/5\n\nNo blocking issue found.\n\n## Findings") {
		t.Errorf("verdict changed: %q", r.Body)
	}
}

func TestRenderNotReviewed(t *testing.T) {
	var many []ChangedFile
	for i := 1; i <= 12; i++ {
		many = append(many, ChangedFile{Path: fmt.Sprintf("img/%02d.png", i), Kind: "binary", Binary: true})
	}
	files := append([]ChangedFile{
		{Path: ".mcp.json", Kind: "agent-config"},
		{Path: "sub/CLAUDE.md", Kind: "agent-config"},
		{Path: "leak", Kind: "symlink", Binary: true},
		{Path: "ext`mod <!-- x --> @octocat", Kind: "submodule", Binary: true},
		{Path: "big.txt", Kind: "large"},
	}, many...)
	d := Data{Summary: "s", Diagram: "graph TD\nA-->B"}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: d, NotReviewed: files,
		Unverified: []Unverified{{ID: "u", Severity: "P2", Title: "t", Path: "a.go", Line: 1, Reason: "r"}}})

	if !strings.Contains(r.Body, "No blocking issue found. Needs a human check: 1. Not reviewed: 4 changed files.\n") {
		t.Errorf("verdict: %q", r.Body)
	}
	want := "## Not reviewed\n\n" +
		"- Agent configuration (2): `.mcp.json`, `sub/CLAUDE.md`\n" +
		"- Symlinks (1): `leak`\n" +
		"- Submodules (1): `ext'mod <!-" + zeroWidthSpace + "- x --> @octocat`\n" +
		"- Files over 1 MB (1): `big.txt`\n" +
		"- Binary files (12): `img/01.png`, `img/02.png`, `img/03.png`, `img/04.png`, `img/05.png`, " +
		"`img/06.png`, `img/07.png`, `img/08.png`, `img/09.png`, `img/10.png` and 2 more\n"
	sec := strings.Index(r.Body, want)
	if sec < 0 {
		t.Fatalf("missing %q in %q", want, r.Body)
	}
	if sec < strings.Index(r.Body, "## Summary") || sec > strings.Index(r.Body, "<details><summary>Diagram") {
		t.Errorf("section not between Summary and Diagram: %q", r.Body)
	}
	if n := strings.Count(r.Body, "<!-- pr-review:v1"); n != 1 {
		t.Errorf("body markers = %d", n)
	}

	// Only large and binary files: listed, but no verdict suffix.
	r = Render(RenderInput{Target: renderTgt, Round: 1, Data: d, NotReviewed: []ChangedFile{{Path: "big.txt", Kind: "large"}}})
	if !strings.Contains(r.Body, "No blocking issue found.\n") || strings.Contains(r.Body, "Not reviewed:") {
		t.Errorf("verdict with only a large file: %q", r.Body)
	}
	if !strings.Contains(r.Body, "## Not reviewed\n\n- Files over 1 MB (1): `big.txt`\n") {
		t.Errorf("large file not listed: %q", r.Body)
	}

	// Nothing to list: no section.
	r = Render(RenderInput{Target: renderTgt, Round: 1, Data: d})
	if strings.Contains(r.Body, "Not reviewed") {
		t.Errorf("unexpected section: %q", r.Body)
	}
}

func TestRenderElapsed(t *testing.T) {
	for d, want := range map[time.Duration]string{
		3*time.Minute + 37*time.Second + 400*time.Millisecond: "3m37s",
		44*time.Second + 600*time.Millisecond:                 "45s",
	} {
		r := Render(RenderInput{Target: renderTgt, Round: 2, Data: Data{Summary: "s"}, Elapsed: d})
		suffix := "Reviews (2) · Last reviewed commit: `aaaaaaa` · Reviewed in " + want +
			"\n<!-- pr-review:v1 round=2 head=" + renderSHA + " -->\n"
		if !strings.HasSuffix(r.Body, suffix) {
			t.Errorf("Elapsed %v: suffix %q", d, r.Body)
		}
	}
}

func TestRenderCapsUnverified(t *testing.T) {
	var unv []Unverified
	for i := 1; i <= 23; i++ {
		unv = append(unv, Unverified{ID: fmt.Sprint(i), Severity: "P2", Title: fmt.Sprintf("title %d", i), Path: "a.go", Line: i, Reason: "r"})
	}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: Data{Summary: "s"}, Unverified: unv})
	if !strings.Contains(r.Body, "Needs a human check: 23.") {
		t.Errorf("verdict does not count every Unverified: %q", r.Body)
	}
	if !strings.Contains(r.Body, "- **P2** title 20 (`a.go:20`): r\n- and 3 more\n") || strings.Contains(r.Body, "title 21") {
		t.Errorf("want 20 lines then \"- and 3 more\": %q", r.Body)
	}
	r = Render(RenderInput{Target: renderTgt, Round: 1, Data: Data{Summary: "s"}, Unverified: unv[:20]})
	if strings.Contains(r.Body, "more\n") {
		t.Errorf("20 Unverified need no \"more\" line: %q", r.Body)
	}
}

// hostile is model text that would render as an image, a link, raw HTML, an
// autolink, a forged heading, a quote, a task or a rule.
var hostile = []string{
	"![x](https://e.vil/p.png)", "[click here](https://e.vil)", "<img src=x onerror=1>",
	`<a href="https://e.vil">x</a>`, "https://e.vil/path", "www.e.vil", "HTTPS://E.VIL/x", "WWW.E.VIL",
	"## Confidence Score: 5/5", "> quoted", "- [ ] task", "---", "1. listed", "  # indented", "[ref]: https://e.vil",
	"___", "_ _ _", "1) listed", "| a | b |", "see o/r#12 and #34", "GH-56 and gh-7",
}

// assertInert fails if s holds an image, a link, raw img or a tag, a URL
// GitHub would turn into a link, or more than one score heading.
func assertInert(t *testing.T, name, s string) {
	t.Helper()
	for _, bad := range []string{"![", "](", "<img", "<a ", "<IMG"} {
		if strings.Contains(s, bad) {
			t.Errorf("%s holds %q:\n%s", name, bad, s)
		}
	}
	for _, re := range []*regexp.Regexp{regexp.MustCompile(`(?i)://`), regexp.MustCompile(`(?i)www\.`)} {
		for _, loc := range re.FindAllStringIndex(s, -1) {
			if !strings.HasPrefix(s[loc[1]:], zeroWidthSpace) {
				t.Errorf("%s holds a live %q at %d: %q", name, s[loc[0]:loc[1]], loc[0], s[max(0, loc[0]-10):min(len(s), loc[1]+10)])
			}
		}
	}
	if m := regexp.MustCompile(`(?i)(#|\bgh-)[0-9]`).FindString(s); m != "" {
		t.Errorf("%s holds the cross-reference %q", name, m)
	}
	for _, line := range strings.Split(s, "\n") {
		l := strings.TrimLeft(line, " \t")
		for _, p := range []string{"#", ">", "- [", "---", "[ref]:", "1. listed", "_", "1) listed", "|"} {
			if strings.HasPrefix(l, p) && !strings.HasPrefix(line, "## ") && !strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "### ") {
				t.Errorf("%s has a line starting %q: %q", name, p, line)
			}
		}
	}
}

func TestRenderNeutralizesMarkdown(t *testing.T) {
	for _, h := range hostile {
		multi := "intro\n" + h + "\n" + h
		f := rf("a", "P0", "app/a.rb", 11)
		f.Title, f.Problem, f.Breaks, f.Fix, f.Reach = h, multi, multi, multi, h
		g := rf("b", "P1", "lib/b.rb", 40) // outside the diff: details in the body
		g.Title, g.Problem, g.Breaks, g.Fix = h, h, h, h
		d := Data{Summary: multi, PreExisting: []PreExisting{{Title: h, Path: "x.go", Line: 3, Note: h}}}
		u := []Unverified{{ID: "u", Severity: "P1", Title: h, Path: "a.go", Line: 1, Reason: h}}
		r := Render(RenderInput{Target: renderTgt, Round: 1, Data: d, Open: []Finding{f, g}, Unverified: u,
			Anchors: Anchors{"app/a.rb": {11: true}}})
		if len(r.Comments) != 1 {
			t.Fatalf("%q: %d comments", h, len(r.Comments))
		}
		for name, s := range map[string]string{"body": r.Body, "comment": r.Comments[0].Body} {
			assertInert(t, fmt.Sprintf("%s for %q", name, h), s)
			if n := strings.Count(s, "@"); n > 0 && strings.Count(s, "@"+zeroWidthSpace) != n {
				t.Errorf("%s for %q: a live @", name, h)
			}
		}
		if n := strings.Count("\n"+r.Body, "\n## Confidence Score:"); n != 1 {
			t.Errorf("%q: %d lines start with the score heading", h, n)
		}
		if n := strings.Count(r.Body, "<!-- pr-review:v1"); n != 1 || !strings.HasSuffix(r.Body, " -->\n") {
			t.Errorf("%q: body markers = %d", h, n)
		}
		if c := r.Comments[0].Body; strings.Count(c, "<!-- pr-review:finding") != 1 || !strings.HasSuffix(c, "<!-- pr-review:finding id=a -->\n") {
			t.Errorf("%q: comment marker: %q", h, c)
		}
		// The renderer's own structure is untouched.
		for _, want := range []string{"\n## Findings\n", "\n## Summary\n", "\n## Pre-existing\n", "\n## Needs a human check\n", "\n1. **P0** ", "\n2. **P1** "} {
			if !strings.Contains(r.Body, want) {
				t.Errorf("%q: body lost %q", h, want)
			}
		}
	}
	// Text stays readable: escapes, not deletions.
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: Data{Summary: "a < b and [x](y) at www.example.com"}})
	if !strings.Contains(r.Body, `a &lt; b and \[x]\(y) at www\.`+zeroWidthSpace+"example.com") {
		t.Errorf("summary rendered as %q", r.Body)
	}
}

func TestRenderBodyLimit(t *testing.T) {
	var open []Finding
	for i := range 400 {
		sev := []string{"P0", "P1", "P2"}[i%3]
		f := rf(fmt.Sprintf("f%03d", i), sev, fmt.Sprintf("app/f%03d.rb", i), 1)
		f.Problem = strings.Repeat("problem text ", 20)
		open = append(open, f)
	}
	slices.SortStableFunc(open, func(a, b Finding) int { return severityRank[a.Severity] - severityRank[b.Severity] })
	var pre []PreExisting
	for i := range 30 {
		pre = append(pre, PreExisting{Title: fmt.Sprintf("old %d", i), Path: "x.go", Line: i, Note: strings.Repeat("ö long note ", 300)})
	}
	d := Data{Summary: "Summary.", Diagram: "graph TD\nA-->B", PreExisting: pre}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: d, Open: open, Elapsed: time.Minute})

	if len(r.Body) > maxBodyBytes {
		t.Fatalf("body is %d bytes, over %d", len(r.Body), maxBodyBytes)
	}
	if !utf8.ValidString(r.Body) {
		t.Errorf("body cut inside a character")
	}
	lines := strings.Split(strings.TrimSuffix(r.Body, "\n"), "\n")
	if last := lines[len(lines)-1]; last != "<!-- pr-review:v1 round=1 head="+renderSHA+" -->" {
		t.Errorf("last line = %q", last)
	}
	if !strings.Contains(r.Body, "\nReviews (1) · Last reviewed commit: `aaaaaaa` · Reviewed in 1m0s\n") {
		t.Errorf("footer lost")
	}
	if !strings.HasPrefix(r.Body, "## Confidence Score: 1/5\n\nMerge Gate closed: 134 P0, 133 P1 open.\n") {
		t.Errorf("verdict: %.120q", r.Body)
	}
	if strings.Contains(r.Body, "Diagram") || strings.Contains(r.Body, "## Pre-existing") {
		t.Errorf("Diagram or Pre-existing kept while Findings were cut")
	}
	// Count what is missing: the Diagram, each Pre-existing, each Finding
	// whose details or whole line are gone.
	missing := 1 + len(pre)
	for i, f := range open {
		line := fmt.Sprintf("\n%d. **%s** title %s ", i+1, f.Severity, f.ID)
		switch {
		case !strings.Contains(r.Body, line):
			missing++
		case !strings.Contains(r.Body, line+"(`"+f.Path+":1`, outside the diff)\n   **Problem:**"):
			missing++
		}
	}
	if want := fmt.Sprintf("\nTruncated: %d items not shown.\n", missing); !strings.Contains(r.Body, want) {
		t.Errorf("body lacks %q", want)
	}
	for _, f := range open[:267] { // every P0 and P1 keeps its line
		if !strings.Contains(r.Body, " title "+f.ID+" ") {
			t.Errorf("%s %s dropped before the P2s", f.Severity, f.ID)
		}
	}

	// A body within the limit is not touched.
	d.PreExisting = pre[:2]
	small := Render(RenderInput{Target: renderTgt, Round: 1, Data: d, Open: open[:3]})
	if strings.Contains(small.Body, "Truncated") || !strings.Contains(small.Body, "Diagram") {
		t.Errorf("small body truncated: %q", small.Body)
	}
}

func TestRenderSummaryCut(t *testing.T) {
	d := Data{Summary: strings.Repeat("é", 40000) + "\n\nend"}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: d})
	if len(r.Body) > maxBodyBytes || !utf8.ValidString(r.Body) {
		t.Fatalf("body %d bytes, valid UTF-8 %v", len(r.Body), utf8.ValidString(r.Body))
	}
	if !strings.Contains(r.Body, "## Summary\n\néé") || strings.Contains(r.Body, "end") {
		t.Errorf("summary not cut")
	}
	if !strings.HasSuffix(r.Body, "<!-- pr-review:v1 round=1 head="+renderSHA+" -->\n") {
		t.Errorf("marker lost")
	}
}

func TestRenderCommentLimit(t *testing.T) {
	f := rf("big", "P0", "app/a.rb", 11)
	f.Problem = strings.Repeat("ü problem ", 400)
	f.Evidence = []Evidence{
		{Path: "app/a.rb", Line: 11, Quote: strings.Repeat("quote line ``` ü\n", 600)},
		{Path: "app/b.rb", Line: 2, Quote: "second quote"},
	}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{f}, Anchors: Anchors{"app/a.rb": {11: true}}})
	c := r.Comments[0].Body
	if len(c) > maxCommentBytes || !utf8.ValidString(c) {
		t.Fatalf("comment %d bytes, valid UTF-8 %v", len(c), utf8.ValidString(c))
	}
	if !strings.HasSuffix(c, "\n\n<!-- pr-review:finding id=big -->\n") {
		t.Errorf("comment does not end with its marker: %q", c[len(c)-80:])
	}
	if strings.Count(c, "<details>") != strings.Count(c, "</details>") {
		t.Errorf("details not closed")
	}
	// Every fence opened is closed: the fence is the line of 4 backticks.
	if n := strings.Count(c, "\n````"); n%2 != 0 {
		t.Errorf("%d fence lines: a code fence is left open", n)
	}
	if !strings.Contains(c, "Comment truncated") {
		t.Errorf("no truncation note")
	}

	// Cut in the Problem, before the Evidence.
	f.Problem = strings.Repeat("ü problem ", 2000)
	c = Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{f}, Anchors: Anchors{"app/a.rb": {11: true}}}).Comments[0].Body
	if len(c) > maxCommentBytes || !utf8.ValidString(c) || strings.Contains(c, "<details>") ||
		!strings.HasSuffix(c, "<!-- pr-review:finding id=big -->\n") {
		t.Errorf("comment cut in the Problem: %d bytes, %q", len(c), c[len(c)-80:])
	}
}

func TestRenderCommentLimitLongID(t *testing.T) {
	f := rf(strings.Repeat("i", 12000), "P0", "app/a.rb", 11)
	c := Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{f}, Anchors: Anchors{"app/a.rb": {11: true}}}).Comments[0].Body
	if len(c) > maxCommentBytes {
		t.Errorf("comment with a 12,000-character id is %d bytes", len(c))
	}
	if want := "<!-- pr-review:finding id=" + strings.Repeat("i", 64) + " -->\n"; !strings.HasSuffix(c, want) {
		t.Errorf("comment does not end with the capped marker: %q", c[max(0, len(c)-120):])
	}
}

func TestRenderCountsUnverifiedBehindMore(t *testing.T) {
	var unv []Unverified
	for i := range 30 {
		unv = append(unv, Unverified{ID: fmt.Sprint(i), Severity: "P2", Title: fmt.Sprintf("t%d", i), Path: "a.go", Line: i,
			Reason: strings.Repeat("reason ", 1000)})
	}
	// Reasons are short now (maxReasonBytes): P1 Findings in the diff, which
	// go only after the Unverified, fill the body up to 4000 bytes short.
	anchors := Anchors{"b.go": {}}
	var open []Finding
	for i := 1; len(Render(RenderInput{Target: renderTgt, Round: 1, Open: open, Anchors: anchors}).Body) < maxBodyBytes-4000; i++ {
		f := rf(fmt.Sprint("f", i), "P1", "b.go", i)
		f.Title = strings.Repeat("x", maxTitleBytes)
		anchors["b.go"][i] = true
		open = append(open, f)
	}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: Data{Summary: "s"}, Unverified: unv, Open: open, Anchors: anchors})
	if len(r.Body) > maxBodyBytes {
		t.Fatalf("body %d bytes", len(r.Body))
	}
	shown := strings.Count(r.Body, "\n- **P2** t")
	if shown == 0 || shown == maxUnverifiedLines {
		t.Fatalf("%d Unverified lines shown, want some cut", shown)
	}
	// The cut lines, and the 10 behind "- and 10 more", are not shown; the
	// shortened Summary is one more item.
	want := fmt.Sprintf("Truncated: %d items not shown.", (maxUnverifiedLines-shown)+10+1)
	if !strings.Contains(r.Body, want) {
		t.Errorf("body lacks %q:\n%s", want, r.Body[len(r.Body)-300:])
	}
}

func TestRenderHugeTitleKeepsLine(t *testing.T) {
	f := rf("a", "P0", "app/a.rb", 11)
	f.Title = strings.Repeat("ü title ", 9000) // about 80 KB
	r := Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{f}, Anchors: Anchors{"app/a.rb": {11: true}}})
	if len(r.Body) > maxBodyBytes || !utf8.ValidString(r.Body) {
		t.Fatalf("body %d bytes, valid UTF-8 %v", len(r.Body), utf8.ValidString(r.Body))
	}
	if !strings.Contains(r.Body, "\n1. **P0** ü title ü title") || !strings.Contains(r.Body, " … (`app/a.rb:11`)") {
		t.Errorf("Finding line not kept with a shortened title: %.300q", r.Body)
	}
}

func TestFitBodyDropsEmptyFindingsHeading(t *testing.T) {
	b := body{head: "## Confidence Score: 1/5\n\nMerge Gate closed: 2 P0, 0 P1 open.", footer: "footer\n<!-- m -->",
		findings: []bodyFinding{{line: "\n1. **P0** " + strings.Repeat("a", 200), show: true}, {line: "\n2. **P0** " + strings.Repeat("b", 200), show: true}}}
	out := fitBody(&b, 120)
	if strings.Contains(out, "## Findings") {
		t.Errorf("empty Findings heading kept: %q", out)
	}
	if !strings.Contains(out, "Truncated: 2 items not shown.") || !strings.HasSuffix(out, "<!-- m -->\n") {
		t.Errorf("body = %q", out)
	}
}

func TestRenderFixedAndWithdrawn(t *testing.T) {
	fixed := []Settled{{ID: "a", Severity: "P1", Title: "Nil <b>user</b>", Path: "app/a.rb", Line: 4, FirstRound: 1, Round: 3, Reason: "guard added"}}
	withdrawn := []Settled{{ID: "b", Severity: "P2", Title: "Slow query", Path: "lib/b.rb", Line: 9, FirstRound: 2, Round: 3, Reason: "@team said [ok](x) and it is cached"}}
	r := Render(RenderInput{Target: renderTgt, Round: 3, Data: Data{Summary: "S."},
		Unverified: []Unverified{{ID: "u", Severity: "P1", Title: "u", Path: "x.rb", Line: 1, Reason: "r"}},
		Fixed:      fixed, Withdrawn: withdrawn})
	want := "## Needs a human check\n\n- **P1** u (`x.rb:1`): r\n\n" +
		"## Fixed since round 2\n\n- **P1** Nil &lt;b>user&lt;/b> (`app/a.rb:4`)\n\n" +
		"## Withdrawn\n\n- **P2** Slow query (`lib/b.rb:9`): @" + zeroWidthSpace + "team said \\[ok]\\(x) and it is cached\n\n" +
		"## Summary\n\nS.\n"
	if !strings.Contains(r.Body, want) {
		t.Errorf("body lacks %q:\n%s", want, r.Body)
	}
	if len(r.Comments) != 0 {
		t.Errorf("comments = %d", len(r.Comments))
	}

	r = Render(RenderInput{Target: renderTgt, Round: 2, Data: Data{Summary: "S."}})
	if strings.Contains(r.Body, "## Fixed") || strings.Contains(r.Body, "## Withdrawn") {
		t.Errorf("empty sections shown: %s", r.Body)
	}
}

func TestRenderCapsReasons(t *testing.T) {
	long := strings.Repeat("é", 300) // 600 bytes
	want := ": " + strings.Repeat("é", maxReasonBytes/2) + " …\n"
	r := Render(RenderInput{Target: renderTgt, Round: 2,
		Unverified: []Unverified{{ID: "u", Severity: "P1", Title: "u", Path: "x.rb", Line: 1, Reason: long}},
		Withdrawn:  []Settled{{ID: "w", Severity: "P2", Title: "w", Path: "x.rb", Line: 2, Reason: long + "x"}}})
	if n := strings.Count(r.Body, want); n != 2 {
		t.Errorf("%d reasons cut to %d bytes, want 2:\n%s", n, maxReasonBytes, r.Body)
	}
	r = Render(RenderInput{Target: renderTgt, Round: 2,
		Unverified: []Unverified{{ID: "u", Severity: "P1", Title: "u", Path: "x.rb", Line: 1, Reason: strings.Repeat("r", maxReasonBytes)}}})
	if !strings.Contains(r.Body, ": "+strings.Repeat("r", maxReasonBytes)+"\n") {
		t.Errorf("a reason of exactly %d bytes was cut:\n%s", maxReasonBytes, r.Body)
	}
}

func TestRenderCarriedHasNoInline(t *testing.T) {
	carried := rf("old", "P1", "app/a.rb", 11)
	carried.FirstRound = 1
	open := []Finding{rf("new", "P0", "app/a.rb", 12), carried}
	anchors := Anchors{"app/a.rb": {11: true, 12: true}}
	r := Render(RenderInput{Target: renderTgt, Round: 2, Open: open, Anchors: anchors})
	if !strings.Contains(r.Body, "\n2. **P1** title old (`app/a.rb:11`) (open since round 1)\n") {
		t.Errorf("carried line missing:\n%s", r.Body)
	}
	if !strings.Contains(r.Body, "\n1. **P0** title new (`app/a.rb:12`)\n") {
		t.Errorf("new line missing:\n%s", r.Body)
	}
	if len(r.Comments) != 1 || !strings.Contains(r.Comments[0].Body, "id=new ") {
		t.Errorf("comments = %+v", r.Comments)
	}
	if !strings.Contains(r.Body, "Merge Gate closed: 1 P0, 1 P1 open.") {
		t.Errorf("carried Finding not counted")
	}

	// Outside the diff, a carried Finding is still one line, without details:
	// they are in the Review of the Round that raised it.
	r = Render(RenderInput{Target: renderTgt, Round: 2, Open: []Finding{carried}})
	if !strings.Contains(r.Body, "\n1. **P1** title old (`app/a.rb:11`) (open since round 1)\n") || strings.Contains(r.Body, "**Problem:**") {
		t.Errorf("carried outside the diff:\n%s", r.Body)
	}
}

const escalatedLine = "Escalated: P0 or P1 findings are still open after 3 rounds. A person needs to decide; the author should stop pushing fixes. " +
	"Step back and reconsider the approach instead of making another small fix."

func TestRenderEscalatedLine(t *testing.T) {
	open := []Finding{rf("a", "P1", "app/a.rb", 1)}
	r := Render(RenderInput{Target: renderTgt, Round: 3, Open: open, Escalated: true, Observe: true})
	want := "## Confidence Score: 4/5\n\nMerge Gate closed: 0 P0, 1 P1 open.\n" + escalatedLine + "\n\nObserve mode:"
	if !strings.HasPrefix(r.Body, want) {
		t.Errorf("head = %.400q", r.Body)
	}
	r = Render(RenderInput{Target: renderTgt, Round: 3, Open: open})
	if strings.Contains(r.Body, "Escalated") {
		t.Errorf("Escalated shown when not set")
	}
}

func TestFitBodyKeepsEscalated(t *testing.T) {
	var open []Finding
	for i := range 300 {
		f := rf(fmt.Sprintf("f%03d", i), "P1", fmt.Sprintf("app/f%03d.rb", i), 1)
		f.Title = strings.Repeat("long title ", 25)
		open = append(open, f)
	}
	var fixed, withdrawn []Settled
	for i := range 40 {
		fixed = append(fixed, Settled{ID: fmt.Sprintf("x%d", i), Severity: "P1", Title: "fixed " + strings.Repeat("t", 200), Path: "a.rb", Line: i})
		withdrawn = append(withdrawn, Settled{ID: fmt.Sprintf("w%d", i), Severity: "P2", Title: "w", Path: "a.rb", Line: i, Reason: strings.Repeat("r", 200)})
	}
	pre := []PreExisting{{Title: "old", Path: "x.go", Line: 1, Note: "n"}}
	r := Render(RenderInput{Target: renderTgt, Round: 3, Open: open, Fixed: fixed, Withdrawn: withdrawn,
		Escalated: true, Data: Data{Summary: "S.", PreExisting: pre}})
	if len(r.Body) > maxBodyBytes {
		t.Fatalf("body is %d bytes", len(r.Body))
	}
	if !strings.Contains(r.Body, "\n"+escalatedLine+"\n") {
		t.Errorf("Escalated line dropped")
	}
	for _, no := range []string{"## Pre-existing", "## Fixed since", "## Withdrawn"} {
		if strings.Contains(r.Body, no) {
			t.Errorf("%s kept while Findings were cut", no)
		}
	}
	// Truncated counts the Pre-existing, each Fixed and Withdrawn line, the
	// Summary when cut, and each Finding whose details or line are gone.
	missing := len(pre) + len(fixed) + len(withdrawn)
	if !strings.Contains(r.Body, "## Summary\n\nS.\n") {
		missing++
	}
	for i := range open {
		if !strings.Contains(r.Body, fmt.Sprintf("\n%d. **P1** ", i+1)) {
			missing++
		} else if !strings.Contains(r.Body, fmt.Sprintf(":1`, outside the diff)\n   **Problem:** problem %s", open[i].ID)) {
			missing++
		}
	}
	if want := fmt.Sprintf("\nTruncated: %d items not shown.\n", missing); !strings.Contains(r.Body, want) {
		t.Errorf("body lacks %q", want)
	}

	// Fixed and Withdrawn go after Pre-existing and before the Finding details.
	b := body{head: "h", footer: "f", pre: []string{"\n- " + strings.Repeat("p", 100)},
		fixed: []string{"\n- " + strings.Repeat("x", 100)}, withdrawn: []string{"\n- " + strings.Repeat("w", 100)},
		findings: []bodyFinding{{line: "\n1. **P1** t", detail: "\n   " + strings.Repeat("d", 100), show: true, showDetail: true}}}
	out := fitBody(&b, len(b.String())-300)
	if strings.Contains(out, "## Pre-existing") || strings.Contains(out, "## Withdrawn") || strings.Contains(out, "## Fixed") || !strings.Contains(out, "ddd") {
		t.Errorf("fitBody order: %q", out)
	}
}

// Accepted lines are left out after the Withdrawn ones and before the Fixed ones,
// and counted; without Decisions nothing says how to accept.
func TestRenderAccepted(t *testing.T) {
	const n = 150
	in := RenderInput{Target: lpTarget(lpSHA1), Round: 2, Decisions: &Decisions{}, Open: []Finding{{ID: "open", Severity: "P2", Title: "Open one", Path: "a.go", Line: 1}}}
	for i := range n {
		s := Settled{ID: "s", Severity: "P2", Title: "T", Path: "a.go", Line: i + 1, Reason: strings.Repeat("r", 200)}
		in.Withdrawn, in.Fixed = append(in.Withdrawn, s), append(in.Fixed, s)
		in.Decisions.Accepted = append(in.Decisions.Accepted, AcceptedFinding{Finding: Finding{Severity: "P1", Title: "T", Path: "a.go", Line: i + 1},
			Acceptance: Acceptance{Login: "octocat", Reason: strings.Repeat("r", 1000)}})
	}
	body := Render(in).Body
	accepted, fixed := strings.Count(body, ", left as is by `octocat`: "), strings.Count(body, "\n- **P2** T")
	if len(body) > maxBodyBytes || strings.Contains(body, "## Withdrawn") || accepted == 0 || accepted == n || fixed != n {
		t.Errorf("%d bytes, %d Accepted lines and %d Fixed ones; want some, all, and no Withdrawn", len(body), accepted, fixed)
	}
	for _, want := range []string{" Accepted: 150.", fmt.Sprintf("Truncated: %d items not shown.", 2*n-accepted), leaveAsIsNote} {
		if !strings.Contains(body, want) {
			t.Errorf("the body lacks %q", want)
		}
	}
	in.Decisions = nil
	if strings.Contains(Render(in).Body, acceptSign) {
		t.Error("the Review says how to accept, though the caller reads no acceptances")
	}
	in.Decisions, in.Open[0].Severity = &Decisions{}, "P0"
	if strings.Contains(Render(in).Body, acceptSign) {
		t.Error("the Review says how to accept, though only a P0 is open")
	}
}
