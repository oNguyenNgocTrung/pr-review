package review

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
)

// LastRound says what the last posted Round reviewed. The zero value is that of
// a first Round, and of a last one that is not known: then the next Round holds
// nothing back.
type LastRound struct {
	Commit string `json:"commit"`
	Base   string `json:"base"` // the pull request's base branch then
}

// unchangedSince returns whether a file is the same at the commit under review
// as at the commit of the last Round: its content and its mode, whatever the
// history between the two. It returns nil when nothing may be held back: in a
// first Round, or when the two cannot be compared. warning is why, when only a
// failure is in the way. mirror holds the commit under review; that of the last
// Round is fetched into it when it is missing, apart from what the Round needs,
// so that a failure of that does not end the Round.
func unchangedSince(ctx context.Context, cfg ReplayConfig, t Target, round int, baseRef, remote, mirror string) (unchanged func(path string) bool, warning string) {
	last := cfg.Last
	if round < 2 || last.Commit == "" || last.Base != baseRef {
		return nil, ""
	}
	then, now, err := map[string]treeEntry{}, map[string]treeEntry{}, error(nil)
	if _, err = (Mirror{Dir: cfg.MirrorDir}).Sync(ctx, t, remote, cfg.Client.Token, last.Commit); err == nil {
		if then, err = filesAt(ctx, mirror, last.Commit); err == nil {
			now, err = filesAt(ctx, mirror, t.SHA)
		}
	}
	if err != nil {
		return nil, fmt.Sprintf("nothing is held back: the commit of the last round, %.7s, cannot be compared: %s",
			last.Commit, collapseSpace(plainBreaks(cleanError(cfg)(err).Error())))
	}
	return func(path string) bool {
		path = filepath.ToSlash(filepath.Clean(path))
		file, exists := now[path]
		return exists && file == then[path]
	}, ""
}

// filesAt are the entries of the tree of commit, by their paths.
func filesAt(ctx context.Context, mirror, commit string) (map[string]treeEntry, error) {
	entries, err := lsTree(ctx, mirror, commit)
	files := make(map[string]treeEntry, len(entries))
	for _, e := range entries {
		files[e.path] = e
	}
	return files, err
}

// holdBack takes out of found, the new Findings of a Round, each P2 whose
// files, those of all its places, are unchanged since the last Round. One with an id of fixed stays: this
// Round rechecked it as fixed, so it is not a late one. A nil unchanged holds
// nothing back.
func holdBack(found []Finding, unchanged func(path string) bool, fixed []Settled) (raised, held []Finding) {
	if unchanged == nil {
		return found, nil
	}
	for _, f := range found {
		again := slices.ContainsFunc(fixed, func(s Settled) bool { return cleanID(s.ID) == cleanID(f.ID) })
		if f.Severity == "P2" && !again && unchanged(f.Path) && !slices.ContainsFunc(f.Places, func(p Place) bool { return !unchanged(p.Path) }) {
			held = append(held, f)
		} else {
			raised = append(raised, f)
		}
	}
	return raised, held
}
