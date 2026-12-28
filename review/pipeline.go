package review

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Candidate is one claim of a defect, as the hunt call states it. It becomes
// a Finding only when a verify call confirms it.
type Candidate struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Claim    string `json:"claim"`
	// Places are the other places of the same mistake, which the hunt says the same
	// fix settles; at most maxPlaces count. One that turns out to need another fix
	// stays.
	Places []Place `json:"places,omitempty"`

	asHunted hunted // set by knownFindings.candidates
}

// Hunt is the data the hunt call returns.
type Hunt struct {
	// Language is the language the hunt call says it wrote in (see
	// usedLanguage); "" when it named none.
	Language    string        `json:"language"`
	Summary     string        `json:"summary"`
	Diagram     string        `json:"diagram"`
	Candidates  []Candidate   `json:"candidates"`
	PreExisting []PreExisting `json:"pre_existing"`
}

// Verdict is the data one verify call returns for one Candidate.
type Verdict struct {
	Verdict  string     `json:"verdict"` // "confirmed" | "refuted" | "unverifiable"
	Reason   string     `json:"reason"`
	Problem  string     `json:"problem"`
	Breaks   string     `json:"breaks"`
	Fix      string     `json:"fix"`
	Reach    string     `json:"reach"`
	Evidence []Evidence `json:"evidence"`
	// Severity is the final severity the verifier sets for a confirmed
	// Candidate: "P0", "P1", "P2", or "none" when the claim is accurate but not
	// worth reporting. It is "none" for the other verdicts.
	Severity       string `json:"severity"`
	SeverityReason string `json:"severity_reason"`
	// Path and Line are the first place where the claim is true: the
	// Candidate's own, or one of its Places when it is not true there. Places
	// are the others. They count only for a Candidate with Places.
	Path   string  `json:"path"`
	Line   int     `json:"line"`
	Places []Place `json:"places"`
}

// Unverified is a Candidate nobody could confirm or refute, with the reason.
// It needs a human check.
type Unverified struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Claim    string `json:"claim"`
	Reason   string `json:"reason"`
	// Places are the other places of the same mistake.
	Places []Place `json:"places,omitempty"`
}

const (
	// MaxCandidates is how many Candidates one Round verifies.
	MaxCandidates = 12
	// VerifyConcurrency is how many verify calls run at the same time when
	// ReplayConfig.VerifyConcurrency is not set.
	VerifyConcurrency = 6
	// HuntMaxBudgetUSD, HuntMaxTurns and HuntTimeout bound the hunt call.
	HuntMaxBudgetUSD = 10.0
	HuntMaxTurns     = 200
	HuntTimeout      = 30 * time.Minute
	// VerifyMaxBudgetUSD and VerifyMaxTurns bound one verify call, and one
	// recheck call (see verifyTimeout too).
	VerifyMaxBudgetUSD = 2.0
	VerifyMaxTurns     = 60
)

// HuntSchema returns the JSON Schema of the hunt call's data. It matches Hunt.
func HuntSchema() map[string]any {
	str := func() map[string]any { return map[string]any{"type": "string"} }
	list := func(required []any, properties map[string]any) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{
			"type": "object", "required": required, "properties": properties}}
	}
	return map[string]any{
		"type":     "object",
		"required": []any{"language", "summary", "diagram", "candidates", "pre_existing"},
		"properties": map[string]any{
			"language": str(),
			"summary":  str(),
			"diagram":  str(),
			"candidates": list([]any{"id", "severity", "kind", "title", "path", "line", "claim", "places"}, map[string]any{
				"id":       map[string]any{"type": "string", "minLength": 1},
				"severity": map[string]any{"type": "string", "enum": []any{"P0", "P1", "P2"}},
				"kind":     map[string]any{"type": "string", "enum": []any{"bug", "checklist", "spec"}},
				"title":    str(),
				"path":     str(),
				"line":     map[string]any{"type": "integer"},
				"claim":    str(),
				"places":   placesSchema(),
			}),
			"pre_existing": list([]any{"title", "path", "line", "note"}, map[string]any{
				"title": str(),
				"path":  str(),
				"line":  map[string]any{"type": "integer"},
				"note":  str(),
			}),
		},
	}
}

