package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/review"
)

// fakeClock is the clock of a watch in a test: no wait takes real time. It
// starts at 12:00:00.
type fakeClock struct {
	t   *testing.T
	ctx context.Context // the command's
	end func()          // ends ctx
	mu  sync.Mutex
	at  time.Time
	// between has what happens in each wait between Rounds, in order: nil is
	// nothing, and so is every wait after the last.
	between []func()
	// during has what happens in each wait during a Round, in order. A wait after
	// the last lasts until the Round ends.
	during []func()
	waits  int
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *fakeClock) wait(ctx context.Context, d time.Duration) error {
	steps := &c.between
	if ctx != c.ctx { // that of a Round
		steps = &c.during
	}
	c.mu.Lock()
	var step func()
	if len(*steps) > 0 {
		step, *steps = (*steps)[0], (*steps)[1:]
	} else if ctx != c.ctx {
		c.mu.Unlock()
		<-ctx.Done()
		return ctx.Err()
	}
	if c.waits++; c.waits > 2000 {
		c.t.Error("the watch does not stop")
		c.end()
	}
	c.mu.Unlock()
	if step != nil {
		step()
	}
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
	return ctx.Err()
}

// onFakeClock makes a watch run on a fakeClock, for a minute of real time at
// most.
func onFakeClock(t *testing.T) *fakeClock {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	c := &fakeClock{t: t, ctx: ctx, end: cancel, at: time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)}
	old := watchClock
	watchClock = c
	t.Cleanup(func() { watchClock = old; cancel() })
	return c
}

// screenWriter is a stderr that a test reads while the command writes to it.
type screenWriter struct {
	mu  sync.Mutex
	all strings.Builder
}

func (w *screenWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.all.Write(p)
}

func (w *screenWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.all.String()
}

