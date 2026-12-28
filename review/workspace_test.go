package review

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const wsToken = "ghs_SECRETTOKEN"

// fixture is a bare repository with a base commit, a main2 commit that moves
// the base branch on, and a head commit (the pull request) on top of base.
type fixture struct {
	Repo              string // path of the bare repository
	Base, Main2, Head string
}

type fixtureOpts struct {
	noChecklist bool              // base has no .github/pr-review.md
	baseExtra   map[string]string // extra files in the base commit
	headExtra   map[string]string // extra files added by the head commit
	// headIndex are files added by the head commit straight to the index,
	// for paths the file system cannot hold side by side (letter case).
	headIndex map[string]string
	headLinks map[string]string // symlinks (path -> target) added by the head commit
	bare      string            // bare repo path under the fixture root; default "repo.git"
	// gitlinks are submodule entries (path -> commit id) added by the head
	// commit, beside extmod.
	gitlinks map[string]string
	// baseGitlinks are submodule entries added by the base commit.
	baseGitlinks map[string]string
	root         string
	headDate     string // the head commit's committer date; default the fixture's // the fixture root; default a new temporary directory
	// headOnly, when not nil, are the only files the head commit changes:
	// none of the usual head changes, nor the other head* options, apply.
	headOnly map[string]string
	// headRemove are files that the head commit removes, with headOnly.
	headRemove []string
}

func newFixture(t *testing.T) fixture {
	return buildFixture(t, fixtureOpts{})
}

func fixtureEnv() []string {
	return append(os.Environ(),
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_NO_LAZY_FETCH=1",
	)
}

func fixGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = fixtureEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// fixGitRaw runs git in dir and returns its stdout untouched.
func fixGitRaw(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = fixtureEnv()
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func writeFixtureFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// renameBody is long enough for git's rename detection to pair r1.rb and r2.rb.
const renameBody = "class R\n  def one\n    1\n  end\n\n  def two\n    2\n  end\n\n  def three\n    3\n  end\nend\n"

// bigText is a 2 MB text file, in lines of 1 KB.
var bigText = strings.Repeat(strings.Repeat("x", 1023)+"\n", 2048)

func buildFixture(t *testing.T, o fixtureOpts) fixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := o.root
	if root == "" {
		root = t.TempDir()
	}
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	fixGit(t, work, "init", "-q", "-b", "main")
	// No background gc: it would move loose objects while clone copies them.
	fixGit(t, work, "config", "gc.auto", "0")
	fixGit(t, work, "config", "maintenance.auto", "false")
	// Commit the bytes as written, whatever .gitattributes a test adds.
	writeFixtureFile(t, work, ".git/info/attributes", "* -working-tree-encoding -ident -filter -text -eol\n")

	// base
	writeFixtureFile(t, work, "app/a.rb", "puts 'a base'\n")
	writeFixtureFile(t, work, "app/old.rb", "puts 'old'\n")
	writeFixtureFile(t, work, "app/r1.rb", renameBody)
	writeFixtureFile(t, work, "app/logo.bin", "BIN\x00\x01\x02base")
	writeFixtureFile(t, work, "assets/logo.png", "\x89PNG\r\n\x1a\nbase")
	writeFixtureFile(t, work, "README.md", "# readme\n")
	if !o.noChecklist {
		writeFixtureFile(t, work, ".github/pr-review.md", "BASE CHECKLIST\n")
	}
	writeFixtureFile(t, work, "docs/superpowers/specs/s.md", "# spec\n")
	writeFixtureFile(t, work, "CLAUDE.md", "base claude\n")
	for rel, c := range o.baseExtra {
		writeFixtureFile(t, work, rel, c)
	}
	fixGit(t, work, "add", "-A")
	for rel, sha := range o.baseGitlinks {
		fixGit(t, work, "-c", "core.ignorecase=false", "update-index", "--add", "--cacheinfo", "160000,"+sha+","+rel)
	}
	fixGit(t, work, "commit", "-q", "-m", "base")
	base := fixGit(t, work, "rev-parse", "HEAD")

	// main2: the base branch moves on.
	writeFixtureFile(t, work, "README.md", "# readme\n\nmore\n")
	fixGit(t, work, "commit", "-q", "-am", "main2")
	main2 := fixGit(t, work, "rev-parse", "HEAD")

	// head: the pull request, branched from base.
	fixGit(t, work, "checkout", "-q", "-b", "pr", base)
	if o.headOnly != nil {
		for _, rel := range o.headRemove {
			if err := os.Remove(filepath.Join(work, rel)); err != nil {
				t.Fatal(err)
			}
		}
		for rel, c := range o.headOnly {
			writeFixtureFile(t, work, rel, c)
		}
		fixGit(t, work, "add", "-A")
	} else {
		writeFixtureFile(t, work, "app/a.rb", "puts 'a head'\nputs 'more'\n")
		writeFixtureFile(t, work, "app/new.rb", "puts 'new'\n")
		writeFixtureFile(t, work, "app/logo.bin", "BIN\x00\x01\x02head")
		writeFixtureFile(t, work, "assets/logo.png", "\x89PNG\r\n\x1a\nhead")
		writeFixtureFile(t, work, "big.txt", bigText)
		writeFixtureFile(t, work, "tools/run.sh", "#!/bin/sh\necho run\n")
		if err := os.Chmod(filepath.Join(work, "tools/run.sh"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(work, "app/old.rb")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(work, "app/r1.rb"), filepath.Join(work, "app/r2.rb")); err != nil {
			t.Fatal(err)
		}
		writeFixtureFile(t, work, ".github/pr-review.md", "HEAD CHECKLIST\n")
		writeFixtureFile(t, work, "sub/dir/CLAUDE.md", "evil nested\n")
		writeFixtureFile(t, work, ".claude/skills/pr-review/SKILL.md", "EVIL")
		writeFixtureFile(t, work, ".mcp.json", `{"mcpServers":{}}`)
		if err := os.Symlink("/etc", filepath.Join(work, "leak")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("app/a.rb", filepath.Join(work, "inside")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("missing/target", filepath.Join(work, "broken")); err != nil {
			t.Fatal(err)
		}
		// Relative and existing, but outside the Workspace.
		if err := os.Symlink("../..", filepath.Join(work, "sub/escrel")); err != nil {
			t.Fatal(err)
		}
		writeFixtureFile(t, work, "sub/claude.md", "case variant\n")
		for rel, c := range o.headExtra {
			writeFixtureFile(t, work, rel, c)
		}
		for rel, target := range o.headLinks {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(work, rel)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(work, rel)); err != nil {
				t.Fatal(err)
			}
		}
		fixGit(t, work, "add", "-A")
		// A submodule entry: a commit id in the tree, no content.
		fixGit(t, work, "update-index", "--add", "--cacheinfo", "160000,"+base+",extmod")
		for rel, sha := range o.gitlinks {
			fixGit(t, work, "-c", "core.ignorecase=false", "update-index", "--add", "--cacheinfo", "160000,"+sha+","+rel)
		}
		for rel, c := range o.headIndex {
			id := hashObject(t, work, c)
			fixGit(t, work, "-c", "core.ignorecase=false", "update-index", "--add", "--cacheinfo", "100644,"+id+","+rel)
		}
	}
	if o.headDate != "" {
		cmd := gitCmd(work, "commit", "-q", "-m", "head")
		cmd.Env = append(cmd.Env, "GIT_COMMITTER_DATE="+o.headDate)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("commit head: %v\n%s", err, out)
		}
	} else {
		fixGit(t, work, "commit", "-q", "-m", "head")
	}
	head := fixGit(t, work, "rev-parse", "HEAD")

	if o.bare == "" {
		o.bare = "repo.git"
	}
	bare := filepath.Join(root, filepath.FromSlash(o.bare))
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	fixGit(t, root, "clone", "-q", "--bare", work, bare)
	fixGit(t, bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	fixGit(t, bare, "config", "uploadpack.allowFilter", "true")
	return fixture{Repo: bare, Base: base, Main2: main2, Head: head}
}

// hashObject writes content as a blob into the repository dir and returns its id.
func hashObject(t *testing.T, dir, content string) string {
	t.Helper()
	cmd := exec.Command("git", "hash-object", "-w", "--stdin")
	cmd.Dir = dir
	cmd.Env = fixtureEnv()
	cmd.Stdin = strings.NewReader(content)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("hash-object: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// blobID returns the id of the blob at rev:path in the fixture repository.
func blobID(t *testing.T, f fixture, rev, path string) string {
	t.Helper()
	return fixGit(t, f.Repo, "rev-parse", rev+":"+path)
}

const specBody = "Spec: docs/superpowers/specs/s.md, plan docs/superpowers/plans/p.md,\n" +
	"https://github.com/o/r/blob/main/docs/superpowers/specs/s.md, docs/specs/missing.md"

// syncMirror makes a blob-less mirror of f holding main2 and head.
func syncMirror(t *testing.T, f fixture) string {
	t.Helper()
	path, err := Mirror{Dir: t.TempDir()}.Sync(context.Background(), mirrorTarget, f.Repo, "", f.Main2, f.Head)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	return path
}

// fixtureInput is the input for reviewing f's head from the mirror, whose
// missing blobs come from f's repository.
func fixtureInput(f fixture, mirror string) PrepareInput {
	return PrepareInput{
		Target: Target{Owner: "o", Repo: "r", Number: 7, SHA: f.Head},
		PR: PullRequest{
			Number: 7, Title: "Add new", Body: specBody,
			BaseRef: "main", BaseSHA: f.Main2, HeadSHA: f.Head,
		},
		MirrorPath: mirror,
		FetchBlobs: func(ctx context.Context, oids []string) error {
			return FetchBlobs(ctx, mirror, f.Repo, wsToken, oids)
		},
		Round: 1,
	}
}

func prepareFixture(t *testing.T, f fixture) (string, Prepared) {
	t.Helper()
	ws := filepath.Join(t.TempDir(), "ws")
	p, err := Prepare(context.Background(), ws, fixtureInput(f, syncMirror(t, f)))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return ws, p
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func filesByPath(files []ChangedFile) map[string]ChangedFile {
	m := map[string]ChangedFile{}
	for _, cf := range files {
		m[cf.Path] = cf
	}
	return m
}

func TestPrepare(t *testing.T) {
	f := newFixture(t)
	ws, p := prepareFixture(t, f)

	if p.MergeBase != f.Base {
		t.Errorf("MergeBase = %s, want base %s (main2 is %s)", p.MergeBase, f.Base, f.Main2)
	}
	if got := readFile(t, filepath.Join(ws, "app/a.rb")); got != "puts 'a head'\nputs 'more'\n" {
		t.Errorf("app/a.rb = %q, want head version", got)
	}

	byPath := filesByPath(p.Files)
	statuses := map[string]bool{}
	for _, cf := range p.Files {
		statuses[cf.Status] = true
	}
	for _, s := range []string{"added", "modified", "deleted", "renamed"} {
		if !statuses[s] {
			t.Errorf("no file with status %q in %+v", s, p.Files)
		}
	}
	want := map[string]string{"app/a.rb": "modified", "app/new.rb": "added", "app/old.rb": "deleted", "app/r2.rb": "renamed"}
	for path, st := range want {
		if byPath[path].Status != st || byPath[path].Binary {
			t.Errorf("%s = %+v, want status %q, not binary", path, byPath[path], st)
		}
	}
	if _, ok := byPath["app/r1.rb"]; ok {
		t.Errorf("renamed file listed under old path")
	}
	if p.Additions <= 0 || p.Deletions <= 0 {
		t.Errorf("Additions/Deletions = %d/%d, want > 0", p.Additions, p.Deletions)
	}
	// Binary by extension, symlinks and submodules: listed, never diffed.
	for path, st := range map[string]string{"app/logo.bin": "modified", "assets/logo.png": "modified", "leak": "added", "extmod": "added"} {
		if cf := byPath[path]; cf.Status != st || !cf.Binary || cf.Additions != 0 || cf.Deletions != 0 {
			t.Errorf("%s = %+v, want %s, binary, 0/0", path, cf, st)
		}
	}
	// Agent configuration: listed with zero counts, never diffed.
	for _, path := range []string{"sub/dir/CLAUDE.md", ".claude/skills/pr-review/SKILL.md", ".mcp.json", "sub/claude.md"} {
		if cf := byPath[path]; cf.Status != "added" || cf.Additions != 0 || cf.Deletions != 0 {
			t.Errorf("%s = %+v, want added, 0/0", path, cf)
		}
	}
	if !slices.IsSortedFunc(p.Files, func(a, b ChangedFile) int { return strings.Compare(a.Path, b.Path) }) {
		t.Errorf("Files not sorted by path: %+v", p.Files)
	}

	diff := readFile(t, filepath.Join(ws, ContextDir, "diff.patch"))
	if !strings.Contains(diff, "+++ b/app/new.rb") || !strings.Contains(diff, "rename to app/r2.rb") {
		t.Errorf("diff.patch lacks app/new.rb or the rename:\n%.2000s", diff)
	}
	for _, s := range []string{"README.md", "logo.png", "logo.bin", "leak", "extmod", "evil nested", "EVIL", "mcpServers", "case variant"} {
		if strings.Contains(diff, s) {
			t.Errorf("diff.patch mentions %q", s)
		}
	}

	baseDir := filepath.Join(ws, ContextDir, "base")
	if got := readFile(t, filepath.Join(baseDir, "app/a.rb")); got != "puts 'a base'\n" {
		t.Errorf("base copy of a.rb = %q", got)
	}
	for _, rel := range []string{"app/old.rb", "app/r1.rb"} {
		if !exists(filepath.Join(baseDir, rel)) {
			t.Errorf("base copy %s missing", rel)
		}
	}
	for _, rel := range []string{"app/new.rb", "app/r2.rb", "app/logo.bin", "assets/logo.png"} {
		if exists(filepath.Join(baseDir, rel)) {
			t.Errorf("base copy %s written (added, new path of a rename, or binary)", rel)
		}
	}
	if fi, err := os.Stat(filepath.Join(baseDir, "app/a.rb")); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("base copy mode = %v, %v; want 0644", fi.Mode(), err)
	}

	var pj map[string]any
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(ws, ContextDir, "pr.json"))), &pj); err != nil {
		t.Fatalf("pr.json: %v", err)
	}
	for _, k := range []string{"owner", "repo", "number", "title", "body", "base_sha", "head_sha", "merge_base", "round", "files", "spec_paths", "has_checklist", "skipped_large"} {
		if _, ok := pj[k]; !ok {
			t.Errorf("pr.json lacks %q", k)
		}
	}
	checks := map[string]any{
		"owner": "o", "repo": "r", "number": float64(7), "title": "Add new", "body": specBody,
		"base_sha": f.Main2, "head_sha": f.Head, "merge_base": f.Base, "round": float64(1), "has_checklist": true,
	}
	for k, v := range checks {
		if pj[k] != v {
			t.Errorf("pr.json %s = %v, want %v", k, pj[k], v)
		}
	}
	files, _ := pj["files"].([]any)
	if len(files) != len(p.Files) {
		t.Errorf("pr.json files has %d entries, want %d", len(files), len(p.Files))
	}
	sawBinary := false
	for _, e := range files {
		m, _ := e.(map[string]any)
		if m["path"] == nil || m["status"] == nil || m["additions"] == nil || m["deletions"] == nil {
			t.Errorf("pr.json file entry = %v", m)
		}
		if m["path"] == "assets/logo.png" {
			sawBinary = m["binary"] == true
		}
		if m["path"] == "app/a.rb" && m["binary"] != nil {
			t.Errorf("pr.json text file carries binary: %v", m)
		}
	}
	if !sawBinary {
		t.Errorf("pr.json lacks binary: true for assets/logo.png")
	}
	if sp, _ := pj["spec_paths"].([]any); len(sp) != 1 || sp[0] != "docs/superpowers/specs/s.md" {
		t.Errorf("pr.json spec_paths = %v", pj["spec_paths"])
	}
}

func TestPrepareWritesOnlySource(t *testing.T) {
	f := newFixture(t)
	ws, p := prepareFixture(t, f)

	want := fixGitRaw(t, f.Repo, "cat-file", "blob", blobID(t, f, f.Head, "app/a.rb"))
	if got, err := os.ReadFile(filepath.Join(ws, "app/a.rb")); err != nil || !bytes.Equal(got, want) {
		t.Errorf("app/a.rb = %q, %v; want the blob's bytes %q", got, err, want)
	}
	for _, rel := range []string{"assets/logo.png", "app/logo.bin", "big.txt", "leak", "inside", "broken", "sub/escrel", "extmod", ".git"} {
		if exists(filepath.Join(ws, rel)) {
			t.Errorf("%s written to the Workspace", rel)
		}
	}
	err := filepath.WalkDir(ws, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			t.Errorf("symlink %s in the Workspace", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertNoAgentConfig(t, ws)

	if !reflect.DeepEqual(p.SkippedLarge, []string{"big.txt"}) {
		t.Errorf("SkippedLarge = %q, want [big.txt]", p.SkippedLarge)
	}
	var pj struct {
		SkippedLarge []string `json:"skipped_large"`
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(ws, ContextDir, "pr.json"))), &pj); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(pj.SkippedLarge, []string{"big.txt"}) {
		t.Errorf("pr.json skipped_large = %q", pj.SkippedLarge)
	}
	if cf := filesByPath(p.Files)["assets/logo.png"]; !cf.Binary || cf.Additions != 0 {
		t.Errorf("assets/logo.png = %+v, want binary with 0 additions", cf)
	}
	if strings.Contains(readFile(t, filepath.Join(ws, ContextDir, "diff.patch")), "logo.png") {
		t.Errorf("diff.patch mentions logo.png")
	}
	for rel, mode := range map[string]fs.FileMode{"tools/run.sh": 0o755, "app/a.rb": 0o644} {
		if fi, err := os.Stat(filepath.Join(ws, rel)); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s mode = %v, %v; want %v", rel, fi.Mode(), err, mode)
		}
	}
}

