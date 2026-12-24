package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

func TestRunNeedsClaude(t *testing.T) {
	clearEnv(t)
	noGitHub(t)
	t.Setenv("GH_TOKEN", "tok")
	notExecutable := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(notExecutable, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathWith(t, "git"))
	for _, bin := range []string{"", "my-claude", "/nonexistent/claude", notExecutable} {
		t.Setenv("CLAUDE_BIN", bin)
		name := bin
		if name == "" {
			name = "claude"
		}
		code, out := command("run", prURL)
		if code != 1 || !strings.Contains(out, `"`+name+`"`) || !strings.Contains(out, "install Claude Code") || !strings.Contains(out, "CLAUDE_BIN") {
			t.Errorf("CLAUDE_BIN=%q: code %d, want 1 and what to install:\n%s", bin, code, out)
		}
	}
}

func TestRunNeedsGit(t *testing.T) {
	clearEnv(t)
	noGitHub(t)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("CLAUDE_BIN", testutil.FakeClaude(t))
	for name, c := range map[string]struct{ path, msg string }{
		"missing":    {t.TempDir(), "git is not installed"},
		"old":        {filepath.Dir(script(t, "git", "echo git version 2.44.9")), "git 2.44 is too old"},
		"older":      {filepath.Dir(script(t, "git", "echo git version 1.99.0")), "git 1.99 is too old"},
		"broken":     {filepath.Dir(script(t, "git", "exit 1")), "git version failed"},
		"unreadable": {filepath.Dir(script(t, "git", "echo hello")), `git version printed "hello"`},
	} {
		t.Setenv("PATH", c.path)
		code, out := command("run", prURL)
		if code != 1 || !strings.Contains(out, c.msg) || !strings.Contains(out, "install git 2.45 or later") {
			t.Errorf("%s: code %d, want 1, %q and what to install:\n%s", name, code, c.msg, out)
		}
	}
}

// The versions run accepts get past the check, to the missing token.
func TestRunAcceptsNewEnoughGit(t *testing.T) {
	clearEnv(t)
	noGitHub(t)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("CLAUDE_BIN", testutil.FakeClaude(t))
	for _, v := range []string{"2.45.0", "2.54.0 (Apple Git-157)", "3.0.1"} {
		t.Setenv("PATH", filepath.Dir(script(t, "git", "echo 'git version "+v+"'")))
		if code, out := command("run", prURL); code != 1 || !strings.Contains(out, "error: no GitHub token") {
			t.Errorf("git %s: code %d, want the token to be what is missing:\n%s", v, code, out)
		}
	}
}

// Claude runs in the Workspace, so a relative CLAUDE_BIN is taken from where
// the command was started.
func TestRunRelativeClaude(t *testing.T) {
	record := reviewable(t).record
	t.Setenv("GH_TOKEN", "tok")
	t.Chdir(filepath.Dir(os.Getenv("CLAUDE_BIN")))
	t.Setenv("CLAUDE_BIN", "./claude")
	if code, out := command("run", "-repo", "acme/app", "-pr", "7"); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	if n := len(testutil.ReadCalls(t, record)); n != 1 {
		t.Errorf("%d calls to claude, want 1", n)
	}
}
