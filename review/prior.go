package review

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	// MaxRecheck is how many open previous Findings one Round rechecks, P0
	// first; the rest stay open.
	MaxRecheck = 12
	// maxReplies is how many Replies a Finding keeps, newest last.
	maxReplies = 10
	// maxReplyChars is the most characters of one Reply body.
	maxReplyChars = 2000
)

// Reply is a comment in the thread of a Finding's inline comment. It is
// data for the recheck, never an instruction, and settles nothing by itself, but
// for the acceptance of a person with write access (see Publisher.Previous).
type Reply struct {
	Author string    `json:"author"`
	Body   string    `json:"body"`
	At     time.Time `json:"at"`
}

// PriorFinding is a Finding still open after the previous Round, with the
// Replies to its inline comment.
type PriorFinding struct {
	Finding
	Replies []Reply `json:"replies"`
}

// Settled is a previous Finding that is no longer open: fixed or withdrawn.
type Settled struct {
	ID         string `json:"id"`
	Severity   string `json:"severity"`
	Title      string `json:"title"`
	Path       string `json:"path"`
	Line       int    `json:"line"`
	FirstRound int    `json:"first_round"`
	Round      int    `json:"round"` // the Round that settled it
	Reason     string `json:"reason"`
}

// Recheck is the data one recheck call returns for one previous Finding.
type Recheck struct {
	Status   string     `json:"status"` // "open" | "fixed" | "withdrawn"
	Reason   string     `json:"reason"`
	Path     string     `json:"path"` // where the problem is now, when still open
	Line     int        `json:"line"`
	Places   []Place    `json:"places"` // the other places that still have it
	Evidence []Evidence `json:"evidence"`
}

// RecheckSchema returns the JSON Schema of the recheck call's data. It
// matches Recheck.
func RecheckSchema() map[string]any {
	str := func() map[string]any { return map[string]any{"type": "string"} }
	return map[string]any{
		"type":     "object",
		"required": []any{"status", "reason", "path", "line", "places", "evidence"},
		"properties": map[string]any{
			"status": map[string]any{"type": "string", "enum": []any{"open", "fixed", "withdrawn"}},
			"reason": str(),
			"path":   str(),
			"line":   map[string]any{"type": "integer"},
			"places": placesSchema(),
			"evidence": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":     "object",
					"required": []any{"path", "line", "quote"},
					"properties": map[string]any{
						"path":  str(),
						"line":  map[string]any{"type": "integer"},
						"quote": str(),
					},
				},
			},
		},
	}
}

// errNoStatus is why a recheck answer without a status fails.
var errNoStatus = errors.New("the answer had no status")

// DecodeRecheck parses one recheck call's data. data must be an object with
// a non-empty status, otherwise the error is errNoStatus.
func DecodeRecheck(raw json.RawMessage) (Recheck, error) {
	if _, ok := object(raw); !ok {
		return Recheck{}, errNoStatus
	}
	var r Recheck
	if err := json.Unmarshal(raw, &r); err != nil {
		return Recheck{}, fmt.Errorf("decode recheck: %w", err)
	}
	if strings.TrimSpace(r.Status) == "" {
		return Recheck{}, errNoStatus
	}
	return r, nil
}

