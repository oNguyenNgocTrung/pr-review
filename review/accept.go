package review

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// acceptSign is how a Reply that accepts a Finding starts, in any letter case.
const acceptSign = "Left as is:"

// Acceptance is the comment by which a person with write access decided to leave
// a Finding as is.
type Acceptance struct {
	Login  string    `json:"login"`
	Reason string    `json:"reason"` // text from outside: never print it as it is
	At     time.Time `json:"at"`
	// CommentID is the Reply, or the comment of the pull request's conversation
	// when Conversation is set.
	CommentID    int64 `json:"comment_id"`
	Conversation bool  `json:"conversation,omitempty"`
	// TextSHA256 is that of the comment, in hex, to tell when it was edited.
	TextSHA256 string `json:"text_sha256"`
}

// AcceptedFinding is a Finding that a person with write access decided to leave
// as is. It is not open, and not fixed or withdrawn either.
type AcceptedFinding struct {
	Finding
	Acceptance Acceptance `json:"acceptance"`
}

// Refusal is why an acceptance does not count.
type Refusal string

const (
	RefusedSeverity    Refusal = "severity"      // only a P1 or a P2 can be accepted
	RefusedNoWrite     Refusal = "no write"      // the person has no write access
	RefusedUnconfirmed Refusal = "not confirmed" // GitHub does not say whether they have
	// RefusedOtherSeverity: the Finding was a P0 or less severe when the
	// acceptance was written, and was raised again since.
	RefusedOtherSeverity Refusal = "other severity"
)

// RefusedAcceptance is an acceptance that does not count: the Finding stays open.
type RefusedAcceptance struct {
	FindingID string  `json:"finding_id"`
	Login     string  `json:"login"`
	Why       Refusal `json:"why"`
}

// UnansweredThread is the thread of a Finding with a Reply newer than the last
// one the Reviewer answered.
type UnansweredThread struct {
	FindingID string `json:"finding_id"`
	ThreadID  int64  `json:"thread_id"` // the inline comment that starts it
	ReplyID   int64  `json:"reply_id"`  // the newest Reply
}

// discussion is what Publisher.decide works from.
type discussion struct {
	// open and accepted are the Findings the last Round left, each with its
	// FirstRound.
	open     []Finding
	accepted []AcceptedFinding
	// reviews has the Round of each of the Reviewer's Reviews, by its id.
	reviews map[int64]int
	// rounds are the Rounds posted, in their order (see raisings).
	rounds []PostedRound
	// comments are the pull request's inline comments (see ReviewComments).
	comments []ThreadComment
	// login is the token's user; "" for a GitHub App, which has none.
	login string
}

// Decisions is what people decided about the Findings of the last Round, and
// where they wait for an answer.
type Decisions struct {
	// Accepted are the Findings left as is, which are not open.
	Accepted []AcceptedFinding `json:",omitempty"`
	// Refused are the acceptances that do not count, at most one for each open
	// Finding.
	Refused []RefusedAcceptance `json:",omitempty"`
	// Unanswered are the threads to answer once the Round has settled their
	// Findings, open and accepted ones.
	Unanswered []UnansweredThread `json:",omitempty"`
	// Late are answers of the last Round that GitHub did not take, in threads
	// that are not in Unanswered.
	Late []Answer `json:",omitempty"`
}

// value is d, or no decisions for nil, which is that of a caller that does not
// ask for them.
func (d *Decisions) value() Decisions {
	if d == nil {
		return Decisions{}
	}
	return *d
}

// ParseAcceptance returns the reason a Reply gives for leaving a Finding as is;
// ok is false when the Reply is not an acceptance: its first line that is not
// blank does not start with acceptSign, or no text follows. What GitHub does not
// show, HTML comments, is no text.
func ParseAcceptance(body string) (reason string, ok bool) {
	body = strings.TrimSpace(body)
	if len(body) < len(acceptSign) || !strings.EqualFold(body[:len(acceptSign)], acceptSign) {
		return "", false
	}
	reason = strings.TrimSpace(htmlCommentRe.ReplaceAllString(body[len(acceptSign):], ""))
	visible := func(r rune) bool { return unicode.IsGraphic(r) && !unicode.IsSpace(r) }
	return cutRunes(reason, maxReplyChars), strings.ContainsFunc(reason, visible)
}

