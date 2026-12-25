package review

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Phase is a step of a Round that a Progress is told of.
type Phase string

// The phases of a Round, in order. The recheck phase is left out when there is
// no previous Finding to recheck, the verify phase when there is no Candidate
// to verify, and every phase after PhasePrepare when the Round is skipped (see
// ReplayResult.Skipped).
const (
	PhaseFetch   Phase = "fetch"   // the commits into the Mirror
	PhasePrepare Phase = "prepare" // the Workspace
	PhaseRecheck Phase = "recheck"
	PhaseHunt    Phase = "hunt"
	PhaseVerify  Phase = "verify"
	PhaseSave    Phase = "save" // the evidence gate, the Review and the files
)

// Progress is told what happens in a Round while it runs. It cannot change the
// Round. Every phase started and every Stage started also ends, whatever
// happens, and the Stages of a phase end before it does. The methods of
// different Stages are called at the same time; the Round waits for each method
// to return.
type Progress interface {
	// PhaseStarted: stages is how many Stages the phase runs at most. One that
	// is canceled before it starts is not told of at all.
	PhaseStarted(p Phase, stages int)
	// PhaseEnded: err is why the phase ended the Round, or nil.
	PhaseEnded(p Phase, took time.Duration, err error)
	// StageStarted: s is on its first turn and has called no tool.
	StageStarted(s RunningStage)
	// StageMoved: Claude sent something, and a is what s is doing now, which may
	// be the same as before.
	StageMoved(s RunningStage, a Activity)
	StageEnded(s RunningStage, end StageEnd)
}

// RunningStage is a Stage of a Round, as a Progress is told of it while it runs.
type RunningStage struct {
	Phase      Phase
	N, Total   int    // the Stage is the N-th, from 1, of its phase's Total
	Transcript string // "" when it could not be created
}

// Activity is what a Stage is doing. It holds nothing else of what Claude wrote,
// asked for or was given, and its texts are Printable, so all of it may be shown.
type Activity struct {
	// Turns are the turns so far as Claude Code counts them, which is what
	// claude.Spec.MaxTurns limits: one more than the tool calls.
	Turns int
	// Tool is the last tool called, "" before the first. A long name is cut.
	Tool string
	// Path is the file or folder that Tool is used on, relative to the
	// Workspace. It is "" when Tool is none of AllowedToolNames, or when what it
	// names is not there, is the Workspace itself, or is or leads outside it.
	Path string
}

// StageEnd is how a Stage ended.
type StageEnd struct {
	Took    time.Duration
	CostUSD float64
	// Err is why the Stage gave no usable answer, or nil. Its text may hold what
	// Claude wrote, on several lines. Candidates and Result are set only when it
	// is nil.
	Err error
	// Candidates is how many the hunt returned.
	Candidates int
	// Result is what the answer makes of a verify call's Candidate
	// ("confirmed", "rejected" or "unverified", the evidence gate still to
	// come) or of a recheck call's Finding ("open", "fixed" or "withdrawn").
	Result string
}

// startPhase tells p that a phase starts. The function it returns tells it
// that the phase ended; only its first call counts. A nil p is told nothing.
func startPhase(p Progress, phase Phase, stages int) (end func(error)) {
	if p == nil {
		return func(error) {}
	}
	start, ended := time.Now(), false
	p.PhaseStarted(phase, stages)
	return func(err error) {
		if !ended {
			ended = true
			p.PhaseEnded(phase, time.Since(start), err)
		}
	}
}

// stageReport tells a Progress about one Stage. A nil *stageReport tells
// nothing.
type stageReport struct {
	to       Progress
	stage    RunningStage
	start    time.Time
	activity activityReader
}

// newStageReport returns the report of s, which runs in the Workspace ws, to p;
// nil when p is nil.
func newStageReport(p Progress, ws string, s RunningStage) *stageReport {
	if p == nil {
		return nil
	}
	return &stageReport{to: p, stage: s, activity: activityReader{ws: ws, now: Activity{Turns: 1}}}
}