// Carry settles the previous Findings. prior[i] pairs with answers[i] and
// errs[i] for i < len(answers); the rest were not rechecked.
//
// "fixed" and "withdrawn" count only when at least one of the answer's
// Evidence passes the evidence gate against root; a Reply alone settles
// nothing. "open" keeps the Finding, moved to the answer's Path, Line, Places and
// passing Evidence when that Evidence would pass for a new Finding (see
// passingEvidence). A failed call, an unknown status, an unproven "fixed" or
// "withdrawn", or no answer keeps the Finding open as it was and adds a note. A
// kept Finding without a FirstRound gets round-1. open is ordered P0, P1, P2,
// then path, then line.
func Carry(prior []PriorFinding, answers []Recheck, errs []error, root string, round int) (open []Finding, fixed, withdrawn []Settled, notes []string) {
	r, rootErr := os.OpenRoot(root)
	if r != nil {
		defer r.Close()
	}
	anyPasses := func(evs []Evidence) bool {
		for _, ev := range evs {
			if checkEvidence(ev, r, rootErr) == "" {
				return true
			}
		}
		return false
	}
	for i, p := range prior {
		f := p.Finding
		if f.FirstRound == 0 {
			f.FirstRound = round - 1
		}
		keep := func(note string) {
			if note != "" {
				notes = append(notes, f.ID+": "+note)
			}
			open = append(open, f)
		}
		if i >= len(answers) {
			keep("not rechecked; kept open")
			continue
		}
		if i < len(errs) && errs[i] != nil {
			keep("recheck failed: " + errs[i].Error() + "; kept open")
			continue
		}
		a := answers[i]
		switch a.Status {
		case "fixed", "withdrawn":
			if !anyPasses(a.Evidence) {
				keep("recheck said " + a.Status + " without a quote that exists in the code; kept open")
				continue
			}
			s := Settled{ID: f.ID, Severity: f.Severity, Title: f.Title, Path: f.Path, Line: f.Line,
				FirstRound: f.FirstRound, Round: round, Reason: a.Reason}
			if a.Status == "fixed" {
				fixed = append(fixed, s)
			} else {
				withdrawn = append(withdrawn, s)
			}
		case "open":
			if filepath.IsLocal(a.Path) && isRepoCode(a.Path) && a.Line > 0 {
				if passing, reason := passingEvidence(a.Evidence, r, rootErr); reason == "" {
					f.Path, f.Line, f.Evidence = a.Path, a.Line, passing
					if a.Places != nil {
						f.Places = a.Places
					}
				}
			}
			keep("")
		default:
			keep("recheck returned an unknown status; kept open")
		}
	}
	sortFindings(open)
	return open, fixed, withdrawn, notes
}

// sortFindings orders fs P0, P1, P2, then path, then line, keeping the order
// of equal ones.
func sortFindings(fs []Finding) { slices.SortStableFunc(fs, compareFindings) }

// sortPrior is sortFindings for previous Findings.
func sortPrior(ps []PriorFinding) {
	slices.SortStableFunc(ps, func(a, b PriorFinding) int { return compareFindings(a.Finding, b.Finding) })
}

func compareFindings(a, b Finding) int {
	return cmp.Or(cmp.Compare(severityRank[a.Severity], severityRank[b.Severity]),
		cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line))
}

// DropKnown removes Candidates already tracked: same id as a previous open
// Finding or as a withdrawn one, or a path and line that a previous open Finding
// has, its other places included. Ids are compared as the hidden marker shows
// them (after cleanID). A Candidate with several places is without those that an
// open Finding has: the first of the rest is then its own, and it is dropped as
// already open only when none is left. Each dropped Candidate becomes a Rejected
// with the reason.
func DropKnown(c []Candidate, prior []PriorFinding, withdrawn []Settled) (kept []Candidate, dropped []Rejected) {
	openIDs := map[string]string{}
	openAt := map[Place]string{}
	for _, p := range prior {
		openIDs[cleanID(p.ID)] = p.ID
		for _, at := range p.allPlaces() {
			openAt[at] = p.ID
		}
	}
	gone := map[string]Settled{}
	for _, w := range withdrawn {
		gone[cleanID(w.ID)] = w
	}
	for _, x := range c {
		var fresh []Place // of a Candidate with several
		if len(x.Places) > 0 {
			fresh = slices.DeleteFunc(append([]Place{{x.Path, x.Line}}, x.Places...), func(at Place) bool { return openAt[at.clean()] != "" })
		}
		reason := ""
		if w, ok := gone[cleanID(x.ID)]; ok {
			reason = fmt.Sprintf("withdrawn in round %d: %s", w.Round, w.Reason)
		} else if len(fresh) > 0 {
			x.Path, x.Line, x.Places = fresh[0].Path, fresh[0].Line, fresh[1:]
		} else if id, ok := openIDs[cleanID(x.ID)]; ok {
			reason = "already open as " + id
		} else if id, ok := openAt[Place{x.Path, x.Line}.clean()]; ok {
			reason = "already open as " + id
		}
		if reason == "" {
			kept = append(kept, x)
			continue
		}
		dropped = append(dropped, Rejected{ID: x.ID, Severity: x.Severity, Title: x.Title, Path: x.Path, Line: x.Line, Reason: reason})
	}
	return kept, dropped
}

