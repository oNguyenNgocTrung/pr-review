package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// CompanionSpec declares a companion repository: another repository the
// reviewed one works with (a client's server, for example), written into the
// Workspace under Path as read-only context.
type CompanionSpec struct {
	Repo string // owner/name
	Path string
}

// Companion is one declared companion repository and whether Prepare wrote
// its source files, at the last commit of its default branch dated at or
// before the reviewed commit, into the Workspace under Path.
type Companion struct {
	Path   string `json:"path"`
	Repo   string `json:"repo"`
	SHA    string `json:"sha"`
	Loaded bool   `json:"loaded"`
	Reason string `json:"reason"`
	Files  int    `json:"files"`
}

// CompanionFunc resolves the commit of owner/repo's default branch as of
// asOf, syncs it into a mirror, and returns the mirror's path, the commit and
// a FetchBlobs for the mirror. It returns ErrNoCommitBefore when the default
// branch has no commit at or before asOf.
type CompanionFunc func(ctx context.Context, owner, repo string, asOf time.Time) (mirrorPath, sha string, fetchBlobs func(context.Context, []string) error, err error)

const (
	// companionConfigPath declares a repository's companions and its Review
	// language; Prepare reads it at the pull request's base commit.
	companionConfigPath = ".github/pr-review.yml"
	// maxCompanionConfigBytes bounds the config file Prepare reads.
	maxCompanionConfigBytes = 16 << 10
	// maxCompanions is the most companions one Round loads.
	maxCompanions = 3
)

// The reasons a companion is not loaded, beyond error texts.
const (
	reasonCompanionsOff       = "companion loading is off"
	reasonTooManyCompanions   = "more than 3 companions"
	reasonSelf                = "the reviewed repository itself"
	reasonNoCommitBefore      = "no commit on the default branch before the reviewed commit"
	reasonBadRepo             = "repo must be owner/name"
	reasonDuplicatePath       = "another companion has this path"
	reasonUnsafeCompanionPath = "unsafe companion path"
)

// companionEntry is one companion read from the config file or given by the
// operator, with what is wrong with it as written (empty when nothing is).
type companionEntry struct {
	spec     CompanionSpec
	problem  string
	operator bool // given by the operator, not the file
	clean    bool // spec.Path passed cleanContextPath and is cleaned
}

// configMapping returns the top-level mapping of a .github/pr-review.yml
// file, or nil and what is wrong with the whole file: over 16 KB, YAML that
// does not parse, more than one document, a document that is not a mapping, or
// any alias. An empty file is nil without a problem.
func configMapping(b []byte) (top *yaml.Node, problem string) {
	if len(b) > maxCompanionConfigBytes {
		return nil, companionConfigPath + " is over 16 KB"
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var doc yaml.Node
	if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
		return nil, "" // empty file
	} else if err != nil {
		return nil, companionConfigPath + " is not valid YAML"
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		return nil, companionConfigPath + " holds more than one YAML document"
	}
	if hasAlias(&doc) {
		return nil, companionConfigPath + " uses YAML aliases, which are not supported"
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, companionConfigPath + " is not a mapping"
	}
	return doc.Content[0], ""
}

