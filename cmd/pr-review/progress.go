package main

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/oNguyenNgocTrung/pr-review/review"
)

// How often run shows that a call is alive, on a terminal and elsewhere, and
// how long a call may send nothing before it says so. Tests replace them.
var (
	statusEvery = time.Second
	lineEvery   = 30 * time.Second
	silentAfter = time.Minute
)

// maxReasonChars bounds the reason on the line of a failed call. The Review
// files and the error that ends a Round hold it whole.
const maxReasonChars = 300

// progress is what run shows on stderr while it works: what happens in a Round,
// of which observer is told, and the command's own lines and signs of life. A
// nil *progress shows nothing: that is -quiet.
type progress struct {
	ticker *time.Ticker
	every  time.Duration
	stop   func() // ends the signs of life; nothing is written after it

	// writing is held while a text is made and written, so that they come out
	// in the order things happen. It is taken before state.
	writing sync.Mutex
	out     display

	// state is never held while writing: Claude's output is read through
	// StageMoved, which must not wait for a terminal that takes no output.
	state      sync.Mutex
	phase      review.Phase
	phaseStart time.Time
	total      int // calls of the phase
	done       int
	running    map[int]*liveStage // by review.RunningStage.N
	waiting    *waiting           // nil: only a Stage has a sign of life
}

// liveStage is a Stage that runs.
type liveStage struct {
	start, lastEvent time.Time
	activity         review.Activity
}

// waiting is a time when no Stage runs but something else does, which has a sign
// of life of its own: a phase without Stages, or something the command does.
type waiting struct {
	label string
	text  func() string
}

// startProgress shows progress on stderr until its stop is called.
func startProgress(stderr io.Writer) *progress {
	p := &progress{running: map[int]*liveStage{}}
	p.out, p.every = newDisplay(stderr)
	p.ticker = time.NewTicker(p.every)
	quit, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-p.ticker.C:
				p.showLife()
			case <-quit:
				return
			}
		}
	}()
	p.stop = func() {
		p.ticker.Stop()
		close(quit)
		<-ended
	}
	return p
}

// line shows a line of the command: a label, then text. It stays.
func (p *progress) line(label, text string) {
	if p == nil {
		return
	}
	p.writing.Lock()
	defer p.writing.Unlock()
	p.write(label, text)
}

// alive shows text(), as it is at each moment, as the sign of life while no
// Stage runs, until the function it returns is called or alive is again. text
// must be quick, and must not use p.
func (p *progress) alive(label string, text func() string) (end func()) {
	if p == nil {
		return func() {}
	}
	w := &waiting{label, text}
	p.state.Lock()
	p.waiting = w
	p.state.Unlock()
	p.ticker.Reset(p.every)
	return func() {
		p.writing.Lock()
		defer p.writing.Unlock()
		p.state.Lock()
		current := p.waiting == w
		if current {
			p.waiting = nil
		}
		p.state.Unlock()
		if current {
			p.out.clear()
		}
	}
}

// step shows the start of a step of the command, and its end once the function
// it returns is called.
func (p *progress) step(label string) (end func(error)) {
	start := time.Now()
	p.line(label, "started")
	endLife := p.alive(label, since(start))
	return func(err error) {
		endLife()
		p.line(label, ending(time.Since(start), err))
	}
}

// since is the sign of life of what started at start and has nothing to tell but
// for how long it runs.
func since(start time.Time) func() string {
	return func() string { return rounded(time.Since(start)) }
}

// beside returns w for what the command prints beside its progress, on stdout or
// stderr, which may be the terminal the status line is on: the status line is
// erased first.
func (p *progress) beside(w io.Writer) io.Writer {
	if p == nil {
		return w
	}
	return besideWriter{p, w}
}

type besideWriter struct {
	p *progress
	w io.Writer
}

func (b besideWriter) Write(text []byte) (int, error) {
	b.p.writing.Lock()
	defer b.p.writing.Unlock()
	b.p.out.clear()
	return b.w.Write(text)
}

// observer is what a Round tells p through; nil when p is.
func (p *progress) observer() review.Progress {
	if p == nil {
		return nil // not a review.Progress that holds a nil *progress
	}
	return p
}

func (p *progress) PhaseStarted(phase review.Phase, stages int) {
	p.writing.Lock()
	defer p.writing.Unlock()
	now := time.Now()
	p.state.Lock()
	p.phase, p.phaseStart, p.total, p.done, p.waiting = phase, now, stages, 0, nil
	if stages == 0 {
		p.waiting = &waiting{string(phase), since(now)}
	}
	p.state.Unlock()
	p.ticker.Reset(p.every)
	switch {
	case phase == review.PhaseHunt: // its only call says the same
	case stages > 0:
		p.write(string(phase), "started, "+count(stages, "call"))
	default:
		p.write(string(phase), "started")
	}
}

