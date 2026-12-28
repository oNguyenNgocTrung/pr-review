package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/oNguyenNgocTrung/pr-review/review"
)

// result is what came of a commit that run was given.
type result int

const (
	// reviewed: a Round wrote a Review, or a saved one was there, and -post posted
	// it.
	reviewed result = iota
	// alreadyReviewed: the commit has a Review on the pull request, so there was
	// no Round.
	alreadyReviewed
	// nothingToReview: the Round found nothing a Review is written for (see
	// review.ReplayResult.Skipped).
	nothingToReview
	// forbiddenTool: a tool outside the allowed list was used. The Review is
	// written, and never posted.
	forbiddenTool
	// stopped: a push, a merge or a close canceled the context. Without a watch,
	// only Ctrl-C or a closed terminal does, and nobody asks which it was.
	stopped
	// interrupted: Ctrl-C or a closed terminal did. Only a watch tells it from stopped.
	interrupted
	// outdated: -post refused the commit, which is no longer the head of an open
	// pull request. If a Round ran, its Review is saved.
	outdated
	// usageLimit: the usage check ended the Round.
	usageLimit
	// unreachable: GitHub failed before a Round started, in a way that can pass.
	unreachable
	// unposted: the same, when a saved Review was to be posted.
	unposted
	// postFailed: a saved Review was not posted, for another reason.
	postFailed
	failed

	results // how many there are
)

// upshot is what came of a commit that run was given.
type upshot struct {
	result result
	round  int   // the Round that ran, 0 when none did
	err    error // why, for a result that is an error of run
}

// endedBy is the upshot of what err ended before a Round. run corrects it for one
// that started.
func endedBy(err error) upshot {
	var limit *review.UsageLimitError
	var notHead *review.NotHeadError
	var gitHub *review.GitHubError
	u := upshot{result: failed, err: err}
	switch {
	case errors.As(err, &limit):
		u.result = usageLimit
	case errors.Is(err, context.Canceled):
		u.result = stopped
	case errors.As(err, &notHead):
		u.result = outdated
	case errors.As(err, &gitHub) && gitHub.CanPass():
		u.result = unreachable
	}
	return u
}

// exitCode is that of a run without -watch.
func (u upshot) exitCode() int {
	switch {
	case u.err != nil:
		return 1
	case u.result == forbiddenTool:
		return 2
	}
	return 0
}

// rounds runs Rounds of a pull request, all as the same flags and settings ask.
type rounds struct {
	// replay is what does not change from one Round to the next: all but Round,
	// Last, Prior, Withdrawn and what was decided about the earlier Findings.
	replay review.ReplayConfig
	poster review.LocalPoster
	number int // of -round; 0: the next after one posted, otherwise 1
	post   bool
	stdout io.Writer
	shown  *progress
	// unposted is the commit whose saved Review the last run could not post but
	// may still, so that the next one does not print again what it is.
	unposted string
}

