package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

// ghFirst puts a fake gh with this script body first on PATH.
func ghFirst(t *testing.T, body string) {
	t.Helper()
	t.Setenv("PATH", filepath.Dir(script(t, "gh", body))+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Both commands that call GitHub use GH_TOKEN, then the gh login.
func TestTokenSources(t *testing.T) {
	clearEnv(t)
	t.Setenv("CLAUDE_BIN", testutil.FakeClaude(t))
	var auth []string
	fakeGitHub(t, filepath.Join(t.TempDir(), "none"), func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		http.NotFound(w, r)
	})
	// Answers as gh does: a GH_TOKEN it is given wins over its login.
	const loggedIn = `[ "$1 $2" = "auth token" ] || exit 9
[ -n "${GH_TOKEN+set}" ] && { echo "$GH_TOKEN"; exit 0; }
printf '  from-gh\n\n'`
	commands := [][]string{{"run", prURL}, {"cases", "-repo", "acme/app", "-bot", "review-bot[bot]"}}
	for _, c := range []struct{ env, gh, want string }{
		{"from-env", loggedIn, "from-env"},
		{" from-env\n", "exit 1", "from-env"},
		{"", loggedIn, "from-gh"},
		{" \t", loggedIn, "from-gh"},
	} {
		t.Setenv("GH_TOKEN", c.env)
		ghFirst(t, c.gh)
		for _, args := range commands {
			auth = nil
			if _, out := command(args...); !slices.Equal(auth, []string{"Bearer " + c.want}) {
				t.Errorf("GH_TOKEN=%q, %s: authorization %q, want one request with %s:\n%s", c.env, args[0], auth, c.want, out)
			}
		}
	}
}

// A token gh printed is used although something gh started outlives it and
// still holds its output.
func TestTokenOfAGhWhoseOutputStaysOpen(t *testing.T) {
	clearEnv(t)
	t.Setenv("GH_TOKEN", "")
	ghFirst(t, "echo from-gh\nsleep 5 &\nexit 0")
	if token, source, err := githubToken(context.Background()); token != "from-gh" || source != fromGHLogin || err != nil {
		t.Errorf("token %q from %q, %v; want that of the gh login", token, source, err)
	}
	// The exit code still counts.
	ghFirst(t, "echo from-gh\nsleep 5 &\nexit 1")
	if token, _, err := githubToken(context.Background()); err == nil {
		t.Errorf("gh failed, and its output %q was used", token)
	}
}

// The texts of run that scripts and people know.
func TestRunTextsOfWhatIsMissing(t *testing.T) {
	clearEnv(t)
	noGitHub(t)
	t.Setenv("CLAUDE_BIN", testutil.FakeClaude(t))
	t.Setenv("GH_TOKEN", "")
	ghFirst(t, "exit 1")
	const token = "error: no GitHub token: GH_TOKEN is not set and gh auth token gave none; set GH_TOKEN, or install the GitHub CLI (https://cli.github.com) and run gh auth login\n"
	if _, out := command("run", prURL); out != token {
		t.Errorf("no token: %q, want %q", out, token)
	}
	ghFirst(t, "exit 1")
	t.Setenv("PATH", filepath.Dir(script(t, "git", "echo git version 2.44.9")))
	const git = "error: git 2.44 is too old: install git 2.45 or later (https://git-scm.com/downloads)\n"
	if _, out := command("run", prURL); out != git {
		t.Errorf("old git: %q, want %q", out, git)
	}
	t.Setenv("HOME", "")
	const home = "error: no home directory to keep files in ($HOME is not defined); set HOME, or all of -out, -work and -mirror\n"
	if _, out := command("run", prURL); out != home {
		t.Errorf("no home: %q, want %q", out, home)
	}
	if _, out := command("cases", "extra"); !strings.HasPrefix(out, "error: -repo must be owner/repo\n") {
		t.Errorf("cases extra: %q", out)
	}
	if _, out := command("cases", "-repo", "acme/app", "-bot", "b", "extra"); !strings.HasPrefix(out, "error: -repo must be owner/repo\n") {
		t.Errorf("cases with an extra argument: %q", out)
	}
}

func TestNoToken(t *testing.T) {
	clearEnv(t)
	t.Setenv("CLAUDE_BIN", testutil.FakeClaude(t))
	t.Setenv("GH_TOKEN", " ")
	noGitHub(t)
	for name, gh := range map[string]string{
		"not logged in": "echo 'no oauth token found' >&2; exit 1",
		"empty answer":  "echo",
		"no gh":         "",
	} {
		if gh != "" {
			ghFirst(t, gh)
		} else {
			t.Setenv("PATH", pathWith(t, "git"))
		}
		for _, args := range [][]string{{"run", prURL}, {"cases", "-repo", "acme/app", "-bot", "review-bot[bot]"}} {
			code, out := command(args...)
			if code != 1 || strings.Count(out, "error:") != 1 || !strings.Contains(out, "GH_TOKEN") || !strings.Contains(out, "gh auth login") {
				t.Errorf("%s, %s: code %d, want one error naming GH_TOKEN and gh auth login:\n%s", name, args[0], code, out)
			}
		}
	}
}