// parseCompanionConfig reads the companions of a .github/pr-review.yml file.
// Other top-level keys are ignored here. companions must be a
// list of mappings with the keys repo and path, each a plain string; an entry
// with another key, a key twice, a value that is not a string or a missing
// value carries a problem. A problem of the whole file (see configMapping),
// companions twice or not a list, or an entry that is not a mapping: then no
// entry is returned.
func parseCompanionConfig(b []byte) (entries []companionEntry, problem string) {
	top, problem := configMapping(b)
	if top == nil {
		return nil, problem
	}
	var list *yaml.Node
	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value == "companions" {
			if list != nil {
				return nil, companionConfigPath + ": companions is given twice"
			}
			list = top.Content[i+1]
		}
	}
	if list == nil || (list.Kind == yaml.ScalarNode && list.Tag == "!!null") {
		return nil, ""
	}
	if list.Kind != yaml.SequenceNode {
		return nil, companionConfigPath + ": companions is not a list"
	}
	for _, item := range list.Content {
		if item.Kind != yaml.MappingNode {
			return nil, companionConfigPath + ": a companion is not a mapping"
		}
		var e companionEntry
		seen := map[string]bool{}
		for i := 0; i+1 < len(item.Content); i += 2 {
			k, v := item.Content[i], item.Content[i+1]
			switch {
			case k.Value != "repo" && k.Value != "path":
				e.problem = "unknown key in the companion entry"
			case seen[k.Value]:
				e.problem = k.Value + " is given twice in the companion entry"
			case v.Kind != yaml.ScalarNode || v.Tag != "!!str":
				e.problem = k.Value + " is not a string"
			case k.Value == "repo":
				e.spec.Repo = v.Value
			default:
				e.spec.Path = v.Value
			}
			seen[k.Value] = true
		}
		if e.problem == "" && (e.spec.Repo == "" || e.spec.Path == "") {
			e.problem = "the companion entry needs repo and path"
		}
		entries = append(entries, e)
	}
	return entries, ""
}

// maxConfigText bounds text from the config file recorded for a rejected
// companion.
const maxConfigText = 120

// boundText collapses whitespace in s and keeps at most maxConfigText runes.
func boundText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxConfigText {
		s = string(r[:maxConfigText])
	}
	return s
}

// maxContextPathBytes is the longest companion or submodule path accepted.
const maxContextPathBytes = 200

// cleanContextPath returns the cleaned slash path p when a companion's or
// submodule's files may be written under it: not empty, at most 200 bytes of
// valid UTF-8 with no control character, backslash or line or paragraph
// separator, no ".." segment, not the Workspace root, local, its first
// component not ContextDir, and no agent configuration or .git component
// (all in any letter case).
func cleanContextPath(p string) (string, bool) {
	if p == "" || len(p) > maxContextPathBytes || !utf8.ValidString(p) ||
		slices.Contains(strings.Split(p, "/"), "..") {
		return "", false
	}
	for _, r := range p {
		if unicode.IsControl(r) || r == '\\' || unicode.In(r, unicode.Zl, unicode.Zp) {
			return "", false
		}
	}
	c := path.Clean(p)
	first, _, _ := strings.Cut(c, "/")
	if c == "." || !filepath.IsLocal(filepath.FromSlash(c)) || strings.EqualFold(first, ContextDir) || hasHiddenComponent(c) {
		return "", false
	}
	return c, true
}

// hasAlias reports whether n or a node under it is an alias.
func hasAlias(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode {
		return true
	}
	for _, c := range n.Content {
		if hasAlias(c) {
			return true
		}
	}
	return false
}

// splitRepo returns the owner and name of "owner/name" when both pass the
// validation a Target's do (see ParseArgs).
func splitRepo(s string) (owner, repo string, ok bool) {
	owner, repo, ok = strings.Cut(s, "/")
	if !ok {
		return "", "", false
	}
	if _, err := ParseArgs(owner + "/" + repo + "#1@" + zeroOID); err != nil {
		return "", "", false
	}
	return owner, repo, true
}

// ParseCompanionFlag parses an operator's companion declaration,
// "<owner>/<repo>:<path>".
func ParseCompanionFlag(s string) (CompanionSpec, error) {
	repo, p, ok := strings.Cut(strings.TrimSpace(s), ":")
	clean, safe := cleanContextPath(p)
	if _, _, valid := splitRepo(repo); !ok || !valid || !safe {
		return CompanionSpec{}, fmt.Errorf("companion %q must be <owner>/<repo>:<path> with a safe relative path", s)
	}
	return CompanionSpec{Repo: repo, Path: clean}, nil
}

