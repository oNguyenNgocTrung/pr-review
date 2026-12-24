package main

import (
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

// Each kind of build that is not a release is told what to run for its kind.
func TestUpdateRefusesABuildThatIsNoRelease(t *testing.T) {
	clearEnv(t)
	old := readBuildInfo
	t.Cleanup(func() { readBuildInfo = old })
	const fromModule = "go install github.com/oNguyenNgocTrung/pr-review/cmd/pr-review@latest"
	const fromClone = "./install.sh --from-source"
	vcs := []debug.BuildSetting{{Key: "vcs", Value: "git"}}
	for name, c := range map[string]struct {
		main           debug.Module
		settings       []debug.BuildSetting
		version        string
		want, dontWant string
	}{
		"go install module@version": {debug.Module{Version: "v0.1.0"}, nil, "v0.1.0", fromModule, fromClone},
		"a clone":                   {debug.Module{Version: "v0.1.1-0.20260101000000-abcdefabcdef"}, vcs, "dev", fromClone, "go install"},
		"a clone, without git":      {debug.Module{Version: "(devel)"}, nil, "dev", fromClone, "go install"},
	} {
		readBuildInfo = func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Path: "github.com/oNguyenNgocTrung/pr-review/cmd/pr-review", Main: c.main, Settings: c.settings}, true
		}
		if _, out := command("version"); out != c.version+"\n" {
			t.Errorf("%s: version %q, want %s", name, out, c.version)
		}
		for _, args := range [][]string{{"update"}, {"update", "-check"}} {
			code, stdout, stderr := streams(args...)
			if code != 1 || stdout != "" || !strings.Contains(stderr, "("+c.version+") is not a release") ||
				!strings.Contains(stderr, c.want) || strings.Contains(stderr, c.dontWant) {
				t.Errorf("%s, %q: code %d, want 1 and %q:\n%s", name, args, code, c.want, stderr)
			}
		}
	}
}

// Only doctor and update look for a newer release: a Round never does.
func TestRunLooksForNoRelease(t *testing.T) {
	f := reviewable(t)
	f.mayPost = true
	t.Setenv("GH_TOKEN", "tok")
	version = "v0.1.0"
	t.Cleanup(func() { version = "" })
	asked := make(chan string, 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r.URL.Path
		w.Write([]byte("v0.2.0\n"))
	}))
	defer srv.Close()
	t.Setenv("PR_REVIEW_DOWNLOAD_BASE", srv.URL)
	for _, args := range [][]string{{"run", pr7URL}, {"run", "-post", pr7URL}} {
		if code, out := command(args...); code != 0 || strings.Contains(out, "v0.2.0") {
			t.Errorf("%q: code %d:\n%s", args, code, out)
		}
	}
	if len(testutil.ReadCalls(t, f.record)) == 0 {
		t.Error("no Round ran")
	}
	if len(asked) != 0 {
		t.Errorf("run asked for %s", <-asked)
	}
	// The server does see who asks.
	command("update", "-check")
	if len(asked) != 1 {
		t.Errorf("update -check made %d requests, want 1", len(asked))
	}
}
