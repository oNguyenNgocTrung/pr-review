package main

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

func TestRunNamesThePullRequest(t *testing.T) {
	clearEnv(t)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("CLAUDE_BIN", testutil.FakeClaude(t))
	var asked []string
	fakeGitHub(t, filepath.Join(t.TempDir(), "none"), func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		http.NotFound(w, r)
	})
	const url = "https://github.com/acme/app/pull/12"
	for _, args := range [][]string{
		{url},
		{url + "/"},
		{url + "/files"},
		{url + "/files?diff=split#discussion_r1"},
		{url + "?diff=split"},
		{url + "#discussion_r1"},
		{url, "-observe"},
		{"-observe", url},
		{"-observe", url, "-keep"},
		{"-repo", "acme/app", "-pr", "12"},
		{url, "-repo", "acme/app", "-pr", "12"},
		{"-repo", "Acme/App", url},
	} {
		asked = nil
		code, out := command(append([]string{"run"}, args...)...)
		if code != 1 || !slices.Equal(asked, []string{"/repos/acme/app/pulls/12"}) {
			t.Errorf("%q: code %d, asked GitHub for %q; want pull request 12 of acme/app only:\n%s", args, code, asked, out)
		}
	}
}

// A flag after the URL has its effect, not only its syntax accepted.
func TestRunReadsFlagsAfterTheURL(t *testing.T) {
	clearEnv(t)
	noGitHub(t)
	for _, c := range []struct {
		args []string
		msg  string
	}{
		{[]string{"-round", "0"}, "-round must be positive"},
		{[]string{"-post", "-round", "2"}, "leave out -round"},
		{[]string{"-nonsense"}, "flag provided but not defined: -nonsense"},
	} {
		code, out := command(append([]string{"run", "https://github.com/acme/app/pull/12"}, c.args...)...)
		if code != 1 || !strings.Contains(out, c.msg) {
			t.Errorf("%q: code %d, want 1 and %q:\n%s", c.args, code, c.msg, out)
		}
	}
}

func TestRunRefusesABadPullRequest(t *testing.T) {
	clearEnv(t)
	noGitHub(t)
	const url, notPR = "https://github.com/acme/app/pull/12", "is not a pull request URL"
	for _, c := range []struct {
		args []string
		msg  string
	}{
		{nil, "name the pull request"},
		{[]string{"https://gitlab.com/acme/app/pull/12"}, "only github.com"},
		{[]string{"https://github.com.example.com/acme/app/pull/12"}, "only github.com"},
		{[]string{"https://github.com@example.com/acme/app/pull/12"}, "only github.com"},
		{[]string{"https://github.com"}, notPR},
		{[]string{"https://github.com/acme/app"}, notPR},
		{[]string{"https://github.com/acme/app/issues/12"}, notPR},
		{[]string{"https://github.com/acme/app/pull"}, notPR},
		{[]string{"https://github.com/acme/app/pull/0"}, notPR},
		{[]string{"https://github.com/acme/app/pull/12x"}, notPR},
		{[]string{"https://github.com/acme/../pull/12"}, notPR},
		{[]string{"https://github.com/acme%2Fapp/x/pull/12"}, notPR},
		{[]string{"ftp://github.com/acme/app/pull/12"}, notPR},
		{[]string{"acme/app"}, notPR},
		{[]string{"-repo", "acme/app", "-pr", "12", "extra"}, notPR},
		{[]string{url, url}, "one pull request"},
		{[]string{url, "-repo", "acme/api"}, "-repo acme/api"},
		{[]string{"-pr", "13", url}, "-pr 13"},
		{[]string{"-pr", "0", url}, "-pr 0"},
		{[]string{"-repo", "acme/app"}, "-pr and -round must be positive"},
	} {
		code, out := command(append([]string{"run"}, c.args...)...)
		if code != 1 || !strings.Contains(out, "error: ") || !strings.Contains(strings.SplitN(out, "\n", 2)[0], c.msg) {
			t.Errorf("%q: code %d, want 1 and %q:\n%s", c.args, code, c.msg, out)
		}
	}
}
