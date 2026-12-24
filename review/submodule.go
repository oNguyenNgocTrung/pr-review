package review

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Submodule is one submodule entry (gitlink) of the commit under review and
// whether Prepare wrote its repository's source files, at the pinned commit,
// into the Workspace under Path as read-only context.
type Submodule struct {
	Path   string `json:"path"`
	Repo   string `json:"repo"` // owner/repo, once derived from .gitmodules
	SHA    string `json:"sha"`
	Loaded bool   `json:"loaded"`
	Reason string `json:"reason"` // why it was not loaded; empty when loaded
	Files  int    `json:"files"`  // files written when loaded
	// OnDefaultBranch is true when the pinned commit is on the submodule
	// repository's default branch (false when that could not be checked).
	OnDefaultBranch bool `json:"on_default_branch"`
	// Changed is true when this pull request added or moved the pointer.
	Changed bool `json:"changed"`
}

// SubmoduleFunc syncs a submodule's repository owner/repo at sha into a
// mirror and returns the mirror's path, a FetchBlobs for it, and whether sha
// is on the repository's default branch (see PrepareInput.Submodule).
type SubmoduleFunc func(ctx context.Context, owner, repo, sha string) (mirrorPath string, fetchBlobs func(context.Context, []string) error, onDefaultBranch bool, err error)

const (
	// maxSubmodules is the most submodules one Round loads.
	maxSubmodules = 3
	// maxGitmodulesBytes and maxGitmodulesSections bound the .gitmodules
	// Prepare reads.
	maxGitmodulesBytes    = 64 << 10
	maxGitmodulesSections = 50
	gitmodulesPath        = ".gitmodules"
)

// The reasons a submodule is not loaded, beyond error texts.
const (
	reasonSubmodulesOff = "submodule loading is off"
	reasonNotAllowed    = "repository not allowed"
	reasonTooMany       = "more than 3 submodules"
	reasonNoURL         = "no URL in .gitmodules"
	reasonBadURL        = "unsupported submodule URL"
	reasonUnsafePath    = "unsafe submodule path"
	reasonCollision     = "path collides with a file of this repository or another submodule"
	reasonConflict      = "conflicting .gitmodules entries for this path"
	reasonReplaced      = "replaced by a companion"
)

// gitmodule is one [submodule "<name>"] section of .gitmodules with both a
// path and a url.
type gitmodule struct{ path, url string }

var sectionRe = regexp.MustCompile(`^\[\s*([A-Za-z0-9.-]+)(\s+"(?:[^"\\]|\\.)*")?\s*\]$`)

// parseGitmodules reads the [submodule "<name>"] sections of a .gitmodules
// file and returns those with a path and a url, in file order. Every other
// section ([include] among them) is skipped with its keys; nothing outside b
// is ever read. Lines starting with # or ; are comments; a value may be
// quoted and end in a # or ; comment. A file over 64 KB or with more than 50
// sections, a bad section header, a bad escape, an unterminated quote or a
// line continuation is an error.
func parseGitmodules(b []byte) ([]gitmodule, error) {
	if len(b) > maxGitmodulesBytes {
		return nil, errors.New(".gitmodules is over 64 KB")
	}
	var out []gitmodule
	var cur *gitmodule
	sections := 0
	flush := func() {
		if cur != nil && cur.path != "" && cur.url != "" {
			out = append(out, *cur)
		}
		cur = nil
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			m := sectionRe.FindStringSubmatch(line)
			if m == nil {
				return nil, errors.New(".gitmodules has a bad section header")
			}
			if sections++; sections > maxGitmodulesSections {
				return nil, errors.New(".gitmodules has more than 50 sections")
			}
			flush()
			if strings.EqualFold(m[1], "submodule") && m[2] != "" {
				cur = &gitmodule{}
			}
			continue
		}
		key, raw, ok := strings.Cut(line, "=")
		if cur == nil || !ok {
			continue
		}
		val, err := configValue(raw)
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "path":
			cur.path = val
		case "url":
			cur.url = val
		}
	}
	flush()
	return out, nil
}

