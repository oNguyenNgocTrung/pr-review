package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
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
	// CallEvent, which must not wait for a terminal that takes no output.
	state      sync.Mutex
	phase      review.Phase
	phaseStart time.Time
	total      int // calls of the phase
	done       int
	running    map[int]*liveCall // by review.Call.N
}

// liveCall is a call that runs.
type liveCall struct {
	start, lastEvent time.Time
	messages         map[string]bool // ids of the model's messages so far
	turns            int
	workspaces       []string // the path of the Workspace, as given and without links
	doing            string   // the last tool, with its target
}

// startProgress shows progress on stderr until its stop is called.
func startProgress(stderr io.Writer) *progress {
	p := &progress{running: map[int]*liveCall{}}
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

func (p *progress) PhaseStarted(phase review.Phase, calls int) {
	p.writing.Lock()
	defer p.writing.Unlock()
	p.state.Lock()
	p.phase, p.phaseStart, p.total, p.done = phase, time.Now(), calls, 0
	p.state.Unlock()
	p.ticker.Reset(p.every)
	switch {
	case phase == review.PhaseHunt: // its only call says the same
	case calls > 0:
		p.line(phase, "started, "+count(calls, "call"))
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

func (p *progress) CallStarted(c review.Call) {
	p.writing.Lock()
	defer p.writing.Unlock()
	now := time.Now()
	live := &liveCall{start: now, lastEvent: now, messages: map[string]bool{}, workspaces: []string{c.Workspace}}
	if real, err := filepath.EvalSymlinks(c.Workspace); err == nil {
		live.workspaces = append(live.workspaces, real) // the one Claude sees
	}
	p.state.Lock()
	p.running[c.N] = live
	p.state.Unlock()
	text := place(c) + "started"
	if c.Transcript != "" {
		text += ", transcript " + c.Transcript
	}
	p.line(c.Phase, text)
}

func (p *progress) CallEvent(c review.Call, event json.RawMessage) {
	now := time.Now()
	p.state.Lock()
	defer p.state.Unlock()
	if live := p.running[c.N]; live != nil {
		live.lastEvent = now
		live.read(event)
	}
}

func (p *progress) CallEnded(c review.Call, end review.CallEnd) {
	p.writing.Lock()
	defer p.writing.Unlock()
	p.state.Lock()
	delete(p.running, c.N)
	p.done++
	p.state.Unlock()
	text := place(c)
	switch {
	case end.Err != nil:
		text += "failed: " + reason(end.Err)
	case c.Phase == review.PhaseHunt:
		text += "done: " + count(end.Candidates, "Candidate")
	default:
		text += "done: " + end.Settled
	}
	text += ", " + rounded(end.Took)
	if end.CostUSD > 0 {
		text += fmt.Sprintf(", $%.2f", end.CostUSD)
	}
	p.line(c.Phase, text)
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
	doing := ""
	for _, c := range p.running {
		silent = max(silent, now.Sub(c.lastEvent))
		if p.phase == review.PhaseHunt { // a single call
			facts = []string{rounded(now.Sub(c.start)), count(c.turns, "turn")}
			doing = c.doing
		}
	}
	if facts == nil {
		facts = []string{fmt.Sprintf("%d/%d done", p.done, p.total), fmt.Sprintf("%d running", len(p.running)), rounded(now.Sub(p.phaseStart))}
	}
	if silent > silentAfter {
		facts = append(facts, "no output for "+rounded(silent))
	}
	if doing != "" {
		facts = append(facts, doing)
	}
	return labelled(p.phase, strings.Join(facts, ", "))
}

// read takes from a stream event how many turns the call has made and the tool
// it is on. Nothing else of the event is kept, so nothing else can be shown.
func (l *liveCall) read(event json.RawMessage) {
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			ID      string          `json:"id"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(event, &ev) != nil || ev.Type != "assistant" {
		return
	}
	// A message of the model comes as several events with its id.
	if id := ev.Message.ID; id == "" || !l.messages[id] {
		l.messages[id] = true
		l.turns++
	}
	var content []struct {
		Type  string          `json:"type"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(ev.Message.Content, &content) != nil {
		return
	}
	for _, c := range content {
		if c.Type == "tool_use" && c.Name != "" {
			l.doing = printable(c.Name)
			if target := l.target(c.Name, c.Input); target != "" {
				l.doing += " " + printable(target)
			}
		}
	}
}

// target is the path a call of tool is about, relative to the Workspace; ""
// when the tool takes none, or when it is the Workspace itself or outside it.
func (l *liveCall) target(tool string, input json.RawMessage) string {
	var in struct {
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	if !slices.Contains(review.AllowedToolNames, tool) || json.Unmarshal(input, &in) != nil {
		return ""
	}
	path := in.Path
	if tool == "Read" {
		path = in.FilePath
	}
	if filepath.IsAbs(path) {
		for _, ws := range l.workspaces {
			if rel, err := filepath.Rel(ws, path); err == nil && filepath.IsLocal(rel) {
				path = rel
				break
			}
		}
	}
	if path = filepath.Clean(path); path == "." || !filepath.IsLocal(path) {
		return ""
	}
	return path
}

// labelled puts phase in front of text, as the lines of report have a word.
func labelled(phase review.Phase, text string) string { return fmt.Sprintf("%-10s%s", phase, text) }

// place is what the lines of c start with, "" for the hunt: it is alone.
func place(c review.Call) string {
	if c.Phase == review.PhaseHunt {
		return ""
	}
	return fmt.Sprintf("%d/%d ", c.N, c.Total)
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
