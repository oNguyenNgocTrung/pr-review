package review

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Inline is one comment anchored to a line of the diff.
type Inline struct {
	Path string
	Line int
	Body string
}

// Review is the markdown body of one pull request review plus its inline
// comments.
type Review struct {
	Body     string
	Comments []Inline
}

// RenderInput is everything Render needs.
type RenderInput struct {
	Target Target
	Round  int
	Data   Data      // Summary, Diagram and PreExisting are used
	Open   []Finding // result of Gate, ordered P0, P1, P2, path, line
	// HeldBack are the Findings that are listed only (see ReplayResult.HeldBack).
	HeldBack []Finding
	// Unverified are the Candidates that need a human check: those Assemble
	// could not settle, then those Gate dropped.
	Unverified []Unverified
	Anchors    Anchors
	Observe    bool
	// NotReviewed are the changed files the reviewer could not see: those of
	// Prepared.Files with a Kind.
	NotReviewed []ChangedFile
	// DiffParts is the number of parts the diff was cut into, and
	// UnreadParts those the hunt call did not read in full.
	DiffParts   int
	UnreadParts []DiffPart
	// Elapsed is how long the Round has taken so far; shown in the footer
	// when not zero.
	Elapsed time.Duration
	// Fixed and Withdrawn are the previous Findings this Round settled (see
	// Carry).
	Fixed, Withdrawn []Settled
	// Escalated adds a line after the verdict saying a person must decide.
	Escalated bool
	// Decisions are about the previous Findings; its Accepted are not among
	// Open. When not nil, a line says how to leave a P1 or P2 as is.
	Decisions *Decisions
}

// leaveAsIsNote is the line that RenderInput.Decisions adds.
const leaveAsIsNote = "To leave a P1 or P2 as is, reply `" + acceptSign + " <reason>` in its thread. If it has no thread, " +
	"quote its line in a new comment and write that below the quote. This takes write access and counts from the next review."

// heldBackNote says why the Findings of RenderInput.HeldBack are only listed.
const heldBackNote = "New small problems, in files that did not change since the last posted review: " +
	"they do not count, and have no inline comment."

// observeNote is the line a Review has in Observe mode.
const observeNote = "Observe mode: the Merge Gate stays open regardless of findings."

const zeroWidthSpace = "​"

const (
	// maxUnverifiedLines is the most Unverified the Review lists; the JSON
	// result keeps them all.
	maxUnverifiedLines = 20
	// maxNotReviewedPaths is the most paths one line of "## Not reviewed" names.
	maxNotReviewedPaths = 10
)

// notReviewedLabels are the lines of "## Not reviewed", in order.
var notReviewedLabels = []struct{ kind, label string }{
	{KindAgentConfig, "Agent configuration"},
	{KindSymlink, "Symlinks"},
	{KindSubmodule, "Submodules"},
	{KindLarge, "Files over 1 MB"},
	{KindCollision, "Name collisions"},
	{KindBinary, "Binary files"},
}

const (
	// maxBodyBytes is the most bytes of a Review body (GitHub refuses
	// longer ones); see fitBody.
	maxBodyBytes = 60000
	// maxCommentBytes is the most bytes of one inline comment body.
	maxCommentBytes = 10000
)

var (
	atRe     = regexp.MustCompile(`@([A-Za-z0-9])`)
	tildesRe = regexp.MustCompile("~{3,}")
	idBadRe  = regexp.MustCompile(`[^A-Za-z0-9._-]`)
	wwwRe    = regexp.MustCompile(`(?i)(www)\.`)
	issueRe  = regexp.MustCompile(`#([0-9])`)
	// ghRe: GitHub makes a link of "éGH-1" too, but not of "HIGH-1".
	ghRe = regexp.MustCompile(`(^|[^A-Za-z0-9])((?i:gh)\\?-)([0-9])`)
	// dollarRe takes a backslash that escapes the dollar sign with it, but not one
	// that is itself escaped.
	dollarRe = regexp.MustCompile(`((?:\\\\)*)(\\?\$)`)
	// lineBreakRe also matches the indent of the next line, which is no part of
	// the text.
	lineBreakRe = regexp.MustCompile(`\n[ \t]*`)
	// whiteSpaceRe also matches the white space of Unicode, such as U+00A0.
	whiteSpaceRe = regexp.MustCompile(`[\s\p{Z}]+`)
)

const (
	// maxIDChars is the most characters of a Finding id (see uniqueIDs and
	// cleanID), which the inline comment's hidden marker carries.
	maxIDChars = 64
	// maxTitleBytes is the most bytes of a model-written title in a line of
	// the Review body; a longer one is shortened, not dropped.
	maxTitleBytes = 300
	// maxReasonBytes is the same for a model-written reason (of a Withdrawn
	// or an Unverified line).
	maxReasonBytes = 400
)