// loadCompanions records the companions declared at the base commit (cfg,
// read by Prepare) and by the operator (on the same path the file's entry
// wins), in path order, and writes up to maxCompanions of them into the
// Workspace (see PrepareInput.Companion). A companion that cannot be loaded
// never fails Prepare. It marks every declared path as replacing a gitlink
// there.
func loadCompanions(ctx context.Context, s *contextSet, fromFile []companionEntry, asOf time.Time, asOfErr error) []Companion {
	// Paths are compared and used cleaned (./server is server).
	entries := slices.Clone(fromFile)
	for _, spec := range s.in.Companions {
		entries = append(entries, companionEntry{spec: spec, operator: true})
	}
	for i := range entries {
		if c, ok := cleanContextPath(entries[i].spec.Path); ok {
			entries[i].spec.Path, entries[i].clean = c, true
		}
	}
	entries = slices.DeleteFunc(entries, func(e companionEntry) bool {
		// On the same path the file's entry wins.
		return e.operator && slices.ContainsFunc(entries, func(f companionEntry) bool {
			return !f.operator && strings.EqualFold(f.spec.Path, e.spec.Path)
		})
	})
	slices.SortStableFunc(entries, func(a, b companionEntry) int { return strings.Compare(a.spec.Path, b.spec.Path) })

	out := []Companion{}
	seen := map[string]bool{}
	attempts := 0
	for _, e := range entries {
		c := Companion{Path: e.spec.Path, Repo: e.spec.Repo}
		lower := strings.ToLower(e.spec.Path)
		owner, repo, repoOK := splitRepo(e.spec.Repo)
		switch {
		case e.problem != "":
			c.Reason = e.problem
		case !e.clean:
			c.Reason = reasonUnsafeCompanionPath
		case seen[lower]:
			c.Reason = reasonDuplicatePath
		case !repoOK:
			c.Reason = reasonBadRepo
		case strings.EqualFold(e.spec.Repo, s.in.Target.Owner+"/"+s.in.Target.Repo):
			c.Reason = reasonSelf
		case s.in.Allow.Check(Target{Owner: owner, Repo: repo}) != nil:
			c.Reason = reasonNotAllowed
		case s.collides(e.spec.Path):
			c.Reason = reasonCollision
		}
		if c.Reason != "" {
			c.Path, c.Repo, c.Reason = boundText(c.Path), boundText(c.Repo), boundText(c.Reason)
			out = append(out, c)
			continue
		}
		seen[lower] = true
		switch {
		case s.in.Companion == nil:
			c.Reason = reasonCompanionsOff
		case asOfErr != nil:
			c.Reason = "cannot read the reviewed commit's date"
		case attempts >= maxCompanions:
			c.Reason = reasonTooManyCompanions
		}
		if c.Reason == "" {
			attempts++
			n, src, err := s.materialize(ctx, c.Path, func(ctx context.Context) (contextSource, error) {
				mirror, sha, fetch, err := s.in.Companion(ctx, owner, repo, asOf)
				return contextSource{mirror: mirror, sha: sha, fetch: fetch}, err
			})
			if shaRe.MatchString(src.sha) {
				c.SHA = src.sha
			}
			switch {
			case errors.Is(err, ErrNoCommitBefore):
				c.Reason, c.SHA = reasonNoCommitBefore, ""
			case err != nil:
				c.Reason = err.Error()
			default:
				c.Loaded, c.Files = true, n
			}
		}
		// A valid declaration replaces a gitlink at its path, loaded or not.
		s.replaced[lower] = c.Reason
		out = append(out, c)
	}
	return out
}

// configEntries lists .github/pr-review.yml in the tree of rev: one entry, or
// none when it is absent or is not a regular file.
func configEntries(ctx context.Context, m, rev string) ([]treeEntry, error) {
	entries, err := lsTree(ctx, m, rev, companionConfigPath)
	return slices.DeleteFunc(entries, func(e treeEntry) bool { return !e.isRegular() || e.path != companionConfigPath }), err
}

