package review

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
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
	atRe      = regexp.MustCompile(`@([A-Za-z0-9])`)
	htmlTagRe = regexp.MustCompile(`(?i)<(/?(?:details|summary)\b)`)
	fenceRe   = regexp.MustCompile("(?:`{3,}|~{3,})")
	idBadRe   = regexp.MustCompile(`[^A-Za-z0-9._-]`)
	wwwRe     = regexp.MustCompile(`(?i)www\.`)
	issueRe   = regexp.MustCompile(`#([0-9])`)
	ghRe      = regexp.MustCompile(`(?i)\b(gh)-([0-9])`)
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

// cleanSpan makes agent text safe inside an inline code span, where
// markdown is not interpreted: it cannot forge a hidden marker, mention a
// GitHub user or team, close a details block or open a code fence.
func cleanSpan(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<!--", "&lt;!--")
	s = strings.ReplaceAll(s, "-->", "--&gt;")
	s = htmlTagRe.ReplaceAllString(s, "&lt;$1")
	s = atRe.ReplaceAllString(s, "@"+zeroWidthSpace+"$1")
	s = fenceRe.ReplaceAllStringFunc(s, func(m string) string {
		return m[:1] + zeroWidthSpace + m[1:]
	})
	return s
}

// clean makes agent text safe to embed as markdown, outside a code fence:
// besides what cleanSpan prevents, it can hold no raw HTML (every "<" is
// escaped), no image or link ("[" and "](" are escaped), no URL GitHub would
// turn into a link (a zero-width space follows "://" and "www."), no
// reference to an issue or pull request ("#12", "owner/repo#12", "GH-12":
// a zero-width space follows "#" and "GH-"), and no line that starts a
// heading, quote, list, rule, table row or setext underline (the first
// character is escaped). The text reads the same.
func clean(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, "-->", "--&gt;")
	s = atRe.ReplaceAllString(s, "@"+zeroWidthSpace+"$1")
	s = fenceRe.ReplaceAllStringFunc(s, func(m string) string {
		return m[:1] + zeroWidthSpace + m[1:]
	})
	s = strings.ReplaceAll(s, "[", `\[`)
	s = strings.ReplaceAll(s, "](", `]\(`)
	s = strings.ReplaceAll(s, "://", "://"+zeroWidthSpace)
	s = wwwRe.ReplaceAllString(s, "${0}"+zeroWidthSpace)
	s = issueRe.ReplaceAllString(s, "#"+zeroWidthSpace+"$1")
	s = ghRe.ReplaceAllString(s, "$1-"+zeroWidthSpace+"$2")
	return escapeLineStarts(s)
}

// escapeLineStarts puts a backslash before the first character of each line
// of s when it is #, >, -, *, +, =, _ or |, or before the dot or parenthesis
// after a leading number, so no line becomes a heading, quote, list item,
// rule, table row or setext underline.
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
		case strings.IndexByte("#>-*+=_|", c) >= 0:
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
func cleanLine(s string) string {
	return clean(strings.Join(strings.Fields(s), " "))
}

// cleanCode is for text inside an inline code span: no backticks, one line.
func cleanCode(s string) string {
	return strings.ReplaceAll(cleanSpan(strings.Join(strings.Fields(s), " ")), "`", "'")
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
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = cutBytes(s, n) + " …"
	}
	return cleanLine(s)
}

// fenceParts returns a code fence around text, longer than any backtick run
// in text: its opening line, the text, and its closing line.
func fenceParts(lang, text string) (open, body, close string) {
	text = strings.ReplaceAll(text, "<!--", "<!-"+zeroWidthSpace+"-")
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
	return fmt.Sprintf("`%s:%d`", cleanCode(path), line)
}

// loginText shows a login so that it notifies nobody.
func loginText(login string) string { return "`" + cleanCode(login) + "`" }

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
			"A person needs to decide; the author should stop pushing fixes.", in.Round)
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
		b.findings = append(b.findings, e)
	}
	if in.Decisions != nil && p1+p2 > 0 {
		b.leaveAsIs = "\n\n" + leaveAsIsNote
	}
	for _, a := range decided.Accepted {
		b.accepted = append(b.accepted, fmt.Sprintf("\n- **%s** %s (%s), left as is by %s: %s", sev(a.Severity), shortTitle(a.Title),
			location(a.Path, a.Line), loginText(a.Acceptance.Login), shortReason(a.Acceptance.Reason)))
	}
	for _, u := range in.Unverified[:min(len(in.Unverified), maxUnverifiedLines)] {
		b.unverified = append(b.unverified, fmt.Sprintf("\n- **%s** %s (%s): %s", sev(u.Severity), shortTitle(u.Title), location(u.Path, u.Line), shortReason(u.Reason)))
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
		b.diagram = "<details><summary>Diagram</summary>\n\n" + fence("mermaid", in.Data.Diagram) + "\n\n</details>"
	}
	for _, p := range in.Data.PreExisting {
		b.pre = append(b.pre, fmt.Sprintf("\n- %s (%s): %s", shortTitle(p.Title), location(p.Path, p.Line), cleanLine(p.Note)))
	}

	sha := in.Target.SHA
	short := sha
	if len(short) > 7 {
		short = short[:7]
	}
	footer := fmt.Sprintf("Reviews (%d) · Last reviewed commit: `%s`", in.Round, cleanCode(short))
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
// Pre-existing, Fixed, Accepted and Withdrawn line, each Finding whose details or line
// are gone, each Unverified and Not reviewed line (and the Unverified behind
// a dropped "and N more" line), and the Summary.
func (b *body) omitted() int {
	n := b.preCut + b.fixedCut + b.acceptedCut + b.withdrawnCut + b.unverifiedCut + b.notReviewedCut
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
// the Accepted, then the Fixed lines, last first; the details of the Findings outside the
// diff, last first; the P2 Findings, last first; then the Summary (shortened
// on a character boundary, or left out); the Not reviewed lines and the Needs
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
			if keep <= 0 {
				b.summary = ""
				break
			}
			b.summary = strings.TrimSuffix(b.summary, note)
			b.summary = cutBytes(b.summary, keep) + note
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
			shown = append(shown, "`"+cleanCode(p)+"`")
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
		shown = append(shown, "`"+cleanCode(p)+"`")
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

// write adds the text s, or as much of it as room allows (never ending
// inside a character); it reports false once it had to cut.
func (w *commentWriter) write(s string) bool {
	if w.cut {
		return false
	}
	if len(s) <= w.room {
		w.b.WriteString(s)
		w.room -= len(s)
		return true
	}
	part := cutBytes(s, w.room)
	w.b.WriteString(part)
	w.room -= len(part)
	w.cut = true
	return false
}

// whole adds the markup s only if all of it fits; it reports false, having
// added nothing, otherwise.
func (w *commentWriter) whole(s string) bool {
	if w.cut || len(s) > w.room {
		w.cut = true
		return false
	}
	return w.write(s)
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
			w.write(open)
			w.room -= len(close)
			full := w.write(quote)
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