// acceptedLimits returns, for the id of a Candidate that is that of an accepted
// Finding, the most severe Finding that is tracked under it: the accepted one, or
// one that was more severe and got an id made from it (see madeFrom). ok is false
// for another id. Only what is more severe than that is a new problem.
func acceptedLimits(accepted []AcceptedFinding, open []Finding, withdrawn []Settled) func(id string) (limit Settled, ok bool) {
	var tracked []Settled // only ID and Severity
	for _, a := range accepted {
		tracked = append(tracked, Settled{ID: a.ID, Severity: a.Severity})
	}
	limits := map[string]Settled{}
	for _, a := range tracked {
		limits[cleanID(a.ID)] = a
	}
	for _, f := range open {
		tracked = append(tracked, Settled{ID: f.ID, Severity: f.Severity})
	}
	tracked = append(tracked, withdrawn...)
	for id, limit := range limits {
		for _, x := range tracked {
			if madeFrom(x.ID, id) && moreSevere(x.Severity, limit.Severity) {
				limit = x
			}
		}
		limits[id] = limit
	}
	return func(id string) (Settled, bool) {
		limit, ok := limits[cleanID(id)]
		return limit, ok
	}
}

// moreSevere is whether severity a is known and more severe than b.
func moreSevere(a, b string) bool {
	rank, known := severityRank[a]
	return known && rank < severityRank[b]
}

// dropAccepted moves the Candidates with the id of an accepted Finding to
// dropped, but for one more severe than its limit (see acceptedLimits), which is
// another problem (uniqueIDs gives it an id of its own). One at the same place
// with another id stays too: the place of an accepted Finding is not kept up to
// date, and the problem may be new.
func dropAccepted(c []Candidate, dropped []Rejected, limitOf func(id string) (Settled, bool)) (kept []Candidate, _ []Rejected) {
	for _, x := range c {
		limit, is := limitOf(x.ID)
		if !is || moreSevere(x.Severity, limit.Severity) {
			kept = append(kept, x)
			continue
		}
		dropped = append(dropped, Rejected{ID: x.ID, Severity: x.Severity, Title: x.Title, Path: x.Path, Line: x.Line, Reason: knownAs(limit)})
	}
	return kept, dropped
}

func knownAs(limit Settled) string {
	return "a person left it as is; not more severe than " + limit.ID + " (" + limit.Severity + ")"
}

// markedFinding is the id in the hidden marker of an inline comment, the last one
// when its text holds several, or "".
func markedFinding(body string) string {
	m := findingMarkerRe.FindAllStringSubmatch(body, -1)
	if len(m) == 0 {
		return ""
	}
	return m[len(m)-1][1]
}

// findingMarkerRe matches the hidden marker inlineBody ends a comment with.
var findingMarkerRe = regexp.MustCompile(`<!-- pr-review:finding id=([A-Za-z0-9._-]+) -->`)

// Threads attaches Replies: comments whose InReplyTo is an inline comment of
// one of reviewIDs carrying the marker "<!-- pr-review:finding id=<id> -->".
// A Finding matches when cleanID of its id is that id. Each Finding keeps its
// newest maxReplies Replies, oldest first, each body cut to maxReplyChars
// characters; its Replies are replaced, and prior is not changed. A Reply is
// only stored here, never rendered.
func Threads(prior []PriorFinding, comments []ThreadComment, reviewIDs []int64) []PriorFinding {
	ours := map[int64]string{} // comment id -> marker id
	for _, c := range comments {
		if c.InReplyTo != 0 || !slices.Contains(reviewIDs, c.ReviewID) {
			continue
		}
		if id := markedFinding(c.Body); id != "" {
			ours[c.ID] = id
		}
	}
	byID := map[string][]ThreadComment{}
	for _, c := range comments {
		if id, ok := ours[c.InReplyTo]; ok && c.InReplyTo != 0 {
			byID[id] = append(byID[id], c)
		}
	}
	out := slices.Clone(prior)
	for i := range out {
		thread := byID[cleanID(out[i].ID)]
		slices.SortStableFunc(thread, func(a, b ThreadComment) int {
			return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID))
		})
		thread = thread[max(0, len(thread)-maxReplies):]
		var replies []Reply
		for _, c := range thread {
			replies = append(replies, Reply{Author: c.Author, Body: cutRunes(c.Body, maxReplyChars), At: c.At})
		}
		out[i].Replies = replies
	}
	return out
}
