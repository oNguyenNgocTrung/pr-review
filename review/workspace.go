package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// AgentConfigNames are files and directories an agent would load as its own
// configuration (Claude's and other agents'). Prepare never
// writes a path with such a component, at any depth, so a pull request cannot
// instruct its reviewer.
var AgentConfigNames = []string{
	".claude", "CLAUDE.md", "CLAUDE.local.md", ".mcp.json", ".claude.json",
	"AGENTS.md", "AGENTS.override.md", ".agents", "GEMINI.md", ".cursorrules", ".cursor",
}

// BinaryExt are the file extensions (compared in any letter case) whose
// files are never fetched, diffed or written to the Workspace.
var BinaryExt = []string{
	"png", "jpg", "jpeg", "gif", "webp", "heic", "heif", "bmp", "tif", "tiff", "ico", "icns", "pdf",
	"mp4", "mov", "m4v", "avi", "webm", "mkv", "mp3", "wav", "m4a", "aac", "ogg", "flac",
	"zip", "gz", "tgz", "bz2", "xz", "7z", "rar", "tar", "jar", "war",
	"ttf", "otf", "woff", "woff2", "eot", "psd", "ai", "sketch", "fig", "xcf",
	"dmg", "pkg", "exe", "dll", "so", "dylib", "a", "o", "class", "wasm",
	"sqlite", "sqlite3", "db", "bin", "car", "nib", "keystore", "jks", "p12", "pfx",
}

// MaxFileBytes is the largest file Prepare writes to the Workspace.
const MaxFileBytes = 1 << 20

// ContextDir is the Workspace directory holding the context files Prepare writes.
const ContextDir = ".pr-review"

// checklistPath is where a repository keeps its Checklist (read from the base commit).
const checklistPath = ".github/pr-review.md"

// emptyTree is git's empty tree. Read from it, attributes are those of
// core.attributesFile and info/attributes only, never a .gitattributes of
// the pull request.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// ChangedFile is one file changed between the merge base and the commit under review.
type ChangedFile struct {
	Path      string `json:"path"`
	Status    string `json:"status"` // "added" | "modified" | "deleted" | "renamed"
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	// Binary marks a file not in the diff because of its extension, or a
	// symlink or submodule entry; its counts are 0.
	Binary bool `json:"binary,omitempty"`
	// Kind says why the file is not in the Workspace, so the reviewer could
	// not see it: one of the Kind* constants, empty for a source file.
	Kind string `json:"kind,omitempty"`
}

// The kinds of changed file the reviewer cannot see (ChangedFile.Kind).
const (
	KindBinary      = "binary"       // an extension in BinaryExt
	KindSymlink     = "symlink"      // a symlink on either side
	KindSubmodule   = "submodule"    // a submodule pointer on either side
	KindAgentConfig = "agent-config" // an agent configuration or .git component
	KindLarge       = "large"        // in SkippedLarge: over MaxFileBytes
	KindCollision   = "collision"    // in SkippedLarge: differs only in letter case from a path written before it
)

// Prepared describes a Workspace Prepare built.
type Prepared struct {
	MergeBase    string
	Files        []ChangedFile
	Additions    int
	Deletions    int
	SpecPaths    []string
	HasChecklist bool
	// SkippedLarge are the source files over MaxFileBytes, and the second
	// of two paths that differ only in letter case (with " (case collision)").
	SkippedLarge []string
	// DiffParts are the parts diff.patch is cut into, in order (see
	// splitDiff): files under <ContextDir>/diff small enough to read whole.
	DiffParts []DiffPart
	// Submodules are the submodule entries of the commit, in path order.
	Submodules []Submodule
	// Companions are the declared companion repositories, in path order;
	// CompanionsAsOf is the reviewed commit's committer date, the date their
	// commits are chosen by.
	Companions     []Companion
	CompanionsAsOf time.Time
	// CompanionsAsOfNote says what CompanionsAsOf could not take into
	// account ("pull request creation time unknown"), empty otherwise.
	CompanionsAsOfNote string
	// ConfigProblem says what is wrong with .github/pr-review.yml at the
	// base commit; empty when it is fine or absent.
	ConfigProblem string
	// Language is the resolved setting of the Review language, and
	// FileLanguage what .github/pr-review.yml says about it.
	Language     LanguageSetting
	FileLanguage FileLanguage
}

