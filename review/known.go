package review

import (
	"fmt"
	"slices"
)

// knownFinding is a Finding of an earlier Round that the Round tracks: open,
// withdrawn or accepted.
type knownFinding struct {
	id, severity string
	open         bool // only then are its places those of this Round's code
	places       []Place
	reason       string // why a Candidate that is this Finding is rejected
}

// knownFindings decides which places of a Candidate, and then of the Finding made
// of it, are new. A place is known when an open Finding has it. It is also known
// when it is in a file of a Finding that has the Candidate's id, or an id made
// from it (see named): a moved line cannot be told from a new place there. When
// none of that Finding's files is there any more, one may have been renamed: then
// the id alone makes a place known. So it does for a place in no file. A known
// place counts all the same when the problem is more severe than the Finding that
// has it.
type knownFindings struct {
	all []knownFinding
	// inFile is whether a place is in a file of the Workspace.
	inFile func(Place) bool
}

// hunted is what is kept of a Candidate until its verify call has answered.
type hunted struct {
	id string // as the hunt gave it
	// exact is whether the Candidate names a place that an open Finding with its
	// id has. Another line of that file is then another place.
	exact bool
	// rejectAs is not "" when the Candidate has known places only, and is checked
	// because the hunt calls it more severe: the reason to reject it otherwise.
	rejectAs string
}

func knownOf(open []Finding, withdrawn []Settled, accepted []AcceptedFinding, inFile func(Place) bool) knownFindings {
	k := knownFindings{inFile: inFile}
	for _, f := range open {
		k.all = append(k.all, knownFinding{f.ID, f.Severity, true, f.allPlaces(), "already open as " + f.ID})
	}
	for _, w := range withdrawn {
		k.all = append(k.all, knownFinding{w.ID, w.Severity, false, Finding{Path: w.Path, Line: w.Line, Places: w.Places}.allPlaces(),
			fmt.Sprintf("withdrawn in round %d: %s", w.Round, w.Reason)})
	}
	for _, a := range accepted {
		k.all = append(k.all, knownFinding{a.ID, a.Severity, false, a.allPlaces(),
			"a person left it as is; not more severe than " + a.ID + " (" + a.Severity + ")"})
	}
	return k
}

// named is whether f has the hunt's id, or got its own made from it while another
// Finding has that id. The id of a fixed Finding is free again.
func (k knownFindings) named(f knownFinding, id string) bool {
	has := func(f knownFinding) bool { return cleanID(f.id) == cleanID(id) }
	return has(f) || madeFrom(f.id, id) && slices.ContainsFunc(k.all, has)
}

// at returns the most severe Finding for which p is a known place of h.
func (k knownFindings) at(h hunted, p Place) (at knownFinding, ok bool) {
	p = p.clean()
	for _, f := range k.all {
		byID := func() bool {
			return slices.ContainsFunc(f.places, func(q Place) bool { return q.Path == p.Path }) ||
				!slices.ContainsFunc(f.places, k.inFile) || !k.inFile(p)
		}
		is := f.open && slices.Contains(f.places, p) || k.named(f, h.id) && !(f.open && h.exact) && byID()
		if is && (!ok || moreSevere(f.severity, at.severity)) {
			at, ok = f, true
		}
	}
	return at, ok
}

// candidates takes the known places out of each Candidate, but for those where
// the hunt calls the problem more severe: these go last. One with none left is
// dropped. Of a Candidate that is known by its id or a place, repeats and places
// in no file go too, so that none of them passes for a new one; when it has no
// other place they stay.
func (k knownFindings) candidates(cs []Candidate) (kept []Candidate, dropped []Rejected) {
	for _, c := range cs {
		h := hunted{id: c.ID}
		var places []Place
		for _, p := range append([]Place{{c.Path, c.Line}}, c.Places...) {
			if p = p.clean(); !slices.Contains(places, p) {
				places = append(places, p)
			}
		}
		known := false
		for _, f := range k.all {
			has := f.open && slices.ContainsFunc(places, func(p Place) bool { return slices.Contains(f.places, p) })
			known = known || has || k.named(f, c.ID)
			h.exact = h.exact || has && k.named(f, c.ID)
		}
		if !known {
			c.asHunted = h
			kept = append(kept, c)
			continue
		}
		if slices.ContainsFunc(places, k.inFile) {
			places = slices.DeleteFunc(places, func(p Place) bool { return !k.inFile(p) })
		}
		var fresh, worse []Place
		reason := ""
		for _, p := range places {
			if f, is := k.at(h, p); !is {
				fresh = append(fresh, p)
			} else if reason = f.reason; moreSevere(c.Severity, f.severity) {
				worse = append(worse, p)
			}
		}
		if len(fresh) == 0 {
			h.rejectAs = reason
		}
		left := append(fresh, worse...)
		if len(left) == 0 {
			dropped = append(dropped, Rejected{ID: c.ID, Severity: c.Severity, Title: c.Title, Path: c.Path, Line: c.Line, Reason: reason})
			continue
		}
		c.Path, c.Line, c.Places, c.asHunted = left[0].Path, left[0].Line, left[1:], h
		kept = append(kept, c)
	}
	return kept, dropped
}

// findings does the same with the Findings made of verify, now that the check has
// set their severity and their places.
func (k knownFindings) findings(fs []Finding, verify []Candidate) (kept []Finding, dropped []Rejected) {
	for _, f := range fs {
		var h hunted
		if i := slices.IndexFunc(verify, func(c Candidate) bool { return c.ID == f.ID }); i >= 0 {
			h = verify[i].asHunted
		}
		reason := ""
		left := slices.DeleteFunc(f.allPlaces(), func(p Place) bool {
			at, is := k.at(h, p)
			if !is || moreSevere(f.Severity, at.severity) {
				return false
			}
			reason = at.reason
			return true
		})
		if len(left) == 0 {
			dropped = append(dropped, Rejected{ID: f.ID, Severity: f.Severity, Title: f.Title, Path: f.Path, Line: f.Line, Reason: reason})
			continue
		}
		if reason != "" {
			f.Path, f.Line, f.Places = left[0].Path, left[0].Line, left[1:]
		}
		kept = append(kept, f)
	}
	return kept, dropped
}