// configValue decodes the value part of a git config line: whitespace
// outside quotes is trimmed at both ends, quotes are removed, \\ \" \n \t \b
// are unescaped, and a # or ; outside quotes starts a comment.
func configValue(raw string) (string, error) {
	var b strings.Builder
	pending := "" // whitespace outside quotes, written only if more follows
	quoted := false
	raw = strings.TrimLeft(raw, " \t")
	put := func(c byte) {
		b.WriteString(pending)
		pending = ""
		b.WriteByte(c)
	}
loop:
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == '\\':
			if i++; i >= len(raw) {
				return "", errors.New(".gitmodules: line continuations are not supported")
			}
			switch raw[i] {
			case '\\', '"':
				put(raw[i])
			case 'n':
				put('\n')
			case 't':
				put('\t')
			case 'b':
				put('\b')
			default:
				return "", errors.New(".gitmodules: bad escape in a value")
			}
		case c == '"':
			b.WriteString(pending)
			pending = ""
			quoted = !quoted
		case !quoted && (c == '#' || c == ';'):
			break loop
		case !quoted && (c == ' ' || c == '\t'):
			pending += string(c)
		default:
			put(c)
		}
	}
	if quoted {
		return "", errors.New(".gitmodules: unterminated quote in a value")
	}
	return b.String(), nil
}

// submoduleRepo returns the GitHub owner and repository a submodule URL
// names. Only these shapes are accepted, with an optional ".git":
// https://github.com/<owner>/<repo>, git@github.com:<owner>/<repo>,
// ssh://git@github.com/<owner>/<repo>, and ../<repo> (owned by parentOwner).
// owner and repo must pass ParseArgs' validation. The URL itself is never
// used: callers build their own from owner and repo.
func submoduleRepo(rawURL, parentOwner string) (owner, repo string, err error) {
	var rest string
	for _, prefix := range []string{"https://github.com/", "git@github.com:", "ssh://git@github.com/"} {
		if r, ok := strings.CutPrefix(rawURL, prefix); ok {
			rest = r
			break
		}
	}
	if rest == "" {
		r, ok := strings.CutPrefix(rawURL, "../")
		if !ok {
			return "", "", errors.New(reasonBadURL)
		}
		rest = parentOwner + "/" + r
	}
	owner, repo, ok := strings.Cut(rest, "/")
	if !ok || strings.Contains(repo, "/") {
		return "", "", errors.New(reasonBadURL)
	}
	repo = strings.TrimSuffix(repo, ".git")
	if _, err := ParseArgs(owner + "/" + repo + "#1@" + zeroOID); err != nil {
		return "", "", errors.New(reasonBadURL)
	}
	return owner, repo, nil
}

// contextSet is what loadCompanions and loadSubmodules need from Prepare,
// and what they have written so far.
type contextSet struct {
	in      PrepareInput
	ws      string
	m       string           // the main repository's mirror
	head    []treeEntry      // the main tree at the commit under review
	sizes   map[string]int64 // sizes of the main tree's source blobs
	wsCase  caseSet          // paths written so far; loaded files are added
	changed map[string]bool  // paths this pull request changed
	// treeCase holds every path of the main tree but its gitlinks, written
	// or not (binary, large, symlink): no companion or submodule may land on
	// one of them.
	treeCase caseSet
	// taken are the lowercase paths of the companions and submodules loaded
	// so far; replaced maps the lowercase path of each valid companion
	// declaration to why it was not loaded ("" when it was): a gitlink there
	// is not loaded as a submodule.
	taken    []string
	replaced map[string]string
}

// loadSubmodules records every gitlink of s.head, in path order, and writes
// the source files of up to maxSubmodules of them into the Workspace (see
// PrepareInput.Submodule). A submodule that cannot be loaded never fails
// Prepare: it is recorded with the reason and nothing is left under its path.
func loadSubmodules(ctx context.Context, s *contextSet) []Submodule {
	out := []Submodule{}
	for _, e := range s.head {
		if e.mode == "160000" {
			out = append(out, Submodule{Path: e.path, SHA: e.oid, Changed: s.changed[e.path]})
		}
	}
	slices.SortFunc(out, func(a, b Submodule) int { return strings.Compare(a.Path, b.Path) })
	if len(out) == 0 {
		return out
	}
	if s.in.Submodule == nil {
		for i := range out {
			out[i].Reason = reasonSubmodulesOff
		}
		return out
	}
	modules, gmErr := s.gitmodules(ctx)
	attempts := 0
	for i := range out {
		sub := &out[i]
		var urls []string
		for _, g := range modules {
			if g.path == sub.Path && !slices.Contains(urls, g.url) {
				urls = append(urls, g.url)
			}
		}
		companionReason, replaced := s.replaced[strings.ToLower(sub.Path)]
		clean, safe := cleanContextPath(sub.Path)
		switch {
		case replaced && companionReason != "":
			sub.Reason = reasonReplaced + " (not loaded: " + companionReason + ")"
		case replaced:
			sub.Reason = reasonReplaced
		case !shaRe.MatchString(sub.SHA):
			sub.Reason = "the pinned commit is not 40 lowercase hex characters"
		case !safe || clean != sub.Path:
			sub.Reason = reasonUnsafePath
		case gmErr != nil:
			sub.Reason = gmErr.Error()
		case len(urls) == 0:
			sub.Reason = reasonNoURL
		case len(urls) > 1:
			sub.Reason = reasonConflict
		}
		if sub.Reason != "" {
			continue
		}
		owner, repo, err := submoduleRepo(urls[0], s.in.Target.Owner)
		if err != nil {
			sub.Reason = err.Error()
			continue
		}
		sub.Repo = owner + "/" + repo
		switch {
		case s.in.Allow.Check(Target{Owner: owner, Repo: repo}) != nil:
			sub.Reason = reasonNotAllowed
		case s.collides(sub.Path):
			sub.Reason = reasonCollision
		case attempts >= maxSubmodules:
			sub.Reason = reasonTooMany
		}
		if sub.Reason != "" {
			continue
		}
		attempts++
		var onDefault bool
		n, _, err := s.materialize(ctx, sub.Path, func(ctx context.Context) (contextSource, error) {
			mirror, fetch, od, err := s.in.Submodule(ctx, owner, repo, sub.SHA)
			onDefault = od
			return contextSource{mirror: mirror, sha: sub.SHA, fetch: fetch}, err
		})
		if err != nil {
			sub.Reason = err.Error()
			continue
		}
		sub.Loaded, sub.Files, sub.OnDefaultBranch = true, n, onDefault
	}
	return out
}

