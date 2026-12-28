package review

import (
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
// v names in its place. Only a Candidate with several places has others.
func confirmedPlaces(c Candidate, v Verdict) (first Place, others []Place) {
	first = Place{c.Path, c.Line}
	if len(c.Places) == 0 {
		return first, nil
	}
	if named := (Place{v.Path, v.Line}).clean(); slices.ContainsFunc(c.Places, func(p Place) bool { return p.clean() == named }) {
		first = named
	}
	return first, v.Places
}

// withPlaces returns fs with the other places of each that counts accepts.
func withPlaces(fs []Finding, counts func(Place) bool) []Finding {
	fs = slices.Clone(fs)
	for i, f := range fs {
		fs[i].Places = otherPlaces(f.place(), f.Places, counts)
	}
	return fs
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