// VerifySchema returns the JSON Schema of the verify call's data. It matches
// Verdict.
func VerifySchema() map[string]any {
	str := func() map[string]any { return map[string]any{"type": "string"} }
	return map[string]any{
		"type":     "object",
		"required": []any{"verdict", "reason", "problem", "breaks", "fix", "reach", "evidence", "severity", "severity_reason", "path", "line", "places"},
		"properties": map[string]any{
			"verdict":         map[string]any{"type": "string", "enum": []any{"confirmed", "refuted", "unverifiable"}},
			"reason":          str(),
			"problem":         str(),
			"breaks":          str(),
			"fix":             str(),
			"reach":           str(),
			"severity":        map[string]any{"type": "string", "enum": []any{"P0", "P1", "P2", "none"}},
			"severity_reason": str(),
			"path":            str(),
			"line":            map[string]any{"type": "integer"},
			"places":          placesSchema(),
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

// DecodeHunt parses the hunt call's data. data must be an object holding
// summary and a candidates array (possibly empty); anything else, `null` and
// a missing data included, is an error, never an empty Hunt. A language that
// is not a string counts as missing.
func DecodeHunt(raw json.RawMessage) (Hunt, error) {
	fields, ok := object(raw)
	if !ok {
		return Hunt{}, errors.New("the answer had no data")
	}
	if c := bytes.TrimSpace(fields["candidates"]); len(c) == 0 || c[0] != '[' {
		return Hunt{}, fmt.Errorf("the answer's data lacked candidates (data keys: %s)", keyList(fields))
	}
	if _, ok := fields["summary"]; !ok {
		return Hunt{}, fmt.Errorf("the answer's data lacked summary (data keys: %s)", keyList(fields))
	}
	if l := bytes.TrimSpace(fields["language"]); len(l) > 0 && l[0] != '"' {
		delete(fields, "language")
		var err error
		if raw, err = json.Marshal(fields); err != nil {
			return Hunt{}, fmt.Errorf("decode data: %w", err)
		}
	}
	var h Hunt
	if err := json.Unmarshal(raw, &h); err != nil {
		return Hunt{}, fmt.Errorf("decode data: %w", err)
	}
	return h, nil
}

// errNoVerdict is why a verify answer without a verdict fails.
var errNoVerdict = errors.New("the answer had no verdict")

// DecodeVerdict parses one verify call's data. data must be an object with a
// non-empty verdict, otherwise the error is errNoVerdict.
func DecodeVerdict(raw json.RawMessage) (Verdict, error) {
	if _, ok := object(raw); !ok {
		return Verdict{}, errNoVerdict
	}
	var v Verdict
	if err := json.Unmarshal(raw, &v); err != nil {
		return Verdict{}, fmt.Errorf("decode verdict: %w", err)
	}
	if strings.TrimSpace(v.Verdict) == "" {
		return Verdict{}, errNoVerdict
	}
	return v, nil
}

// object returns raw's fields when raw is a JSON object.
func object(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil, false
	}
	return fields, true
}

// topLevelKeys returns the keys of the JSON object raw, sorted and joined by
// ", ", or "none" when there are none or raw is not an object.
func topLevelKeys(raw json.RawMessage) string {
	fields, _ := object(raw)
	return keyList(fields)
}

func keyList(fields map[string]json.RawMessage) string {
	if len(fields) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return strings.Join(keys, ", ")
}

// Order sorts Candidates by severity (P0, P1, P2), keeping the original order
// within a severity; an unknown severity goes last. It returns the first limit
// to verify and the rest. c is not changed.
func Order(c []Candidate, limit int) (verify, over []Candidate) {
	sorted := slices.Clone(c)
	rank := func(s string) int {
		if r, ok := severityRank[s]; ok {
			return r
		}
		return len(severityRank)
	}
	slices.SortStableFunc(sorted, func(a, b Candidate) int { return rank(a.Severity) - rank(b.Severity) })
	limit = min(len(sorted), max(limit, 0))
	return sorted[:limit], sorted[limit:]
}

// Assemble builds the Round's Data from the hunt and the verify calls.
// verdicts[i] and errs[i] belong to verify[i]; errs[i] != nil means that call
// failed. over are the Candidates past the cap. Every Candidate ends up in
// exactly one of Findings, Rejected or Unverified. A confirmed Candidate takes
// the verifier's severity (see finalSeverity); one the verifier rates "none"
// is accurate but not worth reporting and goes to Rejected, or to Unverified
// when its own severity is P0 or P1, so a large downgrade gets a human check.
// Of a Candidate with several places, the Finding has those the verify call
// confirmed (see Verdict.Places): its first one may be another of them. A
// Candidate with an empty id, or an id an earlier Candidate has (as the hidden
// marker shows it), gets the id "c<n>", n counting from 1 over verify then over.
func Assemble(h Hunt, verify []Candidate, verdicts []Verdict, errs []error, over []Candidate) Data {
	d := Data{Summary: h.Summary, Diagram: h.Diagram, PreExisting: h.PreExisting}
	ids := uniqueIDs(append(slices.Clone(verify), over...), nil, nil)
	unverified := func(c Candidate, id, reason string) {
		d.Unverified = append(d.Unverified, Unverified{ID: id, Severity: c.Severity, Title: c.Title,
			Path: c.Path, Line: c.Line, Places: c.Places, Claim: c.Claim, Reason: reason})
	}
	rejected := func(c Candidate, id, reason string) {
		d.Rejected = append(d.Rejected, Rejected{ID: id, Severity: c.Severity, Title: c.Title, Path: c.Path, Line: c.Line, Reason: reason})
	}
	for i, c := range verify {
		var v Verdict
		if i < len(verdicts) {
			v = verdicts[i]
		}
		if i < len(errs) && errs[i] != nil {
			unverified(c, ids[i], "verification failed: "+errs[i].Error())
			continue
		}
		switch v.Verdict {
		case "confirmed":
			if v.Severity == "none" {
				why := strings.TrimSpace(v.SeverityReason)
				if c.Severity == "P0" || c.Severity == "P1" {
					// A large downgrade is never silent: a human checks it.
					unverified(c, ids[i], withReason("the check judged this not worth reporting", why))
					continue
				}
				rejected(c, ids[i], withReason("confirmed but not worth reporting", why))
				continue
			}
			first, places := confirmedPlaces(c, v)
			d.Findings = append(d.Findings, Finding{ID: ids[i], Severity: finalSeverity(c, v), Kind: c.Kind, Title: c.Title,
				Path: first.Path, Line: first.Line, Places: places, Problem: v.Problem, Breaks: v.Breaks, Fix: v.Fix, Reach: v.Reach, Evidence: v.Evidence})
		case "refuted":
			if strings.TrimSpace(v.Reason) == "" {
				unverified(c, ids[i], "refuted without a reason")
				continue
			}
			rejected(c, ids[i], v.Reason)
		case "unverifiable":
			if strings.TrimSpace(v.Reason) == "" {
				unverified(c, ids[i], "unverifiable without a reason")
				continue
			}
			unverified(c, ids[i], v.Reason)
		default:
			unverified(c, ids[i], "verification returned an unknown verdict")
		}
	}
	for j, c := range over {
		unverified(c, ids[len(verify)+j], fmt.Sprintf("not verified: more than %d candidates", MaxCandidates))
	}
	return d
}

// withReason returns prefix, followed by ": " and why when why is not empty.
func withReason(prefix, why string) string {
	if why == "" {
		return prefix
	}
	return prefix + ": " + why
}

// finalSeverity is the severity of the Finding a confirmed verdict v makes of
// c: the verifier's when it is P0, P1 or P2, otherwise (an answer from an
// older prompt, or a value outside the schema) the Candidate's own guess.
func finalSeverity(c Candidate, v Verdict) string {
	if _, ok := severityRank[v.Severity]; ok {
		return v.Severity
	}
	return c.Severity
}

// uniqueIDs returns each Candidate's id, cut to its first maxIDChars
// characters, or "c<n>" (n from 1) when it is empty or taken by an earlier
// Candidate ("c<n>-2" and so on if a Candidate already uses "c<n>"). One that is
// in tracked, the ids of other Findings, gets ".2" and so on at its end (see
// madeFrom). An id made here is not that of one of settled either, the Findings
// this Round found to be fixed: a Candidate that has one of these otherwise is that
// Finding, found again. So is one in a file of it that gets its id with ".2" and
// so on. Ids are compared as the hidden marker shows them (after
// cleanID), so "a b" and "a_b" count as the same id.
func uniqueIDs(c []Candidate, tracked []string, settled []Settled) []string {
	taken, fixed := map[string]bool{}, map[string][]Place{}
	for _, id := range tracked {
		taken[cleanID(id)] = true
	}
	for _, s := range settled {
		fixed[cleanID(s.ID)] = Finding{Path: s.Path, Line: s.Line, Places: s.Places}.allPlaces()
	}
	numbered := func(id, sign string, free func(string) bool) string {
		x := id
		for k := 2; !free(cleanID(x)); k++ {
			end := fmt.Sprintf("%s%d", sign, k)
			x = cutRunes(id, maxIDChars-len(end)) + end
		}
		return x
	}
	seen := map[string]bool{}
	ids := make([]string, len(c))
	for i, x := range c {
		id := cutRunes(x.ID, maxIDChars)
		switch {
		case strings.TrimSpace(id) == "" || seen[cleanID(id)]:
			id = numbered(fmt.Sprintf("c%d", i+1), "-", func(id string) bool { return !taken[id] && fixed[id] == nil })
		case taken[cleanID(id)]:
			again := func(p Place) bool {
				return slices.ContainsFunc(Finding{Path: x.Path, Line: x.Line, Places: x.Places}.allPlaces(), func(q Place) bool { return q.Path == p.Path })
			}
			id = numbered(id, ".", func(id string) bool {
				return !taken[id] && (fixed[id] == nil || slices.ContainsFunc(fixed[id], again))
			})
		}
		seen[cleanID(id)], taken[cleanID(id)] = true, true
		ids[i] = id
	}
	return ids
}

// madeFrom is whether uniqueIDs made id from that of a Candidate, base, because
// another Finding had base. The hunt writes ids without a dot, so one of its own,
// such as "http-404" beside "http", is not taken for such a one.
func madeFrom(id, base string) bool {
	id, base = cleanID(id), cleanID(base)
	for stem := id; ; {
		end := madeEndRe.FindString(stem)
		if end == "" {
			return false
		}
		stem = strings.TrimSuffix(stem, end)
		if stem == cutRunes(base, maxIDChars-(len(id)-len(stem))) {
			return true
		}
	}
}

var madeEndRe = regexp.MustCompile(`\.[0-9]+$`)

// SeverityChange is a confirmed Candidate whose final severity differs from
// the hunt's guess.
type SeverityChange struct {
	ID     string `json:"id"`
	From   string `json:"from"`
	To     string `json:"to"` // "P0" | "P1" | "P2" | "none"
	Reason string `json:"reason"`
}

// SeverityChanges lists, in verify order, each Candidate whose confirmed
// verdict (from a call that did not fail) gives it a final severity other than
// its own: the Finding's severity, or "none" when the check judged it not
// worth reporting. Arguments are indexed as for Assemble; ids are the ones
// Assemble gives.
func SeverityChanges(verify []Candidate, verdicts []Verdict, errs []error) []SeverityChange {
	ids := uniqueIDs(verify, nil, nil)
	var out []SeverityChange
	for i, c := range verify {
		if i >= len(verdicts) || (i < len(errs) && errs[i] != nil) || verdicts[i].Verdict != "confirmed" {
			continue
		}
		v := verdicts[i]
		to := finalSeverity(c, v)
		if v.Severity == "none" {
			to = "none"
		}
		if to != c.Severity {
			out = append(out, SeverityChange{ID: ids[i], From: c.Severity, To: to, Reason: v.SeverityReason})
		}
	}
	return out
}