// gitmodules returns the sections of the main tree's .gitmodules (none when
// it has no such regular file), read from the mirror, whose blob Prepare has
// already fetched as a source file.
func (s *contextSet) gitmodules(ctx context.Context) ([]gitmodule, error) {
	for _, e := range s.head {
		if e.path != gitmodulesPath || !e.isRegular() {
			continue
		}
		size, ok := s.sizes[e.oid]
		if !ok {
			return nil, errors.New(".gitmodules is missing from the mirror")
		}
		if size > maxGitmodulesBytes {
			return nil, errors.New(".gitmodules is over 64 KB")
		}
		b, err := mirrorGit(ctx, s.m, "cat-file", "blob", e.oid)
		if err != nil {
			return nil, errors.New("cannot read .gitmodules")
		}
		return parseGitmodules(b)
	}
	return nil, nil
}

// collides reports whether the slash path p, in any letter case, is or lies
// under a file already written, is a directory already written to, or is,
// holds or lies under a loaded companion or submodule.
func (s *contextSet) collides(p string) bool {
	l := strings.ToLower(p)
	for _, set := range []caseSet{s.wsCase, s.treeCase} {
		if set.files[l] || set.dirs[l] {
			return true
		}
		for i := range len(l) {
			if l[i] == '/' && set.files[l[:i]] {
				return true
			}
		}
	}
	for _, q := range s.taken {
		if l == q || strings.HasPrefix(l, q+"/") || strings.HasPrefix(q, l+"/") {
			return true
		}
	}
	return false
}

// loadError is why loading a submodule failed: a short fixed prefix, then
// at most maxReasonDetail characters of the error with host directories
// replaced (see contextSet.reason).
type loadError struct{ prefix, detail string }

func (e loadError) Error() string { return e.prefix + ": " + e.detail }

// maxReasonDetail bounds the error text a submodule's reason carries.
const maxReasonDetail = 200

// fail returns a loadError with prefix and err's text, with the Workspace
// and the mirrors' paths replaced by <workspace> and <mirror>.
func (s *contextSet) fail(prefix string, err error, mirror string) error {
	d := strings.Join(strings.Fields(err.Error()), " ")
	type sub struct{ dir, name string }
	var dirs []sub
	for _, m := range []string{mirror, s.m} {
		if m != "" {
			dirs = append(dirs, sub{m, "<mirror>"}, sub{filepath.Dir(filepath.Dir(m)), "<mirror>"})
		}
	}
	dirs = append(dirs, sub{s.ws, "<workspace>"})
	for _, x := range slices.Clone(dirs) {
		if real, err := filepath.EvalSymlinks(x.dir); err == nil && real != x.dir {
			dirs = append(dirs, sub{real, x.name})
		}
	}
	slices.SortStableFunc(dirs, func(a, b sub) int { return len(b.dir) - len(a.dir) })
	for _, x := range dirs {
		if len(x.dir) > 1 {
			d = strings.ReplaceAll(d, x.dir, x.name)
		}
	}
	if r := []rune(d); len(r) > maxReasonDetail {
		d = string(r[:maxReasonDetail])
	}
	return loadError{prefix: prefix, detail: d}
}

// contextSource is where a companion's or submodule's files come from: a
// mirror holding the commit sha, and a FetchBlobs for it.
type contextSource struct {
	mirror, sha string
	fetch       func(context.Context, []string) error
}