// run runs the Round of the commit t.SHA, and with -post posts its Review. It
// prints on stdout what came of it, but not the error of the upshot. starts is
// given the number of the Round when one starts: it does not when the commit has
// a Review, a saved one is posted, or the pull request cannot be read.
func (r *rounds) run(ctx context.Context, t review.Target, starts func(round int)) upshot {
	cfg, observe := r.replay, r.replay.Observe
	cfg.Round = max(r.number, 1)
	plan := review.PostPlan{Decisions: &review.Decisions{}} // of a first Round
	if r.post {
		var err error
		if plan, err = r.poster.Plan(ctx, t); err != nil {
			return endedBy(err)
		}
		r.warn(plan.Warnings)
		if plan.Posted != nil {
			return r.alreadyPosted(plan)
		}
		if len(cfg.Companions) == 0 {
			saved, err := r.poster.Saved(plan, observe)
			if err != nil {
				return endedBy(err)
			}
			if saved != nil {
				return r.postSaved(ctx, plan, *saved)
			}
		}
		cfg.Round = plan.Round
		fmt.Fprintf(r.stdout, "round     %d: no saved result, reviewing now and posting\n", plan.Round)
	} else if r.number == 0 && r.poster.HasRecords(t) {
		// The Round -post would run, so that its result can be read first.
		next, err := r.poster.Plan(ctx, t)
		switch {
		case errors.Is(err, review.ErrAccessUnknown):
			// A first Round instead could raise again, at a cost, what a person
			// has settled.
			return endedBy(err)
		case err != nil:
			fmt.Fprintf(r.stdout, "warning   reviewing as round 1, without earlier rounds: %v\n", err)
		case next.Posted != nil:
			return r.alreadyPosted(next)
		default:
			plan, cfg.Round = next, next.Round
			r.warn(plan.Warnings)
			fmt.Fprintf(r.stdout, "round     %d: %d earlier findings to recheck, %d accepted\n", plan.Round, len(plan.Prior), len(plan.Decisions.Accepted))
		}
	}

	cfg.Prior, cfg.Withdrawn, cfg.Decisions, cfg.Last = plan.Prior, plan.Withdrawn, plan.Decisions, plan.Last
	started := 0
	cfg.Starts = func() {
		started = cfg.Round
		starts(started)
	}
	u := r.round(ctx, t, cfg, plan)
	if u.round = started; started != 0 && u.result == unreachable {
		u.result = failed // whatever made it, the Round has been
	}
	return u
}

// postSaved is postReview for a Review that an earlier run saved.
func (r *rounds) postSaved(ctx context.Context, plan review.PostPlan, saved review.ReplayResult) upshot {
	if r.unposted != plan.Target.SHA {
		fmt.Fprintf(r.stdout, "saved     %s: posting it, no new review\n", saved.JSONOut)
		fmt.Fprintf(r.stdout, "language  %s\n", languageText(saved.Language))
	}
	r.unposted = ""
	u := r.postReview(ctx, plan, saved)
	switch u.result {
	case unreachable:
		u.result, r.unposted = unposted, plan.Target.SHA
	case failed:
		u.result = postFailed
	}
	return u
}

// round is the part of run that calls Replay, in which the Round starts.
func (r *rounds) round(ctx context.Context, t review.Target, cfg review.ReplayConfig, plan review.PostPlan) upshot {
	res, err := review.Replay(ctx, cfg, t)
	if err != nil {
		return endedBy(err)
	}
	switch code := report(r.stdout, res, cfg.KeepWorkspace); {
	case code != 0:
		return upshot{result: forbiddenTool}
	case res.Skipped != "":
		return upshot{result: nothingToReview}
	case !r.post:
		return upshot{result: reviewed}
	}
	return r.postReview(ctx, plan, res)
}

func (r *rounds) warn(warnings []string) {
	for _, w := range warnings {
		fmt.Fprintf(r.stdout, "warning   %s\n", w)
	}
}

func (r *rounds) alreadyPosted(plan review.PostPlan) upshot {
	fmt.Fprintf(r.stdout, "posted    already, round %d: %s\n", plan.Round, plan.Posted.URL)
	return upshot{result: alreadyReviewed}
}

// postReview posts res, then its answers to replies, and prints where it is.
func (r *rounds) postReview(ctx context.Context, plan review.PostPlan, res review.ReplayResult) upshot {
	end := r.shown.step("post")
	rv, err := r.poster.Post(ctx, plan, res, r.replay.Observe)
	answered := 0
	if err == nil {
		answered = r.poster.Answer(ctx, plan, res)
	}
	end(err)
	if err != nil {
		return endedBy(fmt.Errorf("review not posted: %w", err))
	}
	fmt.Fprintf(r.stdout, "posted    round %d as %s: %s\n", plan.Round, plan.Login, rv.URL)
	if answered > 0 {
		fmt.Fprintf(r.stdout, "answered  %s\n", count(answered, "thread"))
	}
	return upshot{result: reviewed}
}
