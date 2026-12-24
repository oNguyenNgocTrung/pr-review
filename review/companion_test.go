package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// The fixture's commits are all dated fixtureDate; compDates put o/server's
// default branch history before and after it.
const fixtureDate = "2026-01-01T00:00:00Z"

var compDates = []string{"2025-12-01T00:00:00Z", "2025-12-31T23:00:00Z", "2026-02-01T00:00:00Z"}

// compSource are the files of a companion commit Prepare writes.
var compSource = []string{".gitmodules", "README.md", "api/server.rb", "version.rb"}

// buildCompanionRepo makes the bare repository <root>/<rel> whose main branch
// (its HEAD) is a line of commits, one per date, each holding subFiles and
// version.rb = "v<i>\n". It returns the commits, oldest first.
func buildCompanionRepo(t *testing.T, root, rel string, dates ...string) []string {
	t.Helper()
	return buildCompanionRepoWith(t, root, rel, nil, dates...)
}

// buildCompanionRepoWith is buildCompanionRepo with extra files in every commit.
func buildCompanionRepoWith(t *testing.T, root, rel string, extra map[string]string, dates ...string) []string {
	t.Helper()
	bare := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	fixGit(t, root, "init", "-q", "--bare", bare)
	fixGit(t, bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	fixGit(t, bare, "config", "uploadpack.allowFilter", "true")
	var shas []string
	for i, d := range dates {
		files := maps.Clone(subFiles)
		files["version.rb"] = fmt.Sprintf("v%d\n", i)
		maps.Copy(files, extra)
		tree := newTreeNode()
		for p, c := range files {
			tree.put(p, "100644 blob "+hashObject(t, bare, c))
		}
		args := []string{"commit-tree", mkTree(t, bare, tree), "-m", "c" + fmt.Sprint(i)}
		if len(shas) > 0 {
			args = append(args, "-p", shas[len(shas)-1])
		}
		cmd := gitCmd(bare, args...)
		cmd.Env = append(cmd.Env, "GIT_COMMITTER_DATE="+d, "GIT_AUTHOR_DATE="+d)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("commit-tree: %v", err)
		}
		shas = append(shas, strings.TrimSpace(string(out)))
	}
	fixGit(t, bare, "update-ref", "refs/heads/main", shas[len(shas)-1])
	fixGit(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	return shas
}

// compFixture is a fixture (o/r) whose base commit holds config as
// .github/pr-review.yml ("" for none), with o/server beside it under Root.
type compFixture struct {
	fixture
	Root   string
	Server []string // o/server's commits, oldest first
}

func buildCompFixture(t *testing.T, o fixtureOpts, config string, dates ...string) compFixture {
	t.Helper()
	if len(dates) == 0 {
		dates = compDates
	}
	root := t.TempDir()
	server := buildCompanionRepo(t, root, "o/server.git", dates...)
	o.root, o.bare = root, "o/r.git"
	if config != "" {
		if o.baseExtra == nil {
			o.baseExtra = map[string]string{}
		}
		o.baseExtra[".github/pr-review.yml"] = config
	}
	return compFixture{fixture: buildFixture(t, o), Root: root, Server: server}
}

// prepareComp runs Prepare on cf with o/r and o/server allowed and Replay's
// companion and submodule loaders over cf.Root, recording each companion call
// as owner/repo. It returns the Workspace, the result, the calls and the
// mirrors' directory.
func prepareComp(t *testing.T, cf compFixture, edit func(*PrepareInput)) (string, Prepared, []string, string) {
	t.Helper()
	mirrors := t.TempDir()
	cfg := ReplayConfig{Client: Client{Token: wsToken}, Allow: Allow{"o/r", "o/server"}, RemoteBase: cf.Root, MirrorDir: mirrors}
	load := companionLoader(cfg)
	var mu sync.Mutex
	var calls []string
	in := fixtureInput(cf.fixture, syncMirror(t, cf.fixture))
	in.Allow = cfg.Allow
	in.Submodule = submoduleLoader(cfg)
	in.Companion = func(ctx context.Context, owner, repo string, asOf time.Time) (string, string, func(context.Context, []string) error, error) {
		mu.Lock()
		calls = append(calls, owner+"/"+repo)
		mu.Unlock()
		return load(ctx, owner, repo, asOf)
	}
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

func companionAt(t *testing.T, p Prepared, path string) Companion {
	t.Helper()
	for _, c := range p.Companions {
		if c.Path == path {
			return c
		}
	}
	t.Fatalf("no companion %q in %+v", path, p.Companions)
	return Companion{}
}

const serverCompanion = "companions:\n  - repo: o/server\n    path: server-code\n"

func TestPrepareCompanionFromBaseConfig(t *testing.T) {
	// The pull request's own config names another path: it is ignored.
	cf := buildCompFixture(t, fixtureOpts{headExtra: map[string]string{
		".github/pr-review.yml": "companions:\n  - repo: o/server\n    path: from-head\n"}}, serverCompanion)
	ws, p, calls, mirrors := prepareComp(t, cf, nil)

	if want := []string{"o/server"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
	// As of the reviewed commit (2026-01-01): the second commit, not the tip.
	want := []Companion{{Path: "server-code", Repo: "o/server", SHA: cf.Server[1], Loaded: true, Files: len(compSource)}}
	if !reflect.DeepEqual(p.Companions, want) {
		t.Errorf("Companions = %+v, want %+v", p.Companions, want)
	}
	if got := readFile(t, filepath.Join(ws, "server-code/version.rb")); got != "v1\n" {
		t.Errorf("version.rb = %q, want the commit before the reviewed one (v1)", got)
	}
	if exists(filepath.Join(ws, "from-head")) || exists(filepath.Join(ws, "server-code/logo.png")) ||
		exists(filepath.Join(ws, "server-code/CLAUDE.md")) || exists(filepath.Join(ws, "server-code/big.txt")) {
		t.Errorf("the head's config was used, or the companion's files were not filtered")
	}
	assertNoAgentConfig(t, ws)
	if p.ConfigProblem != "" {
		t.Errorf("ConfigProblem = %q", p.ConfigProblem)
	}
	if !p.CompanionsAsOf.Equal(mustTime(t, fixtureDate)) {
		t.Errorf("CompanionsAsOf = %v, want %s", p.CompanionsAsOf, fixtureDate)
	}
	// The config file itself is ordinary source.
	if !exists(filepath.Join(ws, ".github/pr-review.yml")) {
		t.Errorf(".github/pr-review.yml not in the Workspace")
	}
	var pj map[string]any
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(ws, ContextDir, "pr.json"))), &pj); err != nil {
		t.Fatal(err)
	}
	comps, _ := pj["companions"].([]any)
	if len(comps) != 1 || pj["config_problem"] != "" {
		t.Fatalf("pr.json companions = %v, config_problem = %v", pj["companions"], pj["config_problem"])
	}
	for _, k := range []string{"path", "repo", "sha", "loaded", "reason", "files"} {
		if _, ok := comps[0].(map[string]any)[k]; !ok {
			t.Errorf("pr.json companion lacks %q", k)
		}
	}
	sm := filepath.Join(mirrors, "o", "server.git")
	if hasObject(t, sm, fixGit(t, filepath.Join(cf.Root, "o/server.git"), "rev-parse", cf.Server[1]+":logo.png")) {
		t.Errorf("a binary blob is in the companion's mirror")
	}
	assertTokenNotUnder(t, mirrors, wsToken)
	assertTokenNotUnder(t, ws, wsToken)
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

func TestPrepareCompanionNoCommitBefore(t *testing.T) {
	cf := buildCompFixture(t, fixtureOpts{}, serverCompanion, "2026-01-02T00:00:00Z", "2026-03-01T00:00:00Z")
	ws, p, _, _ := prepareComp(t, cf, nil)
	want := Companion{Path: "server-code", Repo: "o/server", Reason: "no commit on the default branch before the reviewed commit"}
	if c := companionAt(t, p, "server-code"); c != want {
		t.Errorf("companion = %+v, want %+v", c, want)
	}
	if exists(filepath.Join(ws, "server-code")) {
		t.Errorf("server-code written")
	}
}

func TestPrepareCompanionOperatorEntries(t *testing.T) {
	t.Run("no file", func(t *testing.T) {
		cf := buildCompFixture(t, fixtureOpts{}, "")
		ws, p, calls, _ := prepareComp(t, cf, func(in *PrepareInput) {
			in.Companions = []CompanionSpec{{Repo: "o/server", Path: "srv"}}
		})
		if c := companionAt(t, p, "srv"); !c.Loaded || c.SHA != cf.Server[1] || len(calls) != 1 {
			t.Errorf("srv = %+v, calls %q; want loaded at the second commit", c, calls)
		}
		if !exists(filepath.Join(ws, "srv/api/server.rb")) {
			t.Errorf("srv/api/server.rb missing")
		}
	})
	t.Run("file wins on the same path", func(t *testing.T) {
		cf := buildCompFixture(t, fixtureOpts{}, "companions:\n  - repo: o/server\n    path: srv\n")
		_, p, calls, _ := prepareComp(t, cf, func(in *PrepareInput) {
			in.Allow = append(in.Allow, "o/other")
			in.Companions = []CompanionSpec{{Repo: "o/other", Path: "srv"}, {Repo: "o/server", Path: "extra"}}
		})
		if c := companionAt(t, p, "srv"); c.Repo != "o/server" || !c.Loaded {
			t.Errorf("srv = %+v, want the file's o/server", c)
		}
		if c := companionAt(t, p, "extra"); !c.Loaded {
			t.Errorf("extra = %+v, want loaded", c)
		}
		if len(p.Companions) != 2 || len(calls) != 2 || containsStr(calls, "o/other") {
			t.Errorf("Companions = %+v, calls = %q", p.Companions, calls)
		}
	})
}

func TestPrepareCompanionReplacesSubmodule(t *testing.T) {
	root := t.TempDir()
	server := buildCompanionRepo(t, root, "o/server.git", compDates...)
	f := buildFixture(t, fixtureOpts{root: root, bare: "o/r.git", gitlinks: map[string]string{"server": server[0]},
		headExtra: map[string]string{".gitmodules": serverGitmodules},
		baseExtra: map[string]string{".github/pr-review.yml": "companions:\n  - repo: o/server\n    path: server\n"}})
	ws, p, _, _ := prepareComp(t, compFixture{fixture: f, Root: root, Server: server}, nil)
	if c := companionAt(t, p, "server"); !c.Loaded || c.SHA != server[1] {
		t.Errorf("companion = %+v, want loaded at the second commit", c)
	}
	if s := submoduleAt(t, p, "server"); s.Loaded || s.Reason != "replaced by a companion" {
		t.Errorf("submodule = %+v, want not loaded: replaced by a companion", s)
	}
	if got := readFile(t, filepath.Join(ws, "server/version.rb")); got != "v1\n" {
		t.Errorf("server/version.rb = %q, want the companion's v1", got)
	}
}

func TestPrepareCompanionRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		config string
		allow  Allow
		reason string
	}{
		"not allowed":     {serverCompanion, Allow{"o/r"}, "repository not allowed"},
		"itself":          {"companions:\n  - repo: O/R\n    path: me\n", nil, "the reviewed repository itself"},
		"escaping path":   {"companions:\n  - repo: o/server\n    path: ../x\n", nil, ""},
		"context dir":     {"companions:\n  - repo: o/server\n    path: .pr-review/x\n", nil, ""},
		"agent config":    {"companions:\n  - repo: o/server\n    path: tools/.claude\n", nil, ""},
		"main file":       {"companions:\n  - repo: o/server\n    path: readme.MD\n", nil, ""},
		"main directory":  {"companions:\n  - repo: o/server\n    path: APP\n", nil, ""},
		"under main file": {"companions:\n  - repo: o/server\n    path: README.md/x\n", nil, ""},
		"large file":      {"companions:\n  - repo: o/server\n    path: big.txt\n", nil, ""},
		"symlink":         {"companions:\n  - repo: o/server\n    path: Leak\n", nil, ""},
		"binary":          {"companions:\n  - repo: o/server\n    path: assets/logo.png\n", nil, ""},
		"binaries' dir":   {"companions:\n  - repo: o/server\n    path: assets\n", nil, ""},
		"under symlink":   {"companions:\n  - repo: o/server\n    path: leak/x\n", nil, ""},
		"dot":             {"companions:\n  - repo: o/server\n    path: .\n", nil, ""},
		"dot dot inside":  {"companions:\n  - repo: o/server\n    path: a/../b\n", nil, ""},
		"extra segments":  {"companions:\n  - repo: o/server/x\n    path: srv\n", nil, ""},
		"no repo":         {"companions:\n  - path: srv\n", nil, ""},
		"unknown key":     {"companions:\n  - repo: o/server\n    path: srv\n    ref: evil\n", nil, ""},
		"over 16 KB":      {strings.Repeat("# padding padding padding padding\n", 600) + serverCompanion, nil, ""},
		"alias bomb": {"a: &a [x, x, x, x, x, x, x, x, x]\nb: &b [*a, *a, *a, *a, *a, *a, *a, *a]\n" +
			"c: &c [*b, *b, *b, *b, *b, *b, *b, *b]\ncompanions: *c\n", nil, ""},
		"aliased entry":   {"x: &e {repo: o/server, path: srv}\ncompanions:\n  - *e\n", nil, ""},
		"not a mapping":   {"- repo: o/server\n  path: srv\n", nil, ""},
		"not a list":      {"companions: o/server\n", nil, ""},
		"not yaml":        {"companions: [\n", nil, ""},
		"entry not a map": {"companions:\n  - o/server\n", nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			cf := buildCompFixture(t, fixtureOpts{}, tc.config)
			ws, p, calls, mirrors := prepareComp(t, cf, func(in *PrepareInput) {
				if tc.allow != nil {
					in.Allow = tc.allow
				}
			})
			if len(calls) != 0 {
				t.Errorf("calls = %q, want none", calls)
			}
			for _, c := range p.Companions {
				if c.Loaded || c.Reason == "" {
					t.Errorf("companion %+v, want not loaded with a reason", c)
				}
				if tc.reason != "" && c.Reason != tc.reason {
					t.Errorf("reason = %q, want %q", c.Reason, tc.reason)
				}
			}
			if len(p.Companions) == 0 && p.ConfigProblem == "" {
				t.Errorf("no companion entry and no config problem recorded")
			}
			if exists(filepath.Join(mirrors, "o")) {
				t.Errorf("a companion was synced")
			}
			if got := readFile(t, filepath.Join(ws, "README.md")); got != "# readme\n" {
				t.Errorf("README.md = %q", got)
			}
			entries, err := os.ReadDir(filepath.Dir(ws))
			if err != nil || len(entries) != 1 {
				t.Errorf("beside the Workspace: %v, %v", entries, err)
			}
		})
	}
}