func (r *stageReport) started(transcript string) {
	if r != nil {
		r.stage.Transcript, r.start = transcript, time.Now()
		r.to.StageStarted(r.stage)
	}
}

func (r *stageReport) event(line json.RawMessage) {
	if r != nil {
		r.activity.read(decodeEvent(line))
		r.to.StageMoved(r.stage, r.activity.now)
	}
}

// ended adds what st and err say to end, and reports it.
func (r *stageReport) ended(st Stage, end StageEnd, err error) {
	if r != nil {
		end.Took, end.CostUSD, end.Err = time.Since(r.start), st.CostUSD, err
		r.to.StageEnded(r.stage, end)
	}
}

// activityReader follows the stream events of a Stage. It keeps nothing of them
// but its Activity.
type activityReader struct {
	ws  string
	now Activity
}

func (r *activityReader) read(ev streamEvent) {
	for _, c := range ev.toolCalls() {
		r.now.Turns++
		r.now.Tool, r.now.Path = Printable(cutName(c.Name)), Printable(r.path(c))
	}
}

// path is Activity.Path of the tool call c.
func (r *activityReader) path(c contentBlock) string {
	var in struct {
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	if !slices.Contains(AllowedToolNames, c.Name) || json.Unmarshal(c.Input, &in) != nil {
		return ""
	}
	path := in.Path
	if c.Name == "Read" {
		path = in.FilePath
	}
	if filepath.IsAbs(path) {
		roots := []string{r.ws}
		if real, err := filepath.EvalSymlinks(r.ws); err == nil {
			roots = append(roots, real) // the one Claude sees
		}
		for _, ws := range roots {
			if rel, err := filepath.Rel(ws, path); err == nil && filepath.IsLocal(rel) {
				path = rel
				break
			}
		}
	}
	// Tools read a leading ~ as a home folder, whatever the Workspace holds.
	if path = filepath.Clean(path); path == "." || !filepath.IsLocal(path) || strings.HasPrefix(path, "~") {
		return ""
	}
	root, err := os.OpenRoot(r.ws)
	if err != nil {
		return ""
	}
	defer root.Close()
	if _, err := root.Stat(path); err != nil { // also when a link leads out
		return ""
	}
	return path
}

// maxToolNameChars is the most characters of Activity.Tool, the "…" of a cut
// name left out. No tool of Claude Code has a longer name.
const maxToolNameChars = 64

func cutName(s string) string {
	if cut := cutRunes(s, maxToolNameChars); cut != s {
		return cut + "…"
	}
	return s
}

// stageError is err as Stage errors are shown, without the package's prefix.
func stageError(err error) error {
	return errors.New(strings.TrimPrefix(err.Error(), "review: replay: "))
}

// candidateResult is StageEnd.Result of the verify call that answered v.
func candidateResult(c Candidate, v Verdict) string {
	d := Assemble(Hunt{}, []Candidate{c}, []Verdict{v}, nil, nil)
	switch {
	case len(d.Findings) > 0:
		return "confirmed"
	case len(d.Rejected) > 0:
		return "rejected"
	}
	return "unverified"
}

// recheckResult is StageEnd.Result of the recheck call that answered a, read
// against the Workspace ws.
func recheckResult(p PriorFinding, a Recheck, ws string) string {
	_, fixed, withdrawn, _ := Carry([]PriorFinding{p}, []Recheck{a}, nil, ws, 0)
	switch {
	case len(fixed) > 0:
		return "fixed"
	case len(withdrawn) > 0:
		return "withdrawn"
	}
	return "open"
}

// Printable is s with a "?" for every character that unicode.IsPrint refuses:
// control and formatting characters, which could move the cursor of a terminal
// or hide text, and every space but the plain one. Combining marks stay.
func Printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
}
