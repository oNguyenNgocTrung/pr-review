package review

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"
)

// Evidence is a literal quote from a file of the checked-out repository.
type Evidence struct {
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Quote string `json:"quote"`
}

// Finding is one issue the reviewer reports.
type Finding struct {
	ID       string     `json:"id"`
	Severity string     `json:"severity"` // "P0" | "P1" | "P2"
	Kind     string     `json:"kind"`     // "bug" | "checklist" | "spec"
	Title    string     `json:"title"`
	Path     string     `json:"path"`
	Line     int        `json:"line"`
	Problem  string     `json:"problem"`
	Breaks   string     `json:"breaks"`
	Fix      string     `json:"fix"`
	Reach    string     `json:"reach"`
	Evidence []Evidence `json:"evidence"`
	// Places are the other places with the same problem, at most maxPlaces: lines
	// of files of the repository. Path and Line are the first place.
	Places []Place `json:"places,omitempty"`
	// FirstRound is the Round that raised the Finding; 0 means the current
	// one. A Finding carried from an earlier Round gets no new inline comment.
	FirstRound int `json:"first_round,omitempty"`
}

// Rejected is a Candidate a verify call refuted, or confirmed but judged not
// worth reporting, with the reason. ID and Severity are the Candidate's own.
type Rejected struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Reason   string `json:"reason"`
}

// PreExisting is a problem that predates the change under review.
type PreExisting struct {
	Title string `json:"title"`
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Note  string `json:"note"`
}

// Data is the result of one Round, assembled from the hunt and verify calls
// (see Assemble).
type Data struct {
	Summary     string        `json:"summary"`
	Diagram     string        `json:"diagram"`
	Findings    []Finding     `json:"findings"`
	Rejected    []Rejected    `json:"rejected"`
	Unverified  []Unverified  `json:"unverified"`
	PreExisting []PreExisting `json:"pre_existing"`
}

const (
	minQuoteChars   = 8
	maxEvidenceSize = 2 << 20 // 2 MB
)

// tooShort is why checkEvidence refuses a quote whose only fault is its length.
const tooShort = "quote too short"

// Decode parses a Data document. `null` and `{}` yield an empty Data.
func Decode(raw json.RawMessage) (Data, error) {
	var d Data
	if err := json.Unmarshal(raw, &d); err != nil {
		return Data{}, err
	}
	return d, nil
}

var severityRank = map[string]int{"P0": 0, "P1": 1, "P2": 2}

// Gate returns the Findings that pass the evidence gate, sorted by severity
// (P0, P1, P2), then path, then line, and the Findings it dropped as
// Unverified: Reason is "evidence gate: <why>", Claim is the Finding's
// Problem. A kept Finding has only its passing Evidence (see passingEvidence);
// d is not changed. Evidence is only ever read through an os.Root on root, so
// no file outside root is read.
func Gate(d Data, root string) (kept []Finding, unverified []Unverified) {
	r, rootErr := os.OpenRoot(root)
	if r != nil {
		defer r.Close()
	}
	seen := map[string]bool{}
	for _, f := range d.Findings {
		reason := checkFinding(f)
		if reason == "" {
			f.Evidence, reason = passingEvidence(f.Evidence, r, rootErr)
		}
		if reason == "" && strings.TrimSpace(f.ID) == "" {
			reason = "empty id"
		}
		if reason == "" && seen[f.ID] {
			reason = "duplicate id"
		}
		if reason != "" {
			unverified = append(unverified, Unverified{ID: f.ID, Severity: f.Severity, Title: f.Title,
				Path: f.Path, Line: f.Line, Claim: f.Problem, Reason: "evidence gate: " + reason})
			continue
		}
		seen[f.ID] = true
		kept = append(kept, f)
	}
	sort.SliceStable(kept, func(i, j int) bool {
		a, b := kept[i], kept[j]
		if a.Severity != b.Severity {
			return severityRank[a.Severity] < severityRank[b.Severity]
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Line < b.Line
	})
	return kept, unverified
}

// checkFinding returns "" when f passes, else the drop reason (its Evidence and
// duplicate ids are handled by the caller).
func checkFinding(f Finding) string {
	if _, ok := severityRank[f.Severity]; !ok {
		return "bad severity"
	}
	if strings.TrimSpace(f.Breaks) == "" {
		return "empty breaks"
	}
	if strings.TrimSpace(f.Reach) == "" {
		return "empty reach"
	}
	if !filepath.IsLocal(f.Path) {
		return "finding path escapes the workspace: " + f.Path
	}
	if !isRepoCode(f.Path) {
		return "finding path is not repository code: " + f.Path
	}
	return ""
}

// passingEvidence applies the evidence gate to all the quotes of one Finding.
// It returns those that pass, without the ones that are only too short, or why
// the Finding is refused: a quote has another fault, or none passes. evs is not
// changed.
func passingEvidence(evs []Evidence, r *os.Root, rootErr error) (passing []Evidence, reason string) {
	if len(evs) == 0 {
		return nil, "no evidence"
	}
	for _, ev := range evs {
		switch reason := checkEvidence(ev, r, rootErr); reason {
		case "":
			passing = append(passing, ev)
		case tooShort:
		default:
			return nil, reason
		}
	}
	if len(passing) == 0 {
		return nil, tooShort
	}
	return passing, ""
}

// checkEvidence returns "" when ev passes, else why not: tooShort only when it
// has no other fault.
func checkEvidence(ev Evidence, r *os.Root, rootErr error) string {
	// Cheap lexical rejection; the os.Root below is the real boundary
	// (it also refuses symlinks that resolve outside root).
	if !filepath.IsLocal(ev.Path) {
		return "evidence path escapes the workspace: " + ev.Path
	}
	if !isRepoCode(ev.Path) {
		return "evidence path is not repository code: " + ev.Path
	}
	if rootErr != nil {
		return "evidence file missing: " + ev.Path
	}
	file, err := r.Open(ev.Path)
	if err != nil {
		if strings.Contains(err.Error(), "escapes") {
			return "evidence path escapes the workspace: " + ev.Path
		}
		return "evidence file missing: " + ev.Path
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxEvidenceSize+1))
	if err != nil { // e.g. the path is a directory
		return "evidence file missing: " + ev.Path
	}
	if len(data) > maxEvidenceSize {
		return "evidence file too large: " + ev.Path
	}
	if !strings.Contains(collapseSpace(string(data)), collapseSpace(ev.Quote)) {
		return "quote not found in " + ev.Path
	}
	if countNonSpace(ev.Quote) < minQuoteChars {
		return tooShort
	}
	return ""
}

