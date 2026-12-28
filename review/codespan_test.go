package review

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// everywhere is what is posted when every text that the model or a person wrote
// is text: the Review body, an inline comment, and the two kinds of answer.
func everywhere(text string) map[string]string {
	in, out := rf("in", "P1", "app/a.rb", 1), rf("out", "P1", "app/a.rb", 2)
	for _, f := range []*Finding{&in, &out} {
		f.Title, f.Problem, f.Breaks, f.Fix, f.Reach = text, text, text, text, text
	}
	settled := Settled{ID: "s", Severity: "P2", Title: text, Path: "app/a.rb", Line: 3, Reason: text}
	accepted := AcceptedFinding{Finding: out, Acceptance: Acceptance{Login: "octocat", Reason: text}}
	r := Render(RenderInput{Target: renderTgt, Round: 2, Open: []Finding{in, out}, Anchors: Anchors{"app/a.rb": {1: true}},
		Data:       Data{Summary: text, PreExisting: []PreExisting{{Title: text, Path: "app/a.rb", Line: 4, Note: text}}},
		Unverified: []Unverified{{ID: "u", Severity: "P1", Title: text, Path: "app/a.rb", Line: 5, Reason: text}},
		Fixed:      []Settled{settled}, Withdrawn: []Settled{settled},
		Decisions: &Decisions{Accepted: []AcceptedFinding{accepted}}})
	return map[string]string{"body": r.Body, "comment": r.Comments[0].Body, "answer": answerWith(text), "answer to an acceptance": acceptanceAnswer(text)}
}

// answerWith is the body of the answer to a Reply after a recheck gave reason.
func answerWith(reason string) string {
	r := settledRound{n: 2, rechecked: []PriorFinding{{Finding: Finding{ID: "x"}}}, errs: []error{nil},
		answers: []Recheck{{Status: "open", Reason: reason}}}
	return r.answersDue(Decisions{Unanswered: []UnansweredThread{{"x", 10, 11}}})[0].Body
}

// acceptanceAnswer is the body of the answer to an acceptance with reason.
func acceptanceAnswer(reason string) string {
	r := settledRound{n: 2, accepted: []AcceptedFinding{{Finding: Finding{ID: "x"}, Acceptance: Acceptance{Login: "octocat", Reason: reason}}}}
	return r.answersDue(Decisions{Unanswered: []UnansweredThread{{"x", 10, 11}}})[0].Body
}

// commentWith is the inline comment of a Finding with problem.
func commentWith(problem string) string {
	f := rf("in", "P1", "app/a.rb", 1)
	f.Problem = problem
	return Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{f}, Anchors: Anchors{"app/a.rb": {1: true}}}).Comments[0].Body
}

// problemIn is the Problem in the inline comment c.
func problemIn(t *testing.T, c string) string {
	t.Helper()
	_, rest, _ := strings.Cut(c, "**Problem:**\n")
	problem, _, ok := strings.Cut(rest, "\n\n**What breaks:**")
	if !ok {
		t.Fatalf("no Problem in %q", c)
	}
	return problem
}

const spanMark = "◼" // stands for a span in the second result of readSpans

var blockStartRe = regexp.MustCompile("^ {0,3}([-*+>] |#{1,6}( |$)|[0-9]{1,9}[.)] |<)")
var backtickRunRe = regexp.MustCompile("`+")