// recordFetch returns a FetchBlobs for in that records every id asked for.
func recordFetch(f fixture, mirror string, asked *[]string) func(context.Context, []string) error {
	var mu sync.Mutex
	return func(ctx context.Context, oids []string) error {
		mu.Lock()
		*asked = append(*asked, oids...)
		mu.Unlock()
		return FetchBlobs(ctx, mirror, f.Repo, "", oids)
	}
}

func TestPrepareFetchesOnlyNeededBlobs(t *testing.T) {
	f := newFixture(t)
	mirror := syncMirror(t, f)
	var asked []string
	in := fixtureInput(f, mirror)
	in.FetchBlobs = recordFetch(f, mirror, &asked)
	if _, err := Prepare(context.Background(), filepath.Join(t.TempDir(), "ws"), in); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	got := map[string]bool{}
	for _, id := range asked {
		got[id] = true
	}
	need := map[string]string{
		"head app/a.rb":                 blobID(t, f, f.Head, "app/a.rb"),
		"head app/new.rb":               blobID(t, f, f.Head, "app/new.rb"),
		"base app/a.rb":                 blobID(t, f, f.Base, "app/a.rb"),
		"base app/old.rb":               blobID(t, f, f.Base, "app/old.rb"),
		"main2 .github/pr-review.md":    blobID(t, f, f.Main2, ".github/pr-review.md"),
		"head README.md (unchanged)":    blobID(t, f, f.Head, "README.md"),
		"head big.txt (size not known)": blobID(t, f, f.Head, "big.txt"),
	}
	for what, id := range need {
		if !got[id] {
			t.Errorf("%s (%s) not fetched", what, id)
		}
	}
	never := map[string]string{
		"head assets/logo.png":   blobID(t, f, f.Head, "assets/logo.png"),
		"base assets/logo.png":   blobID(t, f, f.Base, "assets/logo.png"),
		"head app/logo.bin":      blobID(t, f, f.Head, "app/logo.bin"),
		"base app/logo.bin":      blobID(t, f, f.Base, "app/logo.bin"),
		"head sub/dir/CLAUDE.md": blobID(t, f, f.Head, "sub/dir/CLAUDE.md"),
		"base CLAUDE.md":         blobID(t, f, f.Base, "CLAUDE.md"),
		"head .mcp.json":         blobID(t, f, f.Head, ".mcp.json"),
		"head leak (symlink)":    blobID(t, f, f.Head, "leak"),
		"main2 README.md":        blobID(t, f, f.Main2, "README.md"),
	}
	for what, id := range never {
		if got[id] {
			t.Errorf("%s (%s) fetched", what, id)
		}
	}
	for id := range got {
		if !shaRe.MatchString(id) {
			t.Errorf("asked for %q", id)
		}
	}
	if len(asked) != len(got) {
		t.Errorf("%d ids asked for, %d distinct: duplicates", len(asked), len(got))
	}
}