// PrepareInput is what Prepare needs to build a Workspace.
type PrepareInput struct {
	Target Target
	PR     PullRequest
	// MirrorPath is a bare repository Sync made, holding PR.BaseSHA and Target.SHA.
	MirrorPath string
	// FetchBlobs fetches the given blobs into the mirror (see FetchBlobs).
	// It may be nil when the mirror holds every blob already.
	FetchBlobs func(ctx context.Context, oids []string) error
	Round      int
	// Allow is the allowlist a submodule's repository must be on to be loaded.
	Allow Allow
	// Submodule syncs a submodule's repository owner/repo at sha into a
	// mirror and returns the mirror's path, a FetchBlobs for it and whether
	// sha is on the repository's default branch. Prepare
	// calls it only for a gitlink of the commit whose .gitmodules URL names a
	// GitHub repository on Allow, at most maxSubmodules times, and writes that
	// commit's source files under the gitlink's path as read-only context
	// (see Submodule). When nil, no submodule is loaded.
	Submodule SubmoduleFunc
	// Companions are declarations added by the operator to those of
	// .github/pr-review.yml at the base commit; on the same path the file's
	// entry wins.
	Companions []CompanionSpec
	// Companion resolves and syncs a companion repository (see
	// CompanionFunc). Prepare calls it only for a declared companion on
	// Allow, other than the reviewed repository, at most maxCompanions times,
	// and writes that commit's source files under the declared path as
	// read-only context. Companions are loaded before submodules. When nil,
	// no companion is loaded.
	Companion CompanionFunc
	// Now is the clock the as-of date is capped by; nil means time.Now.
	Now func() time.Time
	// Lang is what the person running the tool asked for; with language: of
	// .github/pr-review.yml at the base commit it gives the Review language
	// (see ResolveLanguage).
	Lang LanguageInput
}

var (
	shaRe  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	specRe = regexp.MustCompile(`[\w.-]+(?:/[\w.-]+)*/specs/[\w./-]+\.md`)
)