var htmlCommentRe = regexp.MustCompile(`(?s)<!--.*?-->`)

// loginRe matches what can be the login of a person.
var loginRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// sign is an acceptance as somebody wrote it, whether it counts or not.
type sign struct {
	comment ThreadComment
	Acceptance
}

func newSign(c ThreadComment, reason string, conversation bool) sign {
	return sign{c, Acceptance{Login: c.Author, Reason: reason, At: c.At, CommentID: c.ID, Conversation: conversation, TextSHA256: textHash(c.Body)}}
}

func textHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// decide finds which Findings of d are accepted now. A Finding is accepted by
// the newest Reply in its threads (see threadsOf) that says so (see
// ParseAcceptance) and counts: the Finding is a P1 or a P2, and the Reply is
// from a person with write access to t's repository. The acceptance the last
// Round recorded for it counts without asking GitHub about that person again, as
// long as the same comment is there with the same text.
//
// For a Finding that a Review raised without an inline comment (see raisings),
// the comments of the pull request's conversation count too, each for the
// Finding that it quotes (see quoted), when they were written after that Review
// and before one that gave it a thread; only then are they read.
//
// Each person is asked about once. An answer that GitHub refuses makes the
// acceptance count for nothing; any other error is returned, that of such a
// question as an ErrAccessUnknown.
//
// open are the Findings to recheck: those that were open and are not accepted
// now, then those whose acceptance is gone.
func (p Publisher) decide(ctx context.Context, t Target, d discussion) (open []Finding, out Decisions, err error) {
	tracked := slices.Clone(d.open)
	for _, a := range d.accepted {
		tracked = append(tracked, a.Finding)
	}
	raised := make([][]raising, len(tracked))
	for i, f := range tracked {
		raised[i] = raisings(f, d)
	}
	// recorded is the acceptance that the last Round recorded for tracked[i]. An
	// open Finding has none, also when it has the id of an accepted one.
	recorded := func(i int) (Acceptance, bool) {
		if i < len(d.open) {
			return Acceptance{}, false
		}
		return d.accepted[i-len(d.open)].Acceptance, true
	}
	alone := func(i int) bool {
		was, _ := recorded(i)
		return was.Conversation || slices.ContainsFunc(raised[i], func(r raising) bool { return r.root == 0 })
	}
	var conversation []ThreadComment
	posted := map[int]time.Time{} // when the Review of a Round was, by its number
	for i := range tracked {
		if !alone(i) {
			continue
		}
		if conversation, err = p.ConversationComments(ctx, t); err != nil {
			return nil, Decisions{}, err
		}
		reviews, err := p.Reviews(ctx, t)
		if err != nil {
			return nil, Decisions{}, err
		}
		for _, rv := range reviews {
			if n, ours := d.reviews[rv.ID]; ours {
				posted[n] = rv.At
			}
		}
		break
	}
	// at is the last raising of tracked[i] that was there when c was written; ok is
	// false when there was none.
	at := func(c ThreadComment, i int, conversation bool) (last raising, ok bool) {
		for _, r := range raised[i] {
			after := !posted[r.round].IsZero() && c.At.After(posted[r.round])
			if r.root != 0 && !conversation {
				after = c.ID > r.root // exact, where the time is in seconds
			}
			if after {
				last, ok = r, true
			}
		}
		return last, ok
	}
	inConversation := quoted(tracked, conversation, func(c ThreadComment, i int) bool {
		_, ok := at(c, i, true)
		return ok
	})

	refusals := map[string]Refusal{} // by login in lower case; "" counts
	for i, f := range tracked {
		var signs []sign
		for _, th := range threadsOf(raised[i], d) {
			for _, c := range th.replies {
				if reason, ok := ParseAcceptance(c.Body); ok && c.AuthorType == "User" {
					signs = append(signs, newSign(c, reason, false))
				}
			}
			if last := th.newest(); last > th.answered {
				out.Unanswered = append(out.Unanswered, UnansweredThread{FindingID: f.ID, ThreadID: th.root, ReplyID: last})
			}
		}
		for _, s := range inConversation[i] {
			if r, _ := at(s.comment, i, true); r.root == 0 { // else it had a thread to write in
				signs = append(signs, s)
			}
		}
		// Ids tell the order of the comments of threads, and of those of the
		// conversation, but not of one of each.
		slices.SortStableFunc(signs, func(a, b sign) int { return cmp.Or(b.At.Compare(a.At), cmp.Compare(b.CommentID, a.CommentID)) })
		was, stands := recorded(i)
		if stands {
			in := d.comments
			if was.Conversation {
				in = conversation
			}
			stands = slices.ContainsFunc(in, func(c ThreadComment) bool { return c.ID == was.CommentID && textHash(c.Body) == was.TextSHA256 })
		}
		var accepted *Acceptance
		var refused *RefusedAcceptance
		if f.Severity != "P1" && f.Severity != "P2" {
			if len(signs) > 0 {
				refused = &RefusedAcceptance{f.ID, signs[0].Login, RefusedSeverity}
			}
			signs, stands = nil, false
		}
		for _, s := range signs {
			if stands && s.CommentID == was.CommentID {
				break
			}
			if r, _ := at(s.comment, i, s.Conversation); r.severity == "P0" || severityRank[f.Severity] < severityRank[r.severity] {
				if refused == nil {
					refused = &RefusedAcceptance{f.ID, s.Login, RefusedOtherSeverity}
				}
				continue
			}
			login := strings.ToLower(s.Login)
			why, known := refusals[login]
			if !known {
				if why, err = p.refusal(ctx, t, s.Login); err != nil {
					return nil, Decisions{}, fmt.Errorf("%w: %w", ErrAccessUnknown, err)
				}
				refusals[login] = why
			}
			if why == "" {
				accepted = &s.Acceptance
				break
			}
			if refused == nil {
				refused = &RefusedAcceptance{f.ID, s.Login, why}
			}
		}
		if accepted == nil && stands {
			accepted = &was
		}
		switch {
		case accepted != nil:
			out.Accepted = append(out.Accepted, AcceptedFinding{Finding: f, Acceptance: *accepted})
			continue
		case refused != nil:
			out.Refused = append(out.Refused, *refused)
		}
		open = append(open, f)
	}
	slices.SortStableFunc(out.Accepted, func(a, b AcceptedFinding) int { return compareFindings(a.Finding, b.Finding) })
	return open, out, nil
}

