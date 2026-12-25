package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/oNguyenNgocTrung/pr-review/review"
)

// result is what came of one Round at one commit.
type result int

const (
	// reviewed: the Round wrote its Review, or a saved one was there, and -post
	// posted it.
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
	// stopped: the context of the Round was canceled.
	stopped
	// outdated: -post refused the commit, which is no longer the head of an open
	// pull request. A Round may have run, and its Review is saved then.
	outdated
	// usageLimit: the usage check ended the Round.
	usageLimit
	failed
)

// outcome is how a Round ended. err says why, and is set for stopped,
// outdated, usageLimit and failed only.
type outcome struct {
	result result
	err    error
}

// ended is the outcome of a Round that err ended.
func ended(err error) outcome {
	var limit *review.UsageLimitError
	var notHead *review.NotHeadError
	switch {
	case errors.As(err, &limit):
		return outcome{usageLimit, err}
	case errors.Is(err, context.Canceled):
		return outcome{stopped, err}
	case errors.As(err, &notHead):
		return outcome{outdated, err}
	}
	return outcome{failed, err}
}

// exitCode is that of a run of this one Round.
func (o outcome) exitCode() int {
	switch {
	case o.err != nil:
		return 1
	case o.result == forbiddenTool:
		return 2
	}
	return 0
}

// rounds runs Rounds of a pull request, all as the same flags and settings ask.
type rounds struct {
	// replay is what does not change from one Round to the next: all but Round,
	// Prior and Withdrawn.
	replay review.ReplayConfig
	poster review.LocalPoster
	number int // of -round; 0: the next after one posted, otherwise 1
	post   bool
	stdout io.Writer
	shown  *progress
}

// run runs the Round of the commit t.SHA, and with -post posts its Review. It
// prints on stdout what came of it, but not the error of the outcome. starts is
// given the number of the Round when one starts: it does not when the commit has
// a Review, or a saved one is posted.
func (r *rounds) run(ctx context.Context, t review.Target, starts func(round int)) outcome {
	cfg, observe := r.replay, r.replay.Observe
	cfg.Round = max(r.number, 1)
	var plan review.PostPlan
	if r.post {
		var err error
		if plan, err = r.poster.Plan(ctx, t); err != nil {
			return ended(err)
		}
		r.warn(plan.Warnings)
		if plan.Posted != nil {
			return r.alreadyPosted(plan)
		}
		if len(cfg.Companions) == 0 {
			saved, err := r.poster.Saved(plan, observe)
			if err != nil {
				return ended(err)
			}
			if saved != nil {
				fmt.Fprintf(r.stdout, "saved     %s: posting it, no new review\n", saved.JSONOut)
				fmt.Fprintf(r.stdout, "language  %s\n", languageText(saved.Language))
				return r.postReview(ctx, plan, *saved)
			}
		}
		cfg.Round = plan.Round
		fmt.Fprintf(r.stdout, "round     %d: no saved result, reviewing now and posting\n", plan.Round)
	} else if r.number == 0 && r.poster.HasRecords(t) {
		// The Round -post would run, so that its result can be read first.
		next, err := r.poster.Plan(ctx, t)
		switch {
		case err != nil:
			fmt.Fprintf(r.stdout, "warning   reviewing as round 1, without earlier rounds: %v\n", err)
		case next.Posted != nil:
			return r.alreadyPosted(next)
		default:
			plan, cfg.Round = next, next.Round
			r.warn(plan.Warnings)
			fmt.Fprintf(r.stdout, "round     %d: %d earlier findings to recheck\n", plan.Round, len(plan.Prior))
		}
	}

	cfg.Prior, cfg.Withdrawn = plan.Prior, plan.Withdrawn
	starts(cfg.Round)
	res, err := review.Replay(ctx, cfg, t)
	if err != nil {
		return ended(err)
	}
	switch code := report(r.stdout, res, cfg.KeepWorkspace); {
	case code != 0:
		return outcome{result: forbiddenTool}
	case res.Skipped != "":
		return outcome{result: nothingToReview}
	case !r.post:
		return outcome{result: reviewed}
	}
	return r.postReview(ctx, plan, res)
}

func (r *rounds) warn(warnings []string) {
	for _, w := range warnings {
		fmt.Fprintf(r.stdout, "warning   %s\n", w)
	}
}

func (r *rounds) alreadyPosted(plan review.PostPlan) outcome {
	fmt.Fprintf(r.stdout, "posted    already, round %d: %s\n", plan.Round, plan.Posted.URL)
	return outcome{result: alreadyReviewed}
}

// postReview posts res and prints where it is.
func (r *rounds) postReview(ctx context.Context, plan review.PostPlan, res review.ReplayResult) outcome {
	end := r.shown.step("post")
	rv, err := r.poster.Post(ctx, plan, res, r.replay.Observe)
	end(err)
	if err != nil {
		return ended(fmt.Errorf("review not posted: %w", err))
	}
	fmt.Fprintf(r.stdout, "posted    round %d as %s: %s\n", plan.Round, plan.Login, rv.URL)
	return outcome{result: reviewed}
}