// Prepare builds the Workspace ws for the commit in.Target.SHA from the
// mirror: a plain directory of its source files, with ContextDir holding
// diff.patch, base copies of changed files, the Checklist from the base
// commit (checklist.md) and pr.json.
//
// A source file is a regular file (not a symlink, not a submodule) with no
// agent configuration component, no extension in BinaryExt, and at most
// MaxFileBytes. Its bytes are the blob's, whatever attributes the commit
// declares. The Workspace has no .git.
//
// Every git command reads the mirror and never fetches (GIT_NO_LAZY_FETCH);
// the blobs it needs come only through in.FetchBlobs. The mirror is not
// locked, so several Prepare calls may read one mirror at once.
//
// Every submodule entry of the commit is recorded in Prepared.Submodules and
// pr.json (see loadSubmodules). One whose .gitmodules URL names a GitHub
// repository on in.Allow is synced through in.Submodule, and its source files
// at the pinned commit, chosen as this repository's are, are written under
// its path as read-only context: they are in neither the diff nor files[].
// A submodule that cannot be loaded never fails Prepare.
//
// ws must not exist or must be empty. On failure ws is left as is; the
// caller owns it.
func Prepare(ctx context.Context, ws string, in PrepareInput) (Prepared, error) {
	sha, baseSHA := in.Target.SHA, in.PR.BaseSHA
	if !shaRe.MatchString(sha) || !shaRe.MatchString(baseSHA) {
		return Prepared{}, fmt.Errorf("review: workspace: sha and base sha must be 40 lowercase hex characters")
	}
	if in.MirrorPath == "" {
		return Prepared{}, errors.New("review: workspace: no mirror")
	}
	ws, err := filepath.Abs(ws)
	if err != nil {
		return Prepared{}, fmt.Errorf("review: workspace: %w", err)
	}
	if err := checkEmpty(ws); err != nil {
		return Prepared{}, err
	}
	if err := checkGitVersion(ctx); err != nil {
		return Prepared{}, err
	}
	m := in.MirrorPath

	for _, c := range []string{baseSHA, sha} {
		if _, err := mirrorGit(ctx, m, "cat-file", "-e", c+"^{commit}"); err != nil {
			return Prepared{}, fmt.Errorf("review: workspace: commit %s is not in the mirror", c)
		}
	}
	out, err := mirrorGit(ctx, m, "merge-base", baseSHA, sha)
	if err != nil {
		return Prepared{}, err
	}
	mergeBase := strings.TrimSpace(string(out))
	if !shaRe.MatchString(mergeBase) {
		return Prepared{}, fmt.Errorf("review: workspace: unexpected merge-base %q", mergeBase)
	}

	head, err := lsTree(ctx, m, sha)
	if err != nil {
		return Prepared{}, err
	}
	for _, e := range head {
		first, _, _ := strings.Cut(e.path, "/")
		// A gitlink is never written as such; loadSubmodules refuses this path.
		if strings.EqualFold(first, ContextDir) && e.mode != "160000" {
			return Prepared{}, fmt.Errorf("review: workspace: the commit's tree contains %s", first)
		}
	}
	changes, err := rawDiff(ctx, m, mergeBase, sha)
	if err != nil {
		return Prepared{}, err
	}
	checklist, err := lsTree(ctx, m, baseSHA, checklistPath)
	if err != nil {
		return Prepared{}, err
	}
	checklist = slices.DeleteFunc(checklist, func(e treeEntry) bool { return !e.isRegular() || e.path != checklistPath })
	// Companions are declared at the base commit, like the Checklist.
	companionCfg, err := lsTree(ctx, m, baseSHA, companionConfigPath)
	if err != nil {
		return Prepared{}, err
	}
	companionCfg = slices.DeleteFunc(companionCfg, func(e treeEntry) bool { return !e.isRegular() || e.path != companionConfigPath })

	source := sourceFiles(head)
	var base []treeEntry // merge-base side of the changed source files
	for _, c := range changes {
		if c.oldMode == "100644" || c.oldMode == "100755" {
			if isSourcePath(c.path) {
				base = append(base, treeEntry{mode: c.oldMode, typ: "blob", oid: c.oldOID, path: c.path})
			}
		}
	}
	// Changed symlinks and submodules are excluded from the diff by path,
	// unless their paths would make argv too long (three git calls carry
	// them): then they stay in the diff, which needs the symlinks' blobs.
	links := map[string]bool{}
	var linkSpec []string
	linkBytes := 0
	for _, c := range changes {
		if c.isLinkOrSubmodule() && !isBinaryPath(c.path) && !hasHiddenComponent(c.path) {
			links[c.path] = true
			linkSpec = append(linkSpec, c.path)
			linkBytes += len(c.path) + len(":(exclude,literal)") + 1
		}
	}
	var linkBlobs []treeEntry
	if linkBytes > maxLinkExcludeBytes {
		linkSpec = nil
		for _, c := range changes {
			for _, side := range [][2]string{{c.oldMode, c.oldOID}, {c.newMode, c.newOID}} {
				if links[c.path] && side[0] == "120000" && side[1] != zeroOID {
					linkBlobs = append(linkBlobs, treeEntry{mode: side[0], typ: "blob", oid: side[1], path: c.path})
				}
			}
		}
	}

	paths := map[string]string{} // blob id -> a path it is at, for errors
	var need []string
	for _, group := range [][]treeEntry{source, base, checklist, companionCfg, linkBlobs} {
		for _, e := range group {
			if _, ok := paths[e.oid]; !ok {
				paths[e.oid] = e.path
				need = append(need, e.oid)
			}
		}
	}
	if in.FetchBlobs != nil && len(need) > 0 {
		if err := in.FetchBlobs(ctx, need); err != nil {
			return Prepared{}, err
		}
	}
	sizes, err := objectSizes(ctx, m, need)
	if err != nil {
		return Prepared{}, err
	}
	for _, id := range need {
		if _, ok := sizes[id]; !ok {
			return Prepared{}, fmt.Errorf("review: workspace: blob %s of %s is missing from the mirror", id, paths[id])
		}
	}

	skipped := []string{}
	collided := map[string]bool{} // source paths not written: a case collision
	var writes []blobWrite
	wsCase, baseCase := newCaseSet(), newCaseSet()
	for _, e := range source {
		switch {
		case sizes[e.oid] > MaxFileBytes:
			skipped = append(skipped, e.path)
		case !wsCase.add(e.path):
			skipped = append(skipped, e.path+" (case collision)")
			collided[e.path] = true
		default:
			writes = append(writes, blobWrite{oid: e.oid, path: e.path, mode: e.fileMode()})
		}
	}
	for _, e := range base {
		if sizes[e.oid] <= MaxFileBytes && baseCase.add(e.path) {
			writes = append(writes, blobWrite{oid: e.oid, path: ContextDir + "/base/" + e.path, mode: 0o644})
		}
	}
	for _, e := range checklist {
		writes = append(writes, blobWrite{oid: e.oid, path: ContextDir + "/checklist.md", mode: 0o644})
	}

	ctxDir := filepath.Join(ws, ContextDir)
	if err := os.MkdirAll(ctxDir, 0o755); err != nil {
		return Prepared{}, fmt.Errorf("review: workspace: %w", err)
	}
	if err := writeBlobs(ctx, m, ws, writes); err != nil {
		return Prepared{}, err
	}
	// Spec paths name files of this repository only, so they are found
	// before any submodule is written.
	specPaths := findSpecs(ws, in.PR.Body)
	changedPaths := map[string]bool{}
	for _, c := range changes {
		changedPaths[c.path] = true
	}
	treeCase := newCaseSet()
	for _, e := range head {
		if e.mode != "160000" {
			treeCase.add(e.path)
		}
	}
	cs := &contextSet{in: in, ws: ws, m: m, head: head, sizes: sizes, wsCase: wsCase, treeCase: treeCase,
		changed: changedPaths, replaced: map[string]string{}}
	fromFile, configProblem, fileLang := cs.readConfig(ctx, companionCfg)
	lang, langProblem, err := ResolveLanguage(in.Lang, fileLang)
	if err != nil {
		return Prepared{}, fmt.Errorf("review: workspace: %w", err)
	}
	switch {
	case configProblem == "":
		configProblem = langProblem
	case langProblem != "" && langProblem != configProblem:
		configProblem += "; " + langProblem
	}
	now := time.Now
	if in.Now != nil {
		now = in.Now
	}
	asOf, asOfNote, asOfErr := companionsAsOf(ctx, m, sha, mergeBase, in.PR.CreatedAt, now())
	companions := loadCompanions(ctx, cs, fromFile, asOf, asOfErr)
	submodules := loadSubmodules(ctx, cs)
	if err := ctx.Err(); err != nil {
		return Prepared{}, fmt.Errorf("review: workspace: %w", err)
	}

	// Paths kept out of the diff (binary, agent configuration, .git,
	// symlinks, submodules) are listed with zero counts.
	var extra []ChangedFile
	for _, c := range changes {
		binary := links[c.path] || isBinaryPath(c.path) || c.isLinkOrSubmodule()
		if kind := c.kind(); kind != "" {
			extra = append(extra, ChangedFile{Path: c.path, Status: c.statusName(), Binary: binary, Kind: kind})
		}
	}
	pathspec := diffPathspec(linkSpec)
	if err := writeDiff(ctx, m, ctxDir, mergeBase, sha, pathspec); err != nil {
		return Prepared{}, err
	}
	files, err := changedFiles(ctx, m, mergeBase, sha, pathspec)
	if err != nil {
		return Prepared{}, err
	}
	files = slices.DeleteFunc(files, func(f ChangedFile) bool { return links[f.Path] }) // listed in extra
	large := map[string]bool{}
	for _, p := range skipped {
		large[p] = true
	}
	for i := range files {
		switch {
		case large[files[i].Path]:
			files[i].Kind = KindLarge
		case collided[files[i].Path]:
			files[i].Kind = KindCollision
		}
	}
	// A file over MaxFileBytes is named under "Not reviewed"; its diff stays
	// in diff.patch but is in no part.
	diffParts, err := writeDiffParts(ctxDir, large)
	if err != nil {
		return Prepared{}, err
	}
	files = append(files, extra...)
	slices.SortStableFunc(files, func(a, b ChangedFile) int { return strings.Compare(a.Path, b.Path) })

	p := Prepared{
		MergeBase:          mergeBase,
		Files:              files,
		SpecPaths:          specPaths,
		HasChecklist:       len(checklist) > 0,
		SkippedLarge:       skipped,
		DiffParts:          diffParts,
		Submodules:         submodules,
		Companions:         companions,
		ConfigProblem:      configProblem,
		CompanionsAsOf:     asOf,
		CompanionsAsOfNote: asOfNote,
		Language:           lang,
		FileLanguage:       fileLang,
	}
	for _, f := range files {
		p.Additions += f.Additions
		p.Deletions += f.Deletions
	}
	if err := writePRJSON(ctxDir, in, p); err != nil {
		return Prepared{}, err
	}
	return p, nil
}