// shows is a step of a fakeClock that waits until text is on w.
func (w *screenWriter) shows(t *testing.T, text string) func() {
	return func() {
		for i := 0; !strings.Contains(w.String(), text); i++ {
			if i == 1000 {
				t.Errorf("waited 10s for %q:\n%q", text, w.String())
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// watching runs a watch of pull request 7 on c and returns its exit code and
// what it printed.
func (c *fakeClock) watching(args ...string) (code int, stdout, stderr string) {
	c.t.Helper()
	var errs bytes.Buffer
	code, stdout = c.watchingOn(&errs, args...)
	return code, stdout, errs.String()
}

func (c *fakeClock) watchingOn(errs interface {
	io.Writer
	String() string
}, args ...string) (code int, stdout string) {
	c.t.Helper()
	var out bytes.Buffer
	code = run(c.ctx, append([]string{"run", "-watch", pr7URL}, args...), &out, errs)
	if c.ctx.Err() == context.DeadlineExceeded {
		c.t.Fatalf("the watch did not end in a minute:\n%s%s", out.String(), errs.String())
	}
	return code, out.String()
}

// watchLines are the watch's own lines in stderr, without the label.
func watchLines(stderr string) (lines []string) {
	for _, l := range strings.Split(stderr, "\n") {
		if text, ok := strings.CutPrefix(l, "watch     "); ok {
			lines = append(lines, text)
		}
	}
	return lines
}

// wantLines fails the test unless the watch's own lines are want.
func wantLines(t *testing.T, stderr string, want ...string) {
	t.Helper()
	if got := watchLines(stderr); !slices.Equal(got, want) {
		t.Errorf("the watch says\n  %s\nwant\n  %s\nstderr:\n%s", strings.Join(got, "\n  "), strings.Join(want, "\n  "), stderr)
	}
}

// reviewsOf are the commits with a report on stdout, in order.
func reviewsOf(stdout string) (shas []string) {
	for _, l := range strings.Split(stdout, "\n") {
		if sha, ok := strings.CutPrefix(l, "target    acme/app#7@"); ok {
			shas = append(shas, sha)
		}
	}
	return shas
}

// watchable is reviewable with a token, on a fakeClock.
func watchable(t *testing.T) (*pullRequest7, *fakeClock) {
	t.Helper()
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	return f, onFakeClock(t)
}

// A watch reviews the head, then a push, and stops when no other comes.
func TestWatchReviewsAPush(t *testing.T) {
	f, c := watchable(t)
	first := f.head
	c.between = []func(){nil, func() { f.push(t) }}
	code, stdout, stderr := c.watching()
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{first, f.head}) || first == f.head {
		t.Fatalf("code %d, reviewed %q:\n%s%s", code, got, stdout, stderr)
	}
	for _, l := range strings.Split(stdout, "\n") {
		if p, ok := strings.CutPrefix(l, "markdown  "); ok {
			if _, err := os.Stat(p); err != nil {
				t.Error(err)
			}
		}
	}
	wantLines(t, stderr,
		first[:7]+": Round 1 started, 1 of at most 5 in this watch",
		first[:7]+": Round 1 done, 0s",
		"waiting for a push since 12:00:00, for at most 30m0s",
		f.head[:7]+" was pushed, its Round starts when no other push follows for 1m0s",
		f.head[:7]+": Round 1 started, 2 of at most 5 in this watch",
		f.head[:7]+": Round 1 done, 0s",
		"waiting for a push since 12:03:00, for at most 30m0s",
		"stopped after 2 Rounds: nothing was pushed for 30m0s")
	if now := c.now().Format(time.TimeOnly); now != "12:33:00" {
		t.Errorf("stopped at %s, want 30 minutes after the last Round", now)
	}
}

// Pushes that follow each other within a minute get one Round.
func TestWatchWaitsForABurstToEnd(t *testing.T) {
	f, c := watchable(t)
	first := f.head
	var pushed []string
	push := func() { f.push(t); pushed = append(pushed, f.head[:7]) }
	c.between = []func(){push, push, push}
	code, stdout, stderr := c.watching()
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{first, f.head}) {
		t.Fatalf("code %d, reviewed %q:\n%s%s", code, got, stdout, stderr)
	}
	const follows = " was pushed, its Round starts when no other push follows for 1m0s"
	if got := watchLines(stderr)[3:7]; !slices.Equal(got, []string{pushed[0] + follows, pushed[1] + follows, pushed[2] + follows,
		pushed[2] + ": Round 1 started, 2 of at most 5 in this watch"}) {
		t.Errorf("%q", got)
	}
}

// A head that goes back to a commit already reviewed needs no Round.
func TestWatchOfAPushTakenBack(t *testing.T) {
	f, c := watchable(t)
	first := f.head
	c.between = []func(){func() { f.push(t) }, func() { f.change(func() { f.head = first }) }}
	code, stdout, stderr := c.watching()
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{first}) || !strings.Contains(stderr, "stopped after 1 Round: nothing was pushed") {
		t.Fatalf("code %d, reviewed %q:\n%s%s", code, got, stdout, stderr)
	}
}

// huntRuns makes the hunt take 30 seconds, unless it is stopped, and returns a
// function that waits until one runs and makes the next ones quick again.
func huntRuns(t *testing.T) func() {
	t.Helper()
	marks := t.TempDir()
	t.Setenv("FAKECLAUDE_MARK_DIR", marks)
	t.Setenv("FAKECLAUDE_SLEEP_MS", "30000")
	return func() {
		for i := 0; !there(filepath.Join(marks, "marks")); i++ {
			if i == 1500 {
				t.Error("no hunt started in 30s")
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		os.Setenv("FAKECLAUDE_SLEEP_MS", "")
	}
}

// A push during a Round stops it, and the new head gets the next one.
func TestWatchStopsTheRoundOfAnOldHead(t *testing.T) {
	f, c := watchable(t)
	first, hunting := f.head, huntRuns(t)
	c.during = []func(){nil, func() { hunting(); f.push(t) }}
	code, stdout, stderr := c.watching()
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{f.head}) {
		t.Fatalf("code %d, reviewed %q:\n%s%s", code, got, stdout, stderr)
	}
	if strings.Contains(stderr, "error:") {
		t.Errorf("a stopped Round is told as an error:\n%s", stderr)
	}
	wantLines(t, stderr,
		first[:7]+": Round 1 started, 1 of at most 5 in this watch",
		f.head[:7]+" was pushed, stopping the Round of "+first[:7],
		first[:7]+": Round 1 stopped, 2m0s",
		f.head[:7]+" was pushed, its Round starts when no other push follows for 1m0s",
		f.head[:7]+": Round 1 started, 2 of at most 5 in this watch",
		f.head[:7]+": Round 1 done, 0s",
		"waiting for a push since 12:03:00, for at most 30m0s",
		"stopped after 2 Rounds: nothing was pushed for 30m0s")
}

func TestWatchStopsWhenThePullRequestEnds(t *testing.T) {
	for want, end := range map[string]func(*pullRequest7){
		"the pull request is merged": func(f *pullRequest7) { f.state, f.merged = "closed", true },
		"the pull request is closed": func(f *pullRequest7) { f.state = "closed" },
	} {
		// While it waits.
		f, c := watchable(t)
		c.between = []func(){nil, func() { f.change(func() { end(f) }) }}
		code, stdout, stderr := c.watching()
		if lines := watchLines(stderr); code != 0 || len(reviewsOf(stdout)) != 1 || lines[len(lines)-1] != "stopped after 1 Round: "+want ||
			c.now().Format(time.TimeOnly) != "12:02:00" {
			t.Errorf("%s: code %d at %s:\n%s", want, code, c.now(), stderr)
		}

		// During a Round.
		f, c = watchable(t)
		hunting := huntRuns(t)
		c.during = []func(){func() { hunting(); f.change(func() { end(f) }) }}
		code, stdout, stderr = c.watching()
		if code != 0 || stdout != "" {
			t.Errorf("%s during a Round: code %d:\n%s", want, code, stdout)
		}
		wantLines(t, stderr,
			f.head[:7]+": Round 1 started, 1 of at most 5 in this watch",
			want+", stopping the Round of "+f.head[:7],
			f.head[:7]+": Round 1 stopped, 1m0s",
			"stopped after 1 Round: "+want)

		// Before the watch.
		f, c = watchable(t)
		end(f)
		code, stdout, stderr = c.watching()
		if code != 0 || stdout != "" {
			t.Errorf("%s before: code %d:\n%s", want, code, stdout)
		}
		wantLines(t, stderr, "stopped after 0 Rounds: "+want)
	}
}

// A Round stopped by a push counts for the limit.
func TestWatchStopsAtTheRoundLimit(t *testing.T) {
	f, c := watchable(t)
	first, hunting := f.head, huntRuns(t)
	c.during = []func(){func() { hunting(); f.push(t) }}
	c.between = []func(){nil, func() { t.Error("the watch goes on") }}
	code, stdout, stderr := c.watching("-max-rounds", "2")
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{f.head}) || f.head == first {
		t.Errorf("code %d, reviewed %q", code, got)
	}
	if lines := watchLines(stderr); lines[len(lines)-1] != "stopped after 2 Rounds: the limit of this watch" {
		t.Errorf("stderr:\n%s", stderr)
	}

	f, c = watchable(t)
	hunting = huntRuns(t)
	c.during = []func(){func() { hunting(); f.push(t) }}
	code, _, stderr = c.watching("-max-rounds", "1")
	if lines := watchLines(stderr); code != 0 || lines[len(lines)-1] != "stopped after 1 Round: the limit of this watch; "+f.head[:7]+" is not reviewed" {
		t.Errorf("code %d, stderr:\n%s", code, stderr)
	}
}

// With -post, a head that already has a Review gets no Round, also at the start,
// and the next Round rechecks what the one before posted.
func TestWatchPosts(t *testing.T) {
	f, c := watchable(t)
	f.mayPost = true
	f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), confirmed, refuted)
	code, _, stderr := c.watching("-post", "-idle", "5m")
	if code != 0 || len(f.reviews()) != 1 {
		t.Fatalf("code %d, %d Reviews:\n%s", code, len(f.reviews()), stderr)
	}

	first := f.head
	c = onFakeClock(t)
	c.between = []func(){func() {
		f.push(t)
		none := huntAnswer("English", "s", [2]string{})
		none["candidates"] = []any{}
		f.answers(t, none)
		f.recheckAnswers(t, review.Recheck{Status: "fixed", Reason: "r", Evidence: confirmed.Evidence})
	}}
	code, stdout, stderr := c.watching("-post", "-max-rounds", "1")
	if code != 0 || len(f.reviews()) != 2 || !strings.Contains(f.reviews()[1], "round=2 head="+f.head) || !strings.Contains(stdout, "posted    already, round 1: ") ||
		len(matching(`recheck   1/1 done: fixed, .*`, stderr)) != 1 || !slices.Equal(reviewsOf(stdout), []string{f.head}) {
		t.Fatalf("code %d, %d Reviews:\n%s%s", code, len(f.reviews()), stdout, stderr)
	}
	wantLines(t, stderr,
		first[:7]+": it already has a Review, no Round",
		"waiting for a push since 12:00:00, for at most 30m0s",
		f.head[:7]+" was pushed, its Round starts when no other push follows for 1m0s",
		f.head[:7]+": Round 2 started, 1 of at most 1 in this watch",
		f.head[:7]+": Round 2 done, 0s",
		"stopped after 1 Round: the limit of this watch")
}

// A Review saved by an earlier run is posted, and that is no Round.
func TestWatchPostsASavedReview(t *testing.T) {
	f, c := watchable(t)
	if code, out := command("run", pr7URL); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	f.mayPost = true
	code, stdout, stderr := c.watching("-post")
	if code != 0 || len(f.reviews()) != 1 || !strings.Contains(stdout, "\nposted    round 1 as me: ") {
		t.Fatalf("code %d, %d Reviews:\n%s%s", code, len(f.reviews()), stdout, stderr)
	}
	wantLines(t, stderr, f.head[:7]+": its saved Review is posted, no Round", "waiting for a push since 12:00:00, for at most 30m0s",
		"stopped after 0 Rounds: nothing was pushed for 30m0s")
}