// ErrAccessUnknown means that GitHub could not say now whether a person who
// wrote an acceptance has write access. It may the next time.
var ErrAccessUnknown = errors.New("review: whether a person has write access is not known")

// refusal is why an acceptance of login does not count, as far as it depends on
// who wrote it; "" when it counts.
func (p Publisher) refusal(ctx context.Context, t Target, login string) (Refusal, error) {
	if !loginRe.MatchString(login) {
		return RefusedUnconfirmed, nil // GitHub names nobody, as for a deleted account
	}
	permission, err := p.Permission(ctx, t, login)
	switch {
	case errors.Is(err, ErrForbidden), errors.Is(err, ErrNotFound):
		return RefusedUnconfirmed, nil
	case err != nil:
		return "", err
	case permission == "admin", permission == "write":
		return "", nil
	}
	return RefusedNoWrite, nil
}

// thread is that of a Finding's inline comment.
type thread struct {
	root     int64
	replies  []ThreadComment // without the Reviewer's answers
	answered int64           // the newest Reply that one of its answers names
}

// newest is the id of the newest Reply, 0 when there is none. GitHub gives ids
// in the order comments are written.
func (th thread) newest() (id int64) {
	for _, c := range th.replies {
		id = max(id, c.ID)
	}
	return id
}