// checkEmpty accepts a missing path or an empty directory (not a symlink).
func checkEmpty(ws string) error {
	fi, err := os.Lstat(ws)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("review: workspace: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("review: workspace: %s is not a directory", ws)
	}
	entries, err := os.ReadDir(ws)
	if err != nil {
		return fmt.Errorf("review: workspace: %w", err)
	}
	if len(entries) > 0 {
		return fmt.Errorf("review: workspace: %s is not empty", ws)
	}
	return nil
}

// git runs git with args and env and returns its stdout. The error carries
// git's stderr.
func git(ctx context.Context, env []string, args ...string) ([]byte, error) {
	return gitIn(ctx, env, nil, args...)
}

// gitIn is git with stdin.
func gitIn(ctx context.Context, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	var stdout bytes.Buffer
	if err := gitTo(ctx, env, stdin, &stdout, args...); err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

// gitTo runs git with stdin, writing its stdout to w.
func gitTo(ctx context.Context, env []string, stdin io.Reader, w io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, w, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("review: workspace: %s: %w: %s", gitName(args), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// gitName is "git <subcommand>" for args.
func gitName(args []string) string {
	if i := subcommandIndex(args); i >= 0 {
		return "git " + args[i]
	}
	return "git"
}

// subcommandIndex returns the index of git's subcommand in args, skipping
// -C <dir>, -c <key=value> and --<option>[=<value>].
func subcommandIndex(args []string) int {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-C" || args[i] == "-c":
			i++
		case strings.HasPrefix(args[i], "--"):
		default:
			return i
		}
	}
	return -1
}

// mirrorArgs is the start of every git command Prepare runs on the mirror m:
// attributes come from neither the commits (the empty tree is their source)
// nor any file outside the repository.
func mirrorArgs(m string) []string {
	return []string{"--attr-source=" + emptyTree, "-C", m, "-c", "core.attributesFile=/dev/null"}
}

// mirrorGit runs a read-only git subcommand on the mirror m.
func mirrorGit(ctx context.Context, m string, args ...string) ([]byte, error) {
	return git(ctx, gitEnv(), append(mirrorArgs(m), args...)...)
}

// maxLinkExcludeBytes is the most argv bytes the paths of changed symlinks
// and submodules may take as diff exclusions (see Prepare).
var maxLinkExcludeBytes = 64 << 10

// diffPathspec returns the pathspec ("--" first) of the diff: everything but
// files with an extension in BinaryExt, agent configuration and .git at any
// depth, and the paths in hidden. Apart from hidden its size is fixed,
// however many files the pull request changes.
func diffPathspec(hidden []string) []string {
	ps := []string{"--", "."}
	for _, ext := range BinaryExt {
		ps = append(ps, ":(exclude,icase,glob)**/*."+ext)
	}
	for _, n := range append(slices.Clone(AgentConfigNames), ".git") {
		ps = append(ps, ":(exclude,icase,glob)**/"+n, ":(exclude,icase,glob)**/"+n+"/**")
	}
	for _, p := range hidden {
		ps = append(ps, ":(exclude,literal)"+p)
	}
	return ps
}

// writeDiff writes the diff from mergeBase to sha, limited to pathspec, to
// <ctxDir>/diff.patch.
func writeDiff(ctx context.Context, m, ctxDir, mergeBase, sha string, pathspec []string) error {
	f, err := createNew(filepath.Join(ctxDir, "diff.patch"), 0o644)
	if err != nil {
		return err
	}
	args := append(mirrorArgs(m), "diff", "--no-ext-diff", "--no-textconv", "--no-color", "-M", mergeBase, sha)
	err = gitTo(ctx, gitEnv(), nil, f, append(args, pathspec...)...)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("review: workspace: %w", cerr)
	}
	return err
}

