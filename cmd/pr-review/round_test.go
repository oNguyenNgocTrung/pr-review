package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

// bareRepo makes <base>/<name>.git with two commits, the second changing
// app/a.rb, and returns both commits.
func bareRepo(t *testing.T, base, name string) (first, second string) {
	t.Helper()
	src := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", src, "-c", "user.name=t", "-c", "user.email=t@example.com",
			"-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			// One date for all: a companion is read as of the reviewed commit's.
			"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(content string) string {
		if err := os.MkdirAll(filepath.Join(src, "app"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "app", "a.rb"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "app/a.rb")
		git("commit", "-qm", "change")
		return git("rev-parse", "HEAD")
	}
	git("init", "-q", "-b", "main")
	first, second = commit("puts 1\n"), commit("puts 2\n")
	bare := filepath.Join(base, name+".git")
	git("clone", "-q", "--bare", src, bare)
	for _, k := range []string{"uploadpack.allowFilter", "uploadpack.allowAnySHA1InWant"} {
		if out, err := exec.Command("git", "-C", bare, "config", k, "true").CombinedOutput(); err != nil {
			t.Fatalf("git config: %v: %s", err, out)
		}
	}
	return first, second
}

// TestRunWithBuiltinPrompts runs a whole Round through the command, with a
// fake GitHub, local repositories and a fake claude, from a directory that
// holds no prompts. PR_REVIEW_REPOS unset, a companion is refused; listed, it
// is loaded. PR_REVIEW_PROMPTS_DIR replaces the built-in prompts.
func TestRunWithBuiltinPrompts(t *testing.T) {
	record := reviewable(t).record
	t.Setenv("GH_TOKEN", "tok-under-test")

	// runs the command and returns its output and the call it made to claude.
	round := func() (string, testutil.Call) {
		t.Helper()
		if err := os.RemoveAll(record + ".calls"); err != nil {
			t.Fatal(err)
		}
		code, out := command("run", "-repo", "acme/app", "-pr", "7", "-companion", "acme/api:api")
		if code != 0 {
			t.Fatalf("code %d:\n%s", code, out)
		}
		calls := testutil.ReadCalls(t, record)
		if len(calls) != 1 {
			t.Fatalf("%d calls to claude, want the hunt only", len(calls))
		}
		return out, calls[0]
	}
	systemPrompt := func(c testutil.Call) string {
		return c.Args[slices.Index(c.Args, "--append-system-prompt")+1]
	}

	out, call := round()
	if sys := systemPrompt(call); !strings.HasPrefix(sys, "You are the first stage of a pull request review.") ||
		!strings.Contains(sys, "Lessons from past misses") {
		t.Errorf("system prompt is not the built-in one: %.200q", sys)
	}
	if strings.Contains(strings.Join(append(call.Args, call.Env...), "\n"), "tok-under-test") {
		t.Error("the token reached the claude process")
	}
	if !strings.Contains(out, `companion "api" not loaded: "repository not allowed"`) {
		t.Errorf("a companion outside PR_REVIEW_REPOS was not refused:\n%s", out)
	}

	t.Setenv("PR_REVIEW_REPOS", "acme/api")
	dir := t.TempDir()
	for name, text := range map[string]string{"SKILL.md": "---\nmax-budget: 1\n---\nMy hunt.\n", "verify.md": "v", "recheck.md": "r"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PR_REVIEW_PROMPTS_DIR", dir)
	out, call = round()
	if sys := systemPrompt(call); sys != "My hunt.\n" {
		t.Errorf("system prompt = %.200q, want the one of PR_REVIEW_PROMPTS_DIR", sys)
	}
	if !strings.Contains(out, `companion "api" acme/api@`) {
		t.Errorf("the companion on PR_REVIEW_REPOS was not loaded:\n%s", out)
	}
}

// pullRequest7 is what reviewable sets up.
type pullRequest7 struct {
	record  string // of the calls to claude, see testutil.ReadCalls
	mayPost bool   // else a request that only -post makes fails the test
	posted  []string
}

// reviewable makes pull request 7 of acme/app ready to review: a fake GitHub,
// local remotes of acme/app and acme/api, a fake claude whose hunt finds
// nothing and writes in Vietnamese, a HOME of its own and an empty working
// directory.
func reviewable(t *testing.T) *pullRequest7 {
	t.Helper()
	clearEnv(t)
	f := &pullRequest7{}
	remotes := t.TempDir()
	base, head := bareRepo(t, remotes, "acme/app")
	bareRepo(t, remotes, "acme/api")
	fakeGitHub(t, remotes, func(w http.ResponseWriter, r *http.Request) {
		const pull = "/repos/acme/app/pulls/7"
		var v any
		switch what := r.Method + " " + r.URL.Path; {
		case what == "GET "+pull:
			v = map[string]any{"number": 7, "state": "open", "title": "T",
				"base": map[string]any{"ref": "main", "sha": base}, "head": map[string]any{"sha": head}}
		case f.mayPost && what == "GET /user":
			v = map[string]any{"login": "me"}
		case f.mayPost && what == "GET "+pull+"/reviews":
			v = []any{}
		case f.mayPost && what == "POST "+pull+"/reviews":
			var b struct{ Body string }
			json.NewDecoder(r.Body).Decode(&b)
			f.posted = append(f.posted, b.Body)
			v = map[string]any{"id": 5, "html_url": "https://github.com/acme/app/pull/7#r5"}
		default:
			t.Errorf("unexpected request %s", what)
		}
		json.NewEncoder(w).Encode(v)
	})

	outcome := filepath.Join(t.TempDir(), "outcome.json")
	if err := os.WriteFile(outcome, []byte(`{"status":"success","summary":"done","data":
		{"language":"Vietnamese","summary":"Prints 2.","diagram":"","candidates":[],"pre_existing":[]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var bin string
	bin, f.record = testutil.FakeClaudeRecording(t)
	t.Setenv("FAKECLAUDE_OUTCOME_FILE", outcome)
	t.Setenv("CLAUDE_BIN", bin)
	t.Setenv("PR_REVIEW_MIN_FREE_MB", "1")
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	return f
}

func TestRunRefusesImpossibleRepo(t *testing.T) {
	clearEnv(t)
	t.Setenv("GH_TOKEN", "")
	for _, repo := range []string{"", "app", "acme/", "/app", "acme/app/x", "acme/*", "acme/..", "a_b/app", "acme/app#1"} {
		for _, args := range [][]string{{"run", "-pr", "1"}, {"cases"}} {
			var out bytes.Buffer
			code := run(context.Background(), append(args, "-repo", repo), &out, &out)
			if code != 1 || !strings.Contains(out.String(), "-repo must be owner/repo") {
				t.Errorf("%v -repo %q: code %d, %s", args, repo, code, out.String())
			}
		}
	}
}
