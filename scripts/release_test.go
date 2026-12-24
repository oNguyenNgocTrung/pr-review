package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A release is made from a version tag on main, and from nothing else.
func TestCheckReleaseTag(t *testing.T) {
	check, err := filepath.Abs("check-release-tag.sh")
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	run := func(name string, args ...string) (string, error) {
		cmd := exec.Command(name, args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := run("git", args...); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	commit := func(msg string) { t.Helper(); git("commit", "-q", "--allow-empty", "-m", msg) }
	git("init", "-q", "-b", "main")
	commit("one")
	commit("two")
	git("update-ref", "refs/remotes/origin/main", "main")

	for tag, ok := range map[string]bool{
		"v1.2.3": true, "v0.1.0": true, "v10.20.30": true, "v1.2.3-rc.1": true, "v1.2.3-beta": true,
		"": false, "v1": false, "v1.2": false, "1.2.3": false, "v1.2.3.4": false, "v1.2.3-": false, "v1.2.3rc1": false,
		"v1.2.3+build": false, "v1.2.x": false, "v01.2.3": false, "vnext": false, "v1.2.3-rc 1": false, "xv1.2.3": false, "v1.2.3\nv1.2.3": false,
	} {
		out, err := run("/bin/bash", check, tag)
		if (err == nil) != ok {
			t.Errorf("tag %q: %v, want ok %v: %s", tag, err, ok, out)
		}
	}
	git("checkout", "-q", "HEAD~1") // an older commit of main
	if out, err := run("/bin/bash", check, "v1.2.3"); err != nil {
		t.Errorf("an older commit of main: %v: %s", err, out)
	}
	git("checkout", "-q", "-b", "side")
	commit("not on main")
	if out, err := run("/bin/bash", check, "v1.2.3"); err == nil || !strings.Contains(out, "not on main") {
		t.Errorf("a commit off main: %v, %s", err, out)
	}
}