// changedFiles lists the files changed from mergeBase to sha, limited to
// pathspec, with renames detected.
func changedFiles(ctx context.Context, m, mergeBase, sha string, pathspec []string) ([]ChangedFile, error) {
	ns, err := mirrorGit(ctx, m, append([]string{"diff", "--no-ext-diff", "--no-textconv", "-M", "--name-status", "-z", mergeBase, sha}, pathspec...)...)
	if err != nil {
		return nil, err
	}
	num, err := mirrorGit(ctx, m, append([]string{"diff", "--no-ext-diff", "--no-textconv", "-M", "--numstat", "-z", mergeBase, sha}, pathspec...)...)
	if err != nil {
		return nil, err
	}
	counts, err := parseNumstat(num)
	if err != nil {
		return nil, err
	}

	fields := splitNUL(ns)
	files := []ChangedFile{}
	for i := 0; i < len(fields); {
		code := fields[i]
		if code == "" {
			return nil, fmt.Errorf("review: workspace: bad name-status output")
		}
		var cf ChangedFile
		switch code[0] {
		case 'R':
			if i+2 >= len(fields) {
				return nil, fmt.Errorf("review: workspace: bad name-status output")
			}
			cf.Path, cf.Status = fields[i+2], "renamed"
			i += 3
		case 'A', 'M', 'D', 'T':
			if i+1 >= len(fields) {
				return nil, fmt.Errorf("review: workspace: bad name-status output")
			}
			cf.Path, cf.Status = fields[i+1], statusNames[code[0]]
			i += 2
		default:
			return nil, fmt.Errorf("review: workspace: unexpected diff status %q", code)
		}
		c := counts[cf.Path]
		cf.Additions, cf.Deletions = c[0], c[1]
		files = append(files, cf)
	}
	return files, nil
}