func TestPrepareNoLazyFetch(t *testing.T) {
	f := newFixture(t)
	mirror := syncMirror(t, f)
	in := fixtureInput(f, mirror)
	in.FetchBlobs = func(context.Context, []string) error { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, err := Prepare(ctx, filepath.Join(t.TempDir(), "ws"), in)
	if err == nil {
		t.Fatal("Prepare succeeded with blobs missing from the mirror")
	}
	if !regexp.MustCompile(`blob [0-9a-f]{40} of \S+ is missing from the mirror`).MatchString(err.Error()) {
		t.Errorf("err = %v, want one naming a missing blob and its path", err)
	}
	// The mirror's promisor remote is a reachable local path: had any git
	// command fetched lazily, the blob would now be there.
	if _, err := git(context.Background(), gitEnv(), "-C", mirror, "cat-file", "-e", blobID(t, f, f.Head, "app/a.rb")); err == nil {
		t.Errorf("a blob was fetched lazily into the mirror")
	}
}

func TestPrepareCaseCollision(t *testing.T) {
	f := buildFixture(t, fixtureOpts{headIndex: map[string]string{"App/X.rb": "upper\n", "app/x.rb": "lower\n"}})
	ws, p := prepareFixture(t, f)
	if got := readFile(t, filepath.Join(ws, "App/X.rb")); got != "upper\n" {
		t.Errorf("App/X.rb = %q, want the first of the two", got)
	}
	if want := "app/x.rb (case collision)"; !slices.Contains(p.SkippedLarge, want) {
		t.Errorf("SkippedLarge = %q, want %q", p.SkippedLarge, want)
	}
	entries, err := os.ReadDir(filepath.Join(ws, "App"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if strings.EqualFold(e.Name(), "x.rb") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d files named x.rb in any case, want 1", n)
	}
}

func TestPrepareDiskUse(t *testing.T) {
	f := newFixture(t)
	ws, _ := prepareFixture(t, f)
	var source int64
	for _, line := range strings.Split(fixGit(t, f.Repo, "ls-tree", "-r", "-l", f.Head), "\n") {
		meta, path, _ := strings.Cut(line, "\t")
		fl := strings.Fields(meta) // mode type id size
		if len(fl) != 4 || fl[1] != "blob" || fl[0] == "120000" || isBinaryPath(path) || hasHiddenComponent(path) {
			continue
		}
		n, _ := strconv.ParseInt(fl[3], 10, 64)
		source += n
	}
	var used int64
	err := filepath.WalkDir(ws, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		fi, err := d.Info()
		if err == nil {
			used += fi.Size()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if used >= source+64<<10 {
		t.Errorf("Workspace holds %d bytes, want under the source blobs' %d + 64 KB", used, source)
	}
}

func TestPrepareConcurrentFromOneMirror(t *testing.T) {
	f := newFixture(t)
	mirror := syncMirror(t, f)
	root := t.TempDir()
	var wg sync.WaitGroup
	errs := make([]error, 4)
	preps := make([]Prepared, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			preps[i], errs[i] = Prepare(context.Background(), filepath.Join(root, strconv.Itoa(i)), fixtureInput(f, mirror))
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("Prepare %d: %v", i, err)
		}
	}
	if t.Failed() {
		return
	}
	want := readFile(t, filepath.Join(root, "0", ContextDir, "diff.patch"))
	for i := 1; i < 4; i++ {
		if !reflect.DeepEqual(preps[i], preps[0]) {
			t.Errorf("Prepared %d = %+v, want %+v", i, preps[i], preps[0])
		}
		if got := readFile(t, filepath.Join(root, strconv.Itoa(i), ContextDir, "diff.patch")); got != want {
			t.Errorf("diff.patch %d differs", i)
		}
	}
	if exists(mirror + ".lock") {
		t.Errorf("mirror lock left behind")
	}
}

func TestPrepareChecklistFromBase(t *testing.T) {
	ws, p := prepareFixture(t, newFixture(t))
	if got := readFile(t, filepath.Join(ws, ContextDir, "checklist.md")); got != "BASE CHECKLIST\n" {
		t.Errorf("checklist.md = %q, want base version", got)
	}
	if !p.HasChecklist {
		t.Errorf("HasChecklist = false")
	}
}

func TestPrepareNoChecklist(t *testing.T) {
	ws, p := prepareFixture(t, buildFixture(t, fixtureOpts{noChecklist: true}))
	if exists(filepath.Join(ws, ContextDir, "checklist.md")) {
		t.Errorf("checklist.md written although base has no checklist")
	}
	if p.HasChecklist {
		t.Errorf("HasChecklist = true")
	}
}

// otherAgentConfig is configuration other agents load,
// at the root, nested and in another letter case.
var otherAgentConfig = map[string]string{
	"AGENTS.md":             "evil agents\n",
	"sub/dir/AGENTS.md":     "evil nested agents\n",
	"sub/agents.md":         "case variant\n",
	"AGENTS.override.md":    "evil override\n",
	".agents/skills/x.md":   "evil\n",
	"GEMINI.md":             "evil gemini\n",
	"sub/dir/Gemini.md":     "case variant\n",
	".cursorrules":          "evil rules\n",
	".cursor/rules/r.mdc":   "evil\n",
	"sub/dir/.cursor/r.mdc": "evil nested\n",
}

func TestPrepareNoAgentConfig(t *testing.T) {
	ws, p := prepareFixture(t, buildFixture(t, fixtureOpts{headExtra: otherAgentConfig}))
	absent := []string{"CLAUDE.md", "sub/dir/CLAUDE.md", ".claude", ".mcp.json", "sub/claude.md",
		".agents", ".cursor", "sub/dir/.cursor"}
	for rel := range otherAgentConfig {
		absent = append(absent, rel)
	}
	for _, rel := range absent {
		if exists(filepath.Join(ws, rel)) {
			t.Errorf("%s present", rel)
		}
	}
	assertNoAgentConfig(t, ws)
	diff := readFile(t, filepath.Join(ws, ContextDir, "diff.patch"))
	for rel, content := range otherAgentConfig {
		if strings.Contains(diff, rel) || strings.Contains(diff, content) {
			t.Errorf("diff.patch carries %s", rel)
		}
		if cf, ok := filesByPath(p.Files)[rel]; !ok || cf.Status != "added" {
			t.Errorf("%s = %+v, want listed as added", rel, cf)
		}
	}
	if got := readFile(t, filepath.Join(ws, "app/new.rb")); got != "puts 'new'\n" {
		t.Errorf("ordinary file damaged: %q", got)
	}
}

// assertNoAgentConfig fails if any entry under ws (ContextDir included) is
// named like agent configuration in any letter case.
func assertNoAgentConfig(t *testing.T, ws string) {
	t.Helper()
	err := filepath.WalkDir(ws, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		for _, n := range AgentConfigNames {
			if strings.EqualFold(d.Name(), n) {
				t.Errorf("agent config %s present", p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", ws, err)
	}
}

func TestPrepareNoAgentConfigInBaseCopies(t *testing.T) {
	f := buildFixture(t, fixtureOpts{
		baseExtra: map[string]string{"sub/dir/CLAUDE.md": "base nested\n", ".claude/settings.json": "{}",
			"AGENTS.md": "base agents\n", "sub/GEMINI.md": "base gemini\n", ".cursor/rules/r.mdc": "base\n"},
		headExtra: map[string]string{"CLAUDE.md": "head claude\n", ".claude/settings.json": `{"x":1}`,
			"AGENTS.md": "head agents\n", "sub/GEMINI.md": "head gemini\n", ".cursor/rules/r.mdc": "head\n"},
	})
	ws, p := prepareFixture(t, f)
	modified := map[string]bool{}
	for _, cf := range p.Files {
		if cf.Status == "modified" {
			modified[cf.Path] = true
		}
	}
	for _, rel := range []string{"CLAUDE.md", "sub/dir/CLAUDE.md", ".claude/settings.json",
		"AGENTS.md", "sub/GEMINI.md", ".cursor/rules/r.mdc"} {
		if !modified[rel] {
			t.Errorf("fixture: %s not listed as modified", rel)
		}
		if exists(filepath.Join(ws, ContextDir, "base", filepath.FromSlash(rel))) {
			t.Errorf("base copy of agent config %s written", rel)
		}
	}
	assertNoAgentConfig(t, ws)
}

// A .gitattributes in the pull request must change neither the diff nor the
// bytes written: the evidence gate and Grep read the Workspace. The mirror is
// set to read attributes from the commit under review (attr.tree), as some
// git versions do by default in a bare repository, to arm the trap.
func TestPrepareIgnoresPRGitattributes(t *testing.T) {
	f := buildFixture(t, fixtureOpts{headExtra: map[string]string{
		".gitattributes": "*.rb -diff working-tree-encoding=UTF-16LE ident eol=crlf\n",
		"app/id.rb":      "# $Id$\nputs 'id'\n",
	}})
	mirror := syncMirror(t, f)
	fixGit(t, mirror, "config", "attr.tree", f.Head)
	ws := filepath.Join(t.TempDir(), "ws")
	p, err := Prepare(context.Background(), ws, fixtureInput(f, mirror))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	// The trap is armed: a plain diff on the mirror (its blobs fetched now)
	// takes app/a.rb for binary.
	if got := fixGit(t, mirror, "diff", "--numstat", f.Base, f.Head, "--", "app/a.rb"); got != "-\t-\tapp/a.rb" {
		t.Fatalf("trap not armed: numstat = %q", got)
	}
	diff := readFile(t, filepath.Join(ws, ContextDir, "diff.patch"))
	if !strings.Contains(diff, "+puts 'more'") || strings.Contains(diff, "Binary files") {
		t.Errorf("diff.patch lacks the real added line of app/a.rb:\n%s", diff)
	}
	if cf := filesByPath(p.Files)["app/a.rb"]; cf.Additions == 0 {
		t.Errorf("app/a.rb Additions = 0: the PR's .gitattributes applied")
	}
	for _, rel := range []string{"app/a.rb", "app/id.rb"} {
		want := fixGitRaw(t, f.Repo, "cat-file", "blob", blobID(t, f, f.Head, rel))
		got, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s in the Workspace = %q, want the blob's bytes %q", rel, got, want)
		}
	}
}

func TestPrepareTokenNotOnDisk(t *testing.T) {
	ws, _ := prepareFixture(t, newFixture(t))
	if n := assertTokenNotUnder(t, ws, wsToken); n == 0 {
		t.Fatal("no files scanned")
	}
}

func TestFetchCommand(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + wsToken))
	sha1, sha2 := strings.Repeat("a", 40), strings.Repeat("c", 40)
	args, env := fetchCommand("/w", wsToken, "--filter=blob:none", "origin", sha1, sha2)
	for _, a := range args {
		if strings.Contains(a, wsToken) || strings.Contains(a, b64) {
			t.Errorf("argv contains the token: %q", a)
		}
	}
	wantArgs := []string{"-C", "/w", "fetch", "-q", "--no-tags", "--filter=blob:none", "origin", sha1, sha2}
	if !reflect.DeepEqual(args, wantArgs) {
		t.Errorf("args = %q, want %q", args, wantArgs)
	}
	for _, kv := range []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraheader",
		"GIT_CONFIG_VALUE_0=AUTHORIZATION: basic " + b64,
		"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"} {
		if !containsStr(env, kv) {
			t.Errorf("env lacks %q", kv)
		}
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_NO_LAZY_FETCH=") {
			t.Errorf("fetch env sets %q", kv)
		}
	}
	if !containsStr(gitEnv(), "GIT_NO_LAZY_FETCH=1") {
		t.Errorf("gitEnv lacks GIT_NO_LAZY_FETCH=1: %q", gitEnv())
	}

	_, env = fetchCommand("/w", "", "origin", sha1, sha2)
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_CONFIG_COUNT=") || strings.HasPrefix(kv, "GIT_CONFIG_VALUE_0=") {
			t.Errorf("empty token still sets %q", kv)
		}
	}
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestPrepareSpecPaths(t *testing.T) {
	_, p := prepareFixture(t, newFixture(t))
	if want := []string{"docs/superpowers/specs/s.md"}; !reflect.DeepEqual(p.SpecPaths, want) {
		t.Errorf("SpecPaths = %q, want %q", p.SpecPaths, want)
	}
}

