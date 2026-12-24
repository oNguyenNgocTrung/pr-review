package review

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// treeEntry is one entry of `git ls-tree -r`.
type treeEntry struct {
	mode, typ, oid, path string
}

func (e treeEntry) isRegular() bool {
	return e.typ == "blob" && (e.mode == "100644" || e.mode == "100755")
}

func (e treeEntry) fileMode() fs.FileMode {
	if e.mode == "100755" {
		return 0o755
	}
	return 0o644
}

// lsTree lists every entry under rev's tree, recursively, or only those at
// paths when given. It fails on a path that is not local.
func lsTree(ctx context.Context, m, rev string, paths ...string) ([]treeEntry, error) {
	args := []string{"ls-tree", "-r", "-z", "--full-tree", rev}
	if len(paths) > 0 {
		args = append(append(args, "--"), paths...)
	}
	out, err := mirrorGit(ctx, m, args...)
	if err != nil {
		return nil, err
	}
	var entries []treeEntry
	for _, rec := range splitNUL(out) {
		meta, p, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta) // mode type id
		if !ok || len(f) != 3 || !shaRe.MatchString(f[2]) {
			return nil, fmt.Errorf("review: workspace: bad ls-tree output %q", rec)
		}
		if !filepath.IsLocal(filepath.FromSlash(p)) {
			return nil, fmt.Errorf("review: workspace: unsafe path %q", p)
		}
		entries = append(entries, treeEntry{mode: f[0], typ: f[1], oid: f[2], path: p})
	}
	return entries, nil
}

// sourceFiles returns the entries of a tree listing that are source files:
// regular files (symlinks and submodules are not) at a source path.
func sourceFiles(entries []treeEntry) []treeEntry {
	var out []treeEntry
	for _, e := range entries {
		if e.isRegular() && isSourcePath(e.path) {
			out = append(out, e)
		}
	}
	return out
}

// isBinaryPath reports whether the slash path p ends in an extension of
// BinaryExt, in any letter case.
func isBinaryPath(p string) bool {
	ext := path.Ext(p)
	return ext != "" && slices.Contains(BinaryExt, strings.ToLower(ext[1:]))
}

// isSourcePath reports whether a regular file at the slash path p may be
// written to the Workspace: no agent configuration or .git component, not
// binary.
func isSourcePath(p string) bool {
	return !hasHiddenComponent(p) && !isBinaryPath(p)
}

// hasHiddenComponent reports whether a component of the slash path p is an
// agent configuration name or .git, in any letter case: such paths are never
// written or diffed.
func hasHiddenComponent(p string) bool {
	for _, c := range strings.Split(p, "/") {
		if isAgentConfig(c) || strings.EqualFold(c, ".git") {
			return true
		}
	}
	return false
}

// zeroOID is the id git gives the missing side of an added or deleted path.
const zeroOID = "0000000000000000000000000000000000000000"

// rawChange is one path of `git diff --raw --no-renames`.
type rawChange struct {
	oldMode, newMode, oldOID, newOID string
	status                           byte
	path                             string
}

func (c rawChange) isLinkOrSubmodule() bool {
	for _, m := range []string{c.oldMode, c.newMode} {
		if m == "120000" || m == "160000" {
			return true
		}
	}
	return false
}

func (c rawChange) statusName() string { return statusNames[c.status] }

// kind returns the ChangedFile.Kind of a path kept out of the diff and the
// Workspace, or "" for a path that may be a source file. An agent
// configuration path is named so first, whatever else it is.
func (c rawChange) kind() string {
	switch {
	case hasHiddenComponent(c.path):
		return KindAgentConfig
	case c.oldMode == "160000" || c.newMode == "160000":
		return KindSubmodule
	case c.oldMode == "120000" || c.newMode == "120000":
		return KindSymlink
	case isBinaryPath(c.path):
		return KindBinary
	}
	return ""
}

// rawDiff lists the paths changed from mergeBase to sha, from the trees
// alone, without rename detection. It fails on a path that is not local.
func rawDiff(ctx context.Context, m, mergeBase, sha string) ([]rawChange, error) {
	out, err := mirrorGit(ctx, m, "diff", "--raw", "-z", "--no-renames", "--no-abbrev", mergeBase, sha, "--")
	if err != nil {
		return nil, err
	}
	fields := splitNUL(out)
	var changes []rawChange
	for i := 0; i+1 < len(fields); i += 2 {
		f := strings.Fields(strings.TrimPrefix(fields[i], ":")) // old mode, new mode, old id, new id, status
		if len(f) != 5 || len(f[4]) != 1 || statusNames[f[4][0]] == "" || !shaRe.MatchString(f[2]) || !shaRe.MatchString(f[3]) {
			return nil, fmt.Errorf("review: workspace: bad raw diff output %q", fields[i])
		}
		p := fields[i+1]
		if !filepath.IsLocal(filepath.FromSlash(p)) {
			return nil, fmt.Errorf("review: workspace: unsafe path %q", p)
		}
		changes = append(changes, rawChange{oldMode: f[0], newMode: f[1], oldOID: f[2], newOID: f[3], status: f[4][0], path: p})
	}
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("review: workspace: bad raw diff output")
	}
	return changes, nil
}

