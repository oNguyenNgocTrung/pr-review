package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// installVersion installs the release v on m.
func installVersion(t *testing.T, m *machine, v string) {
	t.Helper()
	env := m.env
	m.env = append(m.env[:len(m.env):len(m.env)], "PR_REVIEW_VERSION="+v)
	if code, out := m.install(t); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	m.env = env
}

// tool runs the installed pr-review.
func (m *machine) tool(t *testing.T, args ...string) (int, string) {
	t.Helper()
	return finish(t, m.command(m.target(), args...))
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndex(s, "\n")+1:]
}

func TestUpdate(t *testing.T) {
	m := newMachine(t)
	installVersion(t, m, "v1.0.0")

	code, out := m.tool(t, "update", "-check")
	if code != 0 || !strings.Contains(out, "v1.1.0 is out, you have v1.0.0") || !strings.Contains(out, "pr-review update") {
		t.Errorf("-check: code %d, want 0 and both versions:\n%s", code, out)
	}
	wantVersion(t, m.target(), "v1.0.0")

	if code, out = m.tool(t, "update"); code != 0 || lastLine(out) != "v1.0.0 -> v1.1.0" {
		t.Errorf("code %d, want 0 and the two versions last:\n%s", code, out)
	}
	if strings.Contains(out, "A Round can start") || strings.Contains(out, "not on your PATH") {
		t.Errorf("update went on to doctor or to PATH:\n%s", out)
	}
	wantVersion(t, m.target(), "v1.1.0")

	for _, args := range [][]string{{"update"}, {"update", "-check"}, {"update", "-version", "v1.1.0"}} {
		if code, out = m.tool(t, args...); code != 0 || !strings.Contains(out, "v1.1.0") || strings.Contains(out, "->") || strings.Contains(out, "is out") {
			t.Errorf("%q with the latest: code %d, want 0 and nothing to do:\n%s", args, code, out)
		}
	}

	if code, out = m.tool(t, "update", "-version", "v1.0.0"); code != 0 || lastLine(out) != "v1.1.0 -> v1.0.0" {
		t.Errorf("an older one: code %d:\n%s", code, out)
	}
	wantVersion(t, m.target(), "v1.0.0")
	m.wantFiles(t, installed)
}

// The variables of the installer name another target; update keeps to the
// binary that runs.
func TestUpdateIgnoresTheInstallersTarget(t *testing.T) {
	m := newMachine(t)
	installVersion(t, m, "v1.0.0")
	other := t.TempDir()
	m.env = append(m.env, "PR_REVIEW_BIN_DIR="+other, "PR_REVIEW_VERSION=v1.0.0")
	if code, out := m.tool(t, "update"); code != 0 {
		t.Errorf("code %d:\n%s", code, out)
	}
	wantVersion(t, m.target(), "v1.1.0")
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Errorf("it wrote %v in PR_REVIEW_BIN_DIR", entries)
	}
}

// The binary that runs says what to replace: no home folder is needed.
func TestUpdateWithoutHome(t *testing.T) {
	m := newMachine(t)
	installVersion(t, m, "v1.0.0")
	cmd := m.command(m.target(), "update")
	cmd.Env = slices.DeleteFunc(cmd.Env, func(kv string) bool { return strings.HasPrefix(kv, "HOME=") })
	if code, out := finish(t, cmd); code != 0 || lastLine(out) != "v1.0.0 -> v1.1.0" {
		t.Errorf("code %d, want 0 and the two versions last:\n%s", code, out)
	}
	wantVersion(t, m.target(), "v1.1.0")
	m.wantFiles(t, installed)
	// Without --replace the folder to install in comes from HOME.
	cmd = m.command("/bin/bash", script(t))
	cmd.Env = slices.DeleteFunc(cmd.Env, func(kv string) bool { return strings.HasPrefix(kv, "HOME=") })
	if code, out := finish(t, cmd); code != 1 || !strings.Contains(out, "HOME is not set") {
		t.Errorf("install without HOME: code %d, want 1:\n%s", code, out)
	}
}

func TestUpdateBehindALink(t *testing.T) {
	m := newMachine(t)
	installVersion(t, m, "v1.0.0")
	real := filepath.Join(m.home, "opt", "pr-review-1") // of any name
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(m.target(), real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, m.target()); err != nil {
		t.Fatal(err)
	}
	if code, out := m.tool(t, "update"); code != 0 {
		t.Errorf("code %d:\n%s", code, out)
	}
	if to, err := os.Readlink(m.target()); err != nil || to != real {
		t.Errorf("the link is now %q, %v", to, err)
	}
	wantVersion(t, real, "v1.1.0")
	m.wantFiles(t, installed, "opt/pr-review-1")
}