func TestPrepareSHANotInMirror(t *testing.T) {
	f := newFixture(t)
	in := fixtureInput(f, syncMirror(t, f))
	bad := strings.Repeat("b", 40)
	in.Target.SHA = bad
	_, err := Prepare(context.Background(), filepath.Join(t.TempDir(), "ws"), in)
	if err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("err = %v, want one naming %s", err, bad)
	}
}

func TestPrepareNoMirror(t *testing.T) {
	f := newFixture(t)
	in := fixtureInput(f, "")
	ws := filepath.Join(t.TempDir(), "ws")
	if _, err := Prepare(context.Background(), ws, in); err == nil || !strings.Contains(err.Error(), "mirror") {
		t.Fatalf("err = %v, want one naming the mirror", err)
	}
	if exists(ws) {
		t.Errorf("workspace created without a mirror")
	}
}

func TestPrepareNonEmptyWorkspace(t *testing.T) {
	f := newFixture(t)
	ws := t.TempDir()
	keep := filepath.Join(ws, "keep.txt")
	if err := os.WriteFile(keep, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(context.Background(), ws, fixtureInput(f, syncMirror(t, f))); err == nil {
		t.Fatal("Prepare succeeded on a non-empty workspace")
	}
	if got := readFile(t, keep); got != "mine" {
		t.Errorf("keep.txt = %q", got)
	}
	if entries, _ := os.ReadDir(ws); len(entries) != 1 {
		t.Errorf("Prepare wrote into a non-empty workspace: %v", entries)
	}
}

func TestPrepareBadSHA(t *testing.T) {
	f := newFixture(t)
	mirror := syncMirror(t, f)
	for name, mut := range map[string]func(*PrepareInput){
		"target": func(in *PrepareInput) { in.Target.SHA = "--upload-pack=touch /tmp/x" },
		"base":   func(in *PrepareInput) { in.PR.BaseSHA = strings.ToUpper(f.Main2) },
	} {
		in := fixtureInput(f, mirror)
		mut(&in)
		ws := filepath.Join(t.TempDir(), "ws")
		if _, err := Prepare(context.Background(), ws, in); err == nil {
			t.Errorf("%s: Prepare accepted an invalid sha", name)
		}
		if exists(ws) {
			t.Errorf("%s: workspace created before sha validation", name)
		}
	}
}

func TestPrepareRejectsContextDirInTree(t *testing.T) {
	for _, name := range []string{ContextDir, strings.ToUpper(ContextDir)} {
		f := buildFixture(t, fixtureOpts{headExtra: map[string]string{name + "/checklist.md": "PLANTED\n"}})
		_, err := Prepare(context.Background(), filepath.Join(t.TempDir(), "ws"), fixtureInput(f, syncMirror(t, f)))
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("err = %v, want an error naming %s", err, name)
		}
	}
}