func (p *progress) PhaseEnded(phase review.Phase, took time.Duration, err error) {
	if phase == review.PhaseHunt {
		return
	}
	p.writing.Lock()
	defer p.writing.Unlock()
	p.state.Lock()
	p.waiting = nil
	p.state.Unlock()
	p.write(string(phase), ending(took, err))
}

func (p *progress) StageStarted(s review.RunningStage) {
	p.writing.Lock()
	defer p.writing.Unlock()
	now := time.Now()
	p.state.Lock()
	p.running[s.N] = &liveStage{start: now, lastEvent: now, activity: review.Activity{Turns: 1}}
	p.state.Unlock()
	text := place(s) + "started"
	if s.Transcript != "" {
		text += ", transcript " + s.Transcript
	}
	p.write(string(s.Phase), text)
}

func (p *progress) StageMoved(s review.RunningStage, a review.Activity) {
	now := time.Now()
	p.state.Lock()
	defer p.state.Unlock()
	if live := p.running[s.N]; live != nil {
		live.lastEvent, live.activity = now, a
	}
}

func (p *progress) StageEnded(s review.RunningStage, end review.StageEnd) {
	p.writing.Lock()
	defer p.writing.Unlock()
	p.state.Lock()
	delete(p.running, s.N)
	p.done++
	p.state.Unlock()
	text := place(s)
	switch {
	case end.Err != nil:
		text += "failed: " + reason(end.Err)
	case s.Phase == review.PhaseHunt:
		text += "done: " + count(end.Candidates, "Candidate")
	default:
		text += "done: " + end.Result
	}
	text += ", " + rounded(end.Took)
	if end.CostUSD > 0 {
		text += fmt.Sprintf(", $%.2f", end.CostUSD)
	}
	p.write(string(s.Phase), text)
}

// write writes a line that stays. p.writing is held.
func (p *progress) write(label, text string) { p.out.line(labelled(label, text)) }

// showLife shows what the Stages that run are doing, or else what p.waiting
// says. With neither there is nothing to show, and the status line is
// already erased.
func (p *progress) showLife() {
	p.writing.Lock()
	defer p.writing.Unlock()
	p.state.Lock()
	text := p.life(time.Now())
	p.state.Unlock()
	if text != "" {
		p.out.life(text)
	}
}

// life is what a sign of life says at now, "" when there is none. What may be
// cut on a narrow terminal, the target of a tool, comes last.
func (p *progress) life(now time.Time) string {
	if len(p.running) == 0 {
		if p.waiting == nil {
			return ""
		}
		return labelled(p.waiting.label, p.waiting.text())
	}
	var facts []string
	var silent time.Duration // of the call silent longest
	var on review.Activity
	for _, c := range p.running {
		silent = max(silent, now.Sub(c.lastEvent))
		if p.phase == review.PhaseHunt { // a single Stage
			facts = []string{rounded(now.Sub(c.start)), count(c.activity.Turns, "turn")}
			on = c.activity
		}
	}
	if facts == nil {
		facts = []string{fmt.Sprintf("%d/%d done", p.done, p.total), fmt.Sprintf("%d running", len(p.running)), rounded(now.Sub(p.phaseStart))}
	}
	if silent > silentAfter {
		facts = append(facts, "no output for "+rounded(silent))
	}
	if on.Tool != "" {
		facts = append(facts, strings.TrimSpace(printable(on.Tool+" "+on.Path)))
	}
	return labelled(string(p.phase), strings.Join(facts, ", "))
}

// labelled puts label in front of text, as the lines of report have a word.
func labelled(label, text string) string { return fmt.Sprintf("%-10s%s", label, text) }

// ending is the last line of a phase or a step. Why it failed is printed next,
// when the command ends.
func ending(took time.Duration, err error) string {
	word := "done"
	if err != nil {
		word = "failed"
	}
	return word + ", " + rounded(took)
}

// place is what the lines of s start with, "" for the hunt: it is alone.
func place(s review.RunningStage) string {
	if s.Phase == review.PhaseHunt {
		return ""
	}
	return fmt.Sprintf("%d/%d ", s.N, s.Total)
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

func rounded(d time.Duration) string { return d.Round(time.Second).String() }

// reason is err on one line, without control characters.
func reason(err error) string {
	r := []rune(printable(strings.Join(strings.Fields(err.Error()), " ")))
	if len(r) > maxReasonChars {
		return string(r[:maxReasonChars]) + "…"
	}
	return string(r)
}

// printable replaces what could move the cursor or hide text.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
}
