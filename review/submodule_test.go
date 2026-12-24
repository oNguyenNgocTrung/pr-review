package review

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

// subFiles is the tree of the submodule repository o/server: source files,
// and files Prepare must never write (binary, agent configuration, .git
// components, over 1 MB).
var subFiles = map[string]string{
	"api/server.rb":         "def create\n  refuse unless admin?\nend\n",
	"README.md":             "# server\n",
	"logo.png":              "\x89PNG\r\n\x1a\nsub",
	"CLAUDE.md":             "evil sub\n",
	".claude/settings.json": "{}\n",
	"deep/AGENTS.md":        "evil deep\n",
	".git/config":           "[core]\n\tevil = true\n",
	"app/.GIT/hooks/x":      "evil hook\n",
	"big.txt":               bigText,
	".gitmodules":           "[submodule \"inner\"]\n\tpath = vendor/inner\n\turl = https://github.com/o/server.git\n",
}

// subSource are the files of subFiles Prepare writes.
var subSource = []string{".gitmodules", "README.md", "api/server.rb"}

// treeNode is one directory of a tree mkTree writes.
type treeNode struct {
	entries map[string]string // name -> "mode type id"
	dirs    map[string]*treeNode
}

func newTreeNode() *treeNode {
	return &treeNode{entries: map[string]string{}, dirs: map[string]*treeNode{}}
}

func (n *treeNode) put(p, entry string) {
	dir, name := filepath.Split(p)
	for _, c := range strings.Split(strings.Trim(dir, "/"), "/") {
		if c == "" {
			continue
		}
		if n.dirs[c] == nil {
			n.dirs[c] = newTreeNode()
		}
		n = n.dirs[c]
	}
	n.entries[name] = entry
}

// gitCmd is git run in dir with the fixture's environment.
func gitCmd(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = fixtureEnv()
	return cmd
}