func TestIsBinaryPath(t *testing.T) {
	for p, want := range map[string]bool{
		"a/logo.png": true, "A/LOGO.PNG": true, "x.tar.gz": true, "f.Woff2": true, ".png": true,
		"a.rb": false, "png": false, "a.png/b.rb": false, "Makefile": false,
	} {
		if got := isBinaryPath(p); got != want {
			t.Errorf("isBinaryPath(%q) = %v, want %v", p, got, want)
		}
	}
}

// manyBinaryAndLinks is a head commit changing 3,000 .png files under long
// directory names (over 1 MB of paths in all: more than macOS lets into one
// argv) and 50 symlinks.
func manyBinaryAndLinks(t *testing.T) (fixture, []string, []string) {
	t.Helper()
	dir := strings.Repeat("d", 200) + "/" + strings.Repeat("e", 150)
	o := fixtureOpts{headExtra: map[string]string{}, headLinks: map[string]string{}}
	var pngs, links []string
	for i := range 3000 {
		p := fmt.Sprintf("%s/img-%04d.png", dir, i)
		o.headExtra[p] = fmt.Sprintf("\x89PNG\r\n\x1a\n%d", i)
		pngs = append(pngs, p)
	}
	for i := range 50 {
		p := fmt.Sprintf("links/l-%02d", i)
		o.headLinks[p] = "../app/a.rb"
		links = append(links, p)
	}
	return buildFixture(t, o), pngs, links
}