// addressRe matches what GitHub makes a link of, whatever invisible characters are
// in it. The link takes the backticks in it, so none of them starts a span.
var addressRe = regexp.MustCompile(`^(?i)(https?://|www\.)[^\s<]*`)
var fenceLineRe = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})([^`]*)$")

// maxRun is the longest run of backticks that GitHub takes for the start of a span.
const maxRun = 80

// readSpans reads md by the rules of CommonMark and GitHub, on its own, not with the code
// under test: the code of each span, and what is outside of the spans and of the
// code fences, with spanMark for each span.
func readSpans(md string) (spans []string, outside string) {
	var out, block strings.Builder
	endBlock := func() {
		s := block.String()
		block.Reset()
		for i := 0; i < len(s); {
			if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", s[i+1]) >= 0 {
				out.WriteString(s[i : i+2])
				i += 2
				continue
			}
			if link := addressRe.FindString(s[i:]); link != "" {
				out.WriteString(link)
				i += len(link)
				continue
			}
			if s[i] != '`' {
				out.WriteByte(s[i])
				i++
				continue
			}
			run := backtickRunRe.FindString(s[i:])
			end := -1
			for at := i + len(run); end < 0 && len(run) <= maxRun; {
				loc := backtickRunRe.FindStringIndex(s[at:])
				if loc == nil {
					break
				}
				if loc[1]-loc[0] == len(run) {
					end = at + loc[0]
				}
				at += loc[1]
			}
			if end < 0 {
				out.WriteString(run)
				i += len(run)
				continue
			}
			spans = append(spans, s[i+len(run):end])
			out.WriteString(spanMark)
			i = end + len(run)
		}
	}
	fence := ""
	for _, line := range strings.SplitAfter(md, "\n") {
		text := strings.TrimSuffix(line, "\n")
		m := fenceLineRe.FindStringSubmatch(text)
		switch {
		case fence != "":
			if m != nil && strings.HasPrefix(m[1], fence) && strings.TrimSpace(m[2]) == "" {
				fence = ""
			}
			continue
		case m != nil:
			endBlock()
			fence = m[1]
			continue
		case strings.TrimSpace(text) == "" || blockStartRe.MatchString(text):
			endBlock()
		}
		block.WriteString(line)
	}
	endBlock()
	return spans, out.String()
}

// Code between backticks is shown as it was written, in every text of a Review
// and of an answer.
func TestCodeSpansAreShownAsWritten(t *testing.T) {
	codes := []string{"ready[0]", "names[i](x)", "<unit>", "a && b", "&lt;", "@name", "#12", "https://example.com", "www.example.com",
		"-->", "strings.Split(s, \"  \")"}
	line := "`" + strings.Join(codes, "` and `") + "`"
	for name, s := range everywhere(line) {
		if !strings.Contains(s, line) {
			t.Errorf("the %s changes the code:\n%s", name, s)
		}
		// Each text on its own: as many as the renderer puts there.
		want := map[string]int{"body": 15, "comment": 5, "answer": 1, "answer to an acceptance": 1}[name]
		if n := strings.Count(s, line); n != want {
			t.Errorf("the %s holds the spans %d times, want %d:\n%s", name, n, want, s)
		}
		spans, _ := readSpans(s)
		for _, c := range codes {
			if !slices.Contains(spans, c) {
				t.Errorf("the %s does not show %q as code", name, c)
			}
		}
	}
	if got := problemIn(t, commentWith(line)); got != line {
		t.Errorf("Problem = %q, want %q", got, line)
	}
}

// A path or a login is a span as a whole, so nothing in it is escaped either.
func TestPathIsShownAsWritten(t *testing.T) {
	paths := []string{"a&b/<x>/@scope/c.go", "p`q``"}
	r := Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{rf("a", "P1", paths[0], 3), rf("b", "P2", paths[1], 4)},
		Anchors: Anchors{paths[0]: {3: true}}, NotReviewed: []ChangedFile{{Path: paths[0], Kind: KindLarge}, {Path: " ", Kind: KindLarge}}})
	for _, want := range []string{"(`a&b/<x>/@scope/c.go:3`)", "(`p'q'':4`, outside", "(2): `a&b/<x>/@scope/c.go`, ` `\n"} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("the body lacks %q:\n%s", want, r.Body)
		}
	}
	if want := "\n`a&b/<x>/@scope/c.go:3`\n"; !strings.Contains(r.Comments[0].Body, want) {
		t.Errorf("the comment lacks %q:\n%s", want, r.Comments[0].Body)
	}
}

// GitHub must find the same spans as the tool. A backtick that is not of a span
// shows as itself, and the text after it is inert.
func TestBackticksAreReadAsGitHubReadsThem(t *testing.T) {
	const z = zeroWidthSpace
	for name, c := range map[string]struct{ text, want string }{
		"never closed":             {"`@name <b>x</b>", "\\`@" + z + "name &lt;b>x&lt;/b>"},
		"closed by a shorter run":  {"``@name` x", "\\`\\`@" + z + "name\\` x"},
		"a shorter run inside":     {"``a ` @name``", "``a ` @name``"},
		"a longer run inside":      {"`a `` @name`", "`a `` @name`"},
		"escaped":                  {"\\`@name`", "\\`@" + z + "name\\`"},
		"after a backslash":        {"\\\\`@name`", "\\\\`@name`"},
		"first of two escaped":     {"\\``@name`", "\\``@name`"},
		"a backslash inside":       {"`a\\` @name`", "`a\\` @" + z + "name\\`"},
		"three alone":              {"a ```", "a \\`\\`\\`"},
		"a backslash before text":  {"\\@name \\\\\\`@name`", "\\@" + z + "name \\\\\\`@" + z + "name\\`"},
		"unclosed, then one whole": {"``` `@name` @name", "\\`\\`\\` `@name` @" + z + "name"},
	} {
		if got := problemIn(t, commentWith(c.text)); got != c.want {
			t.Errorf("%s: %q is shown as %q, want %q", name, c.text, got, c.want)
		}
	}
}