func TestUpdateFails(t *testing.T) {
	for name, c := range map[string]struct {
		change func(t *testing.T, m *machine)
		args   []string
		want   string
	}{
		"wrong checksum": {func(t *testing.T, m *machine) {
			spoiled(t, m, func(dir string) { write(t, filepath.Join(dir, archiveName), "x", 0o644) })
		}, nil, "does not have the published checksum"},
		"no bash":         {func(t *testing.T, m *machine) { m.lacks(t, "bash") }, nil, "bash"},
		"no curl":         {func(t *testing.T, m *machine) { m.lacks(t, "curl") }, nil, "curl"},
		"no such release": {func(*testing.T, *machine) {}, []string{"-version", "v9.9.9"}, "no release v9.9.9"},
		"not a tag":       {func(*testing.T, *machine) {}, []string{"-version", "latest"}, "-version must be"},
		"two wishes":      {func(*testing.T, *machine) {}, []string{"-check", "-version", "v1.1.0"}, "-check"},
		"no release yet": {func(t *testing.T, m *machine) {
			m.env = append(m.env, "PR_REVIEW_DOWNLOAD_BASE=file://"+t.TempDir())
		}, nil, "no release"},
		"not reachable":       {unreachable, nil, "127.0.0.1"},
		"check not reachable": {unreachable, []string{"-check"}, "127.0.0.1"},
		"not a version": {func(t *testing.T, m *machine) {
			spoiled(t, m, func(dir string) { write(t, filepath.Join(dir, "version.txt"), "<html>", 0o644) })
		}, []string{"-check"}, "version.txt"},
		"folder read-only": {func(t *testing.T, m *machine) {
			if os.Getuid() == 0 {
				t.Skip("root may write anywhere")
			}
			dir := filepath.Dir(m.target())
			if err := os.Chmod(dir, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(dir, 0o755) })
		}, nil, "cannot write"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMachine(t)
			installVersion(t, m, "v1.0.0")
			c.change(t, m)
			code, out := m.tool(t, append([]string{"update"}, c.args...)...)
			if code != 1 || !strings.Contains(out, c.want) || !strings.Contains(out, "error: ") || strings.Contains(out, "sudo") {
				t.Errorf("code %d, want 1 and %q:\n%s", code, c.want, out)
			}
			wantVersion(t, m.target(), "v1.0.0")
			m.wantFiles(t, installed)
		})
	}
}

func unreachable(t *testing.T, m *machine) {
	m.env = append(m.env, "PR_REVIEW_DOWNLOAD_BASE=http://127.0.0.1:1")
}

func TestUpdateOfABuildThatIsNoRelease(t *testing.T) {
	m := newMachine(t)
	for version, want := range map[string]string{"": "./install.sh --from-source", "build-7": "./install.sh --from-source"} {
		if err := os.MkdirAll(filepath.Dir(m.target()), 0o755); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("go", "build", "-ldflags", "-X main.version="+version, "-o", m.target(), "../cmd/pr-review").CombinedOutput()
		if err != nil {
			t.Fatalf("go build: %v: %s", err, out)
		}
		before, err := os.ReadFile(m.target())
		if err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"update"}, {"update", "-check"}, {"update", "-version", "v1.1.0"}} {
			code, out := m.tool(t, args...)
			if code != 1 || !strings.Contains(out, "is not a release") || !strings.Contains(out, want) {
				t.Errorf("%q: code %d, want 1 and %q:\n%s", args, code, want, out)
			}
		}
		if after, err := os.ReadFile(m.target()); err != nil || string(after) != string(before) {
			t.Error("the binary changed")
		}
	}
}

// The line of doctor for the tool itself never changes its exit code.
func TestDoctorOnANewerRelease(t *testing.T) {
	m := newMachine(t)
	installVersion(t, m, "v1.0.0")
	line := func(want string) {
		t.Helper()
		code, out := m.tool(t, "doctor")
		if code != 0 || !strings.Contains(out, want+"\n") {
			t.Errorf("code %d, want 0 and %q:\n%s", code, want, out)
		}
	}
	line("note     pr-review     v1.1.0 is out, you have v1.0.0: pr-review update")
	env := m.env
	unreachable(t, m)
	line("ok       pr-review     v1.0.0")
	m.env = env
	installVersion(t, m, "v1.1.0")
	line("ok       pr-review     v1.1.0")
}

// The real binary removes itself while it runs.
func TestUninstall(t *testing.T) {
	m := newMachine(t)
	installVersion(t, m, "v1.0.0")
	write(t, filepath.Join(m.home, ".pr-review", "out", "r.md"), "", 0o644)
	// Standard input is /dev/null here: a device, and no terminal.
	if code, out := m.tool(t, "uninstall", "-data"); code != 1 || !strings.Contains(out, "-yes") {
		t.Errorf("-data without a terminal: code %d, want 1:\n%s", code, out)
	}
	m.wantFiles(t, installed, ".pr-review/out/r.md")
	if code, out := m.tool(t, "uninstall"); code != 0 {
		t.Errorf("code %d:\n%s", code, out)
	}
	m.wantFiles(t, ".pr-review/out/r.md")
	installVersion(t, m, "v1.0.0")
	if code, out := m.tool(t, "uninstall", "-data", "-yes"); code != 0 {
		t.Errorf("-data -yes: code %d:\n%s", code, out)
	}
	m.wantFiles(t)
}