// placeLines returns fs with each Line that its file under root does not have
// replaced. The lines the Finding quotes from that file are its evidence
// lines: a quote counts when it passes the evidence gate and its own line is
// in the file. The model may have given a patch position: the line
// of the file that parts show there (see partPositions; nil when the number
// may come from another patch) is used when it is an evidence line, or when
// there is none. Otherwise it is the first evidence line inside the diff, else
// the first. With neither the Finding stays as it is. A warning says which.
func placeLines(fs []Finding, root string, anchors Anchors, parts [][]sourceLine) (out []Finding, warnings []string) {
	r, rootErr := os.OpenRoot(root)
	if r != nil {
		defer r.Close()
	}
	out = slices.Clone(fs)
	for i, f := range out {
		lines, exists := 0, false
		if rootErr == nil && filepath.IsLocal(f.Path) {
			if b, err := r.ReadFile(f.Path); err == nil {
				lines, exists = countLines(b), true
			}
		}
		if f.Line >= 1 && f.Line <= lines {
			continue
		}
		size := "no such file in the Workspace"
		if exists {
			size = fmt.Sprintf("%d lines", lines)
		}
		warning := fmt.Sprintf("finding %q: line %d is not in %q (%s): ", f.ID, f.Line, f.Path, size)
		var quoted []int
		for _, ev := range f.Evidence {
			if filepath.Clean(ev.Path) == filepath.Clean(f.Path) && ev.Line >= 1 && ev.Line <= lines &&
				checkEvidence(ev, r, rootErr) == "" {
				quoted = append(quoted, ev.Line)
			}
		}
		n := atPosition(parts, f.Path, f.Line)
		switch {
		case n >= 1 && n <= lines && (len(quoted) == 0 || slices.Contains(quoted, n)):
			out[i].Line = n
			warning += fmt.Sprintf("using line %d, from its patch position", n)
		case len(quoted) > 0:
			out[i].Line = quoted[max(0, slices.IndexFunc(quoted, func(q int) bool { return anchors.Has(f.Path, q) }))]
			warning += fmt.Sprintf("using line %d, from its evidence", out[i].Line)
		default:
			warning += "kept as given, its evidence has no line there"
		}
		warnings = append(warnings, warning)
	}
	return out, warnings
}

// countLines counts the lines of b; the last need not end in a newline.
func countLines(b []byte) int {
	n := bytes.Count(b, []byte("\n"))
	if len(b) > 0 && b[len(b)-1] != '\n' {
		n++
	}
	return n
}

// isRepoCode reports whether the local path p lies outside ContextDir and
// .git (in any letter case). A quote from pr.json (the pull request body) or
// diff.patch (removed lines) would otherwise pass as evidence.
func isRepoCode(p string) bool {
	first, _, _ := strings.Cut(filepath.ToSlash(filepath.Clean(p)), "/")
	return !strings.EqualFold(first, ContextDir) && !strings.EqualFold(first, ".git")
}

func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

func countNonSpace(s string) int {
	n := 0
	for _, c := range s {
		if !unicode.IsSpace(c) {
			n++
		}
	}
	return n
}