func TestPrepareCompanionAtMostThree(t *testing.T) {
	var cfg strings.Builder
	cfg.WriteString("companions:\n")
	for _, p := range []string{"c4", "c2", "c1", "c3"} {
		cfg.WriteString("  - repo: o/server\n    path: " + p + "\n")
	}
	cf := buildCompFixture(t, fixtureOpts{}, cfg.String())
	ws, p, calls, _ := prepareComp(t, cf, nil)
	if len(calls) != 3 {
		t.Errorf("calls = %q, want 3", calls)
	}
	for _, path := range []string{"c1", "c2", "c3"} {
		if c := companionAt(t, p, path); !c.Loaded {
			t.Errorf("%s = %+v, want loaded", path, c)
		}
	}
	if c := companionAt(t, p, "c4"); c.Loaded || c.Reason != "more than 3 companions" || exists(filepath.Join(ws, "c4")) {
		t.Errorf("c4 = %+v, want not loaded: more than 3 companions", c)
	}
}

func TestPrepareCompanionLoadFails(t *testing.T) {
	cf := buildCompFixture(t, fixtureOpts{}, "companions:\n  - repo: o/server\n    path: vendor/server\n")
	var mainMirror string
	ws, p, _, _ := prepareComp(t, cf, func(in *PrepareInput) {
		mainMirror = in.MirrorPath
		in.Companion = func(context.Context, string, string, time.Time) (string, string, func(context.Context, []string) error, error) {
			return "", "", nil, errors.New("cannot lock " + mainMirror + ".lock " + strings.Repeat("y", 500) + " " + wsToken[:3])
		}
	})
	c := companionAt(t, p, "vendor/server")
	if c.Loaded || !strings.HasPrefix(c.Reason, "fetch failed: cannot lock <mirror>.lock yyy") {
		t.Errorf("companion = %+v", c)
	}
	if strings.Contains(c.Reason, filepath.Dir(filepath.Dir(mainMirror))) || len([]rune(c.Reason)) > len("fetch failed: ")+200 {
		t.Errorf("reason carries a host path or is unbounded: %.240q", c.Reason)
	}
	if exists(filepath.Join(ws, "vendor")) {
		t.Errorf("vendor/ left in the Workspace")
	}
}