// objectSizes returns the size of each object of oids the repository m
// holds; an id it does not hold has no entry. It never fetches.
func objectSizes(ctx context.Context, m string, oids []string) (map[string]int64, error) {
	sizes := map[string]int64{}
	if len(oids) == 0 {
		return sizes, nil
	}
	out, err := gitIn(ctx, gitEnv(), strings.NewReader(strings.Join(oids, "\n")+"\n"),
		append(mirrorArgs(m), "cat-file", "--batch-check")...)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		f := strings.Fields(line) // id type size, or id missing
		if len(f) == 3 {
			n, err := strconv.ParseInt(f[2], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("review: workspace: bad cat-file output %q", line)
			}
			sizes[f[0]] = n
		} else if len(f) != 2 || f[1] != "missing" {
			return nil, fmt.Errorf("review: workspace: bad cat-file output %q", line)
		}
	}
	return sizes, nil
}

// caseSet holds paths, telling whether a new one would land on a path
// already there on a case-insensitive file system.
type caseSet struct{ files, dirs map[string]bool }

func newCaseSet() caseSet { return caseSet{files: map[string]bool{}, dirs: map[string]bool{}} }

// clone returns a copy of s.
func (s caseSet) clone() caseSet {
	return caseSet{files: maps.Clone(s.files), dirs: maps.Clone(s.dirs)}
}

// add records the slash path p and reports true, or reports false when p,
// in any letter case, is a file or directory already there or lies under a
// file already there.
func (s caseSet) add(p string) bool {
	l := strings.ToLower(p)
	if s.files[l] || s.dirs[l] {
		return false
	}
	for i := range len(l) {
		if l[i] == '/' && s.files[l[:i]] {
			return false
		}
	}
	s.files[l] = true
	for i := range len(l) {
		if l[i] == '/' {
			s.dirs[l[:i]] = true
		}
	}
	return true
}

// blobWrite is one blob to write to a new file at path (slash separated,
// relative to the Workspace) with mode.
type blobWrite struct {
	oid, path string
	mode      fs.FileMode
}

// writeBlobs writes each blob of writes from the mirror m to its file under
// ws, through one `git cat-file --batch`: one goroutine sends the requests,
// the responses are read in order and each streamed to its file. A file is
// created only if absent (O_EXCL), through an os.Root on ws, so nothing is
// written outside ws or through a symlink.
func writeBlobs(ctx context.Context, m, ws string, writes []blobWrite) (err error) {
	if len(writes) == 0 {
		return nil
	}
	for _, w := range writes {
		if !filepath.IsLocal(filepath.FromSlash(w.path)) {
			return fmt.Errorf("review: workspace: unsafe path %q", w.path)
		}
	}
	root, err := os.OpenRoot(ws)
	if err != nil {
		return fmt.Errorf("review: workspace: %w", err)
	}
	defer root.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append(mirrorArgs(m), "cat-file", "--batch")...)
	cmd.Env = gitEnv()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("review: workspace: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("review: workspace: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("review: workspace: git cat-file: %w", err)
	}
	sent := make(chan error, 1)
	go func() {
		bw := bufio.NewWriter(stdin)
		var err error
		for _, w := range writes {
			if _, err = bw.WriteString(w.oid + "\n"); err != nil {
				break
			}
		}
		if err == nil {
			err = bw.Flush()
		}
		stdin.Close()
		sent <- err
	}()
	defer func() {
		if err != nil {
			cancel() // unblocks the sender and ends git
		}
		<-sent
		werr := cmd.Wait()
		if err == nil && werr != nil {
			err = fmt.Errorf("review: workspace: git cat-file: %w: %s", werr, strings.TrimSpace(stderr.String()))
		}
	}()

	br := bufio.NewReader(stdout)
	for _, w := range writes {
		if err := readBlobTo(br, root, w); err != nil {
			return err
		}
	}
	return nil
}

// readBlobTo reads one `cat-file --batch` response for w from br and writes
// the blob to w's file under root.
func readBlobTo(br *bufio.Reader, root *os.Root, w blobWrite) error {
	header, err := br.ReadString('\n')
	if err != nil {
		return fmt.Errorf("review: workspace: git cat-file: reading %s: %w", w.path, err)
	}
	f := strings.Fields(header) // id type size, or id missing
	if len(f) == 2 && f[1] == "missing" {
		return fmt.Errorf("review: workspace: blob %s of %s is missing from the mirror", w.oid, w.path)
	}
	if len(f) != 3 || f[0] != w.oid || f[1] != "blob" {
		return fmt.Errorf("review: workspace: unexpected cat-file response %q for %s", strings.TrimSpace(header), w.path)
	}
	size, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil || size < 0 {
		return fmt.Errorf("review: workspace: unexpected cat-file response %q for %s", strings.TrimSpace(header), w.path)
	}

	rel := filepath.FromSlash(w.path)
	if dir := filepath.Dir(rel); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("review: workspace: %w", err)
		}
	}
	file, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, w.mode)
	if err != nil {
		return fmt.Errorf("review: workspace: %w", err)
	}
	if err := file.Chmod(w.mode); err != nil { // not narrowed by the umask
		file.Close()
		return fmt.Errorf("review: workspace: %w", err)
	}
	_, err = io.CopyN(file, br, size)
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("review: workspace: writing %s: %w", w.path, err)
	}
	if b, err := br.ReadByte(); err != nil || b != '\n' {
		return errors.New("review: workspace: git cat-file: response not terminated")
	}
	return nil
}
