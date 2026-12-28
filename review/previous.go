package review

import (
	"context"
	"slices"
)

// PostedRound is a Round whose Review is on the pull request.
type PostedRound struct {
	ReviewID int64
	Round    int
	Record   RoundRecord // empty when it is not known any more
}

// Previous is what the Rounds posted so far leave for the next one: the fields
// of the same names of ReplayConfig.
type Previous struct {
	Prior     []PriorFinding
	Withdrawn []Settled
	Decisions *Decisions
	// Last is what the last Round reviewed, as its record says.
	Last LastRound
}

// Previous works out what the next Round of t's pull request starts from, given
// the Rounds posted there. It reads what people wrote about the Findings that
// the last Round left open or accepted: which are accepted now, the Replies to
// the others, and where an answer is due. login is the token's user, "" for a
// GitHub App. Without such Findings nothing is read.
func (p Publisher) Previous(ctx context.Context, t Target, login string, rounds []PostedRound) (Previous, error) {
	return p.previous(ctx, t, login, rounds, true)
}

// previous is Previous for a caller that does not look for acceptances when
// leaveAsIs is false: every such Finding is open then, and Decisions is nil.
func (p Publisher) previous(ctx context.Context, t Target, login string, rounds []PostedRound, leaveAsIs bool) (Previous, error) {
	rounds = slices.Clone(rounds)
	slices.SortStableFunc(rounds, func(a, b PostedRound) int { return a.Round - b.Round })
	out := Previous{Withdrawn: withdrawnIn(rounds)}
	if leaveAsIs {
		out.Decisions = &Decisions{}
	}
	var latest RoundRecord
	var ids []int64
	numbers := map[int64]int{}
	for _, r := range rounds {
		latest = r.Record
		ids = append(ids, r.ReviewID)
		numbers[r.ReviewID] = r.Round
	}
	out.Last = LastRound{Commit: latest.Commit, Base: latest.Base}
	tracked := append(findingIDs(latest.Open), acceptedIDs(latest.Accepted)...)
	if leaveAsIs {
		out.Decisions.Late = latest.AnswersDue
	}
	if len(tracked) == 0 {
		return out, nil
	}
	comments, err := p.ReviewComments(ctx, t)
	if err != nil {
		return Previous{}, err
	}
	open := slices.Clone(latest.Open)
	if leaveAsIs {
		open, *out.Decisions, err = p.decide(ctx, t, discussion{open: latest.Open, accepted: latest.Accepted, reviews: numbers, rounds: rounds, comments: comments, login: login})
		if err != nil {
			return Previous{}, err
		}
		// A thread that this Round answers gets no older answer beside that. One
		// that it does not look at may still have a Finding with an open one's id.
		for _, a := range latest.AnswersDue {
			if !slices.ContainsFunc(out.Decisions.Unanswered, func(th UnansweredThread) bool { return th.ThreadID == a.ThreadID }) {
				out.Decisions.Late = append(out.Decisions.Late, a)
			}
		}
	} else {
		for _, a := range latest.Accepted {
			open = append(open, a.Finding)
		}
	}
	for _, f := range open {
		out.Prior = append(out.Prior, PriorFinding{Finding: f})
	}
	out.Prior = Threads(out.Prior, withoutAnswers(comments, login), ids)
	return out, nil
}

func withdrawnIn(rounds []PostedRound) (out []Settled) {
	for _, r := range rounds {
		out = append(out, r.Record.Withdrawn...)
	}
	return out
}
