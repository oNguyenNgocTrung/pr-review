package main

import (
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
	commands := [][]string{{"run", "https://github.com/acme/app/pull/12"}, {"cases", "-repo", "acme/app"}}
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
		for _, args := range [][]string{{"run", "https://github.com/acme/app/pull/12"}, {"cases", "-repo", "acme/app"}} {
			code, out := command(args...)
			if code != 1 || strings.Count(out, "error:") != 1 || !strings.Contains(out, "GH_TOKEN") || !strings.Contains(out, "gh auth login") {
				t.Errorf("%s, %s: code %d, want one error naming GH_TOKEN and gh auth login:\n%s", name, args[0], code, out)
			}
		}
	}
}