// clean makes agent text safe to embed as markdown, outside a code fence. The
// code spans of s stay as they are (see breakMarkers); the rest is made inert by
// cleanText.
func clean(s string) string {
	var out strings.Builder
	for _, p := range textParts(s) {
		if p.code {
			out.WriteString(breakMarkers(p.s))
		} else {
			out.WriteString(cleanText(p.s))
		}
	}
	return escapeLineStarts(out.String())
}

// lineFeeds writes a carriage return, with its line feed if it has one, as a line
// break, as GitHub reads it.
func lineFeeds(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// plainBreaks is lineFeeds of s with every other control character but a tab as a
// space: some of GitHub's rules take a vertical tab or a form feed for white
// space.
func plainBreaks(s string) string {
	return strings.Map(func(r rune) rune {
		if isControl(r) {
			return ' '
		}
		return r
	}, lineFeeds(s))
}

// isControl is whether r is a control character other than a line feed and a tab.
func isControl(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }

// isHidden is whether r is a format character of Unicode, which is not seen but
// may hide or reorder the text around it. The zero-width ones that emoji and some
// scripts need, and the tool writes itself, are not, nor are the Arabic number
// signs, which are seen.
func isHidden(r rune) bool {
	return unicode.Is(unicode.Cf, r) && (r < '\u200b' || r > '\u200d') && !unicode.Is(unicode.Prepended_Concatenation_Mark, r)
}

// writeOut writes each character of s for which is holds as its code, such as
// "[U+202E]".
func writeOut(s string, is func(rune) bool) string {
	var out strings.Builder
	for _, r := range s {
		if is(r) {
			fmt.Fprintf(&out, "[U+%04X]", r)
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// textPart is a piece of a text: a code span with its backticks, or what is
// between two spans.
type textPart struct {
	s    string
	code bool
}

// textParts cuts s into its code spans, as CommonMark finds them, and the text
// around them. In the text every backtick has a backslash before it. So GitHub
// reads the same spans, and nothing that comes after s pairs with a backtick of
// it. A span is written on one line, with a space for a line break in it, which is
// how GitHub shows it.
func textParts(s string) []textPart {
	s = writeOut(plainBreaks(s), isHidden)
	var parts []textPart
	var text strings.Builder
	endText := func() {
		if text.Len() > 0 {
			parts = append(parts, textPart{s: text.String()})
			text.Reset()
		}
	}
	alone := map[int]int{} // by the length of a run of backticks: up to where it has no partner
	for i := 0; i < len(s); {
		n := 1
		switch pair := s[i:min(i+2, len(s))]; {
		case pair == `\\` || pair == "\\`": // a backslash or a backtick as itself
			n = 2
			text.WriteString(pair)
		case s[i] != '`':
			text.WriteByte(s[i])
		default:
			n = backticks(s[i:])
			end, ok := 0, false
			if i >= alone[n] { // else the search would end where it did before
				if end, ok = spanEnd(s[i:]); !ok {
					alone[n] = i + end
				}
			}
			if !ok {
				text.WriteString(strings.Repeat("\\`", n))
				break
			}
			n = end
			endText()
			parts = append(parts, textPart{lineBreakRe.ReplaceAllString(s[i:i+n], " "), true})
		}
		i += n
	}
	endText()
	return parts
}

// backticks is the number of backticks s starts with.
func backticks(s string) int { return len(s) - len(strings.TrimLeft(s, "`")) }

// maxBackticks is the longest run of backticks that GitHub takes for the start of
// a code span; CommonMark sets no limit.
const maxBackticks = 80

// spanEnd is the end of the code span that s, which starts with a backtick, starts
// with. When that run of backticks has no partner in its paragraph, ok is false
// and end is where the search for one ended. A run of three or more may be a code
// fence, so its partner must be on its line.
func spanEnd(s string) (end int, ok bool) {
	run := backticks(s)
	if run > maxBackticks {
		return run, false
	}
	for i := run; i < len(s); {
		switch {
		case s[i] == '`':
			n := backticks(s[i:])
			i += n
			if n == run {
				return i, true
			}
		case s[i] == '\n' && (run >= 3 || endsParagraph(s[i+1:])):
			return i, false
		default:
			i++
		}
	}
	return len(s), false
}

// endsParagraph is whether the first line of s is blank, or may start a block
// that ends the paragraph before it.
func endsParagraph(s string) bool {
	line, _, _ := strings.Cut(s, "\n")
	text := strings.TrimLeft(line, " \t")
	return text == "" || strings.HasPrefix(text, "```") || strings.HasPrefix(text, "~~~") || escapeLineStarts(line) != line
}

// cleanText makes text outside a code span inert: it can hold no hidden marker
// or raw HTML (every "<" is escaped), no mention of a GitHub user or team, no
// fence of tildes (for backticks see textParts), no image or link ("[" and "]("
// are escaped), no URL GitHub would turn into a link, which would also take the
// first backtick of a span after it ("://" and the dot of "www." are escaped, and
// a zero-width space follows them), and no reference to an issue or pull request
// ("#12", "owner/repo#12", "GH-12": a zero-width space follows "#" and "GH-"),
// and no math (a zero-width space stands before every "$", as two may come from
// two texts; after it, GitHub would still show math). A commit SHA stays a link:
// it leads into the same repository and tells nobody. The text reads the same.
func cleanText(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, "-->", "--&gt;")
	s = atRe.ReplaceAllString(s, "@"+zeroWidthSpace+"$1")
	s = tildesRe.ReplaceAllStringFunc(s, func(m string) string {
		return m[:1] + zeroWidthSpace + m[1:]
	})
	s = strings.ReplaceAll(s, "[", `\[`)
	s = strings.ReplaceAll(s, "](", `]\(`)
	s = strings.ReplaceAll(s, "://", `\://`+zeroWidthSpace)
	s = wwwRe.ReplaceAllString(s, `$1\.`+zeroWidthSpace)
	s = dollarRe.ReplaceAllString(s, "${1}"+zeroWidthSpace+"$2")
	s = issueRe.ReplaceAllString(s, "#"+zeroWidthSpace+"$1")
	return ghRe.ReplaceAllString(s, "$1$2"+zeroWidthSpace+"$3")
}

// breakMarkers keeps s, which is code that GitHub shows as it is, from holding a
// hidden marker: this tool and others look for those in the raw text.
func breakMarkers(s string) string {
	return strings.ReplaceAll(s, "<!--", "<!-"+zeroWidthSpace+"-")
}

// escapeLineStarts puts a backslash before the first character of each line
// of s when it is #, >, -, *, +, =, _ or |, or a colon before a dash, or before
// the dot or parenthesis after a leading number, so no line becomes a heading,
// quote, list item, rule, setext underline, or the row or the delimiter row of a
// table (which would cut the code spans in it at each "|").
func escapeLineStarts(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		j := 0
		for j < len(l) && (l[j] == ' ' || l[j] == '\t') {
			j++
		}
		if j == len(l) {
			continue
		}
		switch c := l[j]; {
		case strings.IndexByte("#>-*+=_|", c) >= 0, strings.HasPrefix(l[j:], ":-"):
			lines[i] = l[:j] + `\` + l[j:]
		case c >= '0' && c <= '9':
			k := j
			for k < len(l) && l[k] >= '0' && l[k] <= '9' {
				k++
			}
			if k < len(l) && (l[k] == '.' || l[k] == ')') {
				lines[i] = l[:k] + `\` + l[k:]
			}
		}
	}
	return strings.Join(lines, "\n")
}

// cleanLine is clean for text that must stay on one line.
func cleanLine(s string) string { return clean(oneLine(s)) }

// oneLine writes s on one line, with one space for white space outside its code
// spans.
func oneLine(s string) string {
	var out strings.Builder
	for _, p := range textParts(s) {
		if !p.code {
			p.s = whiteSpaceRe.ReplaceAllString(p.s, " ")
		}
		out.WriteString(p.s)
	}
	return strings.TrimSpace(out.String())
}

// codeSpan shows s, such as a path or a login, as code on one line, with each
// control character and each one that is not seen written out. A backtick becomes
// "'", so nothing in s ends the span.
func codeSpan(s string) string {
	s = writeOut(s, func(r rune) bool { return unicode.IsControl(r) || isHidden(r) })
	s = breakMarkers(strings.ReplaceAll(collapseSpace(s), "`", "'"))
	if s == "" {
		s = " " // two backticks with nothing between them would be no span
	}
	return "`" + s + "`"
}

// sev returns a known severity, or a fixed placeholder.
func sev(s string) string {
	if _, ok := severityRank[s]; ok {
		return s
	}
	return "P?"
}

// cleanID is s cut to maxIDChars characters, each character outside
// [A-Za-z0-9._-] replaced by "_".
func cleanID(s string) string { return idBadRe.ReplaceAllString(cutRunes(s, maxIDChars), "_") }

// cutRunes returns the first n characters of s.
func cutRunes(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// shortTitle is cleanLine of s, first shortened to maxTitleBytes on a
// character boundary, with " …", when longer.
func shortTitle(s string) string { return shortLine(s, maxTitleBytes) }

// shortReason is shortTitle with maxReasonBytes.
func shortReason(s string) string { return shortLine(s, maxReasonBytes) }

// shortLine is cleanLine of s, first shortened to n bytes on a character
// boundary, with " …", when longer.
func shortLine(s string, n int) string {
	s = oneLine(s)
	if len(s) > n {
		cut := cutBytes(s, n)
		if s[len(cut)] == '`' {
			cut = strings.TrimSuffix(cut, `\`) // the one oneLine wrote before it
		}
		s = cut + " …"
	}
	return clean(s)
}

// fenceParts returns a code fence around text, longer than any backtick run
// in text: its opening line, the text, and its closing line. A character of text
// that is not seen is written out.
func fenceParts(lang, text string) (open, body, close string) {
	text = breakMarkers(writeOut(lineFeeds(text), func(r rune) bool { return isControl(r) || isHidden(r) }))
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	f := strings.Repeat("`", max(3, longest+1))
	return f + lang + "\n", strings.TrimRight(text, "\n"), "\n" + f
}

// fence wraps text in a code fence longer than any backtick run in text.
func fence(lang, text string) string {
	open, body, close := fenceParts(lang, text)
	return open + body + close
}

func location(path string, line int) string {
	return codeSpan(fmt.Sprintf("%s:%d", path, line))
}

// loginText shows a login so that it notifies nobody.
func loginText(login string) string { return codeSpan(login) }

// refusalText says why the acceptance of the Finding id did not count; "" when
// refused has none.
func refusalText(refused []RefusedAcceptance, id string) string {
	for _, r := range refused {
		if r.FindingID != id {
			continue
		}
		why := "a P0 cannot be left as is" // RefusedSeverity
		switch r.Why {
		case RefusedNoWrite:
			why = loginText(r.Login) + " has no write access to this repository"
		case RefusedOtherSeverity:
			why = "it was written when the finding had another severity; write a new one, an edit is not enough"
		case RefusedUnconfirmed:
			why = "the write access of " + loginText(r.Login) + " could not be confirmed"
		}
		return "\"" + strings.TrimSuffix(acceptSign, ":") + "\" did not count: " + why + "."
	}
	return ""
}

// cutBytes returns the longest prefix of s of at most n bytes that does not
// end inside a UTF-8 character.
func cutBytes(s string, n int) string {
	if n >= len(s) {
		return s
	}
	if n <= 0 {
		return ""
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// cutInert is cutBytes for text that clean returned, which it does not cut inside
// a code span, an escape or an entity either: what is left of one would be read
// in another way. It ends before it instead.
func cutInert(s string, n int) string {
	if n >= len(s) {
		return s
	}
	end := 0
	for next := 0; next <= n; {
		end = next
		size := 1
		switch s[end] {
		case '`':
			size, _ = spanEnd(s[end:]) // in such text every backtick is of a span
		case '\\':
			if s[end+1:] != "" && s[end+1] < utf8.RuneSelf {
				size = 2
			}
		case '&':
			size = max(1, strings.IndexByte(s[end:], ';')+1)
		}
		next += size
	}
	return cutBytes(s, end)
}

// Render builds the review body and one inline comment per anchorable
// Finding. The body is at most maxBodyBytes (see fitBody), each comment at
// most maxCommentBytes (see inlineBody). Every text the model wrote is
// cleaned before the renderer adds its own headings, list markers and
// hidden markers.
func Render(in RenderInput) Review {
	decided := in.Decisions.value()
	p0, p1, p2 := Count(in.Open)
	verdict := "No blocking issue found."
	switch {
	case !GateOpen(in.Open):
		verdict = fmt.Sprintf("Merge Gate closed: %d P0, %d P1 open.", p0, p1)
	case p2 > 0:
		verdict = fmt.Sprintf("No blocking issue found. Minor findings: %d.", p2)
	}
	if n := len(in.Unverified); n > 0 {
		verdict += fmt.Sprintf(" Needs a human check: %d.", n)
	}
	if n := len(decided.Accepted); n > 0 {
		verdict += fmt.Sprintf(" Accepted: %d.", n)
	}
	if n := len(in.HeldBack); n > 0 {
		verdict += fmt.Sprintf(" Held back: %d.", n)
	}
	byKind := map[string][]string{}
	for _, f := range in.NotReviewed {
		byKind[f.Kind] = append(byKind[f.Kind], f.Path)
	}
	if n := len(byKind[KindAgentConfig]) + len(byKind[KindSymlink]) + len(byKind[KindSubmodule]) + len(byKind[KindCollision]); n > 0 {
		verdict += fmt.Sprintf(" Not reviewed: %d changed files.", n)
	}
	if n := len(in.UnreadParts); n > 0 {
		verdict += fmt.Sprintf(" Diff not fully read: %d of %d parts.", n, in.DiffParts)
	}
	b := body{head: fmt.Sprintf("## Confidence Score: %d/5\n\n%s", Score(in.Open, in.Round), verdict)}
	if in.Escalated {
		b.head += fmt.Sprintf("\nEscalated: P0 or P1 findings are still open after %d rounds. "+
			"A person needs to decide; the author should stop pushing fixes. "+
			"Step back and reconsider the approach instead of making another small fix.", in.Round)
	}
	if in.Observe {
		b.head += "\n\n" + observeNote
	}

	var comments []Inline
	for i, f := range in.Open {
		loc := location(f.Path, f.Line)
		e := bodyFinding{rank: severityRank[sev(f.Severity)], show: true, showDetail: true}
		if sev(f.Severity) == "P?" {
			e.rank = severityRank["P2"]
		}
		switch {
		case f.FirstRound > 0 && f.FirstRound < in.Round:
			// Carried: its thread, or its details, are in the Review of the
			// Round that raised it.
			e.line = fmt.Sprintf("\n%d. **%s** %s (%s) (open since round %d)", i+1, sev(f.Severity), shortTitle(f.Title), loc, f.FirstRound)
		case in.Anchors.Has(f.Path, f.Line):
			e.line = fmt.Sprintf("\n%d. **%s** %s (%s)", i+1, sev(f.Severity), shortTitle(f.Title), loc)
			comments = append(comments, Inline{Path: f.Path, Line: f.Line, Body: inlineBody(f)})
		default:
			e.line = fmt.Sprintf("\n%d. **%s** %s (%s, outside the diff)", i+1, sev(f.Severity), shortTitle(f.Title), loc)
			e.detail = fmt.Sprintf("\n   **Problem:** %s\n   **What breaks:** %s\n   **Fix:** %s",
				cleanLine(f.Problem), cleanLine(f.Breaks), cleanLine(f.Fix))
		}
		if why := refusalText(decided.Refused, f.ID); why != "" {
			e.line += ". " + why
		}
		if also := alsoAt(f.Places); also != "" {
			e.line += "\n   Also at: " + also
		}
		b.findings = append(b.findings, e)
	}
	if in.Decisions != nil && p1+p2 > 0 {
		b.leaveAsIs = "\n\n" + leaveAsIsNote
	}
	for _, f := range in.HeldBack {
		line := fmt.Sprintf("\n- **%s** %s (%s)", sev(f.Severity), shortTitle(f.Title), location(f.Path, f.Line))
		if also := alsoAt(f.Places); also != "" {
			line += "\n  Also at: " + also
		}
		b.heldBack = append(b.heldBack, line)
	}
	for _, a := range decided.Accepted {
		b.accepted = append(b.accepted, fmt.Sprintf("\n- **%s** %s (%s), left as is by %s: %s", sev(a.Severity), shortTitle(a.Title),
			location(a.Path, a.Line), loginText(a.Acceptance.Login), shortReason(a.Acceptance.Reason)))
	}
	for _, u := range in.Unverified[:min(len(in.Unverified), maxUnverifiedLines)] {
		line := fmt.Sprintf("\n- **%s** %s (%s): %s", sev(u.Severity), shortTitle(u.Title), location(u.Path, u.Line), shortReason(u.Reason))
		if also := alsoAt(u.Places); also != "" {
			line += "\n  Also at: " + also
		}
		b.unverified = append(b.unverified, line)
	}
	if more := len(in.Unverified) - maxUnverifiedLines; more > 0 {
		b.unverifiedMore = fmt.Sprintf("\n- and %d more", more)
		b.unverifiedHidden = more
	}
	b.fixedSince = in.Round - 1
	for _, s := range in.Fixed {
		b.fixed = append(b.fixed, fmt.Sprintf("\n- **%s** %s (%s)", sev(s.Severity), shortTitle(s.Title), location(s.Path, s.Line)))
	}
	for _, s := range in.Withdrawn {
		b.withdrawn = append(b.withdrawn, fmt.Sprintf("\n- **%s** %s (%s): %s", sev(s.Severity), shortTitle(s.Title), location(s.Path, s.Line), shortReason(s.Reason)))
	}
	b.summary = clean(strings.TrimSpace(in.Data.Summary))
	b.notReviewed = notReviewedLines(byKind)
	if line := unreadPartsLine(in.UnreadParts, in.DiffParts); line != "" {
		b.notReviewed = append(b.notReviewed, line)
	}
	if strings.TrimSpace(in.Data.Diagram) != "" {
		// Mermaid could not draw it with characters written out.
		diagram := strings.Map(func(r rune) rune {
			if isHidden(r) {
				return ' '
			}
			return r
		}, plainBreaks(in.Data.Diagram))
		b.diagram = "<details><summary>Diagram</summary>\n\n" + fence("mermaid", diagram) + "\n\n</details>"
	}
	for _, p := range in.Data.PreExisting {
		b.pre = append(b.pre, fmt.Sprintf("\n- %s (%s): %s", shortTitle(p.Title), location(p.Path, p.Line), cleanLine(p.Note)))
	}

	sha := in.Target.SHA
	short := sha
	if len(short) > 7 {
		short = short[:7]
	}
	footer := fmt.Sprintf("Reviews (%d) · Last reviewed commit: %s", in.Round, codeSpan(short))
	if in.Elapsed != 0 {
		footer += " · Reviewed in " + seconds(in.Elapsed)
	}
	b.footer = fmt.Sprintf("%s\n<!-- pr-review:v1 round=%d head=%s -->", footer, in.Round, cleanID(sha))

	return Review{Body: fitBody(&b, maxBodyBytes), Comments: comments}
}

// body is a Review body in parts, each of which fitBody may leave out.
type body struct {
	head             string // score heading and verdict, never left out
	findings         []bodyFinding
	leaveAsIs        string   // follows the findings, or ""
	heldBack         []string // list items, each starting "\n"
	heldBackCut      int      // trailing heldBack lines left out
	accepted         []string // list items, each starting "\n"
	acceptedCut      int      // trailing accepted lines left out
	unverified       []string // list items, each starting "\n"
	unverifiedMore   string   // "\n- and N more", or ""
	unverifiedHidden int      // the N of unverifiedMore
	unverifiedCut    int      // trailing unverified lines left out
	fixed            []string // list items, each starting "\n"
	fixedCut         int      // trailing fixed lines left out
	fixedSince       int      // the N of "## Fixed since round N"
	withdrawn        []string // list items, each starting "\n"
	withdrawnCut     int      // trailing withdrawn lines left out
	summary          string   // cleaned text
	summaryCut       bool     // summary shortened or left out
	notReviewed      []string // list items, each starting "\n"
	notReviewedCut   int      // trailing notReviewed lines left out
	diagram          string   // the whole <details> block, or ""
	diagramCut       bool
	pre              []string // list items, each starting "\n"
	preCut           int      // trailing pre lines left out
	footer           string   // footer line and hidden marker, never left out
}

// bodyFinding is one Finding's entry in "## Findings": its numbered line
// and, outside the diff, its details.
type bodyFinding struct {
	line, detail     string
	rank             int // 0 P0, 1 P1, 2 P2 (or unknown)
	show, showDetail bool
}

// omitted counts the items left out or shortened: the Diagram, each
// Pre-existing, Held back, Fixed, Accepted and Withdrawn line, each Finding whose details or line
// are gone, each Unverified and Not reviewed line (and the Unverified behind
// a dropped "and N more" line), and the Summary.
func (b *body) omitted() int {
	n := b.preCut + b.fixedCut + b.acceptedCut + b.heldBackCut + b.withdrawnCut + b.unverifiedCut + b.notReviewedCut
	if b.unverifiedCut > 0 {
		n += b.unverifiedHidden // the "and N more" line goes with them
	}
	if b.diagramCut {
		n++
	}
	if b.summaryCut {
		n++
	}
	for _, f := range b.findings {
		if !f.show || (f.detail != "" && !f.showDetail) {
			n++
		}
	}
	return n
}

// String renders b, with a "Truncated" line before the footer when anything
// was left out.
func (b *body) String() string {
	sections := []string{b.head}
	switch {
	case len(b.findings) == 0:
		sections = append(sections, "## Findings\n\nNo findings.")
	default:
		var s strings.Builder
		for _, f := range b.findings {
			if !f.show {
				continue
			}
			s.WriteString(f.line)
			if f.showDetail {
				s.WriteString(f.detail)
			}
		}
		if s.Len() > 0 { // no heading over nothing when every Finding is left out
			sections = append(sections, "## Findings\n"+s.String()+b.leaveAsIs)
		}
	}
	if shown := b.heldBack[:len(b.heldBack)-b.heldBackCut]; len(shown) > 0 {
		sections = append(sections, "<details><summary>Held back</summary>\n\n"+heldBackNote+"\n"+strings.Join(shown, "")+"\n\n</details>")
	}
	if shown := b.unverified[:len(b.unverified)-b.unverifiedCut]; len(shown) > 0 {
		more := b.unverifiedMore
		if b.unverifiedCut > 0 {
			more = ""
		}
		sections = append(sections, "## Needs a human check\n"+strings.Join(shown, "")+more)
	}
	if shown := b.accepted[:len(b.accepted)-b.acceptedCut]; len(shown) > 0 {
		sections = append(sections, "## Accepted\n"+strings.Join(shown, ""))
	}
	if shown := b.fixed[:len(b.fixed)-b.fixedCut]; len(shown) > 0 {
		sections = append(sections, fmt.Sprintf("## Fixed since round %d\n", b.fixedSince)+strings.Join(shown, ""))
	}
	if shown := b.withdrawn[:len(b.withdrawn)-b.withdrawnCut]; len(shown) > 0 {
		sections = append(sections, "## Withdrawn\n"+strings.Join(shown, ""))
	}
	if b.summary != "" || !b.summaryCut {
		sections = append(sections, "## Summary\n\n"+b.summary)
	}
	if shown := b.notReviewed[:len(b.notReviewed)-b.notReviewedCut]; len(shown) > 0 {
		sections = append(sections, "## Not reviewed\n"+strings.Join(shown, ""))
	}
	if b.diagram != "" && !b.diagramCut {
		sections = append(sections, b.diagram)
	}
	if shown := b.pre[:len(b.pre)-b.preCut]; len(shown) > 0 {
		sections = append(sections, "## Pre-existing\n"+strings.Join(shown, ""))
	}
	if n := b.omitted(); n > 0 {
		sections = append(sections, fmt.Sprintf("Truncated: %d items not shown.", n))
	}
	sections = append(sections, b.footer)
	return strings.Join(sections, "\n\n") + "\n"
}

// fitBody renders b within limit bytes. While it is too long it leaves out,
// in this order: the Diagram; the Pre-existing, last first; the Withdrawn, then
// the Accepted, then the Fixed, then the Held back lines, last first; the details
// of the Findings outside the diff, last first; the P2 Findings, last first; then the Summary (shortened,
// see cutInert, or left out); the Not reviewed lines and the Needs
// a human check lines, last first; and last the P1 then the P0 Findings. The
// verdict, which counts every Finding, the Escalated line, the footer and the
// hidden marker are always kept, and nothing is ever cut inside a code fence
// (the Diagram, the only one, goes whole).
func fitBody(b *body, limit int) string {
	out := b.String()
	fits := func() bool { out = b.String(); return len(out) <= limit }
	if len(out) <= limit {
		return out
	}
	b.diagramCut = b.diagram != ""
	for b.preCut < len(b.pre) && !fits() {
		b.preCut++
	}
	for b.withdrawnCut < len(b.withdrawn) && !fits() {
		b.withdrawnCut++
	}
	for b.acceptedCut < len(b.accepted) && !fits() {
		b.acceptedCut++
	}
	for b.fixedCut < len(b.fixed) && !fits() {
		b.fixedCut++
	}
	for b.heldBackCut < len(b.heldBack) && !fits() {
		b.heldBackCut++
	}
	for i := len(b.findings) - 1; i >= 0 && !fits(); i-- {
		b.findings[i].showDetail = false
	}
	dropFindings := func(rank int) {
		for i := len(b.findings) - 1; i >= 0 && !fits(); i-- {
			if b.findings[i].rank == rank {
				b.findings[i].show = false
			}
		}
	}
	dropFindings(2)
	if !fits() && b.summary != "" {
		b.summaryCut = true
		const note = " …"
		for !fits() && b.summary != "" {
			keep := len(b.summary) - (len(out) - limit) - len(note)
			b.summary = cutInert(strings.TrimSuffix(b.summary, note), keep)
			if b.summary != "" {
				b.summary += note
			}
		}
	}
	for b.notReviewedCut < len(b.notReviewed) && !fits() {
		b.notReviewedCut++
	}
	for b.unverifiedCut < len(b.unverified) && !fits() {
		b.unverifiedCut++
	}
	dropFindings(1)
	dropFindings(0)
	fits()
	return out
}

// notReviewedLines returns the lines of "## Not reviewed" listing the paths
// of each kind in byKind, each starting "\n".
func notReviewedLines(byKind map[string][]string) []string {
	var lines []string
	for _, l := range notReviewedLabels {
		paths := byKind[l.kind]
		if len(paths) == 0 {
			continue
		}
		shown := make([]string, 0, maxNotReviewedPaths)
		for _, p := range paths[:min(len(paths), maxNotReviewedPaths)] {
			shown = append(shown, codeSpan(p))
		}
		line := fmt.Sprintf("\n- %s (%d): %s", l.label, len(paths), strings.Join(shown, ", "))
		if more := len(paths) - maxNotReviewedPaths; more > 0 {
			line += fmt.Sprintf(" and %d more", more)
		}
		lines = append(lines, line)
	}
	return lines
}

// unreadPartsLine is the "## Not reviewed" line naming the changed files in
// the parts of the diff the hunt call did not read; empty when it read all.
func unreadPartsLine(unread []DiffPart, total int) string {
	if len(unread) == 0 {
		return ""
	}
	var paths []string
	for _, p := range unread {
		for _, path := range p.Paths {
			if !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		}
	}
	shown := make([]string, 0, maxNotReviewedPaths)
	for _, p := range paths[:min(len(paths), maxNotReviewedPaths)] {
		shown = append(shown, codeSpan(p))
	}
	line := fmt.Sprintf("\n- Diff not read by the reviewer (%d of %d parts, %d files): %s", len(unread), total, len(paths), strings.Join(shown, ", "))
	if more := len(paths) - maxNotReviewedPaths; more > 0 {
		line += fmt.Sprintf(" and %d more", more)
	}
	return line
}

// seconds prints d rounded to the second, like 3m37s or 45s.
func seconds(d time.Duration) string { return d.Round(time.Second).String() }

// commentWriter builds an inline comment body within a byte budget,
// remembering whether it had to cut.
type commentWriter struct {
	b    strings.Builder
	room int
	cut  bool
}

// write adds s, which is text that clean returned, or as much of it as room
// allows (see cutInert); it reports false once it had to cut.
func (w *commentWriter) write(s string) bool { return w.add(s, cutInert) }

// writeRaw is write for what clean did not return, such as markup of the tool or
// text in a code fence: it cuts between any two characters.
func (w *commentWriter) writeRaw(s string) bool { return w.add(s, cutBytes) }

func (w *commentWriter) add(s string, cut func(s string, n int) string) bool {
	if w.cut {
		return false
	}
	part := cut(s, w.room)
	w.b.WriteString(part)
	w.room -= len(part)
	w.cut = len(part) < len(s)
	return !w.cut
}

// whole adds the markup s only if all of it fits; it reports false, having
// added nothing, otherwise.
func (w *commentWriter) whole(s string) bool {
	if w.cut || len(s) > w.room {
		w.cut = true
		return false
	}
	return w.writeRaw(s)
}

// inlineBody renders a Finding's inline comment within maxCommentBytes. When
// it must cut, it closes the code fence and the details block it is in, adds
// a line saying the comment was cut, and still ends with the Finding's
// hidden marker.
func inlineBody(f Finding) string {
	marker := fmt.Sprintf("<!-- pr-review:finding id=%s -->\n", cleanID(f.ID))
	const (
		closeDetails = "\n\n</details>\n\n"
		note         = "_Comment truncated._\n\n"
	)
	w := &commentWriter{room: maxCommentBytes - len(marker) - len(closeDetails) - len(note)}
	section := func(label, text string) bool {
		return w.whole(label) && w.write(text) && w.whole("\n\n")
	}
	inDetails := false
	func() {
		if !w.whole("**"+sev(f.Severity)+" · ") || !w.write(cleanLine(f.Title)) || !w.whole("**\n\n") ||
			!section("**Problem:**\n", clean(strings.TrimSpace(f.Problem))) ||
			!section("**What breaks:**\n", clean(strings.TrimSpace(f.Breaks))) ||
			!section("**Fix:**\n", clean(strings.TrimSpace(f.Fix))) ||
			len(f.Places) > 0 && !section("**Also at:**\n", alsoAt(f.Places)) ||
			!w.whole("<details><summary>Evidence</summary>\n") {
			return
		}
		inDetails = true
		for _, ev := range f.Evidence {
			open, quote, close := fenceParts("", ev.Quote)
			if !w.whole("\n" + location(ev.Path, ev.Line) + "\n") {
				return
			}
			// Open the fence only with room to close it.
			if w.room < len(open)+len(close)+1 {
				w.cut = true
				return
			}
			w.writeRaw(open)
			w.room -= len(close)
			full := w.writeRaw(quote)
			w.b.WriteString(close)
			if !full || !w.whole("\n") {
				return
			}
		}
		if w.whole("\nReach: ") && w.write(cleanLine(f.Reach)) && w.whole("\n\n</details>\n\n") {
			inDetails = false
		}
	}()
	out := w.b.String()
	if !w.cut {
		return out + marker
	}
	if inDetails {
		out += closeDetails
	} else {
		out += "\n\n"
	}
	return out + note + marker
}