// GitHub not answering for a while ends neither the wait nor the watch.
func TestWatchOutlastsAGitHubFailure(t *testing.T) {
	f, c := watchable(t)
	first := f.head
	down := func(v bool) func() { return func() { f.change(func() { f.down = v }) } }
	c.between = []func(){down(true), nil, func() { f.push(t) }, down(false)}
	code, stdout, stderr := c.watching()
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{first, f.head}) {
		t.Fatalf("code %d, reviewed %q:\n%s%s", code, got, stdout, stderr)
	}
	wantLines(t, stderr,
		first[:7]+": Round 1 started, 1 of at most 5 in this watch",
		first[:7]+": Round 1 done, 0s",
		"waiting for a push since 12:00:00, for at most 30m0s",
		"GitHub could not be reached at 12:01:00, trying again every 1m0s: status 502:",
		"GitHub answers again after 3m0s",
		f.head[:7]+" was pushed, its Round starts when no other push follows for 1m0s",
		f.head[:7]+": Round 1 started, 2 of at most 5 in this watch",
		f.head[:7]+": Round 1 done, 0s",
		"waiting for a push since 12:05:00, for at most 30m0s",
		"stopped after 2 Rounds: nothing was pushed for 30m0s")

	// Nor does it make the watch wait for ever, or start a Round on a head that
	// may be an old one.
	f, c = watchable(t)
	first = f.head
	c.between = []func(){func() { f.push(t) }, down(true)}
	code, stdout, stderr = c.watching("-idle", "10m")
	lines := watchLines(stderr)
	if got := reviewsOf(stdout); code != 1 || !slices.Equal(got, []string{first}) || c.now().Format(time.TimeOnly) != "12:11:00" || strings.Count(stderr, "error: review: github: status 502: \n") != 1 ||
		lines[len(lines)-1] != "stopped after 1 Round: nothing was pushed for 10m0s, and GitHub could not be reached since 12:02:00; "+f.head[:7]+" is not reviewed" {
		t.Errorf("code %d at %s, reviewed %q:\n%s", code, c.now(), got, stderr)
	}
}

// A failure of GitHub during a Round does not stop the Round.
func TestWatchOutlastsAGitHubFailureDuringARound(t *testing.T) {
	f, c := watchable(t)
	hunting := huntRuns(t)
	first := f.head
	c.during = []func(){func() { hunting(); f.change(func() { f.down = true }) }, func() { f.push(t); f.change(func() { f.down = false }) }}
	code, stdout, stderr := c.watching()
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{f.head}) {
		t.Fatalf("code %d, reviewed %q:\n%s%s", code, got, stdout, stderr)
	}
	if got, want := watchLines(stderr)[1:4], []string{"GitHub could not be reached at 12:01:00, trying again every 1m0s: status 502:",
		"GitHub answers again after 1m0s", f.head[:7] + " was pushed, stopping the Round of " + first[:7]}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// A watch that cannot read the pull request at first does not start.
func TestWatchThatCannotStart(t *testing.T) {
	f, c := watchable(t)
	f.down = true
	code, stdout, stderr := c.watching()
	if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "error: review: github: status 502") || strings.Count(stderr, "\n") != 1 {
		t.Errorf("code %d, stdout %q, stderr:\n%s", code, stdout, stderr)
	}
}

// A Round that fails does not end the watch, but makes its exit code 1.
func TestWatchGoesOnAfterAFailedRound(t *testing.T) {
	f, c := watchable(t)
	first := f.head
	f.answers(t, map[string]any{"candidates": "none"})
	c.between = []func(){func() {
		f.push(t)
		f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), refuted, refuted)
	}}
	code, stdout, stderr := c.watching()
	if got := reviewsOf(stdout); code != 1 || !slices.Equal(got, []string{f.head}) || strings.Count(stderr, "\nerror: review: replay: hunt: ") != 1 {
		t.Fatalf("code %d, reviewed %q:\n%s%s", code, got, stdout, stderr)
	}
	wantLines(t, stderr,
		first[:7]+": Round 1 started, 1 of at most 5 in this watch",
		first[:7]+": Round 1 failed, 0s",
		"waiting for a push since 12:00:00, for at most 30m0s",
		f.head[:7]+" was pushed, its Round starts when no other push follows for 1m0s",
		f.head[:7]+": Round 1 started, 2 of at most 5 in this watch",
		f.head[:7]+": Round 1 done, 0s",
		"waiting for a push since 12:02:00, for at most 30m0s",
		"stopped after 2 Rounds: nothing was pushed for 30m0s; a Round failed")
}

// The usage check ends the watch, which is no failure.
func TestWatchStopsAtAUsageLimit(t *testing.T) {
	f, c := watchable(t)
	f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), refuted, refuted)
	if err := os.WriteFile(filepath.Join(os.Getenv("FAKECLAUDE_OUTCOME_DIR"), "hunt.usage"), []byte("0.97,0.3"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := c.watching()
	if code != 0 || stdout != "" || !strings.Contains(stderr, "\nerror: review: replay: usage limit reached or nearly reached, resets at ") {
		t.Errorf("code %d, stdout %q:\n%s", code, stdout, stderr)
	}
	wantLines(t, stderr,
		f.head[:7]+": Round 1 started, 1 of at most 5 in this watch",
		f.head[:7]+": Round 1 ended at a Claude usage limit, 0s",
		"stopped after 1 Round: a Claude usage limit is reached or nearly reached")
}

// A tool outside the allowed list ends the watch with the exit code of run,
// also after a Round that failed.
func TestWatchStopsAtAForbiddenTool(t *testing.T) {
	f, c := watchable(t)
	f.mayPost = true
	f.answers(t, map[string]any{"candidates": "none"})
	c.between = []func(){func() {
		f.push(t)
		f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), refuted, refuted)
		os.Setenv("FAKECLAUDE_TOOLS", "Bash")
	}}
	t.Setenv("FAKECLAUDE_TOOLS", "")
	code, stdout, stderr := c.watching("-post")
	if lines := watchLines(stderr); code != 2 || len(f.reviews()) != 0 || !strings.Contains(stdout, "WARNING: tools outside the allowed list were used: Bash") ||
		lines[len(lines)-1] != "stopped after 2 Rounds: Claude used a tool outside the allowed list; a Round failed" {
		t.Errorf("code %d:\n%s%s", code, stdout, stderr)
	}
}

// Ctrl-C ends the watch, and a Round under way, without an error.
func TestWatchInterrupted(t *testing.T) {
	f, c := watchable(t)
	c.between = []func(){nil, func() { c.end() }}
	code, _, stderr := c.watching()
	if lines := watchLines(stderr); code != 0 || lines[len(lines)-1] != "stopped after 1 Round: interrupted" {
		t.Errorf("code %d:\n%s", code, stderr)
	}

	f, c = watchable(t)
	f.mayPost = true
	hunting := huntRuns(t)
	c.during = []func(){func() { hunting(); c.end() }}
	code, stdout, stderr := c.watching("-post")
	if code != 0 || len(f.reviews()) != 0 || strings.Contains(stderr, "error:") || len(reviewsOf(stdout)) != 0 {
		t.Errorf("during a Round: code %d, %d Reviews:\n%s%s", code, len(f.reviews()), stdout, stderr)
	}
	wantLines(t, stderr, f.head[:7]+": Round 1 started, 1 of at most 5 in this watch", f.head[:7]+": Round 1 interrupted, 1m0s", "stopped after 1 Round: interrupted")
}