// materialize gets a source from open and writes the source files of its
// commit, chosen as the main repository's are, under <ws>/<path>; gitlinks
// inside it are skipped. On success path is taken. On failure it removes
// <ws>/<path> and the parent directories it created, and says so in the
// error if that fails. The source is returned even on failure, once open
// gave it. ErrNoCommitBefore from open is returned as is.
func (s *contextSet) materialize(ctx context.Context, mount string, open func(context.Context) (contextSource, error)) (n int, src contextSource, err error) {
	// Defence in depth: callers validate the mount path already.
	mount, ok := cleanContextPath(mount)
	if !ok {
		return 0, src, loadError{prefix: "unsafe path", detail: "refused"}
	}
	created := s.missingParents(mount)
	defer func() {
		if err != nil && !errors.Is(err, ErrNoCommitBefore) {
			if rerr := s.remove(mount, created); rerr != nil {
				err = loadError{prefix: err.Error(), detail: s.fail("cannot remove partial files", rerr, "").Error()}
			}
		}
	}()
	touchWorkspace(s.ws)
	src, err = open(ctx)
	if errors.Is(err, ErrNoCommitBefore) {
		return 0, src, err
	}
	if err != nil {
		return 0, src, s.fail("fetch failed", err, src.mirror)
	}
	mirror, sha := src.mirror, src.sha
	if mirror == "" {
		return 0, src, loadError{prefix: "fetch failed", detail: "no mirror"}
	}
	if !shaRe.MatchString(sha) {
		return 0, src, loadError{prefix: "cannot read the pinned commit", detail: "not a 40 lowercase hex sha"}
	}
	if _, err := mirrorGit(ctx, mirror, "cat-file", "-e", sha+"^{commit}"); err != nil {
		return 0, src, loadError{prefix: "cannot read the pinned commit", detail: "not in the mirror"}
	}
	entries, err := lsTree(ctx, mirror, sha)
	if err != nil {
		return 0, src, s.fail("cannot read the pinned commit", err, mirror)
	}
	source := sourceFiles(entries)
	var need []string
	seen := map[string]bool{}
	for _, e := range source {
		if !seen[e.oid] {
			seen[e.oid] = true
			need = append(need, e.oid)
		}
	}
	if src.fetch != nil && len(need) > 0 {
		if err := src.fetch(ctx, need); err != nil {
			return 0, src, s.fail("fetch failed", err, mirror)
		}
	}
	sizes, err := objectSizes(ctx, mirror, need)
	if err != nil {
		return 0, src, s.fail("cannot read blobs", err, mirror)
	}
	trial := s.wsCase.clone()
	var writes []blobWrite
	for _, e := range source {
		size, ok := sizes[e.oid]
		if !ok {
			return 0, src, loadError{prefix: "cannot read blobs", detail: "blob " + e.oid + " is missing from the mirror"}
		}
		p := path.Join(mount, e.path)
		first, _, _ := strings.Cut(p, "/")
		if strings.EqualFold(first, ContextDir) {
			continue // never into the context directory, whatever the mount
		}
		if size <= MaxFileBytes && trial.add(p) {
			writes = append(writes, blobWrite{oid: e.oid, path: p, mode: e.fileMode()})
		}
	}
	if err := writeBlobs(ctx, mirror, s.ws, writes); err != nil {
		return 0, src, s.fail("cannot write files", err, mirror)
	}
	s.wsCase = trial
	s.taken = append(s.taken, strings.ToLower(mount))
	return len(writes), src, nil
}

// missingParents returns the parent directories of the slash path p (deepest
// first) that do not exist under the Workspace yet.
func (s *contextSet) missingParents(p string) []string {
	var out []string
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(s.ws, filepath.FromSlash(dir))); err != nil {
			out = append(out, dir)
		}
	}
	return out
}

// remove removes <ws>/<p>, then each directory of created (deepest first)
// that is empty, through an os.Root on ws. A directory that existed before
// the load is never in created.
func (s *contextSet) remove(p string, created []string) error {
	if c, ok := cleanContextPath(p); !ok || c != p {
		return errors.New("refusing to remove " + boundText(p) + " from the Workspace")
	}
	root, err := os.OpenRoot(s.ws)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.RemoveAll(filepath.FromSlash(p)); err != nil {
		return err
	}
	for _, dir := range created {
		if entries, err := fs.ReadDir(root.FS(), dir); err != nil || len(entries) > 0 {
			break
		}
		if err := root.Remove(filepath.FromSlash(dir)); err != nil {
			return err
		}
	}
	return nil
}
