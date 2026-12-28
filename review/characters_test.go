package review

import (
	"strings"
	"testing"
)

// commentOf is the inline comment of f, which is on line 1 of its file.
func commentOf(f Finding) string {
	return Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{f}, Anchors: Anchors{f.Path: {1: true}}}).Comments[0].Body
}

// evidenceIn is the quote that the inline comment shows for evidence with quote.
func evidenceIn(t *testing.T, quote string) string {
	t.Helper()
	f := rf("in", "P1", "app/a.rb", 1)
	f.Evidence = []Evidence{{Path: "app/a.rb", Line: 1, Quote: quote}}
	_, rest, _ := strings.Cut(commentOf(f), "\n`app/a.rb:1`\n```\n")
	shown, _, ok := strings.Cut(rest, "\n```\n")
	if !ok {
		t.Fatalf("no quote in %q", commentOf(f))
	}
	return shown
}

// A character that is not seen, but may hide or reorder text, is written out in
// every text.
func TestHiddenCharactersAreWrittenOut(t *testing.T) {
	const text = "a\u202eb `c\u202ed`"
	for name, s := range everywhere(text) {
		if strings.Contains(s, "\u202e") {
			t.Errorf("the %s holds U+202E:\n%q", name, s)
		}
		want := map[string]int{"body": 15, "comment": 5, "answer": 1, "answer to an acceptance": 1}[name]
		if n := strings.Count(s, `a\[U+202E]b `+"`c[U+202E]d`"); n != want {
			t.Errorf("the %s shows U+202E %d times, want %d:\n%s", name, n, want, s)
		}
	}
	for char, want := range map[string]string{"\u2066": "U+2066", "\ufeff": "U+FEFF", "\u00ad": "U+00AD", "\U000e0041": "U+E0041"} {
		if got := problemIn(t, commentWith("a"+char+"b")); got != `a\[`+want+"]b" {
			t.Errorf("%s is shown as %q", want, got)
		}
	}
	if got := evidenceIn(t, "a\u202eb"); got != "a[U+202E]b" {
		t.Errorf("the quote is shown as %q", got)
	}
	const path = "app/\u202ea.rb"
	f := rf("in", "P1", path, 1)
	f.Evidence = []Evidence{{Path: path, Line: 1, Quote: "x"}}
	in := RenderInput{Target: renderTgt, Round: 1, Open: []Finding{f}, NotReviewed: []ChangedFile{{Path: path, Kind: KindLarge}}}
	for name, s := range map[string]string{"body": Render(in).Body, "comment": commentOf(f)} {
		if strings.Contains(s, "\u202e") || !strings.Contains(s, "`app/[U+202E]a.rb:1`") {
			t.Errorf("the %s does not write out the U+202E of a file name:\n%q", name, s)
		}
	}
	if want := "(1): `app/[U+202E]a.rb`\n"; !strings.Contains(Render(in).Body, want) {
		t.Errorf("the body lacks %q", want)
	}
}

// Such characters are a part of what is seen.
func TestCharactersThatTextNeedsStay(t *testing.T) {
	const text = "👩\u200d💻 می\u200cخواهم e\u0301 \u0600\u0661"
	const path = "app/" + text + ".rb"
	for name, s := range everywhere(text + " `" + text + "`") {
		if want := text + " `" + text + "`"; !strings.Contains(s, want) || strings.Contains(s, "U+") {
			t.Errorf("the %s changes the text:\n%s", name, s)
		}
	}
	if got := evidenceIn(t, text); got != text {
		t.Errorf("the quote is shown as %q", got)
	}
	if c := commentOf(Finding{ID: "in", Severity: "P1", Path: path, Line: 1, Evidence: []Evidence{{Path: path, Line: 1}}}); !strings.Contains(c, "`"+path+":1`") {
		t.Errorf("the comment changes the file name:\n%s", c)
	}
}

// A terminal must not act on a quote of code, also not on one with C1 controls.
func TestControlCharactersInEvidence(t *testing.T) {
	const quote = "a\x1b[31m\u0085b\tc\r\nd\re\x00\x7f"
	if got, want := evidenceIn(t, quote), "a[U+001B][31m[U+0085]b\tc\nd\ne[U+0000][U+007F]"; got != want {
		t.Errorf("the quote is shown as %q, want %q", got, want)
	}
}

// A name shows each of its characters, a line break too.
func TestControlCharactersInANameAreWrittenOut(t *testing.T) {
	const path = "app/a\x1b[0m\nb\r\t.rb"
	const want = "app/a[U+001B][0m[U+000A]b[U+000D][U+0009].rb"
	f := rf("in", "P1", path, 1)
	in := RenderInput{Target: renderTgt, Round: 1, Open: []Finding{f}, NotReviewed: []ChangedFile{{Path: path, Kind: KindLarge}},
		DiffParts: 1, UnreadParts: []DiffPart{{Paths: []string{path}}}}
	body := Render(in).Body
	for _, line := range []string{"(`" + want + ":1`, outside the diff)", "(1): `" + want + "`\n", "1 files): `" + want + "`\n"} {
		if !strings.Contains(body, line) {
			t.Errorf("the body lacks %q:\n%q", line, body)
		}
	}
}

// Mermaid would not draw a Diagram with a code in the place of the character.
func TestHiddenCharactersInADiagram(t *testing.T) {
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: Data{Diagram: "graph TD\r\n\tA\u202e-->\x1bB\n"}})
	if want := "```mermaid\ngraph TD\n\tA --> B\n```\n"; !strings.Contains(r.Body, want) {
		t.Errorf("the body lacks %q:\n%q", want, r.Body)
	}
}

// GitHub makes a link to an issue of GH-1, whatever markup is around it.
func TestIssueKeyIsNoLink(t *testing.T) {
	const z = zeroWidthSpace
	for text, want := range map[string]string{
		"see __GH-1__":      "see __GH-" + z + "1__",
		`GH\-1 and gh-23`:   `GH\-` + z + "1 and gh-" + z + "23",
		"éGH-1 中GH-1 ²GH-1": "éGH-" + z + "1 中GH-" + z + "1 ²GH-" + z + "1",
		"(GH-1) GH-1 GH-2":  "(GH-" + z + "1) GH-" + z + "1 GH-" + z + "2",
		"`GH-1` `GH\\-1`":   "`GH-1` `GH\\-1`",
		"HIGH-1 1GH-1":      "HIGH-1 1GH-1",
	} {
		if got := problemIn(t, commentWith(text)); got != want {
			t.Errorf("%q is shown as %q, want %q", text, got, want)
		}
	}
}

// GitHub makes a link of a full commit SHA: it leads into the same repository and
// tells nobody.
func TestCommitSHAStaysALink(t *testing.T) {
	const text = "since 0123456789abcdef0123456789abcdef01234567 it fails"
	for name, s := range everywhere(text) {
		if !strings.Contains(s, text) {
			t.Errorf("the %s changes the SHA:\n%s", name, s)
		}
	}
}