// mkTree writes n into the repository repo with git mktree, which accepts
// names (.git) a work tree cannot hold.
func mkTree(t *testing.T, repo string, n *treeNode) string {
	t.Helper()
	var lines []string
	for name, e := range n.entries {
		lines = append(lines, e+"\t"+name)
	}
	for name, d := range n.dirs {
		lines = append(lines, "040000 tree "+mkTree(t, repo, d)+"\t"+name)
	}
	sort.Strings(lines)
	cmd := gitCmd(repo, "mktree")
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("mktree: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// buildSubRepo makes the bare repository <root>/<rel> holding one commit with
// files and gitlinks (path -> commit id), and returns the commit's id.
func buildSubRepo(t *testing.T, root, rel string, files, gitlinks map[string]string) string {
	t.Helper()
	bare := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	fixGit(t, root, "init", "-q", "--bare", bare)
	fixGit(t, bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	fixGit(t, bare, "config", "uploadpack.allowFilter", "true")
	tree := newTreeNode()
	for p, c := range files {
		tree.put(p, "100644 blob "+hashObject(t, bare, c))
	}
	for p, sha := range gitlinks {
		tree.put(p, "160000 commit "+sha)
	}
	commit := fixGit(t, bare, "commit-tree", mkTree(t, bare, tree), "-m", "server")
	fixGit(t, bare, "update-ref", "refs/heads/main", commit)
	fixGit(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	return commit
}

// addSideCommit adds to the bare repository a commit on the branch
// refs/heads/side, child of parent, with subFiles and side.rb, and returns it.
func addSideCommit(t *testing.T, bare, parent string) string {
	t.Helper()
	tree := newTreeNode()
	for p, c := range subFiles {
		tree.put(p, "100644 blob "+hashObject(t, bare, c))
	}
	tree.put("side.rb", "100644 blob "+hashObject(t, bare, "puts 'unmerged'\n"))
	commit := fixGit(t, bare, "commit-tree", mkTree(t, bare, tree), "-p", parent, "-m", "side")
	fixGit(t, bare, "update-ref", "refs/heads/side", commit)
	return commit
}

// subFixture is a fixture whose head pins o/server at Sub under each path of
// paths, with gitmodules as its .gitmodules ("" for none), and with o/server's
// bare repository beside o/r's under Root.
type subFixture struct {
	fixture
	Root, Sub string
}

func buildSubFixture(t *testing.T, o fixtureOpts, gitmodules string, paths ...string) subFixture {
	t.Helper()
	root := t.TempDir()
	sub := buildSubRepo(t, root, "o/server.git", subFiles, map[string]string{"vendor/inner": zeroOID[:39] + "1"})
	o.root = root
	if o.bare == "" {
		o.bare = "o/r.git"
	}
	o.gitlinks = map[string]string{}
	for _, p := range paths {
		o.gitlinks[p] = sub
	}
	if gitmodules != "" {
		o.headExtra = map[string]string{".gitmodules": gitmodules}
	}
	return subFixture{fixture: buildFixture(t, o), Root: root, Sub: sub}
}

// subLoader is a PrepareInput.Submodule that syncs the repository from
// <root>/<owner>/<repo>.git (in lowercase, as GitHub names are compared) into
// a mirror under mirrors with wsToken, checks the default branch, and records
// each call as owner/repo@sha.
func subLoader(root, mirrors string, calls *[]string) SubmoduleFunc {
	var mu sync.Mutex
	return func(ctx context.Context, owner, repo, sha string) (string, func(context.Context, []string) error, bool, error) {
		mu.Lock()
		*calls = append(*calls, owner+"/"+repo+"@"+sha)
		mu.Unlock()
		remote := filepath.Join(root, strings.ToLower(owner), strings.ToLower(repo)+".git")
		m, st := Mirror{Dir: mirrors}, Target{Owner: owner, Repo: repo}
		p, err := m.Sync(ctx, st, remote, wsToken, sha)
		if err != nil {
			return "", nil, false, err
		}
		onDefault, _ := m.OnDefaultBranch(ctx, st, remote, wsToken, sha)
		return p, func(ctx context.Context, oids []string) error {
			return FetchBlobs(ctx, p, remote, wsToken, oids)
		}, onDefault, nil
	}
}

const serverGitmodules = "[submodule \"server\"]\n\tpath = server\n\turl = https://github.com/o/server.git\n"

// prepareSub runs Prepare on sf with o/r and o/server allowed and a
// subLoader. It returns the Workspace, the result, the calls and the
// submodule mirrors' directory.
func prepareSub(t *testing.T, sf subFixture, edit func(*PrepareInput)) (string, Prepared, []string, string) {
	t.Helper()
	var calls []string
	mirrors := t.TempDir()
	in := fixtureInput(sf.fixture, syncMirror(t, sf.fixture))
	in.Allow = Allow{"o/r", "o/server"}
	in.Submodule = subLoader(sf.Root, mirrors, &calls)
	if edit != nil {
		edit(&in)
	}
	ws := filepath.Join(t.TempDir(), "ws")
	p, err := Prepare(context.Background(), ws, in)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return ws, p, calls, mirrors
}

func submoduleAt(t *testing.T, p Prepared, path string) Submodule {
	t.Helper()
	for _, s := range p.Submodules {
		if s.Path == path {
			return s
		}
	}
	t.Fatalf("no submodule %q in %+v", path, p.Submodules)
	return Submodule{}
}

func TestPrepareSubmoduleLoaded(t *testing.T) {
	sf := buildSubFixture(t, fixtureOpts{}, serverGitmodules, "server")
	ws, p, calls, mirrors := prepareSub(t, sf, nil)

	if want := []string{"o/server@" + sf.Sub}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls = %q, want %q (the nested vendor/inner never loaded)", calls, want)
	}
	if got := readFile(t, filepath.Join(ws, "server/api/server.rb")); got != subFiles["api/server.rb"] {
		t.Errorf("server/api/server.rb = %q", got)
	}
	var written []string
	err := filepath.WalkDir(filepath.Join(ws, "server"), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(filepath.Join(ws, "server"), p)
			written = append(written, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(written)
	if !reflect.DeepEqual(written, subSource) {
		t.Errorf("files under server/ = %q, want %q", written, subSource)
	}
	assertNoAgentConfig(t, ws)

	want := []Submodule{
		{Path: "extmod", SHA: sf.Base, Reason: "no URL in .gitmodules", Changed: true},
		{Path: "server", Repo: "o/server", SHA: sf.Sub, Loaded: true, Files: len(subSource), OnDefaultBranch: true, Changed: true},
	}
	if !reflect.DeepEqual(p.Submodules, want) {
		t.Errorf("Submodules = %+v, want %+v", p.Submodules, want)
	}
	var pj struct {
		Submodules []map[string]any `json:"submodules"`
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(ws, ContextDir, "pr.json"))), &pj); err != nil {
		t.Fatal(err)
	}
	if len(pj.Submodules) != 2 || pj.Submodules[1]["path"] != "server" || pj.Submodules[1]["repo"] != "o/server" ||
		pj.Submodules[1]["sha"] != sf.Sub || pj.Submodules[1]["loaded"] != true || pj.Submodules[1]["files"] != float64(len(subSource)) ||
		pj.Submodules[1]["on_default_branch"] != true || pj.Submodules[1]["changed"] != true || pj.Submodules[1]["reason"] != "" {
		t.Errorf("pr.json submodules = %v", pj.Submodules)
	}
	for _, e := range pj.Submodules {
		for _, k := range []string{"path", "repo", "sha", "loaded", "reason", "files", "on_default_branch", "changed"} {
			if _, ok := e[k]; !ok {
				t.Errorf("pr.json submodule %v lacks %q", e["path"], k)
			}
		}
	}

	// Context only: the pointer is still a changed submodule, nothing of the
	// submodule is in the diff.
	if cf := filesByPath(p.Files)["server"]; cf.Kind != KindSubmodule {
		t.Errorf("server = %+v, want kind submodule", cf)
	}
	if strings.Contains(readFile(t, filepath.Join(ws, ContextDir, "diff.patch")), "refuse unless admin") {
		t.Errorf("diff.patch carries the submodule's code")
	}
	// The submodule's mirror holds no blob Prepare did not write.
	sm := filepath.Join(mirrors, "o", "server.git")
	subBare := filepath.Join(sf.Root, "o/server.git")
	// (Like the main repository's, a file over 1 MB is fetched to learn its
	// size, then not written.)
	for _, rel := range []string{"logo.png", "CLAUDE.md", ".git/config"} {
		if hasObject(t, sm, fixGit(t, subBare, "rev-parse", sf.Sub+":"+rel)) {
			t.Errorf("blob of %s in the submodule's mirror", rel)
		}
	}
	if !hasObject(t, sm, fixGit(t, subBare, "rev-parse", sf.Sub+":api/server.rb")) {
		t.Errorf("source blob missing from the submodule's mirror")
	}
	assertTokenNotUnder(t, mirrors, wsToken)
	assertTokenNotUnder(t, ws, wsToken)
}

func TestPrepareSubmoduleURLShapes(t *testing.T) {
	for _, url := range []string{
		"https://github.com/o/server.git",
		"https://github.com/o/server",
		"git@github.com:o/server.git",
		"git@github.com:o/server",
		"ssh://git@github.com/o/server.git",
		"ssh://git@github.com/o/server",
		"../server.git",
		"../server",
	} {
		t.Run(url, func(t *testing.T) {
			sf := buildSubFixture(t, fixtureOpts{}, "[submodule \"s\"]\n\tpath = server\n\turl = "+url+"\n", "server")
			var calls []string
			_, p, _, _ := prepareSub(t, sf, func(in *PrepareInput) {
				in.Submodule = func(_ context.Context, owner, repo, sha string) (string, func(context.Context, []string) error, bool, error) {
					calls = append(calls, owner+"/"+repo+"@"+sha)
					return "", nil, false, errors.New("not syncing in this test")
				}
			})
			if want := []string{"o/server@" + sf.Sub}; !reflect.DeepEqual(calls, want) {
				t.Errorf("calls = %q, want %q", calls, want)
			}
			if s := submoduleAt(t, p, "server"); s.Repo != "o/server" || s.Loaded || s.Reason != "fetch failed: not syncing in this test" {
				t.Errorf("server = %+v", s)
			}
		})
	}
}

func TestPrepareSubmoduleNotAllowed(t *testing.T) {
	sf := buildSubFixture(t, fixtureOpts{}, serverGitmodules, "server")
	ws, p, calls, mirrors := prepareSub(t, sf, func(in *PrepareInput) { in.Allow = Allow{"o/r"} })
	if len(calls) != 0 {
		t.Errorf("calls = %q, want none", calls)
	}
	want := Submodule{Path: "server", Repo: "o/server", SHA: sf.Sub, Reason: "repository not allowed", Changed: true}
	if s := submoduleAt(t, p, "server"); s != want {
		t.Errorf("server = %+v, want %+v", s, want)
	}
	if exists(filepath.Join(ws, "server")) || exists(filepath.Join(mirrors, "o")) {
		t.Errorf("a repository not allowed was written or synced")
	}
}

func TestPrepareSubmoduleHostileGitmodules(t *testing.T) {
	section := func(path, url string) string {
		return "[submodule \"s\"]\n\tpath = " + path + "\n\turl = " + url + "\n"
	}
	cases := map[string]string{
		"other host":           section("server", "https://gitlab.com/o/server.git"),
		"github lookalike":     section("server", "https://github.com.evil.example/o/server.git"),
		"credentials":          section("server", "https://token@github.com/o/server"),
		"port":                 section("server", "https://github.com:443/o/server.git"),
		"extra segment":        section("server", "https://github.com/o/server/extra.git"),
		"file url":             section("server", "file:///etc"),
		"file url to repo":     section("server", "file:///o/server.git"),
		"absolute path":        section("server", "/o/server.git"),
		"relative two up":      section("server", "../../o/server.git"),
		"dot repo":             section("server", "https://github.com/o/..git"),
		"option-like":          section("server", "--upload-pack=touch /tmp/x"),
		"escaping path":        section("../../x", "https://github.com/o/server.git"),
		"path matches nothing": section("other", "https://github.com/o/server.git"),
		"include":              "[include]\n\tpath = server\n\turl = https://github.com/o/server.git\n",
		"include path":         "[include]\n\tpath = /etc/passwd\n",
		"not a submodule":      "[core]\n\tpath = server\n\turl = https://github.com/o/server.git\n",
		"over 64 KB":           strings.Repeat("# padding padding padding padding\n", 3000) + serverGitmodules,
		"over 50 sections":     strings.Repeat("[x]\n", 50) + serverGitmodules,
	}
	for name, gm := range cases {
		t.Run(name, func(t *testing.T) {
			sf := buildSubFixture(t, fixtureOpts{}, gm, "server")
			ws, p, calls, mirrors := prepareSub(t, sf, nil)
			if len(calls) != 0 {
				t.Errorf("calls = %q, want none", calls)
			}
			if s := submoduleAt(t, p, "server"); s.Loaded || s.Reason == "" || s.Files != 0 {
				t.Errorf("server = %+v, want not loaded with a reason", s)
			}
			if exists(filepath.Join(ws, "server")) || exists(filepath.Join(mirrors, "o")) {
				t.Errorf("the submodule was written or synced")
			}
			entries, err := os.ReadDir(filepath.Dir(ws))
			if err != nil || len(entries) != 1 {
				t.Errorf("beside the Workspace: %v, %v; want only the Workspace", entries, err)
			}
		})
	}
}

func TestPrepareSubmoduleNoURL(t *testing.T) {
	sf := buildSubFixture(t, fixtureOpts{}, "", "server")
	_, p, calls, _ := prepareSub(t, sf, nil)
	if len(calls) != 0 {
		t.Errorf("calls = %q, want none", calls)
	}
	for _, path := range []string{"extmod", "server"} {
		if s := submoduleAt(t, p, path); s.Loaded || !strings.Contains(s.Reason, "no URL") {
			t.Errorf("%s = %+v, want not loaded, no URL", path, s)
		}
	}
}

func TestPrepareSubmoduleAtMostThree(t *testing.T) {
	var gm strings.Builder
	paths := []string{"s4", "s2", "s1", "s3"}
	for _, p := range paths {
		gm.WriteString("[submodule \"" + p + "\"]\n\tpath = " + p + "\n\turl = ../server.git\n")
	}
	sf := buildSubFixture(t, fixtureOpts{}, gm.String(), paths...)
	ws, p, calls, _ := prepareSub(t, sf, nil)
	if len(calls) != 3 {
		t.Errorf("calls = %q, want 3", calls)
	}
	for _, path := range []string{"s1", "s2", "s3"} {
		if s := submoduleAt(t, p, path); !s.Loaded || !exists(filepath.Join(ws, path, "api/server.rb")) {
			t.Errorf("%s = %+v, want loaded", path, s)
		}
	}
	if s := submoduleAt(t, p, "s4"); s.Loaded || s.Reason != "more than 3 submodules" || exists(filepath.Join(ws, "s4")) {
		t.Errorf("s4 = %+v, want not loaded: more than 3 submodules", s)
	}
}

func TestPrepareSubmoduleSyncFails(t *testing.T) {
	// The pinned commit is not in o/server.
	root := t.TempDir()
	sub := buildSubRepo(t, root, "o/server.git", subFiles, nil)
	f := buildFixture(t, fixtureOpts{root: root, bare: "o/r.git", gitlinks: map[string]string{"server": zeroOID[:39] + "2"},
		headExtra: map[string]string{".gitmodules": serverGitmodules}})
	ws, p, calls, _ := prepareSub(t, subFixture{fixture: f, Root: root, Sub: sub}, nil)
	if len(calls) != 1 {
		t.Errorf("calls = %q, want 1", calls)
	}
	s := submoduleAt(t, p, "server")
	if s.Loaded || !strings.Contains(s.Reason, "fetch failed") || strings.Contains(s.Reason, wsToken) {
		t.Errorf("server = %+v, want not loaded with the fetch error, token redacted", s)
	}
	if exists(filepath.Join(ws, "server")) {
		t.Errorf("server/ left in the Workspace")
	}
}

func TestPrepareSubmoduleFetchFails(t *testing.T) {
	for _, tc := range []struct {
		path string
		gone string // a parent directory the load created and must remove
		keep string // a parent directory that existed before and must stay
	}{
		{path: "server"},
		{path: "vendor/server", gone: "vendor"},
		{path: "deep/er/server", gone: "deep"},
		{path: "app/server", keep: "app"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			gm := "[submodule \"s\"]\n\tpath = " + tc.path + "\n\turl = ../server.git\n"
			sf := buildSubFixture(t, fixtureOpts{}, gm, tc.path)
			mirrors := t.TempDir()
			var calls []string
			load := subLoader(sf.Root, mirrors, &calls)
			ws, p, _, _ := prepareSub(t, sf, func(in *PrepareInput) {
				in.Submodule = func(ctx context.Context, owner, repo, sha string) (string, func(context.Context, []string) error, bool, error) {
					path, _, onDefault, err := load(ctx, owner, repo, sha)
					return path, func(context.Context, []string) error { return errors.New("network down") }, onDefault, err
				}
			})
			if s := submoduleAt(t, p, tc.path); s.Loaded || s.Reason != "fetch failed: network down" {
				t.Errorf("%s = %+v, want not loaded: fetch failed: network down", tc.path, s)
			}
			if exists(filepath.Join(ws, tc.path)) {
				t.Errorf("%s left in the Workspace", tc.path)
			}
			if tc.gone != "" && exists(filepath.Join(ws, tc.gone)) {
				t.Errorf("%s, created by the failed load, left in the Workspace", tc.gone)
			}
			if tc.keep != "" && !exists(filepath.Join(ws, tc.keep, "a.rb")) {
				t.Errorf("%s/a.rb of the main repository is gone", tc.keep)
			}
			if !exists(filepath.Join(ws, "app/a.rb")) {
				t.Errorf("the main repository's files are gone")
			}
		})
	}
}

func TestPrepareSubmoduleReasonIsBounded(t *testing.T) {
	sf := buildSubFixture(t, fixtureOpts{}, serverGitmodules, "server")
	var mainMirror string
	_, p, _, _ := prepareSub(t, sf, func(in *PrepareInput) {
		mainMirror = in.MirrorPath
		in.Submodule = func(context.Context, string, string, string) (string, func(context.Context, []string) error, bool, error) {
			return "", nil, false, errors.New("cannot lock " + mainMirror + ".lock:\n" + strings.Repeat("x", 1000))
		}
	})
	s := submoduleAt(t, p, "server")
	if !strings.HasPrefix(s.Reason, "fetch failed: cannot lock <mirror>.lock: xxx") {
		t.Errorf("Reason = %.120q, want the fixed prefix and <mirror>", s.Reason)
	}
	if strings.Contains(s.Reason, filepath.Dir(filepath.Dir(mainMirror))) || strings.Contains(s.Reason, "\n") {
		t.Errorf("Reason carries a host path or a newline: %.200q", s.Reason)
	}
	if n := len([]rune(s.Reason)); n > len("fetch failed: ")+200 {
		t.Errorf("Reason is %d characters, want at most 200 after the prefix", n)
	}
}

func TestPrepareSubmoduleCaseInsensitiveRepo(t *testing.T) {
	gm := "[submodule \"server\"]\n\tpath = server\n\turl = https://github.com/O/Server.git\n"
	sf := buildSubFixture(t, fixtureOpts{}, gm, "server")
	ws, p, calls, mirrors := prepareSub(t, sf, nil)
	if want := []string{"O/Server@" + sf.Sub}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
	if s := submoduleAt(t, p, "server"); !s.Loaded || s.Repo != "O/Server" {
		t.Errorf("server = %+v, want loaded as O/Server", s)
	}
	if !exists(filepath.Join(ws, "server/api/server.rb")) || !exists(filepath.Join(mirrors, "o", "server.git")) {
		t.Errorf("not loaded through the mirror o/server.git")
	}
}

func TestPrepareSubmodulePathCollision(t *testing.T) {
	for name, tc := range map[string]struct {
		path  string
		index map[string]string
	}{
		"main file under it":   {"Srv", map[string]string{"srv/x.rb": "main x\n"}},
		"main file at it":      {"README.MD", nil},
		"context dir":          {".pr-review", nil},
		"under context dir":    {".pr-review/x", nil},
		"agent configuration":  {".claude/server", nil},
		"under agent config":   {"x/CLAUDE.md", nil},
		"main file case match": {"APP", nil},
	} {
		t.Run(name, func(t *testing.T) {
			gm := "[submodule \"s\"]\n\tpath = " + tc.path + "\n\turl = ../server.git\n"
			sf := buildSubFixture(t, fixtureOpts{headIndex: tc.index}, gm, tc.path)
			ws, p, calls, _ := prepareSub(t, sf, nil)
			if len(calls) != 0 {
				t.Errorf("calls = %q, want none", calls)
			}
			if s := submoduleAt(t, p, tc.path); s.Loaded || s.Reason == "" {
				t.Errorf("%s = %+v, want not loaded", tc.path, s)
			}
			if got := readFile(t, filepath.Join(ws, "README.md")); got != "# readme\n" {
				t.Errorf("README.md = %q", got)
			}
			if tc.index != nil && readFile(t, filepath.Join(ws, "srv/x.rb")) != "main x\n" {
				t.Errorf("srv/x.rb overwritten")
			}
		})
	}
}

func TestPrepareSubmoduleOff(t *testing.T) {
	sf := buildSubFixture(t, fixtureOpts{}, serverGitmodules, "server")
	ws, p, _, _ := prepareSub(t, sf, func(in *PrepareInput) { in.Submodule = nil })
	for _, s := range p.Submodules {
		if s.Loaded || s.Reason != "submodule loading is off" {
			t.Errorf("%+v, want not loaded: submodule loading is off", s)
		}
	}
	if len(p.Submodules) != 2 || exists(filepath.Join(ws, "server")) {
		t.Errorf("Submodules = %+v", p.Submodules)
	}
}

func TestPrepareNoSubmodulesIsEmptyList(t *testing.T) {
	f := newFixture(t)
	mirror := syncMirror(t, f)
	in := fixtureInput(f, mirror)
	ws := filepath.Join(t.TempDir(), "ws")
	// Drop extmod: review the main2 commit, whose tree has no gitlink.
	in.Target.SHA, in.PR.HeadSHA = f.Main2, f.Main2
	p, err := Prepare(context.Background(), ws, in)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if p.Submodules == nil || len(p.Submodules) != 0 {
		t.Errorf("Submodules = %#v, want empty, non-nil", p.Submodules)
	}
	if !strings.Contains(readFile(t, filepath.Join(ws, ContextDir, "pr.json")), `"submodules": []`) {
		t.Errorf("pr.json lacks \"submodules\": []")
	}
}

func TestParseGitmodules(t *testing.T) {
	in := "# comment\n; other comment\n[submodule \"a b\"]\n\tPath = srv\n  url = \"https://github.com/o/server.git\" # tail\n" +
		"[include]\n\tpath = /etc/passwd\n" +
		"[submodule \"q\\\"x\"]\n\tpath = \"with space\"\n\turl = ../r.git ; tail\n" +
		"[submodule]\n\tpath = nameless\n\turl = ../n.git\n"
	got, err := parseGitmodules([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	want := []gitmodule{{path: "srv", url: "https://github.com/o/server.git"}, {path: "with space", url: "../r.git"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseGitmodules = %+v, want %+v", got, want)
	}
	if _, err := parseGitmodules([]byte(strings.Repeat("[x]\n", 51))); err == nil {
		t.Error("51 sections accepted")
	}
	if _, err := parseGitmodules([]byte(strings.Repeat("#", 64<<10+1))); err == nil {
		t.Error("a file over 64 KB accepted")
	}
}

func TestSubmoduleRepo(t *testing.T) {
	ok := map[string][2]string{
		"https://github.com/acme/server.git": {"acme", "server"},
		"https://github.com/acme/server":     {"acme", "server"},
		"git@github.com:acme/my.repo.git":    {"acme", "my.repo"},
		"ssh://git@github.com/acme/server":   {"acme", "server"},
		"../server.git":                      {"parent", "server"},
		"../server":                          {"parent", "server"},
	}
	for url, want := range ok {
		owner, repo, err := submoduleRepo(url, "parent")
		if err != nil || owner != want[0] || repo != want[1] {
			t.Errorf("submoduleRepo(%q) = %q, %q, %v; want %q", url, owner, repo, err, want)
		}
	}
	for _, url := range []string{
		"", "https://github.com/acme", "https://github.com/acme/server/", "https://github.com/acme/server/x",
		"http://github.com/acme/server", "https://user:pw@github.com/acme/server", "https://github.com:22/acme/server",
		"git@gitlab.com:acme/server.git", "ssh://github.com/acme/server", "ssh://git@github.com:22/acme/server",
		"file:///etc", "/srv/git/server.git", "./server", "../../acme/server", "../acme/server", "../",
		"../.git", "https://github.com/acme/..", "https://github.com/-acme/server", "https://github.com/acme/ser%20ver",
		"https://github.com/acme/server?x=1", "https://github.com/acme/server#frag", "../server\n",
	} {
		if owner, repo, err := submoduleRepo(url, "parent"); err == nil {
			t.Errorf("submoduleRepo(%q) = %q, %q; want an error", url, owner, repo)
		}
	}
}

func TestReplaySubmodule(t *testing.T) {
	root := t.TempDir()
	sub := buildSubRepo(t, root, "o/server.git", subFiles, nil)
	e := newReplayEnvWith(t, fixtureOpts{root: root, gitlinks: map[string]string{"server": sub},
		headExtra: map[string]string{".gitmodules": serverGitmodules}})
	e.cfg.Allow = Allow{"o/r", "o/server"}
	e.cfg.KeepWorkspace = true
	cand := Candidate{ID: "srv", Severity: "P1", Kind: "bug", Title: "Server refuses", Path: "app/a.rb", Line: 1,
		Claim: "the server refuses non-admins"}
	v := confirmed("srv", "refuse unless admin?")
	v.Evidence[0].Path = "server/api/server.rb"
	v.Evidence[0].Line = 2
	// A Finding about the submodule's own code is not about this change.
	inSub := Candidate{ID: "in-sub", Severity: "P2", Kind: "bug", Title: "Server bug", Path: "server/api/server.rb", Line: 2,
		Claim: "the server code is wrong"}
	vIn := confirmed("in-sub", "refuse unless admin?")
	vIn.Evidence[0].Path, vIn.Evidence[0].Line = "server/api/server.rb", 2
	setStages(t, huntOutcome(cand, inSub), verdictOutcome(v), verdictOutcome(vIn))

	res, err := Replay(context.Background(), e.cfg, e.target)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	want := []Submodule{
		{Path: "extmod", SHA: e.f.Base, Reason: "no URL in .gitmodules", Changed: true},
		{Path: "server", Repo: "o/server", SHA: sub, Loaded: true, Files: len(subSource), OnDefaultBranch: true, Changed: true},
	}
	if !reflect.DeepEqual(res.Submodules, want) {
		t.Errorf("Submodules = %+v, want %+v", res.Submodules, want)
	}
	// The fake ran in the Workspace that holds the submodule's files.
	calls := readCalls(t, e.record)
	if len(calls) == 0 || !exists(filepath.Join(calls[0].Cwd, "server/api/server.rb")) {
		t.Errorf("the reviewer's working directory lacks server/api/server.rb")
	}
	if got := readFile(t, filepath.Join(res.Workspace, "server/api/server.rb")); got != subFiles["api/server.rb"] {
		t.Errorf("server/api/server.rb = %q", got)
	}
	// The evidence gate accepts a quote from a loaded submodule.
	if len(res.Open) != 1 || res.Open[0].ID != "srv" {
		t.Errorf("Open = %+v, Unverified = %+v; want srv kept", res.Open, res.Unverified)
	}
	var sev string
	for _, f := range res.Data.Findings {
		if f.ID == "in-sub" {
			sev = f.Severity
		}
	}
	if len(res.Unverified) != 1 || res.Unverified[0].ID != "in-sub" || sev == "" || res.Unverified[0].Severity != sev ||
		res.Unverified[0].Reason != "points at code in the submodule server, which is not part of this change" {
		t.Errorf("Unverified = %+v, want in-sub moved with its severity %q", res.Unverified, sev)
	}
	var back ReplayResult
	if err := json.Unmarshal([]byte(readFile(t, res.JSONOut)), &back); err != nil || !reflect.DeepEqual(back.Submodules, want) {
		t.Errorf("JSON Submodules = %+v, %v", back.Submodules, err)
	}
	if !strings.Contains(readFile(t, filepath.Join(res.Context, "pr.json")), `"submodules"`) {
		t.Errorf("copied pr.json lacks submodules")
	}

	sm := filepath.Join(e.cfg.MirrorDir, "o", "server.git")
	subBare := filepath.Join(root, "o/server.git")
	if !hasCommit(t, sm, sub) || !hasObject(t, sm, fixGit(t, subBare, "rev-parse", sub+":api/server.rb")) {
		t.Errorf("the submodule's mirror lacks its commit or source blob")
	}
	for _, rel := range []string{"logo.png", "CLAUDE.md", ".git/config", "deep/AGENTS.md"} {
		if hasObject(t, sm, fixGit(t, subBare, "rev-parse", sub+":"+rel)) {
			t.Errorf("blob of %s in the submodule's mirror", rel)
		}
	}
	for _, dir := range []string{e.cfg.MirrorDir, res.Workspace, res.Context, e.cfg.OutDir} {
		if n := assertTokenNotUnder(t, dir, wsToken); n == 0 {
			t.Errorf("no files scanned under %s", dir)
		}
	}
}

func TestReplaySubmoduleNotAllowedNeverSynced(t *testing.T) {
	root := t.TempDir()
	sub := buildSubRepo(t, root, "o/server.git", subFiles, nil)
	e := newReplayEnvWith(t, fixtureOpts{root: root, gitlinks: map[string]string{"server": sub},
		headExtra: map[string]string{".gitmodules": serverGitmodules}})
	setStages(t, huntOutcome())

	res, err := Replay(context.Background(), e.cfg, e.target)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if s := res.Submodules[1]; s.Loaded || s.Reason != "repository not allowed" {
		t.Errorf("server = %+v, want not allowed", s)
	}
	if exists(filepath.Join(e.cfg.MirrorDir, "o", "server.git")) {
		t.Errorf("a repository not allowed was synced")
	}
}

func TestSubmoduleLoader(t *testing.T) {
	root := t.TempDir()
	sub := buildSubRepo(t, root, "o/server.git", subFiles, nil)
	cfg := ReplayConfig{Client: Client{Token: wsToken}, Allow: Allow{"o/r", "o/server"}, RemoteBase: root,
		MirrorDir: filepath.Join(t.TempDir(), "mirrors")}
	load := submoduleLoader(cfg)

	path, fetch, onDefault, err := load(context.Background(), "o", "server", sub)
	if err != nil || path != filepath.Join(cfg.MirrorDir, "o", "server.git") || !hasCommit(t, path, sub) {
		t.Fatalf("load = %q, %v; want the synced mirror", path, err)
	}
	id := fixGit(t, filepath.Join(root, "o/server.git"), "rev-parse", sub+":api/server.rb")
	if err := fetch(context.Background(), []string{id}); err != nil || !hasObject(t, path, id) {
		t.Errorf("fetch: %v", err)
	}

	// An unreachable commit: the error carries no token.
	if !onDefault {
		t.Errorf("onDefault = false, want true: the pinned commit is main's tip")
	}
	_, _, _, err = load(context.Background(), "o", "server", zeroOID[:39]+"3")
	if err == nil || strings.Contains(err.Error(), wsToken) || strings.Contains(err.Error(), authHeader(wsToken)) {
		t.Errorf("err = %v, want an error without the token", err)
	}
	// A repository not on the allowlist is refused before any sync.
	if _, _, _, err := load(context.Background(), "o", "other", sub); !errors.Is(err, ErrRepoNotAllowed) {
		t.Errorf("err = %v, want ErrRepoNotAllowed", err)
	}
	if exists(filepath.Join(cfg.MirrorDir, "o", "other.git")) {
		t.Errorf("a repository not allowed was synced")
	}
	assertTokenNotUnder(t, cfg.MirrorDir, wsToken)

	// The default branch cannot be read (the remote is gone, the commit is
	// in the mirror already): still loaded, not on the default branch.
	gone := cfg
	gone.RemoteBase = filepath.Join(t.TempDir(), "gone")
	path, _, onDefault, err = submoduleLoader(gone)(context.Background(), "o", "server", sub)
	if err != nil || path == "" || onDefault {
		t.Errorf("load with the remote gone = %q, %v, %v; want the mirror, false, nil", path, onDefault, err)
	}
}

func TestPrepareSubmoduleChangedAndBranch(t *testing.T) {
	root := t.TempDir()
	sub := buildSubRepo(t, root, "o/server.git", subFiles, nil)
	side := addSideCommit(t, filepath.Join(root, "o/server.git"), sub)
	gm := "[submodule \"pinned\"]\n\tpath = pinned\n\turl = ../server.git\n" +
		"[submodule \"side\"]\n\tpath = side\n\turl = ../server.git\n"
	f := buildFixture(t, fixtureOpts{root: root, bare: "o/r.git", baseGitlinks: map[string]string{"pinned": sub},
		gitlinks: map[string]string{"side": side}, baseExtra: map[string]string{".gitmodules": gm}})
	ws, p, _, _ := prepareSub(t, subFixture{fixture: f, Root: root, Sub: sub}, nil)

	// pinned: at main's tip since the base commit; side: an unmerged branch,
	// added by this pull request. Both are loaded.
	if s := submoduleAt(t, p, "pinned"); !s.Loaded || !s.OnDefaultBranch || s.Changed {
		t.Errorf("pinned = %+v, want loaded, on the default branch, not changed", s)
	}
	if s := submoduleAt(t, p, "side"); !s.Loaded || s.OnDefaultBranch || !s.Changed {
		t.Errorf("side = %+v, want loaded, not on the default branch, changed", s)
	}
	if !exists(filepath.Join(ws, "side/side.rb")) || exists(filepath.Join(ws, "pinned/side.rb")) {
		t.Errorf("each submodule is not at its own pinned commit")
	}
}

func TestMirrorOnDefaultBranch(t *testing.T) {
	root := t.TempDir()
	bare := filepath.Join(root, "o/server.git")
	sub := buildSubRepo(t, root, "o/server.git", subFiles, nil)
	side := addSideCommit(t, bare, sub)
	m, st := Mirror{Dir: t.TempDir()}, Target{Owner: "o", Repo: "server"}
	path, err := m.Sync(context.Background(), st, bare, wsToken, sub, side)
	if err != nil {
		t.Fatal(err)
	}
	for sha, want := range map[string]bool{sub: true, side: false} {
		got, err := m.OnDefaultBranch(context.Background(), st, bare, wsToken, sha)
		if err != nil || got != want {
			t.Errorf("OnDefaultBranch(%.7s) = %v, %v; want %v", sha, got, err, want)
		}
	}
	// The tip moves on: it is fetched (blob-less) and side is now on it.
	fixGit(t, bare, "update-ref", "refs/heads/main", side)
	if got, err := m.OnDefaultBranch(context.Background(), st, bare, wsToken, side); err != nil || !got {
		t.Errorf("after main moved to side: %v, %v; want true", got, err)
	}
	if hasObject(t, path, fixGit(t, bare, "rev-parse", side+":logo.png")) {
		t.Errorf("the tip's blobs were fetched")
	}
	if _, err := m.OnDefaultBranch(context.Background(), st, filepath.Join(root, "gone.git"), wsToken, sub); err == nil {
		t.Errorf("OnDefaultBranch on a missing remote succeeded")
	}
	assertTokenNotUnder(t, m.Dir, wsToken)
}

func TestParseSymrefHEAD(t *testing.T) {
	tip := strings.Repeat("a", 40)
	if got, err := parseSymrefHEAD("ref: refs/heads/main\tHEAD\n" + tip + "\tHEAD\n"); err != nil || got != tip {
		t.Errorf("parseSymrefHEAD = %q, %v", got, err)
	}
	for _, out := range []string{
		"", tip + "\tHEAD\n", "ref: refs/heads/main\tHEAD\n",
		"ref: refs/tags/v1\tHEAD\n" + tip + "\tHEAD\n",
		"ref: refs/heads/main\tHEAD\n" + tip[:39] + "\tHEAD\n",
		"ref: refs/heads/main\tHEAD\n" + strings.ToUpper(tip) + "\tHEAD\n",
		"ref: refs/heads/main\tHEAD\n" + tip + "\tHEAD\n" + tip + "\trefs/heads/x\n",
		"ref: refs/heads/main\tHEAD\n" + tip + "\tHEAD extra\n",
	} {
		if got, err := parseSymrefHEAD(out); err == nil {
			t.Errorf("parseSymrefHEAD(%q) = %q, want an error", out, got)
		}
	}
}