var statusNames = map[byte]string{'A': "added", 'M': "modified", 'D': "deleted", 'T': "modified"}

// parseNumstat maps each (new) path of `git diff --numstat -z` output to its
// added and deleted line counts; binary files count 0/0.
func parseNumstat(b []byte) (map[string][2]int, error) {
	out := map[string][2]int{}
	fields := splitNUL(b)
	for i := 0; i < len(fields); {
		parts := strings.SplitN(fields[i], "\t", 3)
		if len(parts) != 3 {
			return nil, fmt.Errorf("review: workspace: bad numstat output")
		}
		path := parts[2]
		i++
		if path == "" { // rename: old and new paths follow as their own fields
			if i+1 >= len(fields) {
				return nil, fmt.Errorf("review: workspace: bad numstat output")
			}
			path = fields[i+1]
			i += 2
		}
		add, _ := strconv.Atoi(parts[0]) // "-" for binary files -> 0
		del, _ := strconv.Atoi(parts[1])
		out[path] = [2]int{add, del}
	}
	return out, nil
}

// splitNUL splits NUL-terminated git output into fields.
func splitNUL(b []byte) []string {
	s := strings.TrimSuffix(string(b), "\x00")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\x00")
}

// createNew creates the file p with mode (parents 0755). It fails if p
// already exists, so it never writes through a symlink.
func createNew(p string, mode fs.FileMode) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, fmt.Errorf("review: workspace: %w", err)
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return nil, fmt.Errorf("review: workspace: %w", err)
	}
	if err := f.Chmod(mode); err != nil { // not narrowed by the umask
		f.Close()
		return nil, fmt.Errorf("review: workspace: %w", err)
	}
	return f, nil
}