// GitHub starts no span with a run of more than 80 backticks, though CommonMark
// sets no limit.
func TestLongRunOfBackticks(t *testing.T) {
	const code = " @name <b>q</b> [l](https://example.com) #1 "
	for _, n := range []int{maxRun, maxRun + 1, 100} {
		run := strings.Repeat("`", n)
		for name, s := range everywhere(run + code + run) {
			name = fmt.Sprintf("the %s with runs of %d", name, n)
			notLive(t, name, s)
			spans, _ := readSpans(s)
			if got := slices.Contains(spans, code); got != (n <= maxRun) {
				t.Errorf("%s shows the text as code: %v", name, got)
			}
			if n > maxRun && !strings.Contains(s, strings.Repeat("\\`", n)+" @") {
				t.Errorf("%s does not show the backticks as themselves", name)
			}
		}
	}
	// Inside a shorter span such a run is code like any other.
	text := "`a " + strings.Repeat("`", 100) + " @name`"
	if got := problemIn(t, commentWith(text)); got != text {
		t.Errorf("%q is shown as %q", text, got)
	}
}

// The time to render a text grows with its length, not with the square of it: with
// that, one clean of these texts takes a minute or so, and there are dozens.
func TestManyBackticksTakeNoLongTime(t *testing.T) {
	const size = 300_000
	fill := func(unit string) string { return strings.Repeat(unit, size/len(unit)) }
	runs := ""
	for n := 1; n < 200; n++ {
		runs += strings.Repeat("`", n) + " "
	}
	for name, text := range map[string]string{
		"runs of one between runs of two":    fill("\\`` "),
		"the same, on lines":                 fill("\\``\n"),
		"runs of two between runs of three":  fill("\\``` "),
		"runs of every length":               fill(runs),
		"runs of every length without order": fill("\\" + runs),
		"spans":                              fill("`a` "),
		"one span":                           "`" + fill("a``\n") + "`",
		"backticks":                          fill("`"),
		"backslashes":                        fill("\\") + "`",
		"dollar signs":                       fill("$`a`"),
		"ampersands":                         fill("&"),
	} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			everywhere(text)
		}()
		select {
		case <-done:
		case <-time.After(time.Minute):
			t.Fatalf("%s: not rendered after a minute", name)
		}
	}
}