func TestWatchRefusesFlags(t *testing.T) {
	clearEnv(t)
	noGitHub(t)
	t.Setenv("GH_TOKEN", "")
	for _, tc := range []struct {
		args []string
		msg  string
	}{
		{[]string{"-watch", "-sha", strings.Repeat("a", 40)}, "leave out -sha and -round"},
		{[]string{"-watch", "-round", "2"}, "leave out -sha and -round"},
		{[]string{"-watch", "-idle", "0s"}, "-idle must be positive"},
		{[]string{"-watch", "-max-rounds", "0"}, "-max-rounds must be positive"},
		{[]string{"-idle", "5m"}, "-idle and -max-rounds go with -watch"},
		{[]string{"-max-rounds", "2"}, "-idle and -max-rounds go with -watch"},
	} {
		code, stdout, stderr := streams(append([]string{"run", pr7URL}, tc.args...)...)
		if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "error: ") || !strings.Contains(stderr, tc.msg) || !strings.Contains(stderr, "usage:") {
			t.Errorf("%q: code %d, want 1 and %q:\n%s", tc.args, code, tc.msg, stderr)
		}
	}
}

// While it waits, a watch says what for, for how long, and when it stops: in the
// status line of a terminal, in lines elsewhere.
func TestWatchShowsThatItWaits(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		f, c := watchable(t)
		signsOfLife(t, 20*time.Millisecond, time.Minute)
		if terminal {
			onTerminal(t, 80)
		}
		w := &screenWriter{}
		c.between = []func(){
			w.shows(t, "watch     waiting for a push, 0s, stops in 30m0s"),
			w.shows(t, "watch     waiting for a push, 1m0s, stops in 29m0s"),
			func() { f.change(func() { f.down = true }) },
			func() {
				w.shows(t, "watch     GitHub could not be reached since 12:03:00, stops in 27m0s")()
				f.push(t)
				f.change(func() { f.down = false })
			},
			func() { w.shows(t, "watch     "+f.head[:7]+" was pushed, its Round starts in 1m0s")() },
		}
		code, _ := c.watchingOn(w)
		if code != 0 {
			t.Fatalf("terminal %v: code %d:\n%s", terminal, code, w)
		}
		if !terminal {
			if strings.ContainsAny(w.String(), "\r\x1b") {
				t.Errorf("control characters where there is no terminal: %q", w)
			}
			continue
		}
		lines := screen(t, w.String())
		if left := strings.Join(lines, "\n"); lines[len(lines)-1] != "" || strings.Contains(left, "stops in") || strings.Contains(left, "starts in") {
			t.Errorf("a status line stayed:\n%s", left)
		}
		if last := lines[len(lines)-2]; last != "watch     stopped after 2 Rounds: nothing was pushed for 30m0s" {
			t.Errorf("the last line is %q", last)
		}
	}
}

// With -quiet only errors are on stderr, and stdout is the same.
func TestWatchQuiet(t *testing.T) {
	f, c := watchable(t)
	first := f.head
	c.between = []func(){func() { f.push(t) }}
	code, stdout, stderr := c.watching("-quiet")
	if got := reviewsOf(stdout); code != 0 || stderr != "" || !slices.Equal(got, []string{first, f.head}) {
		t.Errorf("code %d, reviewed %q, stderr %q", code, got, stderr)
	}
}

// A push that the watch has not seen yet can make -post refuse the old head.
// That is no failure: the new head gets a Round.
func TestWatchOfAPushJustBeforePosting(t *testing.T) {
	const (
		plans = 2 // the read of the pull request by which a Round is planned
		posts = 4 // and the one before its Review is posted
	)
	for read, said := range map[int][]string{
		plans: {": the pull request has changed, no Round"},
		posts: {": Round 1 started, 1 of at most 5 in this watch", ": Round 1 done, not posted: the pull request has changed, 0s"},
	} {
		f, c := watchable(t)
		f.mayPost = true
		old := f.head
		f.push(t)
		pushed := f.head
		f.head = old
		f.onRead = func(n int) {
			if n == read {
				f.head = pushed
			}
		}
		code, stdout, stderr := c.watching("-post")
		if code != 0 || strings.Contains(stderr, "error:") || len(f.reviews()) != 1 || !strings.Contains(f.reviews()[0], "head="+pushed) {
			t.Fatalf("at read %d: code %d, %d Reviews:\n%s%s", read, code, len(f.reviews()), stdout, stderr)
		}
		want := []string{}
		for _, l := range said {
			want = append(want, old[:7]+l)
		}
		want = append(want, pushed[:7]+" was pushed, its Round starts when no other push follows for 1m0s")
		if got := watchLines(stderr); !slices.Equal(got[:min(len(want), len(got))], want) {
			t.Errorf("at read %d: %q, want %q first", read, got, want)
		}
	}
}

// A Round that finds nothing to review is no reason to stop.
func TestWatchOfDocumentationOnly(t *testing.T) {
	f, c := watchable(t)
	f.base = f.head
	f.pushChange(t, func(src string) { put(t, filepath.Join(src, "docs", "a.md")) })
	docs := f.head
	c.between = []func(){func() { f.push(t) }}
	code, stdout, stderr := c.watching()
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{docs, f.head}) || strings.Count(stdout, "\nskipped   ") != 1 {
		t.Fatalf("code %d, reviewed %q:\n%s%s", code, got, stdout, stderr)
	}
	if got, want := watchLines(stderr)[1], docs[:7]+": Round 1 done, nothing to review, 0s"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

// The real clock ends a wait when the command is interrupted.
func TestWallClock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	if err := (wallClock{}).wait(ctx, time.Millisecond); err != nil {
		t.Error(err)
	}
	cancel()
	start := time.Now()
	if err := (wallClock{}).wait(ctx, 20*time.Second); err != context.Canceled || time.Since(start) > 10*time.Second {
		t.Errorf("err = %v after %s", err, time.Since(start))
	}
}