// writeNew creates the file p with mode 0644 holding content (see createNew).
func writeNew(p string, content []byte) error {
	f, err := createNew(p, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(content); err != nil {
		f.Close()
		return fmt.Errorf("review: workspace: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("review: workspace: %w", err)
	}
	return nil
}

func isAgentConfig(name string) bool {
	for _, n := range AgentConfigNames {
		// Case-insensitive: on a case-insensitive file system "claude.md"
		// is loaded as CLAUDE.md.
		if strings.EqualFold(name, n) {
			return true
		}
	}
	return false
}

// findSpecs returns the Spec files the pull request body points to that exist
// as regular files in ws, without duplicates, in order of first mention.
func findSpecs(ws, body string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, m := range specRe.FindAllString(body, -1) {
		cands := []string{m}
		for i, c := range m {
			if c == '/' {
				cands = append(cands, m[i+1:])
			}
		}
		for _, c := range cands {
			if !isSafeRel(c) {
				continue
			}
			fi, err := os.Lstat(filepath.Join(ws, filepath.FromSlash(c)))
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
			break
		}
	}
	return out
}

// isSafeRel reports whether c is a clean relative path in the Workspace,
// outside .git and ContextDir.
func isSafeRel(c string) bool {
	if c == "" || !filepath.IsLocal(c) || filepath.ToSlash(filepath.Clean(c)) != c {
		return false
	}
	first, _, _ := strings.Cut(c, "/")
	return first != ".git" && first != ContextDir
}

func writePRJSON(ctxDir string, in PrepareInput, p Prepared) error {
	doc := struct {
		Owner         string        `json:"owner"`
		Repo          string        `json:"repo"`
		Number        int           `json:"number"`
		Title         string        `json:"title"`
		Body          string        `json:"body"`
		BaseSHA       string        `json:"base_sha"`
		HeadSHA       string        `json:"head_sha"`
		MergeBase     string        `json:"merge_base"`
		Round         int           `json:"round"`
		Files         []ChangedFile `json:"files"`
		DiffParts     []DiffPart    `json:"diff_parts"`
		SpecPaths     []string      `json:"spec_paths"`
		HasChecklist  bool          `json:"has_checklist"`
		SkippedLarge  []string      `json:"skipped_large"`
		Submodules    []Submodule   `json:"submodules"`
		Companions    []Companion   `json:"companions"`
		ConfigProblem string        `json:"config_problem"`
		AsOf          string        `json:"companions_as_of"`
		AsOfNote      string        `json:"companions_as_of_note"`
		// ReviewLanguage is AutoLanguage or the language to write in.
		ReviewLanguage string `json:"review_language"`
	}{
		Owner: in.Target.Owner, Repo: in.Target.Repo, Number: in.Target.Number,
		Title: in.PR.Title, Body: in.PR.Body,
		BaseSHA: in.PR.BaseSHA, HeadSHA: in.Target.SHA, MergeBase: p.MergeBase,
		Round: in.Round, Files: p.Files, DiffParts: nonNil(p.DiffParts), SpecPaths: p.SpecPaths, HasChecklist: p.HasChecklist,
		SkippedLarge: p.SkippedLarge, Submodules: nonNil(p.Submodules),
		Companions: nonNil(p.Companions), ConfigProblem: p.ConfigProblem, ReviewLanguage: p.Language.Value,
	}
	if len(p.Companions) > 0 && !p.CompanionsAsOf.IsZero() {
		doc.AsOf = p.CompanionsAsOf.UTC().Format(time.RFC3339)
		doc.AsOfNote = p.CompanionsAsOfNote
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("review: workspace: %w", err)
	}
	return writeNew(filepath.Join(ctxDir, "pr.json"), append(b, '\n'))
}
