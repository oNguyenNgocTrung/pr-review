package review

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Answer is a comment to post in the thread of a previous Finding, after
// somebody wrote there: what the Round made of the Finding, and why.
type Answer struct {
	UnansweredThread
	// Body ends with a hidden marker that names ReplyID.
	Body string `json:"body"`
}

// answerMarkerRe matches the hidden marker an Answer ends with. Anywhere else in
// a comment it is text that somebody copied.
var answerMarkerRe = regexp.MustCompile(`<!-- pr-review:answer reply=([1-9][0-9]*) -->\s*$`)

// answeredReply is the Reply that c, if it is one of the Reviewer's own answers,
// was written after. Only a comment of login or of a Bot can be one, as with
// Reviews (see LocalPoster).
func answeredReply(c ThreadComment, login string) (reply int64, ok bool) {
	if c.AuthorType != "Bot" && (login == "" || !strings.EqualFold(c.Author, login)) {
		return 0, false
	}
	m := answerMarkerRe.FindStringSubmatch(c.Body)
	if m == nil {
		return 0, false
	}
	reply, err := strconv.ParseInt(m[1], 10, 64)
	return reply, err == nil
}

// withoutAnswers returns comments without the Reviewer's own answers, which are written
// by login, the token's user, or by a Bot: what Threads is to be given.
func withoutAnswers(comments []ThreadComment, login string) []ThreadComment {
	var out []ThreadComment
	for _, c := range comments {
		if _, own := answeredReply(c, login); !own {
			out = append(out, c)
		}
	}
	return out
}

// maxAnswerBytes is the most bytes of the reason an Answer gives.
const maxAnswerBytes = 1000

func newAnswer(to UnansweredThread, round int, state, reason string) Answer {
	return Answer{to, fmt.Sprintf("**Round %d: %s.** %s\n\n<!-- pr-review:answer reply=%d -->\n", round, state, reason, to.ReplyID)}
}

// settledRound is what a Round made of its previous Findings.
type settledRound struct {
	n                int
	rechecked        []PriorFinding // those with a recheck call
	answers          []Recheck      // of those calls
	errs             []error
	tookForFixed     []Settled // by the recheck; fixed is without those found again
	fixed, withdrawn []Settled
	accepted         []AcceptedFinding
	refused          []RefusedAcceptance
}

// answersDue are the late answers of d about Findings that are not open again,
// then an Answer to each unanswered thread of d whose Finding the Round settled:
// it was rechecked or is accepted. The others stay unanswered.
func (r settledRound) answersDue(d Decisions, open []Finding) []Answer {
	var out []Answer
	for _, a := range d.Late {
		if !slices.ContainsFunc(open, func(f Finding) bool { return f.ID == a.FindingID }) {
			out = append(out, a)
		}
	}
	for _, th := range d.Unanswered {
		if state, reason := r.outcome(th.FindingID); state != "" {
			out = append(out, newAnswer(th, r.n, state, reason))
		}
	}
	return out
}

// outcome is the state of the previous Finding id after the Round, and why, as
// inert text; "" when the Round did not settle it.
func (r settledRound) outcome(id string) (state, reason string) {
	for _, a := range r.accepted {
		if a.ID == id {
			return "accepted", fmt.Sprintf("Left as is by %s: %s", loginText(a.Acceptance.Login), shortLine(a.Acceptance.Reason, maxAnswerBytes))
		}
	}
	for i, p := range r.rechecked {
		if p.ID != id {
			continue
		}
		if r.errs[i] != nil {
			return "", ""
		}
		is := func(s Settled) bool { return s.ID == id }
		a := r.answers[i]
		reason = shortLine(a.Reason, maxAnswerBytes)
		switch {
		case slices.ContainsFunc(r.fixed, is):
			return "fixed", reason
		case slices.ContainsFunc(r.withdrawn, is):
			return "withdrawn", reason
		case slices.ContainsFunc(r.tookForFixed, is):
			reason = "The recheck took it for fixed, but this Round found it again."
		case a.Status == "fixed", a.Status == "withdrawn":
			reason = "The recheck quoted no code that shows it is " + a.Status + "."
		case a.Status != "open":
			return "", ""
		}
		if why := refusalText(r.refused, id); why != "" {
			reason = why + " " + reason
		}
		return "still open", reason
	}
	return "", ""
}

// PostAnswers posts answers in the threads of t's pull request. It reads the
// threads again first and passes over an answer that is no longer due: one that
// is there already, or whose Reply or thread was deleted. login is the token's
// user, "" for a GitHub App. failed are the answers GitHub did not take, for the
// next Round to post, and errs says why.
func (p Publisher) PostAnswers(ctx context.Context, t Target, login string, answers []Answer) (posted int, failed []Answer, errs []error) {
	if len(answers) == 0 {
		return 0, nil, nil
	}
	comments, err := p.ReviewComments(ctx, t)
	if err != nil {
		return 0, answers, []error{err}
	}
	for i, a := range answers {
		if ctx.Err() != nil {
			return posted, append(failed, answers[i:]...), append(errs, ctx.Err())
		}
		there := slices.ContainsFunc(comments, func(c ThreadComment) bool { return c.ID == a.ThreadID })
		th := threadFrom(a.ThreadID, comments, login)
		due := slices.ContainsFunc(th.replies, func(c ThreadComment) bool { return c.ID > th.answered && c.ID <= a.ReplyID })
		if !there || !due {
			continue
		}
		if err := p.ReplyToComment(ctx, t, a.ThreadID, a.Body); err != nil {
			failed, errs = append(failed, a), append(errs, err)
			continue
		}
		posted++
	}
	return posted, failed, errs
}