// roots are the inline comments of f's id in the Reviews of d, by the Round of
// each.
func roots(f Finding, d discussion) map[int]int64 {
	out := map[int]int64{}
	for _, c := range d.comments {
		if round, ours := d.reviews[c.ReviewID]; c.InReplyTo == 0 && ours && markedFinding(c.Body) == cleanID(f.ID) {
			out[round] = max(out[round], c.ID)
		}
	}
	return out
}

// raising is a Round whose Review raised a Finding, or raised it again.
type raising struct {
	round    int
	severity string // the Finding's, from then on
	root     int64  // its inline comment in that Review; 0 when it has none
}

// raisings are those of f since when it is open without a gap, the last being
// that of its FirstRound. A Finding found again in the Round that rechecked it as
// fixed was never gone: the record of the Round before has it. After a gap, a
// Finding with the same id is another one.
func raisings(f Finding, d discussion) []raising {
	all := roots(f, d)
	out := []raising{{f.FirstRound, f.Severity, all[f.FirstRound]}}
	for i := len(d.rounds) - 1; i >= 0; i-- {
		last := out[0].round
		if d.rounds[i].Round >= last {
			continue
		}
		if d.rounds[i].Round != last-1 {
			break // nothing is known of the Round before
		}
		before := slices.Clone(d.rounds[i].Record.Open)
		for _, a := range d.rounds[i].Record.Accepted {
			before = append(before, a.Finding)
		}
		j := slices.IndexFunc(before, func(b Finding) bool { return cleanID(b.ID) == cleanID(f.ID) })
		if j < 0 {
			break
		}
		out = slices.Insert(out, 0, raising{before[j].FirstRound, before[j].Severity, all[before[j].FirstRound]})
	}
	return out
}

// threadsOf finds the threads of a Finding, the newest first: one for each
// inline comment that raised it. Another of the same id is that of a Finding that
// is gone, also when somebody writes there later.
func threadsOf(raised []raising, d discussion) []thread {
	var out []thread
	for _, r := range slices.Backward(raised) {
		if r.root != 0 {
			out = append(out, threadFrom(r.root, d.comments, d.login))
		}
	}
	return out
}

func threadFrom(root int64, comments []ThreadComment, login string) thread {
	th := thread{root: root}
	for _, c := range comments {
		if c.InReplyTo != root {
			continue
		}
		if reply, ok := answeredReply(c, login); ok {
			th.answered = max(th.answered, reply)
		} else {
			th.replies = append(th.replies, c)
		}
	}
	return th
}

// quoted finds in the comments of a pull request's conversation the acceptances
// of people, by the index in fs of the Finding each is for: a quote with a line
// that shows the Finding, and the text after the quote being an acceptance. When
// the quote fits several of fs, the one whose place it names is meant; when that
// is not one either, none is. A comment may quote several Findings, each with an
// acceptance of its own. It is for none that was raised after it was written, as
// after says of a comment and an index.
func quoted(fs []Finding, comments []ThreadComment, after func(ThreadComment, int) bool) map[int][]sign {
	out := map[int][]sign{}
	for _, c := range comments {
		if c.AuthorType != "User" {
			continue
		}
		for _, q := range quotes(c.Body) {
			reason, ok := ParseAcceptance(q.after)
			if !ok {
				continue
			}
			var fits []int
			for i, f := range fs {
				if after(c, i) && q.shows(f) {
					fits = append(fits, i)
				}
			}
			if len(fits) > 1 {
				fits = slices.DeleteFunc(fits, func(i int) bool { return !q.hasPlace(fs[i].Path, fs[i].Line) })
			}
			if len(fits) == 1 {
				out[fits[0]] = append(out[fits[0]], newSign(c, reason, true))
			}
		}
	}
	return out
}

