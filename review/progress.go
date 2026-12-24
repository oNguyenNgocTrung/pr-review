package review

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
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
// Round. Every phase started and every call started also ends, whatever
// happens, and the calls of a phase end before it does. The methods of
// different calls are called at the same time; the Round waits for each method
// to return.
type Progress interface {
	// PhaseStarted: calls is how many Claude calls the phase makes.
	PhaseStarted(p Phase, calls int)
	// PhaseEnded: err is why the phase ended the Round, or nil.
	PhaseEnded(p Phase, took time.Duration, err error)
	CallStarted(c Call)
	// CallEvent: event is a stream event of c, a JSON object, as it arrives.
	// It must not be changed.
	CallEvent(c Call, event json.RawMessage)
	CallEnded(c Call, end CallEnd)
}

// Call is one Claude call of a Round, as a Progress is told of it.
type Call struct {
	Phase      Phase
	N, Total   int    // the call is the N-th, from 1, of its phase's Total
	Transcript string // "" when it could not be created
	Workspace  string // the working directory of the call
}

// CallEnd is how a Call ended.
type CallEnd struct {
	Took    time.Duration
	CostUSD float64
	// Err is why the call gave no usable answer, or nil. The rest is set only
	// when it is nil.
	Err error
	// Candidates is how many the hunt call returned.
	Candidates int
	// Settled is what the answer makes of a verify call's Candidate
	// ("confirmed", "rejected" or "unverified", the evidence gate still to
	// come) or of a recheck call's Finding ("open", "fixed" or "withdrawn").
	Settled string
}

// startPhase tells p that a phase starts. The function it returns tells it
// that the phase ended; only its first call counts. A nil p is told nothing.
func startPhase(p Progress, phase Phase, calls int) (end func(error)) {
	if p == nil {
		return func(error) {}
	}
	start, ended := time.Now(), false
	p.PhaseStarted(phase, calls)
	return func(err error) {
		if !ended {
			ended = true
			p.PhaseEnded(phase, time.Since(start), err)
		}
	}
}

// callReport tells a Progress about one call. A nil *callReport tells nothing.
type callReport struct {
	to    Progress
	call  Call
	start time.Time
}

// newCallReport returns the report of call to p, nil when p is nil.
func newCallReport(p Progress, call Call) *callReport {
	if p == nil {
		return nil
	}
	return &callReport{to: p, call: call}
}

func (r *callReport) started(transcript string) {
	if r != nil {
		r.call.Transcript, r.start = transcript, time.Now()
		r.to.CallStarted(r.call)
	}
}

func (r *callReport) event(line json.RawMessage) {
	if r != nil {
		r.to.CallEvent(r.call, line)
	}
}

// ended adds what st and err say to end, and reports it.
func (r *callReport) ended(st Stage, end CallEnd, err error) {
	if r != nil {
		end.Took, end.CostUSD, end.Err = time.Since(r.start), st.CostUSD, err
		r.to.CallEnded(r.call, end)
	}
}

// stageError is err as Stage errors are shown, without the package's prefix.
func stageError(err error) error {
	return errors.New(strings.TrimPrefix(err.Error(), "review: replay: "))
}

// settledCandidate is CallEnd.Settled of the verify call that answered v.
func settledCandidate(c Candidate, v Verdict) string {
	d := Assemble(Hunt{}, []Candidate{c}, []Verdict{v}, nil, nil)
	switch {
	case len(d.Findings) > 0:
		return "confirmed"
	case len(d.Rejected) > 0:
		return "rejected"
	}
	return "unverified"
}

// settledFinding is CallEnd.Settled of the recheck call that answered a, read
// against the Workspace ws.
func settledFinding(p PriorFinding, a Recheck, ws string) string {
	_, fixed, withdrawn, _ := Carry([]PriorFinding{p}, []Recheck{a}, nil, ws, 0)
	switch {
	case len(fixed) > 0:
		return "fixed"
	case len(withdrawn) > 0:
		return "withdrawn"
	}
	return "open"
}