// Every result has a meaning for a watch, and a line with and without a Round.
func TestWatchKnowsEveryResult(t *testing.T) {
	want := map[result]struct {
		round, noRound string
		m              meaning // without its texts, but for whether ends is set
	}{
		reviewed:        {"abcdef0: Round 3 done, 2s", "abcdef0: its saved Review is posted, no Round", meaning{headDone: true}},
		alreadyReviewed: {"abcdef0: Round 3 done, 2s", "abcdef0: it already has a Review, no Round", meaning{headDone: true}},
		nothingToReview: {"abcdef0: Round 3 done, nothing to review, 2s", "abcdef0: nothing to review, no Round", meaning{headDone: true}},
		forbiddenTool:   {"abcdef0: Round 3 done, 2s", "abcdef0: a tool outside the allowed list was used, no Round", meaning{ends: "x", endCode: 2, headDone: true}},
		stopped:         {"abcdef0: Round 3 stopped, 2s", "abcdef0: stopped, no Round", meaning{}},
		interrupted:     {"abcdef0: Round 3 interrupted, 2s", "abcdef0: interrupted, no Round", meaning{ends: "x"}},
		outdated:        {"abcdef0: Round 3 done, not posted: the pull request has changed, 2s", "abcdef0: the pull request has changed, no Round", meaning{askAgain: true}},
		usageLimit:      {"abcdef0: Round 3 ended at a Claude usage limit, 2s", "abcdef0: a Claude usage limit, no Round", meaning{ends: "x", headDone: true, tellErr: true}},
		unreachable:     {"abcdef0: Round 3 failed, 2s", "abcdef0: no Round yet", meaning{retry: true}},
		unposted:        {"abcdef0: Round 3 failed, 2s", "abcdef0: its saved Review is not posted yet, no Round", meaning{retry: true}},
		postFailed:      {"abcdef0: Round 3 failed, 2s", "abcdef0: its saved Review could not be posted, no Round", meaning{headDone: true, failure: true, tellErr: true}},
		failed:          {"abcdef0: Round 3 failed, 2s", "abcdef0: failed, no Round", meaning{headDone: true, failure: true, tellErr: true}},
	}
	for r := range results {
		w, ok := want[r]
		if !ok || meanings[r].round == "" || meanings[r].noRound == "" {
			t.Errorf("result %d has no row", r)
			continue
		}
		const sha = "abcdef0123456789"
		if got := (upshot{result: r, round: 3}).line(sha, 2*time.Second); got != w.round {
			t.Errorf("result %d with a Round: %q, want %q", r, got, w.round)
		}
		if got := (upshot{result: r}).line(sha, 2*time.Second); got != w.noRound {
			t.Errorf("result %d without a Round: %q, want %q", r, got, w.noRound)
		}
		got := meanings[r]
		if got.round, got.noRound = "", ""; got.ends != "" {
			got.ends = "x"
		}
		if got != w.m {
			t.Errorf("result %d means %+v, want %+v", r, got, w.m)
		}
	}
}

// GitHub failing before a Round starts does not cost the head its Round: it is
// tried again with the next poll.
func TestWatchTriesAHeadAgainAfterAGitHubFailure(t *testing.T) {
	f, c := watchable(t)
	f.mayPost = true
	f.onRead = func(n int) { f.down = n == 2 } // the read that plans the Round
	signsOfLife(t, 20*time.Millisecond, time.Minute)
	w := &screenWriter{}
	c.between = []func(){w.shows(t, "watch     GitHub could not be reached since 12:00:00, stops in 30m0s")}
	code, stdout := c.watchingOn(w, "-post")
	if code != 0 || len(f.reviews()) != 1 || strings.Contains(w.String(), "error:") {
		t.Fatalf("code %d, %d Reviews:\n%s%s", code, len(f.reviews()), stdout, w)
	}
	var lines []string // without the signs of life
	for _, l := range watchLines(w.String()) {
		if !strings.Contains(l, "stops in") {
			lines = append(lines, l)
		}
	}
	if want := []string{
		"GitHub could not be reached at 12:00:00, trying again every 1m0s: status 502:",
		f.head[:7] + ": no Round yet",
		"GitHub answers again after 1m0s",
		f.head[:7] + ": Round 1 started, 1 of at most 5 in this watch",
		f.head[:7] + ": Round 1 done, 0s",
		"waiting for a push since 12:01:00, for at most 30m0s",
		"stopped after 1 Round: nothing was pushed for 30m0s",
	}; !slices.Equal(lines, want) {
		t.Errorf("the watch says %q, want %q", lines, want)
	}
}

// When no try works, the watch stops at the idle time with the last error, and
// says of no Round that it failed.
func TestWatchOfAHeadThatNeverGetsARound(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		f, c := watchable(t)
		f.mayPost, f.loginStatus = true, 502
		c.between = []func(){nil, func() { f.change(func() { f.loginStatus = 503 }) }}
		args := []string{"-post", "-idle", "4m30s"}
		if quiet {
			args = append(args, "-quiet")
		}
		code, stdout, stderr := c.watching(args...)
		if code != 1 || stdout != "" || strings.Count(stderr, "error: ") != 1 || !strings.Contains(stderr, "error: review: github: status 503: \n") ||
			c.now().Format(time.TimeOnly) != "12:04:30" {
			t.Errorf("code %d at %s, stdout %q:\n%s", code, c.now(), stdout, stderr)
		}
		if quiet {
			continue
		}
		wantLines(t, stderr,
			"GitHub could not be reached at 12:00:00, trying again every 1m0s: status 502:",
			f.head[:7]+": no Round yet",
			"stopped after 0 Rounds: nothing was pushed for 4m30s, and GitHub could not be reached since 12:00:00; "+f.head[:7]+" is not reviewed")
	}
}