func TestPrepareManyBinaryAndLinks(t *testing.T) {
	f, pngs, links := manyBinaryAndLinks(t)
	ws, p := prepareFixture(t, f)
	byPath := filesByPath(p.Files)
	diff := readFile(t, filepath.Join(ws, ContextDir, "diff.patch"))
	for _, rel := range append(pngs, links...) {
		if cf := byPath[rel]; cf.Status != "added" || !cf.Binary || cf.Additions != 0 {
			t.Fatalf("%s = %+v, want added, binary, 0/0", rel, cf)
		}
	}
	if strings.Contains(diff, "img-") || strings.Contains(diff, "links/") {
		t.Errorf("diff.patch mentions a .png or a symlink")
	}
	if !strings.Contains(diff, "+++ b/app/new.rb") {
		t.Errorf("diff.patch lacks app/new.rb")
	}
}

// Over maxLinkExcludeBytes of symlink and submodule paths, they are not
// excluded from the diff by path, so argv stays small; they are still listed
// once each, as binary.
func TestPrepareManyLinksStayInArgvLimit(t *testing.T) {
	old := maxLinkExcludeBytes
	maxLinkExcludeBytes = 0
	defer func() { maxLinkExcludeBytes = old }()
	f := buildFixture(t, fixtureOpts{headLinks: map[string]string{"links/one": "../app/a.rb"}})
	ws, p := prepareFixture(t, f)
	n := 0
	for _, cf := range p.Files {
		if cf.Path == "links/one" {
			n++
			if !cf.Binary || cf.Additions != 0 || cf.Deletions != 0 {
				t.Errorf("links/one = %+v, want binary, 0/0", cf)
			}
		}
	}
	if n != 1 {
		t.Errorf("links/one listed %d times, want once", n)
	}
	if exists(filepath.Join(ws, "links", "one")) {
		t.Errorf("symlink written")
	}
}