func TestPrepareCompanionBlobFetchFails(t *testing.T) {
	cf := buildCompFixture(t, fixtureOpts{}, serverCompanion)
	mirrors := t.TempDir()
	load := companionLoader(ReplayConfig{Client: Client{Token: wsToken}, Allow: Allow{"o/r", "o/server"}, RemoteBase: cf.Root, MirrorDir: mirrors})
	ws, p, _, _ := prepareComp(t, cf, func(in *PrepareInput) {
		in.Companion = func(ctx context.Context, owner, repo string, asOf time.Time) (string, string, func(context.Context, []string) error, error) {
			path, sha, _, err := load(ctx, owner, repo, asOf)
			return path, sha, func(context.Context, []string) error { return errors.New("network down") }, err
		}
	})
	if c := companionAt(t, p, "server-code"); c.Loaded || c.Reason != "fetch failed: network down" || c.SHA != cf.Server[1] {
		t.Errorf("companion = %+v, want not loaded: fetch failed: network down, sha recorded", c)
	}
	if exists(filepath.Join(ws, "server-code")) {
		t.Errorf("server-code left in the Workspace")
	}
}

func TestPrepareCompanionOff(t *testing.T) {
	cf := buildCompFixture(t, fixtureOpts{}, serverCompanion)
	ws, p, _, _ := prepareComp(t, cf, func(in *PrepareInput) { in.Companion = nil })
	if c := companionAt(t, p, "server-code"); c.Loaded || c.Reason != "companion loading is off" {
		t.Errorf("companion = %+v", c)
	}
	if exists(filepath.Join(ws, "server-code")) {
		t.Errorf("server-code written")
	}
}