// A push replaces a head that waits for GitHub.
func TestWatchOfAPushWhileAHeadWaitsForGitHub(t *testing.T) {
	f, c := watchable(t)
	f.mayPost, f.loginStatus = true, 502
	c.between = []func(){nil, func() { f.push(t); f.change(func() { f.loginStatus = 0 }) }}
	code, stdout, stderr := c.watching("-post")
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{f.head}) {
		t.Fatalf("code %d, reviewed %q:\n%s", code, got, stderr)
	}
	if got, want := watchLines(stderr)[2:5], []string{"GitHub answers again after 2m0s",
		f.head[:7] + " was pushed, its Round starts when no other push follows for 1m0s",
		f.head[:7] + ": Round 1 started, 1 of at most 5 in this watch"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// A saved Review that GitHub did not take is posted at the next try.
func TestWatchPostsASavedReviewAgain(t *testing.T) {
	f, c := watchable(t)
	if code, out := command("run", pr7URL); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	f.mayPost, f.badPosts = true, 2
	code, stdout, stderr := c.watching("-post")
	if code != 0 || len(f.reviews()) != 1 || strings.Count(stdout, "saved     ") != 1 || strings.Count(stdout, "language  ") != 1 {
		t.Errorf("code %d, %d Reviews:\n%s%s", code, len(f.reviews()), stdout, stderr)
	}
	wantLines(t, stderr,
		"GitHub could not be reached at 12:00:00, trying again every 1m0s: status 502:",
		f.head[:7]+": its saved Review is not posted yet, no Round",
		"GitHub answers again after 2m0s",
		f.head[:7]+": its saved Review is posted, no Round",
		"waiting for a push since 12:02:00, for at most 30m0s",
		"stopped after 0 Rounds: nothing was pushed for 30m0s")
}

// A saved Review that never gets posted is not said to be missing, neither when
// GitHub is down nor when it refuses the post.
func TestWatchOfASavedReviewThatIsNotPosted(t *testing.T) {
	for status, want := range map[int][]string{
		502: {"GitHub could not be reached at 12:00:00, trying again every 1m0s: status 502:",
			"HEAD: its saved Review is not posted yet, no Round",
			"stopped after 0 Rounds: nothing was pushed for 3m0s, and GitHub could not be reached since 12:00:00; the saved Review of HEAD is not posted"},
		403: {"HEAD: its saved Review could not be posted, no Round",
			"waiting for a push since 12:00:00, for at most 3m0s",
			"stopped after 0 Rounds: nothing was pushed for 3m0s; a saved Review could not be posted"},
	} {
		f, c := watchable(t)
		if code, out := command("run", pr7URL); code != 0 {
			t.Fatalf("code %d:\n%s", code, out)
		}
		f.mayPost, f.badPosts, f.badPost = true, 100, status
		code, _, stderr := c.watching("-post", "-idle", "3m")
		if code != 1 || strings.Count(stderr, "error: review not posted: review: github: status ") != 1 {
			t.Errorf("status %d: code %d:\n%s", status, code, stderr)
		}
		for i := range want {
			want[i] = strings.ReplaceAll(want[i], "HEAD", f.head[:7])
		}
		wantLines(t, stderr, want...)
	}
}

// A head that got no Round because of an error gets none when it comes back.
func TestWatchOfAFailedHeadThatComesBack(t *testing.T) {
	f, c := watchable(t)
	first := f.head
	f.mayPost, f.loginStatus = true, 401
	c.between = []func(){func() { f.push(t); f.change(func() { f.loginStatus = 0 }) }, nil, func() { f.change(func() { f.head = first }) }}
	code, stdout, stderr := c.watching("-post")
	if got := reviewsOf(stdout); code != 1 || len(got) != 1 || got[0] == first {
		t.Errorf("code %d, reviewed %q", code, got)
	}
	if want := first[:7] + " was pushed again: it got no Round because of an error, and is not tried again"; !slices.Contains(watchLines(stderr), want) {
		t.Errorf("no line %q:\n%s", want, stderr)
	}
}

// A Round that has started is not tried again, whatever made it fail.
func TestWatchOfAGitHubFailureInARound(t *testing.T) {
	f, c := watchable(t)
	f.mayPost, f.badPosts = true, 1
	code, _, stderr := c.watching("-post")
	if code != 1 || len(f.reviews()) != 0 || strings.Count(stderr, "error: review not posted: review: github: status 502") != 1 {
		t.Errorf("code %d, %d Reviews:\n%s", code, len(f.reviews()), stderr)
	}
	wantLines(t, stderr,
		f.head[:7]+": Round 1 started, 1 of at most 5 in this watch",
		f.head[:7]+": Round 1 failed, 0s",
		"waiting for a push since 12:00:00, for at most 30m0s",
		"stopped after 1 Round: nothing was pushed for 30m0s; a Round failed")
}

// What fails before a Round for another reason is not tried again, and no Round
// is said to have failed.
func TestWatchOfAFailureWithoutARound(t *testing.T) {
	f, c := watchable(t)
	f.mayPost = true
	out := t.TempDir()
	saved := filepath.Join(out, review.Target{Owner: "acme", Repo: "app", Number: 7, SHA: f.head}.Key(1)+".json")
	if err := os.WriteFile(saved, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := c.watching("-post", "-out", out)
	if code != 1 || strings.Count(stderr, "error: ") != 1 {
		t.Errorf("code %d:\n%s", code, stderr)
	}
	wantLines(t, stderr, f.head[:7]+": failed, no Round", "waiting for a push since 12:00:00, for at most 30m0s",
		"stopped after 0 Rounds: nothing was pushed for 30m0s; a head got no Round because of an error")
}

// A head gets one Round in a watch, also without -post, whatever was pushed in
// between. A push that brings one back counts for the idle time.
func TestWatchReviewsAHeadOnce(t *testing.T) {
	f, c := watchable(t)
	first := f.head
	c.between = []func(){func() { f.push(t) }, nil, nil, func() { f.change(func() { f.head = first }) }}
	code, stdout, stderr := c.watching()
	if got := reviewsOf(stdout); code != 0 || len(got) != 2 || got[0] != first || got[1] == first {
		t.Fatalf("code %d, reviewed %q:\n%s", code, got, stderr)
	}
	lines := watchLines(stderr)
	if got, want := lines[len(lines)-3:], []string{
		first[:7] + " was pushed again: it already had its Round in this watch",
		"waiting for a push since 12:04:00, for at most 30m0s",
		"stopped after 2 Rounds: nothing was pushed for 30m0s"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// With -post, a head that already has a Review arrives as a push.
func TestWatchOfAPushThatHasAReview(t *testing.T) {
	f, c := watchable(t)
	f.mayPost = true
	reviewedHead := f.head
	if code, out := command("run", "-post", pr7URL); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	f.push(t)
	first := f.head
	c.between = []func(){func() { f.change(func() { f.head = reviewedHead }) }, nil, nil,
		func() { f.change(func() { f.head = first }) }, nil, func() { f.change(func() { f.head = reviewedHead }) }}
	code, stdout, stderr := c.watching("-post")
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{first}) || len(f.reviews()) != 2 {
		t.Fatalf("code %d, reviewed %q, %d Reviews:\n%s", code, got, len(f.reviews()), stderr)
	}
	wantLines(t, stderr,
		first[:7]+": Round 2 started, 1 of at most 5 in this watch",
		first[:7]+": Round 2 done, 0s",
		"waiting for a push since 12:00:00, for at most 30m0s",
		reviewedHead[:7]+" was pushed, its Round starts when no other push follows for 1m0s",
		reviewedHead[:7]+": it already has a Review, no Round",
		"waiting for a push since 12:02:00, for at most 30m0s",
		first[:7]+" was pushed again: it already had its Round in this watch",
		"waiting for a push since 12:04:00, for at most 30m0s",
		reviewedHead[:7]+" was pushed again: it already has a Review",
		"waiting for a push since 12:06:00, for at most 30m0s",
		"stopped after 1 Round: nothing was pushed for 30m0s")
}

// At the limit, a head that already had its Round is not said to lack one.
func TestWatchAtTheLimitOnAReviewedHead(t *testing.T) {
	f, c := watchable(t)
	first := f.head
	c.between = []func(){func() {
		f.push(t)
		hunting := huntRuns(t)
		c.during = []func(){func() { hunting(); f.change(func() { f.head = first }) }}
	}}
	code, _, stderr := c.watching("-max-rounds", "2")
	if lines := watchLines(stderr); code != 0 || lines[len(lines)-1] != "stopped after 2 Rounds: the limit of this watch" {
		t.Errorf("code %d:\n%s", code, stderr)
	}
}

// A post that is cut short may still have reached GitHub, and the watch says so.
// The next Round then finds the Review and rechecks its Findings.
func TestWatchOfAPostCutShort(t *testing.T) {
	for _, interrupt := range []bool{true, false} {
		f, c := watchable(t)
		f.mayPost = true
		f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), confirmed, refuted)
		posting := make(chan struct{})
		var once sync.Once
		f.onPost = func(ctx context.Context) {
			once.Do(func() {
				close(posting)
				awaitFor(t, 30*time.Second, ctx.Done(), "the post to be cut short")
			})
		}
		first := f.head
		c.during = []func(){func() {
			awaitFor(t, 30*time.Second, posting, "a post") // a whole Round comes first
			if interrupt {
				c.end()
				return
			}
			none := huntAnswer("English", "s", [2]string{})
			none["candidates"] = []any{}
			f.answers(t, none)
			f.recheckAnswers(t, review.Recheck{Status: "fixed", Reason: "r", Evidence: confirmed.Evidence})
			f.push(t)
		}}
		code, _, stderr := c.watching("-post")
		if code != 0 || strings.Contains(stderr, "error:") {
			t.Errorf("code %d:\n%s", code, stderr)
		}
		lines := watchLines(stderr)
		if interrupt {
			wantLines(t, stderr,
				first[:7]+": Round 1 started, 1 of at most 5 in this watch",
				first[:7]+": Round 1 interrupted, 1m0s; its Review may have been posted",
				"stopped after 1 Round: interrupted")
			continue
		}
		if want := first[:7] + ": Round 1 stopped, 1m0s; its Review may have been posted"; lines[2] != want {
			t.Errorf("%q, want %q", lines[2], want)
		}
		if reviews := f.reviews(); len(reviews) != 2 || !strings.Contains(reviews[1], "round=2 head="+f.head) ||
			len(matching(`recheck   1/1 done: fixed, .*`, stderr)) != 1 {
			t.Errorf("%d Reviews:\n%s", len(reviews), stderr)
		}
	}
}

// An answer whose head is no commit is no answer, and is not shown.
func TestWatchOfAHeadThatIsNoCommit(t *testing.T) {
	for _, bad := range []string{"", "\x1b[2Jabcdef", strings.Repeat("A", 40)} {
		f, c := watchable(t)
		first := f.head
		f.head = bad
		code, stdout, stderr := c.watching()
		if want := "error: review: github: the answer names no head commit\n"; code != 1 || stdout != "" || stderr != want {
			t.Errorf("%q at first: code %d, stdout %q, stderr %q, want %q", bad, code, stdout, stderr, want)
		}

		f.head = first
		c = onFakeClock(t)
		c.between = []func(){func() { f.change(func() { f.head = bad }) }, nil, func() { f.change(func() { f.head = first }) }}
		code, stdout, stderr = c.watching()
		if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{first}) || strings.Contains(stderr, "\x1b") {
			t.Errorf("%q: code %d, reviewed %q:\n%q", bad, code, got, stderr)
		}
		wantLines(t, stderr,
			first[:7]+": Round 1 started, 1 of at most 5 in this watch",
			first[:7]+": Round 1 done, 0s",
			"waiting for a push since 12:00:00, for at most 30m0s",
			"GitHub could not be reached at 12:01:00, trying again every 1m0s: the answer names no head commit",
			"GitHub answers again after 2m0s",
			"stopped after 1 Round: nothing was pushed for 30m0s")
	}
}

