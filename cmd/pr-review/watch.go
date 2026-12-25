package main

import (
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
	shown     *progress
	stderr    io.Writer // for errors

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
			return whyOver(pr), 0, nil
		case pr.HeadSHA == done:
			next = ""
		case pr.HeadSHA != next:
			next, since = pr.HeadSHA, now
		}
		switch {
		case err == nil && next != "" && (ready || now.Sub(since) >= settleTime):
			w.stopLife()
			w.told = waitingFor{}
			u, news := w.review(ctx, next)
			if why, code, stop := w.after(ctx, u, news); stop {
				return why, code, nil
			}
			done = "" // should it be the head again, it needs a Round
			if meanings[u.result].headDone {
				done = next
			}
			next, since, ready = "", w.clock.now(), false
			if meanings[u.result].askAgain && news == nil {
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
		d := askEvery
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

// meaning is what a result means for a watch.
type meaning struct {
	ends     string // why the watch ends with it; "" when it goes on
	endCode  int    // the exit code then
	headDone bool   // the head gets no other Round
	askAgain bool   // the pull request has changed: GitHub is asked at once
	failure  bool   // the exit code of the watch is 1
	tellErr  bool   // the error is printed
	// round and noRound are what the watch says of the head, with a Round and
	// without.
	round, noRound string
}

// meanings has a row for each result.
var meanings = [results]meaning{
	reviewed:        {headDone: true, round: "done", noRound: "its saved Review is posted, no Round"},
	alreadyReviewed: {headDone: true, round: "done", noRound: "it already has a Review, no Round"},
	nothingToReview: {headDone: true, round: "done, nothing to review", noRound: "nothing to review, no Round"},
	forbiddenTool: {ends: "Claude used a tool outside the allowed list", endCode: 2, headDone: true,
		round: "done", noRound: "a tool outside the allowed list was used, no Round"},
	stopped:  {round: "stopped", noRound: "stopped, no Round"},
	outdated: {askAgain: true, round: "done, not posted: the pull request has changed", noRound: "the pull request has changed, no Round"},
	usageLimit: {ends: "a Claude usage limit is reached or nearly reached", headDone: true, tellErr: true,
		round: "stopped", noRound: "stopped, no Round"},
	failed: {headDone: true, failure: true, tellErr: true, round: "failed", noRound: "failed, no Round"},
}

// line is what a watch says of the head sha once u came of it, in that time.
func (u upshot) line(sha string, took time.Duration) string {
	m := meanings[u.result]
	if u.round == 0 {
		return fmt.Sprintf("%.7s: %s", sha, m.noRound)
	}
	return fmt.Sprintf("%.7s: Round %d %s, %s", sha, u.round, m.round, rounded(took))
}

// after says whether the watch ends with what came of a head, and why. news is
// the pull request that made the watch stop that Round, if any.
func (w *watch) after(ctx context.Context, u upshot, news *review.PullRequest) (why string, code int, stop bool) {
	m := meanings[u.result]
	switch {
	case m.ends != "":
		return m.ends, m.endCode, true
	case ctx.Err() != nil:
		return interrupted, 0, true
	case news != nil && news.State != "open":
		return whyOver(*news), 0, true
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

// whyOver says how pr ended, which is not open.
func whyOver(pr review.PullRequest) string {
	if pr.Merged {
		return "the pull request is merged"
	}
	return "the pull request is closed"
}

// review runs the Round of the head sha, and stops it when the pull request gets
// another head or is no longer open: news is the pull request then.
func (w *watch) review(ctx context.Context, sha string) (u upshot, news *review.PullRequest) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	asked := make(chan struct{}) // closed when GitHub is asked no more
	go func() {
		defer close(asked)
		for w.clock.wait(ctx, askEvery) == nil {
			pr, err := w.read(ctx)
			if err != nil || ctx.Err() != nil || (pr.State == "open" && pr.HeadSHA == sha) {
				continue // also when the Round has just ended: the loop asks again
			}
			what := whyOver(pr)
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
	u = w.rounds.run(ctx, t, func(round int) {
		w.started++
		w.say("%.7s: Round %d started, %d of at most %d in this watch", sha, round, w.started, w.maxRounds)
	})
	stop()
	<-asked
	m := meanings[u.result]
	w.failed = w.failed || m.failure
	if m.tellErr {
		fail(w.stderr, u.err)
	}
	w.say("%s", u.line(sha, w.clock.now().Sub(start)))
	return u, news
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
		w.say("GitHub could not be reached at %s, trying again every %s: %s", timeOfDay(w.lostAt), rounded(askEvery),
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
			w.say("%.7s was pushed, its Round starts when no other push follows for %s", f.head, rounded(settleTime))
		}
	}
	w.told = f
	left := func(d time.Duration) string { return rounded(max(f.since.Add(d).Sub(w.clock.now()), 0)) }
	w.stopLife = w.shown.alive("watch", func() string {
		switch {
		case !f.lost.IsZero():
			return fmt.Sprintf("GitHub could not be reached since %s, stops in %s", timeOfDay(f.lost), left(w.idle))
		case f.head != "":
			return fmt.Sprintf("%.7s was pushed, its Round starts in %s", f.head, left(settleTime))
		}
		return fmt.Sprintf("waiting for a push, %s, stops in %s", rounded(w.clock.now().Sub(f.since)), left(w.idle))
	})
}

// say shows a line of the watch, which stays.
func (w *watch) say(format string, args ...any) { w.shown.line("watch", fmt.Sprintf(format, args...)) }

func timeOfDay(t time.Time) string { return t.Local().Format(time.TimeOnly) }