// readConfig returns the companions and the Review language of
// .github/pr-review.yml at the base commit (cfg: its configEntries,
// whose blobs Prepare fetched). problem is what is wrong with the companions;
// FileLanguage.Problem is the same text when the whole file is at fault.
func (s *contextSet) readConfig(ctx context.Context, cfg []treeEntry) (entries []companionEntry, problem string, lang FileLanguage) {
	if len(cfg) == 0 {
		return nil, "", FileLanguage{}
	}
	if s.sizes[cfg[0].oid] > maxCompanionConfigBytes {
		problem = companionConfigPath + " is over 16 KB"
		return nil, problem, FileLanguage{Problem: problem}
	}
	b, err := mirrorGit(ctx, s.m, "cat-file", "blob", cfg[0].oid)
	if err != nil {
		problem = "cannot read " + companionConfigPath
		return nil, problem, FileLanguage{Problem: problem}
	}
	entries, problem = parseCompanionConfig(b)
	return entries, problem, parseConfigLanguage(b)
}

// commitDate returns the committer date of the commit sha in the mirror m,
// read from the commit object itself (no mailmap, nothing fetched).
func commitDate(ctx context.Context, m, sha string) (time.Time, error) {
	out, err := mirrorGit(ctx, m, "cat-file", "commit", sha)
	if err != nil {
		return time.Time{}, err
	}
	return parseCommitterDate(out)
}

// maxCommitTime is the last second of year 9999.
const maxCommitTime = 253402300799

// parseCommitterDate returns the committer date of a raw commit object: its
// header (up to the first blank line, continuation lines starting with a
// space skipped) must hold exactly one "committer <name> <<email>> <seconds>
// <zone>" line, with seconds a decimal from 0 to the end of year 9999.
func parseCommitterDate(raw []byte) (time.Time, error) {
	bad := errors.New("review: workspace: commit has no valid committer date")
	var found []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" {
			break
		}
		if rest, ok := strings.CutPrefix(line, "committer "); ok {
			found = append(found, rest)
		}
	}
	if len(found) != 1 {
		return time.Time{}, bad
	}
	gt := strings.LastIndexByte(found[0], '>')
	if gt < 0 {
		return time.Time{}, bad
	}
	f := strings.Fields(found[0][gt+1:])
	if len(f) != 2 || f[0] == "" || strings.Trim(f[0], "0123456789") != "" || len(f[0]) > 12 {
		return time.Time{}, bad
	}
	secs, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil || secs > maxCommitTime {
		return time.Time{}, bad
	}
	return time.Unix(secs, 0).UTC(), nil
}

// noteCreatedUnknown is Prepared.CompanionsAsOfNote when GitHub gave no
// creation time for the pull request.
const noteCreatedUnknown = "pull request creation time unknown"

// companionsAsOf is the date companions are chosen by: the latest of the
// reviewed commit's committer date and the pull request's creation time on
// GitHub (each at most now) and the merge base's committer date (merged
// history). note says when the creation time was unknown (zero).
func companionsAsOf(ctx context.Context, m, sha, mergeBase string, created, now time.Time) (asOf time.Time, note string, err error) {
	now = now.UTC().Truncate(time.Second)
	reviewed, err := commitDate(ctx, m, sha)
	if err != nil {
		return time.Time{}, "", err
	}
	base, err := commitDate(ctx, m, mergeBase)
	if err != nil {
		return time.Time{}, "", err
	}
	if created.IsZero() {
		note = noteCreatedUnknown
	}
	asOf = base
	for _, t := range []time.Time{reviewed, created.UTC()} {
		if t.After(now) {
			t = now
		}
		if t.After(asOf) {
			asOf = t
		}
	}
	return asOf, note, nil
}
