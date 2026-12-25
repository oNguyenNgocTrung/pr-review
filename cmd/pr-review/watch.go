package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/review"
)

const (
	// askEvery is how often a watch asks GitHub for the pull request.
	askEvery = time.Minute
	// settleTime is how long a head must stay the same before its Round: several
	// pushes in a row get one.
	settleTime = time.Minute

	defaultIdle      = 30 * time.Minute
	defaultMaxRounds = 5
)

// clock is the time a watch goes by.
type clock interface {
	now() time.Time
	// wait returns after d, or with the error of ctx once that is done.
	wait(ctx context.Context, d time.Duration) error
}

// watchClock is replaced by tests.
var watchClock clock = wallClock{}

type wallClock struct{}

func (wallClock) now() time.Time { return time.Now() }

func (wallClock) wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// watch reviews the head of a pull request, then each new one, until there is a
// reason to stop.
type watch struct {
	rounds    *rounds
	target    review.Target // its SHA is not used
	idle      time.Duration
	maxRounds int
	clock     clock
	// ask is how often GitHub is asked, and settle how long a head must stay.
	ask, settle time.Duration
	shown       *progress
	stderr      io.Writer // for errors

	started  int        // Rounds
	failed   bool       // one or more of them
	lostAt   time.Time  // since when GitHub cannot be reached; zero: it can
	told     waitingFor // what showWaiting last said
	stopLife func()     // ends its signs of life
}

// waitingFor is what a watch waits for between Rounds.
type waitingFor struct {
	head  string    // pushed at since, and to be reviewed; "" for a push
	since time.Time // or the end of the last Round
	lost  time.Time // watch.lostAt
}

// run watches until there is a reason to stop, says which, and returns the exit
// code.
func (w *watch) run(ctx context.Context) int {
	w.stopLife = func() {}
	why, code, err := w.loop(ctx)
	w.stopLife()
	if err != nil {
		return fail(w.stderr, err)
	}
	if w.failed {
		why += "; a Round failed"
		if code == 0 {
			code = 1
		}
	}
	w.say("stopped after %s: %s", count(w.started, "Round"), why)
	return code
}

const interrupted = "interrupted"

// loop is run without its last line. err is why the watch could not start.
func (w *watch) loop(ctx context.Context) (why string, code int, err error) {
	pr, err := w.request(ctx)
	switch {
	case ctx.Err() != nil:
		return interrupted, 0, nil
	case err != nil:
		return "", 0, err
	}
	var (
		done  string          // the head that needs no Round any more
		next  = pr.HeadSHA    // the head that needs one, "" when there is none
		since = w.clock.now() // the last push seen, or the end of the last Round
		ready = true          // next needs no time to settle: it is the first
	)
	for {
		now := w.clock.now()
		switch {
		case err != nil:
		case pr.State != "open":
			return closed(pr), 0, nil
		case pr.HeadSHA == done:
			next = ""
		case pr.HeadSHA != next:
			next, since = pr.HeadSHA, now
		}
		switch {
		case err == nil && next != "" && (ready || now.Sub(since) >= w.settle):
			w.stopLife()
			w.told = waitingFor{}
			o, news := w.review(ctx, next)
			if why, code, stop := w.after(ctx, o, news); stop {
				return why, code, nil
			}
			done, next, since, ready = next, "", w.clock.now(), false
			if o.result == stopped || o.result == outdated {
				done = "" // should it be the head again, it still needs a Round
			}
			if o.result == outdated && news == nil {
				if pr, err = w.read(ctx); ctx.Err() != nil {
					return interrupted, 0, nil
				}
				continue
			}
			if news != nil {
				pr = *news
				continue
			}
		case now.Sub(since) >= w.idle && (next == "" || err != nil):
			why := "nothing was pushed for " + rounded(w.idle)
			if err != nil {
				why += ", and GitHub could not be reached since " + timeOfDay(w.lostAt)
			}
			if next != "" {
				why += notReviewed(next)
			}
			return why, 0, nil
		}
		w.showWaiting(waitingFor{next, since, w.lostAt})
		d := w.ask
		if next == "" {
			d = min(d, max(since.Add(w.idle).Sub(w.clock.now()), 0))
		}
		if w.clock.wait(ctx, d) != nil {
			return interrupted, 0, nil
		}
		if pr, err = w.read(ctx); ctx.Err() != nil {
			return interrupted, 0, nil
		}
	}
}

// after says whether the watch ends with a Round that came to o, and why. news
// is the pull request that made the watch stop that Round, if any.
func (w *watch) after(ctx context.Context, o outcome, news *review.PullRequest) (why string, code int, stop bool) {
	switch {
	case o.result == forbiddenTool:
		return "Claude used a tool outside the allowed list", o.exitCode(), true
	case o.result == usageLimit:
		return "a Claude usage limit is reached or nearly reached", 0, true
	case ctx.Err() != nil:
		return interrupted, 0, true
	case news != nil && news.State != "open":
		return closed(*news), 0, true
	case w.started >= w.maxRounds:
		why = "the limit of this watch"
		if news != nil {
			why += notReviewed(news.HeadSHA)
		}
		return why, 0, true
	}
	return "", 0, false
}