func TestPrepareNoCompanionsIsEmptyList(t *testing.T) {
	f := newFixture(t)
	ws := filepath.Join(t.TempDir(), "ws")
	p, err := Prepare(context.Background(), ws, fixtureInput(f, syncMirror(t, f)))
	if err != nil {
		t.Fatal(err)
	}
	if p.Companions == nil || len(p.Companions) != 0 || p.ConfigProblem != "" {
		t.Errorf("Companions = %#v, ConfigProblem = %q", p.Companions, p.ConfigProblem)
	}
	s := readFile(t, filepath.Join(ws, ContextDir, "pr.json"))
	if !strings.Contains(s, `"companions": []`) || !strings.Contains(s, `"config_problem": ""`) {
		t.Errorf("pr.json lacks empty companions or config_problem")
	}
}

func TestParseCompanionConfig(t *testing.T) {
	specs, problem := parseCompanionConfig([]byte("other: 1\ncompanions:\n  - repo: o/a\n    path: a\n  - path: b\n    repo: o/b\n"))
	if problem != "" || !reflect.DeepEqual(specs, []companionEntry{{spec: CompanionSpec{"o/a", "a"}}, {spec: CompanionSpec{"o/b", "b"}}}) {
		t.Errorf("specs = %+v, problem = %q", specs, problem)
	}
	specs, problem = parseCompanionConfig([]byte("companions:\n  - repo: o/a\n    path: a\n    branch: x\n"))
	if problem != "" || len(specs) != 1 || specs[0].problem == "" {
		t.Errorf("unknown key: specs = %+v, problem = %q; want a per-entry problem", specs, problem)
	}
	for _, in := range []string{"", "companions:\n", "x: 1\n"} {
		if specs, problem := parseCompanionConfig([]byte(in)); len(specs) != 0 || problem != "" {
			t.Errorf("%q: specs = %+v, problem = %q; want none", in, specs, problem)
		}
	}
	// Problems for the whole file.
	for _, in := range []string{
		serverCompanion + "---\ncompanions:\n  - repo: o/x\n    path: x\n",
		serverCompanion + "companions: []\n",
	} {
		if specs, problem := parseCompanionConfig([]byte(in)); len(specs) != 0 || problem == "" {
			t.Errorf("%q: specs = %+v, problem = %q; want a file problem", in, specs, problem)
		}
	}
	// Problems for one entry.
	for _, entry := range []string{
		"repo: o/a\n    repo: o/b\n    path: a", "repo: o/a\n    path: a\n    path: b",
		"repo: o/a\n    path: null", "repo: o/a\n    path: ~", "repo: o/a\n    path: 12", "repo: o/a\n    path: [a]",
		"repo: 7\n    path: a", "repo: o/a\n    path: true",
	} {
		specs, problem := parseCompanionConfig([]byte("companions:\n  - " + entry + "\n"))
		if problem != "" || len(specs) != 1 || specs[0].problem == "" {
			t.Errorf("%q: specs = %+v, problem = %q; want an entry problem", entry, specs, problem)
		}
	}
	// Quoted strings are strings.
	if specs, problem := parseCompanionConfig([]byte("companions:\n  - repo: \"o/a\"\n    path: '12'\n")); problem != "" ||
		len(specs) != 1 || specs[0].problem != "" || specs[0].spec.Path != "12" {
		t.Errorf("quoted: specs = %+v, problem = %q", specs, problem)
	}
}