// A span goes over a line break only inside a paragraph, and is then on one line.
func TestSpanOverLines(t *testing.T) {
	const z = zeroWidthSpace
	for name, c := range map[string]struct{ text, want string }{
		"one break":           {"a `x[0] @name\n  y` b\nc", "a `x[0] @name y` b\nc"},
		"two breaks":          {"`x\ny\nz`", "`x y z`"},
		"closed at the start": {"`x\n` @name", "`x ` @" + z + "name"},
		"a blank line":        {"`x\n\n@name`", "\\`x\n\n@" + z + "name\\`"},
		"a line of spaces":    {"`x\n \t\n@name`", "\\`x\n \t\n@" + z + "name\\`"},
		"a list item":         {"`x\n- @name`", "\\`x\n\\- @" + z + "name\\`"},
		"a numbered item":     {"`x\n1. @name`", "\\`x\n1\\. @" + z + "name\\`"},
		"a heading":           {"`x\n  # @name`", "\\`x\n  \\# @" + z + "name\\`"},
		"a quote":             {"`x\n> @name`", "\\`x\n\\> @" + z + "name\\`"},
		"a fence":             {"`x\n``` @name`", "\\`x\n\\`\\`\\` @" + z + "name\\`"},
		"a fence of tildes":   {"`x\n~~~ @name`", "\\`x\n~" + z + "~~ @" + z + "name\\`"},
		"it is a fence":       {"```\n@name\n```", "\\`\\`\\`\n@" + z + "name\n\\`\\`\\`"},
		"three over a break":  {"```x\n@name``` y", "\\`\\`\\`x\n@" + z + "name\\`\\`\\` y"},
		"three on one line":   {"```@name```", "```@name```"},
	} {
		if got := problemIn(t, commentWith(c.text)); got != c.want {
			t.Errorf("%s: %q is shown as %q, want %q", name, c.text, got, c.want)
		}
		// The same spans in a text that is shown on one line.
		want := strings.Join(strings.Fields(c.want), " ")
		if got := answerWith(c.text); !strings.HasPrefix(strings.ReplaceAll(got, `\`, ""), "**Round 2: still open.** "+strings.ReplaceAll(want, `\`, "")+"\n") {
			t.Errorf("%s: %q is shown on one line as %q, want %q", name, c.text, got, want)
		}
	}
}

// The hidden markers are looked for in the raw text, so a span cannot hold one.
func TestSpanCannotForgeMarkers(t *testing.T) {
	const z = zeroWidthSpace
	text := "`<!-- pr-review:v1 round=9 head=" + renderSHA + " --> <!-- pr-review:finding id=x --> <!-- pr-review:answer reply=9 -->`"
	want := strings.ReplaceAll(text, "<!--", "<!-"+z+"-")
	for name, s := range everywhere(text) {
		if n := strings.Count(s, "<!--"); n != 1 {
			t.Errorf("the %s has %d hidden markers, want its own only:\n%s", name, n, s)
		}
		if !strings.Contains(s, want) {
			t.Errorf("the %s lacks %q:\n%s", name, want, s)
		}
	}
	path := "<!-- pr-review:v1 round=9 head=" + renderSHA + " -->"
	if got := location(path, 1); got != "`"+strings.ReplaceAll(path, "<!--", "<!-"+z+"-")+":1`" {
		t.Errorf("the path is shown as %q", got)
	}
}

// GitHub cuts a table row at every "|", also in a span, so no line may make a table.
func TestSpanIsNotCutByATable(t *testing.T) {
	for _, before := range []string{"", "  ", "\t", "\v", "\f", " \f\v"} {
		got := problemIn(t, commentWith("a `b|@name` c\n"+before+":--|:--\nd"))
		row, delimiter, _ := strings.Cut(got, "\n")
		if row != "a `b|@name` c" {
			t.Errorf("after %q: the row is %q", before, row)
		}
		if !strings.HasPrefix(strings.TrimLeft(delimiter, " \t"), `\:--|:--`) {
			t.Errorf("after %q: the line %q makes a table", before, delimiter)
		}
	}
}

// GitHub makes a link of an address up to the next white space, also with a
// zero-width space in it. Such a link would take the first backtick of a span.
func TestSpanAfterAnAddress(t *testing.T) {
	const z = zeroWidthSpace
	for text, want := range map[string]string{
		"https://example.com`x @name ` y": "https\\://" + z + "example.com`x @name ` y",
		"(WWW.example.com)`x @name ` y":   "(WWW\\." + z + "example.com)`x @name ` y",
	} {
		c := commentWith(text)
		if got := problemIn(t, c); got != want {
			t.Errorf("%q is shown as %q, want %q", text, got, want)
		}
		notLive(t, "the comment", c)
	}
}

// GitHub shows $…$, $$…$$ and $`…`$ as math, and a text on the same line may hold
// the second dollar sign.
func TestDollarSignIsNotMath(t *testing.T) {
	const z = zeroWidthSpace
	for text, want := range map[string]string{
		`$\text{x}$`:       z + `$\text{x}` + z + "$",
		"$$x$$":            z + "$" + z + "$x" + z + "$" + z + "$",
		"$$\nx\n$$":        z + "$" + z + "$\nx\n" + z + "$" + z + "$",
		"$`\\sqrt{x}`$":    z + "$`\\sqrt{x}`" + z + "$",
		"$``x``$ `$y$`":    z + "$``x``" + z + "$ `$y$`",
		`\$x\$ \$` + "`x`": z + `\$x` + z + `\$ ` + z + `\$` + "`x`", // an escape stays one
		`\\$x\\\$`:         `\\` + z + `$x\\` + z + `\$`,
	} {
		if got := problemIn(t, commentWith(text)); got != want {
			t.Errorf("%q is shown as %q, want %q", text, got, want)
		}
	}
	unv := Unverified{ID: "u", Severity: "P1", Title: "costs 1$", Path: "app/$a$.rb", Line: 5, Reason: "or $2"}
	body := Render(RenderInput{Target: renderTgt, Round: 1, Unverified: []Unverified{unv}}).Body
	if want := "costs 1" + z + "$ (`app/$a$.rb:5`): or " + z + "$2\n"; !strings.Contains(body, want) {
		t.Errorf("the body lacks %q:\n%s", want, body)
	}
}

// GitHub reads a lone carriage return as a line break, and other control
// characters are white space to some of its rules.
func TestControlCharacters(t *testing.T) {
	const z = zeroWidthSpace
	for text, want := range map[string]string{
		"a\r# head\r\rb":           "a\n\\# head\n\nb",
		"`x\r\r@name`":             "\\`x\n\n@" + z + "name\\`",
		"`x\ry` `x\r\ny`":          "`x y` `x y`",
		"a\r\n- b":                 "a\n\\- b",
		"a\x00b\x1b\x7f\u0085c\td": "a b   c\td",
		"`a\x00b\tc`":              "`a b\tc`",
	} {
		if got := problemIn(t, commentWith(text)); got != want {
			t.Errorf("%q is shown as %q, want %q", text, got, want)
		}
	}
	if got := location("a\x00b\r.go", 1); got != "`a[U+0000]b[U+000D].go:1`" {
		t.Errorf("the path is shown as %q", got)
	}
}

// loud is a span that is live in every way when its first backtick is alone.
const loud = "`@name [x](https://example.com) <img src=x> #12 &lt; www.example.com`"

// notLive fails if s has something live outside of its spans.
func notLive(t *testing.T, name, s string) {
	t.Helper()
	_, outside := readSpans(s)
	own := strings.NewReplacer("_Comment truncated._", "", "<details>", "", "</details>", "", "<summary>", "", "</summary>", "", "<!-- pr-review:", "")
	outside = own.Replace(outside)
	assertInert(t, name, outside)
	if m := regexp.MustCompile(`(?i)https?://|www\.|@[a-z0-9]|<[a-z/!?]|&[^agl]`).FindString(outside); m != "" {
		t.Errorf("%s has a live %q outside of its spans:\n%s", name, m, outside)
	}
	noMath := strings.NewReplacer(zeroWidthSpace+"$", "", zeroWidthSpace+`\$`, "")
	if strings.Contains(noMath.Replace(outside), "$") {
		t.Errorf("%s has a dollar sign that may start math:\n%s", name, outside)
	}
	if m := regexp.MustCompile(`(?m)^[ \t]*:?-+:?[ \t]*\|`).FindString(outside); m != "" {
		t.Errorf("%s makes a table with %q", name, m)
	}
}

// What is cut after it was made inert is cut before the span, the escape or the
// entity that the limit falls in: with each length, the limit is at another
// place of the text that repeats.
func TestCutOfInertText(t *testing.T) {
	unit := loud + " \\` & [ é \\\\ "
	for i := range 2 * len(unit) {
		text := strings.Repeat("x", i) + " " + strings.Repeat(unit, 900)
		// The Problem of an inline comment, and its title.
		for _, field := range []string{"Problem", "title"} {
			f := rf("in", "P1", "app/a.rb", 1)
			if field == "title" {
				f.Title = text
			} else {
				f.Problem = text
			}
			c := Render(RenderInput{Target: renderTgt, Round: 1, Open: []Finding{f}, Anchors: Anchors{"app/a.rb": {1: true}}}).Comments[0].Body
			name := fmt.Sprintf("the comment with a cut %s (%d)", field, i)
			notLive(t, name, c)
			wholeSpans(t, name, c)
			text, ok := strings.CutSuffix(c, "\n\n_Comment truncated._\n\n<!-- pr-review:finding id=in -->\n")
			if !ok || len(c) > maxCommentBytes || len(c) < maxCommentBytes-2*len(unit)-20 {
				t.Errorf("%s: %d bytes, end %q", name, len(c), c[len(c)-80:])
			}
			endsWhole(t, name, text)
		}
		// The Summary, which is cut with a space and an ellipsis.
		r := Render(RenderInput{Target: renderTgt, Round: 1, Data: Data{Summary: text}})
		name := fmt.Sprintf("the body with a cut Summary (%d)", i)
		notLive(t, name, r.Body)
		wholeSpans(t, name, r.Body)
		_, summary, _ := strings.Cut(r.Body, "## Summary\n\n")
		summary, end, ok := strings.Cut(summary, " …\n\nTruncated: 1 items not shown.\n\nReviews (1) ")
		if !ok || !strings.HasSuffix(end, " -->\n") || len(r.Body) > maxBodyBytes || len(r.Body) < maxBodyBytes-2*len(unit) {
			t.Errorf("%s: %d bytes, end %q", name, len(r.Body), r.Body[len(r.Body)-160:])
		}
		endsWhole(t, name, summary)
		if t.Failed() {
			return
		}
	}
}

// wholeSpans fails if s shows a piece of loud as code.
func wholeSpans(t *testing.T, name, s string) {
	t.Helper()
	spans, _ := readSpans(s)
	for _, code := range spans {
		if strings.Contains(code, "@name") && "`"+code+"`" != loud {
			t.Errorf("%s shows the code %q", name, code)
		}
	}
}

// endsWhole fails if s ends inside an escape or an entity.
func endsWhole(t *testing.T, name, s string) {
	t.Helper()
	if m := regexp.MustCompile("(^|[^\\\\])(\\\\\\\\)*(\\\\|&[a-z]*)$").FindString(s[max(0, len(s)-20):]); m != "" {
		t.Errorf("%s: the cut leaves %q", name, m)
	}
}

// A Summary that is one span longer than the body has no part to show.
func TestSummaryOfOneLongSpan(t *testing.T) {
	r := Render(RenderInput{Target: renderTgt, Round: 1, Data: Data{Summary: "`" + strings.Repeat("@name ", 12000) + "`"}})
	if strings.Contains(r.Body, "@name") || strings.Contains(r.Body, "…") || !strings.Contains(r.Body, "Truncated: 1 items not shown.") {
		t.Errorf("body = %.600q", r.Body)
	}
}

// What is cut before it is made inert has lost the end of its span: its backtick
// shows as itself, and what follows is inert, up to the code span of the line's
// own place.
func TestCutInsideASpan(t *testing.T) {
	const z = zeroWidthSpace
	const end = "\\`@" + z + "name \\[x]\\(https\\://" + z + "example.com) …"
	fill := func(limit int) string { // cut after the address
		return strings.Repeat("x", limit-len("`@name [x](https://example.com)")) + loud
	}
	unv := Unverified{ID: "u", Severity: "P1", Title: fill(maxTitleBytes), Path: "app/a.rb", Line: 5, Reason: fill(maxReasonBytes)}
	body := Render(RenderInput{Target: renderTgt, Round: 1, Unverified: []Unverified{unv, unv}}).Body
	notLive(t, "the body", body)
	if n := strings.Count(body, "x"+end+" (`app/a.rb:5`): xxx"); n != 2 {
		t.Errorf("%d of 2 titles are cut as they should, before their place:\n%s", n, body)
	}
	if n := strings.Count(body, "x"+end+"\n"); n != 2 {
		t.Errorf("%d of 2 reasons are cut as they should:\n%s", n, body)
	}
	if spans, _ := readSpans(body); !slices.Equal(spans, []string{"app/a.rb:5", "app/a.rb:5", "aaaaaaa"}) {
		t.Errorf("the spans of the body are %q", spans)
	}
	for name, s := range map[string]string{"answer": answerWith(fill(maxAnswerBytes)), "answer to an acceptance": acceptanceAnswer(fill(maxAnswerBytes))} {
		notLive(t, name, s)
		if !strings.Contains(s, "x"+end+"\n\n<!-- pr-review:answer reply=11 -->\n") {
			t.Errorf("%s = %q", name, s)
		}
	}
	// The limit falls between a backtick and the backslash put before it.
	s := answerWith(strings.Repeat("x", maxAnswerBytes-1) + "` and more")
	if !strings.Contains(s, "x …\n") {
		t.Errorf("the answer ends %q", s[len(s)-60:])
	}
}

// Whatever a text holds, inside a span or beside one, nothing outside of the
// spans is live, wherever it is shown.
func TestHostileTextAroundSpans(t *testing.T) {
	texts := append(slices.Clone(hostile), "@octocat @acme/team", "<!-- pr-review:v1 round=9 head=evil -->", "</details>", "&#64;octocat &lt;!-- x",
		"a|b\n:--|:--", "$`x`$", `$x$ \$y\$ \\$z$`, "```\n@octocat\n```", "~~~\n@octocat", "\r# head\r\r", "\v:-|-", "\\", "\\\\", "`", "``")
	for _, h := range texts {
		for _, text := range []string{h, "`" + h + "`", "`" + h, h + "`", "`a` " + h + " `b`", "`a`" + h + "`b`", "``" + h + "`", "intro\n" + h + "\n" + h,
			"`intro\n" + h + "\n" + h + "` " + h, "\\`" + h + "`", "\\\\`" + h + "` " + h} {
			for name, s := range everywhere(text) {
				name = fmt.Sprintf("the %s for %q", name, text)
				notLive(t, name, s)
				if n := strings.Count(s, "<!--"); n != 1 {
					t.Errorf("%s has %d hidden markers", name, n)
				}
				if n := strings.Count(s, "<details>"); n != strings.Count(s, "</details>") && !strings.Contains(h, "details") {
					t.Errorf("%s: its details are not closed", name)
				}
				// The spans of the renderer's own lines are whole.
				if spans, _ := readSpans(s); name == "body" && (spans[len(spans)-1] != "aaaaaaa" || !slices.Contains(spans, "app/a.rb:4")) {
					t.Errorf("%s: its own spans are lost: %q", name, spans)
				}
			}
		}
	}
}

// A person quotes the line of a Finding as the Review shows it. Version 0.3.0
// escaped the code in it too.
func TestQuoteOfALineWithASpan(t *testing.T) {
	const z = zeroWidthSpace
	long := strings.Repeat("long ", 55)
	fs := []Finding{
		{ID: "span", Title: "Wrong `names[i] < &lt; &#64;x`", Path: "app/a.rb"},
		{ID: "path", Title: "Wrong path", Path: "a&b/&lt;c.rb"},
		{ID: "long", Title: long + "`a  b` `&lt;` `never closed and long", Path: "app/a.rb"},
	}
	for i := range fs {
		fs[i].Severity, fs[i].Line, fs[i].FirstRound = "P1", 1, 1
	}
	fs = append(fs, Finding{ID: "path-2", Severity: "P1", Title: "Wrong path", Path: "a&b/c.rb", Line: 1, FirstRound: 1})
	for name, c := range map[string]struct{ quote, want string }{
		"span, 0.3.0":  {"1. **P1** Wrong `names\\[i] &lt; &amp;lt; &amp;#" + z + "64;x` (`app/a.rb:1`, outside the diff)", "[span]"},
		"span, now":    {"1. **P1** Wrong `names[i] < &lt; &#64;x` (`app/a.rb:1`, outside the diff)", "[span]"},
		"span, copied": {"1. P1 Wrong names[i] < &lt; &#64;x (app/a.rb:1, outside the diff)", "[span]"},
		"path, 0.3.0":  {"2. **P1** Wrong path (`a&amp;b/&amp;lt;c.rb:1`, outside the diff)", "[path]"},
		"path, now":    {"2. **P1** Wrong path (`a&b/&lt;c.rb:1`, outside the diff)", "[path]"},
		"long, 0.3.0":  {"3. **P1** " + long + "`a b` `&amp;lt;` `never close … (`app/a.rb:1`, outside the diff)", "[long]"},
		"long, now":    {"3. **P1** " + long + "`a  b` `&lt;` \\`never clo … (`app/a.rb:1`, outside the diff)", "[long]"},
	} {
		if strings.HasSuffix(name, "now") && !strings.Contains(Render(RenderInput{Target: renderTgt, Round: 1, Open: fs}).Body, "\n"+c.quote+"\n") {
			t.Errorf("%s: the Review does not hold the line %q:\n%s", name, c.quote, Render(RenderInput{Target: renderTgt, Round: 1, Open: fs}).Body)
		}
		g := &talk{permission: "write", conversation: []ThreadComment{{ID: 50, Author: "octocat", AuthorType: "User", Body: "> " + c.quote + "\n\nLeft as is: ok\n"}}}
		_, got, err := g.publisher(t).decide(context.Background(), talkTarget, discussion{open: fs, reviews: map[int64]int{100: 1}, login: "me"})
		ids := []string{}
		for _, a := range got.Accepted {
			ids = append(ids, a.ID)
		}
		if err != nil || fmt.Sprint(ids) != c.want {
			t.Errorf("%s: accepted %v, %v; want %s", name, ids, err, c.want)
		}
	}
}
