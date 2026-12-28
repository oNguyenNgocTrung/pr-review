package review

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// maxPlaces is the most other places one Candidate or Finding names.
const maxPlaces = 10

// Place is a line of a file.
type Place struct {
	Path string `json:"path"`
	Line int    `json:"line"`
}

// clean is p with its path in one form, so that two can be compared.
func (p Place) clean() Place { return Place{filepath.ToSlash(filepath.Clean(p.Path)), p.Line} }

// place is the Finding's own place, the first one.
func (f Finding) place() Place { return Place{f.Path, f.Line}.clean() }

// allPlaces are the Finding's own place, then the others.
func (f Finding) allPlaces() []Place {
	all := []Place{f.place()}
	for _, p := range f.Places {
		all = append(all, p.clean())
	}
	return all
}

// otherPlaces are the first maxPlaces of ps that counts accepts, without own and
// without repeats. A nil counts accepts all.
func otherPlaces(own Place, ps []Place, counts func(Place) bool) []Place {
	var out []Place
	for _, p := range ps {
		if len(out) == maxPlaces {
			break
		}
		if p = p.clean(); p != own.clean() && !slices.Contains(out, p) && (counts == nil || counts(p)) {
			out = append(out, p)
		}
	}
	return out
}

// confirmedPlaces are the first and the other places of the Finding that the
// confirmed verdict v makes of c. The first is that of c, or another one of c that
// v names in its place, with the line v gives: that of the hunt may be wrong. Only
// a Candidate with several places has others.
func confirmedPlaces(c Candidate, v Verdict) (first Place, others []Place) {
	first = Place{c.Path, c.Line}
	if len(c.Places) == 0 {
		return first, nil
	}
	if named := (Place{v.Path, v.Line}).clean(); named != first.clean() &&
		slices.ContainsFunc(c.Places, func(p Place) bool { return p.clean().Path == named.Path }) {
		first = named
	}
	return first, v.Places
}

// goodPlaceFirst returns fs with the first other place that counts accepts in the
// place of a Finding's own, when it does not accept that one. A warning says so.
// With no such place the Finding stays as it is.
func goodPlaceFirst(fs []Finding, counts func(Place) bool) (out []Finding, warnings []string) {
	out = slices.Clone(fs)
	for i, f := range out {
		good := slices.IndexFunc(f.Places, counts)
		if good < 0 || counts(f.place()) {
			continue
		}
		first := f.Places[good].clean()
		warnings = append(warnings, fmt.Sprintf("finding %q: %q line %d is not in the repository's files: using %q line %d, another of its places",
			f.ID, f.Path, f.Line, first.Path, first.Line))
		out[i].Path, out[i].Line, out[i].Places = first.Path, first.Line, slices.Delete(slices.Clone(f.Places), good, good+1)
	}
	return out, warnings
}

// withPlaces is goodPlaceFirst, and leaves out the other places of each Finding
// that counts does not accept.
func withPlaces(fs []Finding, counts func(Place) bool) (out []Finding, warnings []string) {
	out, warnings = goodPlaceFirst(fs, counts)
	for i, f := range out {
		out[i].Places = otherPlaces(f.place(), f.Places, counts)
	}
	return out, warnings
}

// unverified is the Finding f as one that a human must check.
func (f Finding) unverified(reason string) Unverified {
	return Unverified{ID: f.ID, Severity: f.Severity, Title: f.Title, Path: f.Path, Line: f.Line,
		Places: otherPlaces(f.place(), f.Places, nil), Claim: f.Problem, Reason: reason}
}

// repositoryLines returns whether a place is a line of a file of the repository
// under review in the Workspace at root. What a submodule or a companion holds
// (see contextReason) is not of it.
func repositoryLines(root string, inContext func(path string) string) func(Place) bool {
	return func(p Place) bool {
		if p.Line < 1 || !filepath.IsLocal(p.Path) || !isRepoCode(p.Path) || inContext(p.Path) != "" {
			return false
		}
		r, err := os.OpenRoot(root)
		if err != nil {
			return false
		}
		defer r.Close()
		b, err := r.ReadFile(p.Path)
		return err == nil && p.Line <= countLines(b)
	}
}

// inFilesOf returns whether a place is in a file that lines accepts a line of.
func inFilesOf(lines func(Place) bool) func(Place) bool {
	return func(p Place) bool { return lines(Place{p.Path, 1}) }
}

// placesSchema is the JSON Schema of a list of Places.
func placesSchema() map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{
		"type": "object", "required": []any{"path", "line"},
		"properties": map[string]any{"path": map[string]any{"type": "string"}, "line": map[string]any{"type": "integer"}}}}
}

// alsoAt names the other places of a Finding, or is "".
func alsoAt(ps []Place) string {
	var out []string
	for _, p := range ps {
		out = append(out, location(p.Path, p.Line))
	}
	return strings.Join(out, ", ")
}