// The idle time counts from the end of the last Round, not from its start.
func TestWatchIdleTimeStartsAfterTheRound(t *testing.T) {
	f, c := watchable(t)
	f.mayPost = true
	twoMinutes := make(chan struct{})
	f.onPost = func(context.Context) { await(t, twoMinutes, "the clock") }
	c.during = []func(){nil, func() { close(twoMinutes) }}
	code, _, stderr := c.watching("-post")
	if now := c.now().Format(time.TimeOnly); code != 0 || now != "12:32:00" {
		t.Errorf("code %d at %s, want 0 at 12:32:00:\n%s", code, now, stderr)
	}
	if want := f.head[:7] + ": Round 1 done, 2m0s"; watchLines(stderr)[1] != want {
		t.Errorf("no line %q:\n%s", want, stderr)
	}
}

// The watch stops at its idle time, also between two requests to GitHub.
func TestWatchIdleTimeOfNoWholeMinutes(t *testing.T) {
	_, c := watchable(t)
	code, _, stderr := c.watching("-idle", "90s")
	if now := c.now().Format(time.TimeOnly); code != 0 || now != "12:01:30" {
		t.Errorf("code %d at %s, want 0 at 12:01:30:\n%s", code, now, stderr)
	}
}

// A head whose Round was stopped gets one when it comes back.
func TestWatchOfAStoppedHeadThatComesBack(t *testing.T) {
	f, c := watchable(t)
	first, hunting := f.head, huntRuns(t)
	c.during = []func(){func() { hunting(); f.push(t) }}
	c.between = []func(){func() { f.change(func() { f.head = first }) }}
	code, stdout, stderr := c.watching()
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{first}) || !strings.Contains(stderr, "stopped after 2 Rounds: nothing") {
		t.Errorf("code %d, reviewed %q:\n%s", code, got, stderr)
	}
}

// A head whose Review -post refused, because of a push, is posted when it comes
// back.
func TestWatchOfAnOutdatedHeadThatComesBack(t *testing.T) {
	f, c := watchable(t)
	f.mayPost = true
	first := f.head
	f.push(t)
	pushed := f.head
	f.head = first
	f.onRead = func(n int) {
		if n == 4 { // the one before the Review is posted
			f.head = pushed
		}
	}
	c.between = []func(){func() { f.change(func() { f.head = first }) }}
	code, _, stderr := c.watching("-post")
	if reviews := f.reviews(); code != 0 || len(reviews) != 1 || !strings.Contains(reviews[0], "head="+first) {
		t.Errorf("code %d, %d Reviews:\n%s", code, len(reviews), stderr)
	}
}

// In one watch with -post, Round 2 rechecks what Round 1 posted.
func TestWatchRechecksItsOwnFindings(t *testing.T) {
	f, c := watchable(t)
	f.mayPost = true
	f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), confirmed, refuted)
	c.between = []func(){func() {
		none := huntAnswer("English", "s", [2]string{})
		none["candidates"] = []any{}
		f.answers(t, none)
		f.recheckAnswers(t, review.Recheck{Status: "fixed", Reason: "r", Evidence: confirmed.Evidence})
		f.push(t)
	}}
	code, _, stderr := c.watching("-post")
	if reviews := f.reviews(); code != 0 || len(reviews) != 2 || !strings.Contains(reviews[1], "round=2 head="+f.head) ||
		len(matching(`recheck   1/1 done: fixed, .*`, stderr)) != 1 {
		t.Errorf("code %d, %d Reviews:\n%s", code, len(reviews), stderr)
	}
}

// A merge while the watch waits for more pushes stops it before the Round.
func TestWatchOfAMergeRightAfterAPush(t *testing.T) {
	f, c := watchable(t)
	first := f.head
	c.between = []func(){func() { f.push(t) }, func() { f.change(func() { f.state, f.merged = "closed", true }) }}
	code, stdout, stderr := c.watching()
	lines := watchLines(stderr)
	if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{first}) || lines[len(lines)-1] != "stopped after 1 Round: the pull request is merged" {
		t.Errorf("code %d, reviewed %q:\n%s", code, got, stderr)
	}
}