func notReviewed(sha string) string { return fmt.Sprintf("; %.7s is not reviewed", sha) }

func closed(pr review.PullRequest) string {
	if pr.Merged {
		return "the pull request is merged"
	}
	return "the pull request is closed"
}

// review runs the Round of the head sha, and stops it when the pull request gets
// another head or is no longer open: news is the pull request then.
func (w *watch) review(ctx context.Context, sha string) (o outcome, news *review.PullRequest) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for w.clock.wait(ctx, w.ask) == nil {
			pr, err := w.read(ctx)
			if err != nil || ctx.Err() != nil || (pr.State == "open" && pr.HeadSHA == sha) {
				continue // also when the Round has just ended: the loop asks again
			}
			what := closed(pr)
			if pr.State == "open" {
				what = fmt.Sprintf("%.7s was pushed", pr.HeadSHA)
			}
			w.say("%s, stopping the Round of %.7s", what, sha)
			news = &pr
			stop()
		}
	}()
	t, start := w.target, w.clock.now()
	t.SHA = sha
	round := 0 // until one starts
	o = w.rounds.run(ctx, t, func(n int) {
		w.started++
		round = n
		w.say("%.7s: Round %d started, %d of at most %d in this watch", sha, n, w.started, w.maxRounds)
	})
	stop()
	<-ended
	if o.result == failed {
		w.failed = true
	}
	if o.result == failed || o.result == usageLimit {
		fail(w.stderr, o.err)
	}
	if round == 0 {
		w.say("%.7s: %s, no Round", sha, withoutRound[o.result])
	} else {
		w.say("%.7s: Round %d %s, %s", sha, round, cmp.Or(howRoundEnded[o.result], "done"), rounded(w.clock.now().Sub(start)))
	}
	return o, news
}

// howRoundEnded is what a watch says of a Round that ended other than "done".
var howRoundEnded = map[result]string{
	nothingToReview: "done, nothing to review",
	outdated:        "done, not posted: the pull request has changed",
	stopped:         "stopped",
	usageLimit:      "stopped",
	failed:          "failed",
}

// withoutRound is what a watch says of a head for which no Round started.
var withoutRound = map[result]string{
	reviewed:        "its saved Review is posted",
	alreadyReviewed: "it already has a Review",
	outdated:        "the pull request has changed",
	stopped:         "stopped",
	failed:          "failed",
}

// request asks GitHub for the pull request.
func (w *watch) request(ctx context.Context) (review.PullRequest, error) {
	pr, err := w.rounds.replay.Client.PullRequest(ctx, w.target)
	if err == nil && pr.HeadSHA == "" {
		err = errors.New("review: github: the answer names no head commit")
	}
	return pr, err
}

// read is request, and says when GitHub cannot be reached any more, and when it
// can again.
func (w *watch) read(ctx context.Context) (review.PullRequest, error) {
	pr, err := w.request(ctx)
	switch {
	case ctx.Err() != nil: // the request was cut short, which says nothing of GitHub
	case err != nil && w.lostAt.IsZero():
		w.lostAt = w.clock.now()
		w.say("GitHub could not be reached at %s, trying again every %s: %s", timeOfDay(w.lostAt), rounded(w.ask),
			strings.TrimPrefix(reason(err), "review: github: "))
	case err == nil && !w.lostAt.IsZero():
		w.say("GitHub answers again after %s", rounded(w.clock.now().Sub(w.lostAt)))
		w.lostAt = time.Time{}
	}
	return pr, err
}

// showWaiting says what the watch waits for now, once, and has signs of life
// tell for how long.
func (w *watch) showWaiting(f waitingFor) {
	if f == w.told {
		return
	}
	if f.head != w.told.head || f.since != w.told.since {
		if f.head == "" {
			w.say("waiting for a push since %s, for at most %s", timeOfDay(f.since), rounded(w.idle))
		} else {
			w.say("%.7s was pushed, its Round starts when no other push follows for %s", f.head, rounded(w.settle))
		}
	}
	w.told = f
	left := func(d time.Duration) string { return rounded(max(f.since.Add(d).Sub(w.clock.now()), 0)) }
	w.stopLife = w.shown.alive("watch", func() string {
		switch {
		case !f.lost.IsZero():
			return fmt.Sprintf("GitHub could not be reached since %s, stops in %s", timeOfDay(f.lost), left(w.idle))
		case f.head != "":
			return fmt.Sprintf("%.7s was pushed, its Round starts in %s", f.head, left(w.settle))
		}
		return fmt.Sprintf("waiting for a push, %s, stops in %s", rounded(w.clock.now().Sub(f.since)), left(w.idle))
	})
}

// say shows a line of the watch, which stays.
func (w *watch) say(format string, args ...any) { w.shown.line("watch", fmt.Sprintf(format, args...)) }

func timeOfDay(t time.Time) string { return t.Local().Format(time.TimeOnly) }