// quotedBlock is a block of quoted lines of a comment, plain (see plain), and the text
// between it and the next one.
type quotedBlock struct {
	lines []string
	after string
}

func quotes(body string) []quotedBlock {
	var out []quotedBlock
	inQuote, inCode := false, false
	for _, line := range strings.Split(body, "\n") {
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "```") || strings.HasPrefix(text, "~~~") {
			inCode = !inCode
		}
		rest, isQuote := strings.CutPrefix(text, ">")
		isQuote = isQuote && !inCode
		switch {
		case isQuote && !inQuote:
			out = append(out, quotedBlock{lines: []string{plain(rest)}})
		case isQuote:
			out[len(out)-1].lines = append(out[len(out)-1].lines, plain(rest))
		case len(out) > 0:
			out[len(out)-1].after += line + "\n"
		}
		inQuote = isQuote
	}
	return out
}

// placeRe matches the end of a place as the Review shows it, in plain text.
var placeRe = regexp.MustCompile(`:[0-9]+[,)]`)

// shows is whether a line of q holds the title of f, whole or as the Review
// shortens it, and no place in another file after it.
func (q quotedBlock) shows(f Finding) bool {
	titles := []string{plain(f.Title), plain(strings.TrimSuffix(shortTitle(f.Title), " …")),
		plain(cutBytes(collapseSpace(f.Title), maxTitleBytes))} // as version 0.3.0 shortened it
	return slices.ContainsFunc(q.lines, func(line string) bool {
		return slices.ContainsFunc(titles, func(title string) bool {
			if !holds(line, title) {
				return false
			}
			_, rest, _ := strings.Cut(line, title)
			return !placeRe.MatchString(rest) ||
				slices.ContainsFunc(shownNames(f.Path), func(name string) bool { return holds(rest, name) })
		})
	})
}

func (q quotedBlock) hasPlace(path string, line int) bool {
	return slices.ContainsFunc(shownNames(fmt.Sprintf("%s:%d", path, line)), func(place string) bool {
		return slices.ContainsFunc(q.lines, func(l string) bool { return holds(l, place) })
	})
}

// shownNames are the forms, plain (see plain), in which a Review shows name: that
// of codeSpan, and that of version 0.3.1, which wrote no character out.
func shownNames(name string) []string {
	return []string{plain(codeSpan(name)), plain(strings.ReplaceAll(plainBreaks(name), "`", "'"))}
}

// holds is whether part is in s, and not as a piece of a longer word, number or
// path.
func holds(s, part string) bool {
	if part == "" {
		return false
	}
	inWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	for from := 0; ; {
		i := strings.Index(s[from:], part)
		if i < 0 {
			return false
		}
		before, after := []rune(s[:from+i]), []rune(s[from+i+len(part):])
		first, last := []rune(part)[0], []rune(part)[len([]rune(part))-1]
		if (len(before) == 0 || !inWord(first) || !inWord(before[len(before)-1]) && before[len(before)-1] != '/') &&
			(len(after) == 0 || !inWord(last) || !inWord(after[0])) {
			return true
		}
		from += i + len(string(first))
	}
}

// ampRe matches an ampersand written as an entity, as often as that was done.
var ampRe = regexp.MustCompile(`&(?:amp;)+`)

// plain is s in lower case without what differs between a title and a quote of
// the Review that shows it: Markdown marks, HTML entities, characters that are
// not seen, and white space beyond one space. An entity in the title itself is
// read too, however often it was escaped: up to version 0.3.0 the Review escaped
// the code between backticks, and since then it does not.
func plain(s string) string {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune("*_`~\\[]", r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	return strings.ToLower(collapseSpace(html.UnescapeString(ampRe.ReplaceAllString(s, "&"))))
}