func TestIsSourcePath(t *testing.T) {
	for p, want := range map[string]bool{
		"app/a.rb": true, ".gitignore": true, ".github/pr-review.md": true, "a/.gitkeep": true,
		".git/config": false, "a/.GIT/hooks/x": false, "a/.Git": false, "CLAUDE.md": false, "x/logo.PNG": false,
	} {
		if got := isSourcePath(p); got != want {
			t.Errorf("isSourcePath(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestParseGitVersion(t *testing.T) {
	for s, want := range map[string][2]int{
		"git version 2.54.0 (Apple Git-157)\n": {2, 54},
		"git version 2.39.5":                   {2, 39},
		"git version 2.45.0.windows.1":         {2, 45},
	} {
		maj, min, err := parseGitVersion(s)
		if err != nil || maj != want[0] || min != want[1] {
			t.Errorf("parseGitVersion(%q) = %d, %d, %v; want %v", s, maj, min, err, want)
		}
	}
	for _, s := range []string{"", "garbage", "git version x.y", "git version 2"} {
		if _, _, err := parseGitVersion(s); err == nil {
			t.Errorf("parseGitVersion(%q) accepted", s)
		}
	}
	for s, ok := range map[string]bool{"git version 2.54.0": true, "git version 2.45.1": true, "git version 2.44.9": false, "git version 1.99.0": false, "git version 3.0.0": true, "garbage": false} {
		if err := checkGitVersionString(s); (err == nil) != ok {
			t.Errorf("checkGitVersionString(%q) = %v, want ok %v", s, err, ok)
		}
	}
	if err := checkGitVersion(context.Background()); err != nil {
		t.Errorf("installed git: %v", err)
	}
}

func TestPrepareKinds(t *testing.T) {
	f := newFixture(t)
	ws, p := prepareFixture(t, f)
	byPath := filesByPath(p.Files)
	want := map[string]string{
		"app/a.rb": "", "app/new.rb": "", "app/old.rb": "", "app/r2.rb": "",
		"app/logo.bin": "binary", "assets/logo.png": "binary",
		"leak": "symlink", "inside": "symlink", "broken": "symlink", "sub/escrel": "symlink",
		"extmod":            "submodule",
		"sub/dir/CLAUDE.md": "agent-config", ".claude/skills/pr-review/SKILL.md": "agent-config",
		".mcp.json": "agent-config", "sub/claude.md": "agent-config",
		"big.txt": "large",
	}
	for path, kind := range want {
		cf, ok := byPath[path]
		if !ok {
			t.Errorf("%s not listed", path)
			continue
		}
		if cf.Kind != kind {
			t.Errorf("%s Kind = %q, want %q", path, cf.Kind, kind)
		}
		if wantBinary := kind == "binary" || kind == "symlink" || kind == "submodule"; cf.Binary != wantBinary {
			t.Errorf("%s Binary = %v, want %v", path, cf.Binary, wantBinary)
		}
	}
	var pj struct {
		Files []map[string]any `json:"files"`
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(ws, ContextDir, "pr.json"))), &pj); err != nil {
		t.Fatal(err)
	}
	for _, m := range pj.Files {
		if w := want[m["path"].(string)]; w != "" && m["kind"] != w {
			t.Errorf("pr.json %v: kind = %v, want %q", m["path"], m["kind"], w)
		}
		if m["path"] == "app/a.rb" && m["kind"] != nil {
			t.Errorf("pr.json source file carries kind: %v", m)
		}
	}
}

// fileKind returns the Kind of path in files, and whether it is listed.
func fileKind(files []ChangedFile, path string) (string, bool) {
	for _, f := range files {
		if f.Path == path {
			return f.Kind, true
		}
	}
	return "", false
}

func TestPrepareCaseCollisionKind(t *testing.T) {
	f := buildFixture(t, fixtureOpts{headIndex: map[string]string{"App/X.rb": "upper\n", "app/x.rb": "lower\n"}})
	_, p := prepareFixture(t, f)
	if kind, ok := fileKind(p.Files, "app/x.rb"); !ok || kind != KindCollision {
		t.Errorf("app/x.rb kind = %q (listed %v), want %q", kind, ok, KindCollision)
	}
	if kind, ok := fileKind(p.Files, "App/X.rb"); !ok || kind != "" {
		t.Errorf("App/X.rb kind = %q (listed %v), want a source file", kind, ok)
	}

	// The collision is not part of the change: skipped_large only.
	f = buildFixture(t, fixtureOpts{baseExtra: map[string]string{"app/x.rb": "lower\n"}, headIndex: map[string]string{"App/X.rb": "upper\n"}})
	_, p = prepareFixture(t, f)
	if !slices.Contains(p.SkippedLarge, "app/x.rb (case collision)") {
		t.Errorf("SkippedLarge = %q, want the collision", p.SkippedLarge)
	}
	if kind, ok := fileKind(p.Files, "app/x.rb"); ok {
		t.Errorf("unchanged app/x.rb listed in files with kind %q", kind)
	}
}

// partPaths are the paths that the parts of p name.
func partPaths(p Prepared) []string {
	var out []string
	for _, d := range p.DiffParts {
		out = append(out, d.Paths...)
	}
	slices.Sort(out)
	return out
}

// Git writes such names in quotes in a diff.
func TestPrepareNamesInParts(t *testing.T) {
	want := []string{"trang-é.rb", `a "b".rb`, "two\nlines.rb", "x`<b>\x1b.rb"}
	files := map[string]string{}
	for _, name := range want {
		files[name] = "puts 1\n"
	}
	_, p := prepareFixture(t, buildFixture(t, fixtureOpts{headOnly: files}))
	slices.Sort(want)
	if got := partPaths(p); !slices.Equal(got, want) {
		t.Errorf("the parts name %q, want %q", got, want)
	}
}

// The diff of such a file has no "+++" line with its name.
func TestPrepareNamesInPartsWithoutNewSide(t *testing.T) {
	want := []string{"foo b/x.dat", "mới.rb", "cũ.rb", `trống "b/a.rb`}
	_, p := prepareFixture(t, buildFixture(t, fixtureOpts{
		baseExtra:  map[string]string{"old.rb": renameBody, "cũ.rb": "puts 1\n"},
		headOnly:   map[string]string{"mới.rb": renameBody, "foo b/x.dat": "\x00\x01", `trống "b/a.rb`: ""},
		headRemove: []string{"old.rb", "cũ.rb"},
	}))
	slices.Sort(want)
	if got := partPaths(p); !slices.Equal(got, want) {
		t.Errorf("the parts name %q, want %q", got, want)
	}
	if f := filesByPath(p.Files)["mới.rb"]; f.Status != "renamed" {
		t.Errorf("mới.rb is %q, want renamed", f.Status)
	}
}

// The second name is not UTF-8.
func TestPrepareLargeFileIsInNoPart(t *testing.T) {
	large := []string{"lớn.txt", "l\xe9\".txt"}
	ws, p := prepareFixture(t, buildFixture(t, fixtureOpts{headExtra: map[string]string{"trang-é.rb": "puts 1\n"},
		headIndex: map[string]string{large[0]: bigText, large[1]: bigText}}))
	files, parts := filesByPath(p.Files), partPaths(p)
	for _, name := range large {
		if files[name].Kind != KindLarge {
			t.Errorf("%q is of kind %q, want %q", name, files[name].Kind, KindLarge)
		}
		if slices.Contains(parts, name) {
			t.Errorf("a part names %q", name)
		}
	}
	text := ""
	for _, d := range p.DiffParts {
		text += readFile(t, filepath.Join(ws, ContextDir, d.File))
	}
	if strings.Contains(text, "xxxx") {
		t.Error("a part holds the diff of a file over 1 MB")
	}
	if want := "+++ b/trang-é.rb\n"; !strings.Contains(text, want) {
		t.Errorf("no part holds %q", want)
	}
}