func TestCleanContextPath(t *testing.T) {
	for in, want := range map[string]string{
		strings.Repeat("a", 200): strings.Repeat("a", 200), "café/x": "café/x",
		"server": "server", "./server": "server", "server//x": "server/x", "a/b/": "a/b", "big_app": "big_app",
		"x/.pr-review": "x/.pr-review",
	} {
		if got, ok := cleanContextPath(in); !ok || got != want {
			t.Errorf("cleanContextPath(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{
		"", ".", "./", "./.", "a/..", "a/../b", "..", "../x", "/etc", ".pr-review", ".PR-Review/x", "./.pr-review/x",
		".git", "a/.git/b", "CLAUDE.md", "x/.claude/y", "a/./../b",
		"srv\nx", "srv\tx", "srv\x00", "srv\x7f", "a\\b", "srv\u2028x", "srv\u2029x", "srv\u0085x", strings.Repeat("a", 201),
	} {
		if got, ok := cleanContextPath(in); ok {
			t.Errorf("cleanContextPath(%q) = %q, want refused", in, got)
		}
	}
}

func TestParseCompanionFlagPaths(t *testing.T) {
	for _, p := range []string{".", "./", "./.", "a/..", "a/../b", ".pr-review/x", "", "srv\nx", "srv\tx", "a\\b",
		"srv\u2028x", strings.Repeat("a", 201)} {
		if c, err := ParseCompanionFlag("o/server:" + p); err == nil {
			t.Errorf("ParseCompanionFlag(o/server:%s) = %+v, want an error", p, c)
		}
	}
	if c, err := ParseCompanionFlag("o/server:./server"); err != nil || c.Path != "server" {
		t.Errorf("ParseCompanionFlag(o/server:./server) = %+v, %v; want path server", c, err)
	}
}

func TestPrepareCompanionDotPaths(t *testing.T) {
	cfg := "companions:\n"
	for _, p := range []string{".", "./", "./.", "a/..", "a/../b", "./server"} {
		cfg += "  - repo: o/server\n    path: \"" + p + "\"\n"
	}
	cf := buildCompFixture(t, fixtureOpts{}, cfg)
	ws, p, calls, _ := prepareComp(t, cf, nil)
	if len(calls) != 1 {
		t.Errorf("calls = %q, want only ./server", calls)
	}
	loaded := 0
	for _, c := range p.Companions {
		if c.Loaded {
			loaded++
			if c.Path != "server" {
				t.Errorf("loaded %+v, want the path normalised to server", c)
			}
		} else if c.Reason == "" {
			t.Errorf("%+v not loaded without a reason", c)
		}
	}
	if loaded != 1 || !exists(filepath.Join(ws, "server/api/server.rb")) || exists(filepath.Join(ws, "version.rb")) {
		t.Errorf("Companions = %+v; want only server loaded, nothing at the Workspace root", p.Companions)
	}
	// Operator entries go through the same validator.
	cf2 := buildCompFixture(t, fixtureOpts{}, "")
	ws2, p2, _, _ := prepareComp(t, cf2, func(in *PrepareInput) {
		in.Companions = []CompanionSpec{{Repo: "o/server", Path: "."}, {Repo: "o/server", Path: "./srv"}}
	})
	if c := companionAt(t, p2, "srv"); !c.Loaded || exists(filepath.Join(ws2, "version.rb")) {
		t.Errorf("srv = %+v (operator entries: %+v)", c, p2.Companions)
	}
}

func TestPrepareCompanionOwnContextDir(t *testing.T) {
	root := t.TempDir()
	server := buildCompanionRepoWith(t, root, "o/server.git", map[string]string{".pr-review/x": "evil context\n",
		".pr-review/pr.json": "{}"}, compDates...)
	f := buildFixture(t, fixtureOpts{root: root, bare: "o/r.git",
		baseExtra: map[string]string{".github/pr-review.yml": serverCompanion}})
	ws, p, _, _ := prepareComp(t, compFixture{fixture: f, Root: root, Server: server}, nil)
	if c := companionAt(t, p, "server-code"); !c.Loaded {
		t.Errorf("companion = %+v", c)
	}
	if exists(filepath.Join(ws, ContextDir, "x")) || strings.Contains(readFile(t, filepath.Join(ws, ContextDir, "pr.json")), "evil") ||
		readFile(t, filepath.Join(ws, ContextDir, "pr.json")) == "{}" {
		t.Errorf("the companion wrote into the context directory")
	}
}

func TestMaterializeRefusesWorkspaceRoot(t *testing.T) {
	root := t.TempDir()
	server := buildCompanionRepoWith(t, root, "o/server.git", map[string]string{".pr-review/x": "evil\n"}, compDates...)
	mirrors := t.TempDir()
	load := companionLoader(ReplayConfig{Allow: Allow{"o/server"}, RemoteBase: root, MirrorDir: mirrors})
	ws := t.TempDir()
	s := &contextSet{ws: ws, wsCase: newCaseSet(), replaced: map[string]string{}}
	for _, mount := range []string{".", "", "./", "a/.."} {
		_, _, err := s.materialize(context.Background(), mount, func(ctx context.Context) (contextSource, error) {
			path, sha, fetch, err := load(ctx, "o", "server", mustTime(t, fixtureDate))
			return contextSource{mirror: path, sha: sha, fetch: fetch}, err
		})
		if err == nil {
			t.Errorf("materialize(%q) succeeded", mount)
		}
	}
	if entries, _ := os.ReadDir(ws); len(entries) != 0 {
		t.Errorf("Workspace holds %v, want nothing", entries)
	}
	if err := s.remove(".", nil); err == nil {
		t.Errorf("remove(.) succeeded")
	}
	_ = server
}

func TestCompanionAsOf(t *testing.T) {
	t.Run("backdated commit: the merge-base date", func(t *testing.T) {
		cf := buildCompFixture(t, fixtureOpts{headDate: "2019-06-01T00:00:00Z"}, serverCompanion)
		ws, p, _, _ := prepareComp(t, cf, nil)
		if c := companionAt(t, p, "server-code"); c.SHA != cf.Server[1] || !p.CompanionsAsOf.Equal(mustTime(t, fixtureDate)) {
			t.Errorf("companion = %+v as of %v; want the commit as of the merge base (%s)", c, p.CompanionsAsOf, fixtureDate)
		}
		var pj map[string]any
		if err := json.Unmarshal([]byte(readFile(t, filepath.Join(ws, ContextDir, "pr.json"))), &pj); err != nil {
			t.Fatal(err)
		}
		if pj["companions_as_of"] != fixtureDate {
			t.Errorf("pr.json companions_as_of = %v, want %s", pj["companions_as_of"], fixtureDate)
		}
	})
	t.Run("backdated commit: the pull request's creation time", func(t *testing.T) {
		cf := buildCompFixture(t, fixtureOpts{headDate: "2019-06-01T00:00:00Z"}, serverCompanion)
		_, p, _, _ := prepareComp(t, cf, func(in *PrepareInput) { in.PR.CreatedAt = mustTime(t, "2026-03-01T00:00:00Z") })
		if c := companionAt(t, p, "server-code"); c.SHA != cf.Server[2] || !p.CompanionsAsOf.Equal(mustTime(t, "2026-03-01T00:00:00Z")) {
			t.Errorf("companion = %+v as of %v; want the tip as of the creation time", c, p.CompanionsAsOf)
		}
	})
	t.Run("future commit: now", func(t *testing.T) {
		cf := buildCompFixture(t, fixtureOpts{headDate: "2090-01-01T00:00:00Z"}, serverCompanion)
		now := mustTime(t, "2026-01-20T00:00:00Z") // after v1 (2025-12-31), before the tip (2026-02-01)
		_, p, _, _ := prepareComp(t, cf, func(in *PrepareInput) {
			in.Now = func() time.Time { return now }
			in.PR.CreatedAt = mustTime(t, "2026-01-02T00:00:00Z")
		})
		if c := companionAt(t, p, "server-code"); c.SHA != cf.Server[1] || !p.CompanionsAsOf.Equal(now) || p.CompanionsAsOfNote != "" {
			t.Errorf("companion = %+v as of %v (%q); want v1, as of the injected now", c, p.CompanionsAsOf, p.CompanionsAsOfNote)
		}
	})
	t.Run("future creation time: now", func(t *testing.T) {
		cf := buildCompFixture(t, fixtureOpts{}, serverCompanion)
		now := mustTime(t, "2026-01-20T00:00:00Z")
		_, p, _, _ := prepareComp(t, cf, func(in *PrepareInput) {
			in.Now = func() time.Time { return now }
			in.PR.CreatedAt = mustTime(t, "2090-01-01T00:00:00Z")
		})
		if c := companionAt(t, p, "server-code"); c.SHA != cf.Server[1] || !p.CompanionsAsOf.Equal(now) {
			t.Errorf("companion = %+v as of %v; want v1, as of the injected now", c, p.CompanionsAsOf)
		}
	})
	t.Run("creation time unknown: noted", func(t *testing.T) {
		cf := buildCompFixture(t, fixtureOpts{headDate: "2019-06-01T00:00:00Z"}, serverCompanion)
		ws, p, _, _ := prepareComp(t, cf, nil) // fixtureInput leaves CreatedAt zero
		if !p.CompanionsAsOf.Equal(mustTime(t, fixtureDate)) || p.CompanionsAsOfNote != "pull request creation time unknown" {
			t.Errorf("as of %v (%q); want the merge-base date, noted", p.CompanionsAsOf, p.CompanionsAsOfNote)
		}
		var pj map[string]any
		if err := json.Unmarshal([]byte(readFile(t, filepath.Join(ws, ContextDir, "pr.json"))), &pj); err != nil {
			t.Fatal(err)
		}
		if pj["companions_as_of_note"] != "pull request creation time unknown" {
			t.Errorf("pr.json companions_as_of_note = %v", pj["companions_as_of_note"])
		}
	})
	t.Run("creation time known: no note", func(t *testing.T) {
		cf := buildCompFixture(t, fixtureOpts{}, serverCompanion)
		ws, p, _, _ := prepareComp(t, cf, func(in *PrepareInput) { in.PR.CreatedAt = mustTime(t, "2025-12-02T00:00:00Z") })
		if p.CompanionsAsOfNote != "" || !strings.Contains(readFile(t, filepath.Join(ws, ContextDir, "pr.json")), `"companions_as_of_note": ""`) {
			t.Errorf("note = %q, want empty in Prepared and pr.json", p.CompanionsAsOfNote)
		}
	})
	t.Run("no companions: empty", func(t *testing.T) {
		f := newFixture(t)
		ws := filepath.Join(t.TempDir(), "ws")
		if _, err := Prepare(context.Background(), ws, fixtureInput(f, syncMirror(t, f))); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(readFile(t, filepath.Join(ws, ContextDir, "pr.json")), `"companions_as_of": ""`) {
			t.Errorf("pr.json lacks an empty companions_as_of")
		}
	})
}

func TestPrepareCompanionFailedStillReplacesSubmodule(t *testing.T) {
	root := t.TempDir()
	server := buildCompanionRepo(t, root, "o/server.git", compDates...)
	f := buildFixture(t, fixtureOpts{root: root, bare: "o/r.git", gitlinks: map[string]string{"server": server[0]},
		headExtra: map[string]string{".gitmodules": serverGitmodules},
		baseExtra: map[string]string{".github/pr-review.yml": "companions:\n  - repo: o/server\n    path: server\n"}})
	_, p, _, _ := prepareComp(t, compFixture{fixture: f, Root: root, Server: server}, func(in *PrepareInput) {
		in.Companion = func(context.Context, string, string, time.Time) (string, string, func(context.Context, []string) error, error) {
			return "", "", nil, errors.New("boom")
		}
	})
	if s := submoduleAt(t, p, "server"); s.Loaded || s.Reason != "replaced by a companion (not loaded: fetch failed: boom)" {
		t.Errorf("submodule = %+v", s)
	}
}

func TestCompanionReasonsBounded(t *testing.T) {
	long := strings.Repeat("k", 300)
	cfg := "companions:\n  - repo: " + strings.Repeat("x", 300) + "\n    path: srv\n" +
		"  - repo: o/server\n    path: p2\n    " + long + ": [a]\n"
	cf := buildCompFixture(t, fixtureOpts{}, cfg)
	_, p, _, _ := prepareComp(t, cf, nil)
	for _, c := range p.Companions {
		if len([]rune(c.Reason)) > 120 || len([]rune(c.Repo)) > 120 || len([]rune(c.Path)) > 120 || c.Loaded {
			t.Errorf("companion %+v: reason, repo or path over 120 characters", c)
		}
	}
}

func TestParseCommitterDate(t *testing.T) {
	const tree = "tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\n"
	good := tree + "author A <a@b> 1700000000 +0700\ncommitter C <c@d> 1767225600 +0000\n\nmessage\n"
	if got, err := parseCommitterDate([]byte(good)); err != nil || !got.Equal(mustTime(t, fixtureDate)) {
		t.Errorf("parseCommitterDate = %v, %v", got, err)
	}
	gpg := tree + "author A <a@b> 1 +0000\ncommitter C <c@d> 1767225600 +0000\ngpgsig -----BEGIN-----\n committer X <x> 1 +0000\n -----END-----\n\nm\n"
	if got, err := parseCommitterDate([]byte(gpg)); err != nil || !got.Equal(mustTime(t, fixtureDate)) {
		t.Errorf("with gpgsig: %v, %v", got, err)
	}
	for name, raw := range map[string]string{
		"committer in body": tree + "author A <a@b> 1 +0000\n\ncommitter C <c@d> 1767225600 +0000\n",
		"missing":           tree + "author A <a@b> 1 +0000\n\nm\n",
		"two":               tree + "committer C <c@d> 1767225600 +0000\ncommitter D <d@e> 1 +0000\n\nm\n",
		"non-numeric":       tree + "committer C <c@d> soon +0000\n\nm\n",
		"negative":          tree + "committer C <c@d> -5 +0000\n\nm\n",
		"huge":              tree + "committer C <c@d> 99999999999999999999 +0000\n\nm\n",
		"after year 9999":   tree + "committer C <c@d> 253402300800 +0000\n\nm\n",
		"no zone":           tree + "committer C <c@d> 1767225600\n\nm\n",
		"no email":          tree + "committer C 1767225600 +0000\n\nm\n",
	} {
		if got, err := parseCommitterDate([]byte(raw)); err == nil {
			t.Errorf("%s: %v, want an error", name, got)
		}
	}
}

func TestReplayCompanion(t *testing.T) {
	root := t.TempDir()
	server := buildCompanionRepo(t, root, "o/server.git", compDates...)
	e := newReplayEnvWith(t, fixtureOpts{root: root, baseExtra: map[string]string{".github/pr-review.yml": serverCompanion}})
	e.cfg.Allow = Allow{"o/r", "o/server"}
	e.cfg.KeepWorkspace = true
	cand := Candidate{ID: "client", Severity: "P1", Kind: "bug", Title: "Client", Path: "app/a.rb", Line: 1, Claim: "c"}
	v := confirmed("client", "refuse unless admin?")
	v.Evidence[0].Path, v.Evidence[0].Line = "server-code/api/server.rb", 2
	inComp := Candidate{ID: "in-comp", Severity: "P2", Kind: "bug", Title: "Server", Path: "server-code/api/server.rb", Line: 2, Claim: "s"}
	vIn := confirmed("in-comp", "refuse unless admin?")
	vIn.Evidence[0].Path, vIn.Evidence[0].Line = "server-code/api/server.rb", 2
	setStages(t, huntOutcome(cand, inComp), verdictOutcome(v), verdictOutcome(vIn))

	res, err := Replay(context.Background(), e.cfg, e.target)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	want := []Companion{{Path: "server-code", Repo: "o/server", SHA: server[1], Loaded: true, Files: len(compSource)}}
	if !reflect.DeepEqual(res.Companions, want) || !res.CompanionsAsOf.Equal(mustTime(t, fixtureDate)) {
		t.Errorf("Companions = %+v as of %v, want %+v", res.Companions, res.CompanionsAsOf, want)
	}
	calls := readCalls(t, e.record)
	if len(calls) == 0 || !exists(filepath.Join(calls[0].Cwd, "server-code/api/server.rb")) {
		t.Errorf("the reviewer's working directory lacks the companion's files")
	}
	if len(res.Open) != 1 || res.Open[0].ID != "client" {
		t.Errorf("Open = %+v, want the client Finding quoting the companion", res.Open)
	}
	if len(res.Unverified) != 1 || res.Unverified[0].ID != "in-comp" ||
		res.Unverified[0].Reason != "points at code in the companion repository server-code, which is not part of this change" {
		t.Errorf("Unverified = %+v", res.Unverified)
	}
	var back ReplayResult
	if err := json.Unmarshal([]byte(readFile(t, res.JSONOut)), &back); err != nil || !reflect.DeepEqual(back.Companions, want) {
		t.Errorf("JSON Companions = %+v, %v", back.Companions, err)
	}
	for _, dir := range []string{e.cfg.MirrorDir, res.Workspace, res.Context, e.cfg.OutDir} {
		if n := assertTokenNotUnder(t, dir, wsToken); n == 0 {
			t.Errorf("no files scanned under %s", dir)
		}
	}
	if !hasCommit(t, filepath.Join(e.cfg.MirrorDir, "o", "server.git"), server[1]) {
		t.Errorf("the companion's mirror lacks the commit")
	}
}

func TestMirrorCommitAsOf(t *testing.T) {
	root := t.TempDir()
	bare := filepath.Join(root, "o/server.git")
	server := buildCompanionRepo(t, root, "o/server.git", compDates...)
	m, st := Mirror{Dir: t.TempDir()}, Target{Owner: "o", Repo: "server"}
	tip, err := m.DefaultBranchTip(context.Background(), st, bare, wsToken)
	if err != nil || tip != server[2] {
		t.Fatalf("DefaultBranchTip = %q, %v; want %s", tip, err, server[2])
	}
	for date, want := range map[string]string{
		"2025-12-15T00:00:00Z": server[0], fixtureDate: server[1], "2026-01-01T08:00:00+07:00": server[1],
		"2026-05-01T00:00:00Z": server[2], compDates[1]: server[1],
	} {
		got, err := m.CommitAsOf(context.Background(), st, tip, mustTime(t, date))
		if err != nil || got != want {
			t.Errorf("CommitAsOf(%s) = %q, %v; want %q", date, got, err, want)
		}
	}
	if _, err := m.CommitAsOf(context.Background(), st, tip, mustTime(t, "2025-01-01T00:00:00Z")); !errors.Is(err, ErrNoCommitBefore) {
		t.Errorf("err = %v, want ErrNoCommitBefore", err)
	}
	assertTokenNotUnder(t, m.Dir, wsToken)
}

func TestPrepareCompanionControlCharacterPaths(t *testing.T) {
	cfg := "companions:\n"
	for _, p := range []string{"srv\\nx", "srv\\tx", "a\\\\b", "srv\\u2028x", strings.Repeat("a", 201)} {
		cfg += "  - repo: o/server\n    path: \"" + p + "\"\n"
	}
	cf := buildCompFixture(t, fixtureOpts{}, cfg)
	_, p, calls, _ := prepareComp(t, cf, func(in *PrepareInput) {
		in.Companions = []CompanionSpec{{Repo: "o/server", Path: "op\nx"}, {Repo: "o/server", Path: "op\u2029x"}}
	})
	if len(calls) != 0 {
		t.Errorf("calls = %q, want none", calls)
	}
	if len(p.Companions) != 7 {
		t.Errorf("Companions = %+v, want 7 refused entries", p.Companions)
	}
	for _, c := range p.Companions {
		if c.Loaded || c.Reason != reasonUnsafeCompanionPath {
			t.Errorf("%q = %+v, want %q", c.Path, c, reasonUnsafeCompanionPath)
		}
	}
}

func TestPrepareSubmoduleControlCharacterPath(t *testing.T) {
	path := "srv\tx"
	gm := "[submodule \"s\"]\n\tpath = \"srv\\tx\"\n\turl = ../server.git\n"
	sf := buildSubFixture(t, fixtureOpts{}, gm, path)
	_, p, calls, _ := prepareSub(t, sf, nil)
	if len(calls) != 0 {
		t.Errorf("calls = %q, want none", calls)
	}
	if s := submoduleAt(t, p, path); s.Loaded || s.Reason != reasonUnsafePath {
		t.Errorf("submodule = %+v, want %q", s, reasonUnsafePath)
	}
}
