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

// phasePost is the phase run adds to those of a Round with -post.
const phasePost review.Phase = "post"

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

// progress is the review.Progress of run: it words what happens and has it
// shown on stderr.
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
}

// liveStage is a Stage that runs.
type liveStage struct {
	start, lastEvent time.Time
	activity         review.Activity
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

func (p *progress) PhaseStarted(phase review.Phase, stages int) {
	p.writing.Lock()
	defer p.writing.Unlock()
	p.state.Lock()
	p.phase, p.phaseStart, p.total, p.done = phase, time.Now(), stages, 0
	p.state.Unlock()
	p.ticker.Reset(p.every)
	switch {
	case phase == review.PhaseHunt: // its only call says the same
	case stages > 0:
		p.line(phase, "started, "+count(stages, "call"))
	default:
		p.line(phase, "started")
	}
}

func (p *progress) PhaseEnded(phase review.Phase, took time.Duration, err error) {
	if phase == review.PhaseHunt {
		return
	}
	p.writing.Lock()
	defer p.writing.Unlock()
	word := "done"
	if err != nil {
		word = "failed" // the error is printed next, when the Round ends
	}
	p.line(phase, word+", "+rounded(took))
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
	p.line(s.Phase, text)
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
	p.line(s.Phase, text)
}

// line writes a line that stays. p.writing is held.
func (p *progress) line(phase review.Phase, text string) { p.out.line(labelled(phase, text)) }

// showLife shows what the calls that run are doing. Without one there is
// nothing to show: the status line is then erased, by the line that said that
// the last one ended.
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

// life is what a sign of life says at now, "" when no call runs. What may be
// cut on a narrow terminal, the target of a tool, comes last.
func (p *progress) life(now time.Time) string {
	if len(p.running) == 0 {
		return ""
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
	return labelled(p.phase, strings.Join(facts, ", "))
}

// labelled puts phase in front of text, as the lines of report have a word.
func labelled(phase review.Phase, text string) string { return fmt.Sprintf("%-10s%s", phase, text) }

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