func TestWatchInterruptedAfterAFailedRound(t *testing.T) {
	f, c := watchable(t)
	f.answers(t, map[string]any{"candidates": "none"})
	c.between = []func(){func() { c.end() }}
	code, _, stderr := c.watching()
	if lines := watchLines(stderr); code != 1 || lines[len(lines)-1] != "stopped after 1 Round: interrupted; a Round failed" {
		t.Errorf("code %d, want 1:\n%s", code, stderr)
	}
}

// The read of the pull request that a Round begins with comes before its start
// too, with -post and without.
func TestWatchTriesAgainWhenTheRoundCannotReadThePullRequest(t *testing.T) {
	for _, post := range []bool{false, true} {
		f, c := watchable(t)
		f.mayPost = post
		var args []string
		fails := 2 // the read after the watch's own
		if post {
			args, fails = []string{"-post"}, 3 // and after that of the plan
		}
		f.onRead = func(n int) { f.down = n == fails }
		code, stdout, stderr := c.watching(args...)
		if got := reviewsOf(stdout); code != 0 || !slices.Equal(got, []string{f.head}) || strings.Contains(stderr, "error:") {
			t.Errorf("post %t: code %d, reviewed %q:\n%s", post, code, got, stderr)
		}
		wantLines(t, stderr,
			"GitHub could not be reached at 12:00:00, trying again every 1m0s: status 502:",
			f.head[:7]+": no Round yet",
			"GitHub answers again after 1m0s",
			f.head[:7]+": Round 1 started, 1 of at most 5 in this watch",
			f.head[:7]+": Round 1 done, 0s",
			"waiting for a push since 12:01:00, for at most 30m0s",
			"stopped after 1 Round: nothing was pushed for 30m0s")
	}
}

// GitHub down at the idle time is an error only when a head waits for its Round.
// The watch stops at the idle time either way.
func TestWatchIdleWhileGitHubIsDown(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		for _, pushed := range []bool{false, true} {
			f, c := watchable(t)
			first, down, now := f.head, func() { f.change(func() { f.down = true }) }, "12:01:30"
			c.between = []func(){down}
			wantCode, errs := 0, 0
			last := "stopped after 1 Round: nothing was pushed for 1m30s, and GitHub could not be reached since 12:01:00"
			if pushed {
				c.between = []func(){func() { f.push(t) }, down}
				wantCode, errs, now = 1, 1, "12:02:30"
			}
			args := []string{"-idle", "90s"}
			if quiet {
				args = append(args, "-quiet")
			}
			code, stdout, stderr := c.watching(args...)
			if pushed {
				last = strings.Replace(last, "12:01:00", "12:02:00", 1) + "; " + f.head[:7] + " is not reviewed"
			}
			if got := reviewsOf(stdout); code != wantCode || !slices.Equal(got, []string{first}) || c.now().Format(time.TimeOnly) != now ||
				strings.Count(stderr, "error: review: github: status 502: \n") != errs {
				t.Errorf("quiet %t, pushed %t: code %d at %s, reviewed %q:\n%s", quiet, pushed, code, c.now(), got, stderr)
			}
			if lines := watchLines(stderr); !quiet && lines[len(lines)-1] != last {
				t.Errorf("pushed %t: %q, want %q last", pushed, lines, last)
			}
		}
	}
}

// What GitHub refuses before a Round, and will refuse again, is not tried again,
// and is not called an outage.
func TestWatchOfARefusalBeforeARound(t *testing.T) {
	for status, text := range map[int]string{401: "status 401", 403: "status 403", 404: "not found", 422: "unprocessable"} {
		f, c := watchable(t)
		f.mayPost, f.loginStatus = true, status
		code, stdout, stderr := c.watching("-post", "-idle", "2m")
		if code != 1 || stdout != "" || strings.Count(stderr, "error: review: github: "+text+": \n") != 1 || f.reads != 4 {
			t.Errorf("status %d: code %d, %d reads, stdout %q:\n%s", status, code, f.reads, stdout, stderr)
		}
		wantLines(t, stderr, f.head[:7]+": failed, no Round", "waiting for a push since 12:00:00, for at most 2m0s",
			"stopped after 0 Rounds: nothing was pushed for 2m0s; a head got no Round because of an error")
	}
}

// Whichever request before a Round fails, the head is tried again.
func TestWatchTriesAgainWhateverRequestFails(t *testing.T) {
	const pull = "GET /repos/acme/app/pulls/7"
	for _, broken := range []string{"GET /user", pull + "/reviews", pull + "/comments", "GET /repos/acme/app/contents/.github"} {
		f, c := watchable(t)
		f.mayPost, f.configStatus = true, 404
		came := "Round 2 done, 0s"
		switch broken {
		case pull + "/comments": // read when there are Findings to recheck
			f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), confirmed, refuted)
			if code, out := command("run", "-post", pr7URL); code != 0 {
				t.Fatalf("code %d:\n%s", code, out)
			}
			none := huntAnswer("English", "s", [2]string{})
			none["candidates"] = []any{}
			f.answers(t, none)
			f.recheckAnswers(t, review.Recheck{Status: "fixed", Reason: "r", Evidence: confirmed.Evidence})
			f.push(t)
		case "GET /repos/acme/app/contents/.github": // when the base of a saved Review has moved
			if code, out := command("run", pr7URL); code != 0 {
				t.Fatalf("code %d:\n%s", code, out)
			}
			f.base, came = strings.Repeat("b", 40), "its saved Review is posted, no Round"
		default:
			came = "Round 1 done, 0s"
		}
		posted := len(f.reviews())
		f.broken = broken
		c.between = []func(){func() { f.change(func() { f.broken = "" }) }}
		code, _, stderr := c.watching("-post")
		lines := watchLines(stderr)
		if code != 0 || len(f.reviews()) != posted+1 || strings.Contains(stderr, "error:") ||
			lines[0] != "GitHub could not be reached at 12:00:00, trying again every 1m0s: status 502:" ||
			lines[1] != f.head[:7]+": no Round yet" || !slices.Contains(lines, f.head[:7]+": "+came) {
			t.Errorf("%s: code %d, %d Reviews:\n%s", broken, code, len(f.reviews())-posted, stderr)
		}
	}
}

// A close that the watch learns of only when it plans the Round is no failure.
func TestWatchOfACloseJustBeforeARound(t *testing.T) {
	f, c := watchable(t)
	f.mayPost = true
	f.onRead = func(n int) {
		if n == 2 { // the read that plans the Round
			f.state = "closed"
		}
	}
	code, stdout, stderr := c.watching("-post")
	if code != 0 || stdout != "" || strings.Contains(stderr, "error:") {
		t.Errorf("code %d, stdout %q:\n%s", code, stdout, stderr)
	}
	wantLines(t, stderr, f.head[:7]+": the pull request has changed, no Round", "stopped after 0 Rounds: the pull request is closed")
}
