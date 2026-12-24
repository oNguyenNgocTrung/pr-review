// Package scripts tests install.sh and build-release.sh as programs, in a
// scratch home folder and with a scratch PATH.
package scripts

import (
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var (
	releasesOnce sync.Once
	releasesDir  string
	releasesErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if releasesDir != "" {
		os.RemoveAll(releasesDir)
	}
	os.Exit(code)
}

// releases is a folder laid out as the releases on GitHub are, made by
// build-release.sh: v1.0.0, and v1.1.0, which is the latest.
func releases(t *testing.T) string {
	t.Helper()
	releasesOnce.Do(func() {
		if releasesDir, releasesErr = os.MkdirTemp("", "pr-review-releases"); releasesErr != nil {
			return
		}
		for _, v := range []string{"v1.0.0", "v1.1.0"} {
			out, err := exec.Command("/bin/bash", "build-release.sh", v, filepath.Join(releasesDir, "download", v)).CombinedOutput()
			if err != nil {
				releasesErr = err
				t.Logf("build-release.sh: %s", out)
				return
			}
		}
		if releasesErr = os.Mkdir(filepath.Join(releasesDir, "latest"), 0o755); releasesErr == nil {
			releasesErr = os.Symlink("../download/v1.1.0", filepath.Join(releasesDir, "latest", "download"))
		}
	})
	if releasesErr != nil {
		t.Fatal(releasesErr)
	}
	return releasesDir
}

// machine is where one test runs install.sh.
type machine struct {
	home string
	path []string // the folders of PATH
	env  []string // more variables, which win over the others
	dir  string   // the working directory
}

// newMachine is a machine that lacks nothing doctor calls MISSING. GitHub
// cannot be reached: requests go to a proxy that is not there. It has only the
// programs named here.
func newMachine(t *testing.T) *machine {
	t.Helper()
	base := "file://" + releases(t)
	m := &machine{home: t.TempDir(), dir: t.TempDir()}
	tools := t.TempDir()
	sum := "sha256sum"
	if runtime.GOOS == "darwin" {
		sum = "shasum"
	}
	for _, name := range []string{"bash", "uname", "curl", "tar", "gzip", sum, "mktemp", "mkdir", "mv", "cp", "rm", "chmod", "cat", "grep", "dirname"} {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	m.path = []string{tools}
	m.fake(t, "git", "echo git version 2.45.0")
	m.fake(t, "claude", `case "$*" in
--help) echo "--restricted --tools --json-schema" ;;
"auth status --json") echo '{"loggedIn": true}' ;;
*) echo "a session was started" >&2; exit 9 ;;
esac`)
	m.env = []string{"PR_REVIEW_DOWNLOAD_BASE=" + base, "GH_TOKEN=tok", "PR_REVIEW_MIN_FREE_MB=1"}
	return m
}

// fake puts a program with this script body first on PATH.
func (m *machine) fake(t *testing.T, name, body string) {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, name), "#!/bin/sh\n"+body+"\n", 0o755)
	m.path = append([]string{dir}, m.path...)
}

func (m *machine) lacks(t *testing.T, name string) {
	t.Helper()
	for _, dir := range m.path {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func (m *machine) target() string { return filepath.Join(m.home, ".local", "bin", "pr-review") }

func (m *machine) command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Dir = m.dir
	const nowhere = "http://127.0.0.1:1"
	cmd.Env = append([]string{"HOME=" + m.home, "SHELL=/bin/zsh", "TMPDIR=" + os.TempDir(),
		"PATH=" + strings.Join(m.path, string(os.PathListSeparator)),
		"HTTPS_PROXY=" + nowhere, "HTTP_PROXY=" + nowhere}, m.env...)
	return cmd
}

func finish(t *testing.T, cmd *exec.Cmd) (int, string) {
	t.Helper()
	out, err := cmd.CombinedOutput()
	if _, exited := err.(*exec.ExitError); err != nil && !exited {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

// install runs install.sh of the clone, with the system's own bash.
func (m *machine) install(t *testing.T, args ...string) (int, string) {
	t.Helper()
	return finish(t, m.command("/bin/bash", append([]string{script(t)}, args...)...))
}

func script(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs("../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func wantVersion(t *testing.T, bin, want string) {
	t.Helper()
	if out, err := exec.Command(bin, "version").Output(); err != nil || strings.TrimSpace(string(out)) != want {
		t.Errorf("%s is version %q, %v; want %s", bin, out, err, want)
	}
}

func wantText(t *testing.T, out string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(out, p) {
			t.Errorf("lacks %q:\n%s", p, out)
		}
	}
}

// wantFiles fails unless the home folder holds exactly these files.
func (m *machine) wantFiles(t *testing.T, want ...string) {
	t.Helper()
	var got []string
	err := filepath.WalkDir(m.home, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(m.home, p)
			got = append(got, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the home folder holds %q, want %q", got, want)
	}
}

const installed = ".local/bin/pr-review"

func TestFreshInstall(t *testing.T) {
	m := newMachine(t)
	code, out := m.install(t)
	if code != 0 {
		t.Errorf("code %d, want 0", code)
	}
	wantText(t, out, "Installed pr-review v1.1.0 in "+filepath.Dir(m.target()), "ok       git", "A Round can start.",
		// The folder is not on this machine's PATH.
		"is not on your PATH", "~/.zshrc", `export PATH="$HOME/.local/bin:$PATH"`)
	wantVersion(t, m.target(), "v1.1.0")
	m.wantFiles(t, installed)
}

// The way of the one-line install: the script comes on standard input.
func TestPipedInstall(t *testing.T) {
	m := newMachine(t)
	in, err := os.Open(script(t))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	cmd := m.command("/bin/bash")
	cmd.Stdin = in
	if code, out := finish(t, cmd); code != 0 {
		t.Errorf("code %d, want 0:\n%s", code, out)
	}
	wantVersion(t, m.target(), "v1.1.0")

	cmd = m.command("/bin/bash", "-s", "--", "--from-source")
	if in, err = os.Open(script(t)); err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	cmd.Stdin = in
	code, out := finish(t, cmd)
	if code != 1 {
		t.Errorf("--from-source without a clone: code %d, want 1", code)
	}
	wantText(t, out, "works in a clone only")
}

// A download cut off anywhere before the end installs nothing.
func TestCutOffScriptRunsNothing(t *testing.T) {
	m := newMachine(t)
	b, err := os.ReadFile(script(t))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(b))
	lastLine := strings.LastIndex(text, "\n")
	for _, n := range []int{len(text) / 3, len(text) / 2, len(text) * 9 / 10, lastLine, lastLine + 3} {
		cmd := m.command("/bin/bash")
		cmd.Stdin = strings.NewReader(text[:n])
		if _, out := finish(t, cmd); strings.Contains(out, "Downloading") {
			t.Errorf("cut at %d of %d it ran:\n%s", n, len(text), out)
		}
	}
	m.wantFiles(t)
}

func TestPinnedVersionThenUpdate(t *testing.T) {
	m := newMachine(t)
	m.path = append(m.path, filepath.Dir(m.target()))
	env := m.env
	m.env = append(m.env, "PR_REVIEW_VERSION=v1.0.0")
	code, out := m.install(t)
	if code != 0 || strings.Contains(out, "is not on your PATH") {
		t.Errorf("code %d, want 0 and nothing about PATH:\n%s", code, out)
	}
	wantVersion(t, m.target(), "v1.0.0")

	m.env = env
	if code, out = m.install(t); code != 0 {
		t.Errorf("update: code %d, want 0:\n%s", code, out)
	}
	wantVersion(t, m.target(), "v1.1.0")
	m.wantFiles(t, installed)
}

func TestFolderOnPathWithATrailingSlash(t *testing.T) {
	m := newMachine(t)
	m.path = append(m.path, filepath.Dir(m.target())+"/")
	if code, out := m.install(t); code != 0 || strings.Contains(out, "is not on your PATH") {
		t.Errorf("code %d, want 0 and nothing about PATH:\n%s", code, out)
	}
}

// A download that is intact but cannot run here, or runs and is another
// program, leaves the old one in place.
func TestDownloadThatIsNoWorkingPrReview(t *testing.T) {
	for body, want := range map[string]string{"exit 126": "does not run on this machine", "echo v1.2.0": "is not pr-review"} {
		t.Run(want, func(t *testing.T) { refusesDownload(t, body, want) })
	}
}

// refusesDownload installs an archive whose pr-review is a script with this body.
func refusesDownload(t *testing.T, body, want string) {
	m := newMachine(t)
	if code, out := m.install(t); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	files, dir := t.TempDir(), filepath.Join(t.TempDir(), "latest", "download")
	write(t, filepath.Join(files, "pr-review"), "#!/bin/sh\n"+body+"\n", 0o755)
	archive := archiveName
	write(t, filepath.Join(dir, "checksums.txt"), "", 0o644)
	if out, err := exec.Command("tar", "-czf", filepath.Join(dir, archive), "-C", files, "pr-review").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v: %s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(dir, archive))
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "checksums.txt"), fmt.Sprintf("%x  %s\n", sha256.Sum256(b), archive), 0o644)
	m.env = append(m.env, "PR_REVIEW_DOWNLOAD_BASE=file://"+filepath.Dir(filepath.Dir(dir)))
	code, out := m.install(t)
	if code != 1 {
		t.Errorf("code %d, want 1", code)
	}
	wantText(t, out, want)
	wantVersion(t, m.target(), "v1.1.0")
	m.wantFiles(t, installed)
}

// On Ubuntu sh is dash, which cannot run the script.
func TestStartedByDash(t *testing.T) {
	dash, err := exec.LookPath("dash")
	if err != nil {
		t.Skip("no dash")
	}
	m := newMachine(t)
	in, err := os.Open(script(t))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	piped := m.command(dash)
	piped.Stdin = in
	for name, cmd := range map[string]*exec.Cmd{"piped": piped, "file": m.command(dash, script(t)), "check": m.command(dash, script(t), "check")} {
		code, out := finish(t, cmd)
		if code != 1 {
			t.Errorf("%s: code %d, want 1", name, code)
		}
		wantText(t, out, "needs bash", "install.sh | bash", "./install.sh")
		if strings.Contains(out, "Illegal") {
			t.Errorf("%s:\n%s", name, out)
		}
	}
	m.wantFiles(t)
}

// The exit code is that of doctor, and pr-review stays installed.
func TestInstallWithGaps(t *testing.T) {
	m := newMachine(t)
	m.fake(t, "git", "echo git version 2.43.0")
	code, out := m.install(t)
	if code != 1 {
		t.Errorf("code %d, want 1", code)
	}
	wantText(t, out, "Installed pr-review v1.1.0", "MISSING  git", "git 2.43 is too old")
	wantVersion(t, m.target(), "v1.1.0")
}

func TestAnotherFolder(t *testing.T) {
	m := newMachine(t)
	m.env = append(m.env, "PR_REVIEW_BIN_DIR=my tools/bin", "SHELL=/usr/bin/fish")
	code, out := m.install(t)
	if code != 0 {
		t.Errorf("code %d, want 0", code)
	}
	wantText(t, out, "fish_add_path", "/my tools/bin")
	wantVersion(t, filepath.Join(m.dir, "my tools", "bin", "pr-review"), "v1.1.0")
	m.wantFiles(t)
}

// archiveName is the archive for the system the test runs on.
const archiveName = "pr-review_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"

// spoiled gives m a copy of the latest release, v1.1.0, that spoil has changed.
func spoiled(t *testing.T, m *machine, spoil func(dir string)) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "download", "v1.1.0")
	if err := os.MkdirAll(filepath.Join(root, "latest"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(releases(t), "download", "v1.1.0"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../download/v1.1.0", filepath.Join(root, "latest", "download")); err != nil {
		t.Fatal(err)
	}
	spoil(dir)
	m.env = append(m.env, "PR_REVIEW_DOWNLOAD_BASE=file://"+root)
}

func TestInstallRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		change func(t *testing.T, m *machine)
		want   string
	}{
		"wrong checksum": {func(t *testing.T, m *machine) {
			spoiled(t, m, func(dir string) {
				f, err := os.OpenFile(filepath.Join(dir, archiveName), os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				f.WriteString("x")
				f.Close()
			})
		}, "does not have the published checksum"},
		"no checksum": {func(t *testing.T, m *machine) {
			spoiled(t, m, func(dir string) { write(t, filepath.Join(dir, "checksums.txt"), "", 0o644) })
		}, "the release has no " + archiveName},
		"no archive": {func(t *testing.T, m *machine) {
			spoiled(t, m, func(dir string) { os.Remove(filepath.Join(dir, archiveName)) })
		}, "the release has no " + archiveName},
		"no release yet": {func(t *testing.T, m *machine) {
			m.env = append(m.env, "PR_REVIEW_DOWNLOAD_BASE=file://"+t.TempDir())
		}, "no release yet"},
		"no such version": {func(t *testing.T, m *machine) { m.env = append(m.env, "PR_REVIEW_VERSION=v9.9.9") }, "no release v9.9.9"},
		"version not a tag": {func(t *testing.T, m *machine) { m.env = append(m.env, "PR_REVIEW_VERSION=v1/../v1.0.0") },
			"must be the tag of a release"},
		"server not reachable": {func(t *testing.T, m *machine) {
			m.env = append(m.env, "PR_REVIEW_DOWNLOAD_BASE=http://127.0.0.1:1")
		}, "cannot download"},
		"unsupported system": {func(t *testing.T, m *machine) { m.fake(t, "uname", "echo FreeBSD") }, "FreeBSD is not supported"},
		"unsupported architecture": {func(t *testing.T, m *machine) {
			m.fake(t, "uname", `[ "$1" = -s ] && echo Linux || echo riscv64`)
		}, "riscv64 is not supported"},
		"no curl": {func(t *testing.T, m *machine) { m.lacks(t, "curl") }, "curl is needed"},
		"no tar":  {func(t *testing.T, m *machine) { m.lacks(t, "tar") }, "tar is needed"},
		"no checksum tool": {func(t *testing.T, m *machine) { m.lacks(t, "sha256sum"); m.lacks(t, "shasum") },
			"sha256sum or shasum is needed"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMachine(t)
			c.change(t, m)
			code, out := m.install(t)
			if code != 1 {
				t.Errorf("code %d, want 1", code)
			}
			wantText(t, out, "error: ", c.want)
			m.wantFiles(t)
		})
	}
}

// A server that accepts and never answers does not hold the installer for ever.
func TestServerThatNeverAnswers(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0") // the system accepts; nobody reads
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	m := newMachine(t)
	// The real limits, made short: what is tested is that curl gets them.
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Fatal(err)
	}
	m.fake(t, "curl", `n=$#
while [ "$n" -gt 0 ]; do
  arg=$1; shift; n=$((n - 1))
  case $arg in
  --connect-timeout | --speed-time) shift; n=$((n - 1)); set -- "$@" "$arg" 1 ;;
  *) set -- "$@" "$arg" ;;
  esac
done
exec '`+curl+`' "$@"`)
	m.env = append(m.env, "PR_REVIEW_DOWNLOAD_BASE=http://"+l.Addr().String(), "NO_PROXY=127.0.0.1")
	cmd := m.command("/bin/bash", script(t))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stop := time.AfterFunc(10*time.Second, func() {
		t.Error("the installer still waited after 10 seconds")
		syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	})
	defer stop.Stop()
	code, out := finish(t, cmd)
	if code != 1 {
		t.Errorf("code %d, want 1", code)
	}
	wantText(t, out, "cannot download")
	m.wantFiles(t)
}

// The other architecture is picked by its own name.
func TestPicksTheArchive(t *testing.T) {
	for uname, want := range map[string]string{
		"Linux aarch64": "pr-review_linux_arm64.tar.gz", "Linux x86_64": "pr-review_linux_amd64.tar.gz",
		"Darwin arm64": "pr-review_darwin_arm64.tar.gz", "Darwin x86_64": "pr-review_darwin_amd64.tar.gz",
	} {
		m := newMachine(t)
		system, arch, _ := strings.Cut(uname, " ")
		m.fake(t, "uname", `[ "$1" = -s ] && echo `+system+` || echo `+arch)
		m.env = append(m.env, "PR_REVIEW_DOWNLOAD_BASE=file://"+t.TempDir()) // the name is enough
		_, out := m.install(t)
		wantText(t, out, want)
	}
}

func TestForeignFile(t *testing.T) {
	const theirs = "#!/bin/sh\n# not github.com/oNguyenNgocTrung/pr-review/cmd/pr-review\necho theirs\n"
	for _, args := range [][]string{nil, {"--from-source"}} {
		m := newMachine(t)
		write(t, m.target(), theirs, 0o755)
		code, out := m.install(t, args...)
		if code != 1 {
			t.Errorf("%q: code %d, want 1", args, code)
		}
		wantText(t, out, "is not pr-review", "PR_REVIEW_BIN_DIR")
		if b, err := os.ReadFile(m.target()); err != nil || string(b) != theirs {
			t.Errorf("%q: the file is now %q, %v", args, b, err)
		}
	}
	m := newMachine(t)
	if err := os.MkdirAll(m.target(), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, out := m.install(t); code != 1 || !strings.Contains(out, "is not pr-review") {
		t.Errorf("a folder at the target: code %d, want 1:\n%s", code, out)
	}
}

func TestCheck(t *testing.T) {
	m := newMachine(t)
	code, out := m.install(t, "check")
	if code != 1 {
		t.Errorf("nothing installed: code %d, want 1", code)
	}
	wantText(t, out, "pr-review is not installed")
	m.wantFiles(t)

	if code, out = m.install(t); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	code, out = m.install(t, "check")
	if code != 0 || strings.Contains(out, "Downloading") {
		t.Errorf("code %d, want 0 and no download:\n%s", code, out)
	}
	wantText(t, out, "A Round can start.")

	// Installed elsewhere, but on PATH.
	m.path = append(m.path, filepath.Dir(m.target()))
	m.env = append(m.env, "PR_REVIEW_BIN_DIR="+t.TempDir())
	if code, out = m.install(t, "check"); code != 0 {
		t.Errorf("on PATH: code %d, want 0:\n%s", code, out)
	}
	m.fake(t, "git", "exit 1")
	if code, out = m.install(t, "check"); code != 1 || !strings.Contains(out, "MISSING  git") {
		t.Errorf("a gap: code %d, want 1:\n%s", code, out)
	}
}

func TestFromSource(t *testing.T) {
	m := newMachine(t)
	m.lacks(t, "curl") // it downloads nothing
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"GOCACHE", "GOPATH", "GOMODCACHE", "GOROOT"} {
		v, err := exec.Command("go", "env", k).Output()
		if err != nil {
			t.Fatal(err)
		}
		m.env = append(m.env, k+"="+strings.TrimSpace(string(v)))
	}
	m.env = append(m.env, "GOTELEMETRY=off", "GOPROXY=off", "GOFLAGS=-buildvcs=false")

	code, out := m.install(t, "--from-source")
	if code != 1 {
		t.Errorf("without Go: code %d, want 1", code)
	}
	wantText(t, out, "Go 1.25 or later is needed")

	m.fake(t, "go", "echo go1.22.2")
	if code, out = m.install(t, "--from-source"); code != 1 {
		t.Errorf("with an old Go: code %d, want 1", code)
	}
	wantText(t, out, "Go 1.25 or later is needed", "1.22.2")
	m.wantFiles(t)

	// Go must not download another Go, neither to say its version nor to build.
	m.fake(t, "go", `[ "$GOTOOLCHAIN" = local ] || { echo "GOTOOLCHAIN is not local for go $1"; exit 1; }
exec '`+goBin+`' "$@"`)
	if code, out = m.install(t, "--from-source"); code != 0 {
		t.Errorf("code %d, want 0", code)
	}
	wantText(t, out, "Installed pr-review dev", "A Round can start.")
	wantVersion(t, m.target(), "dev")
}

func TestUsage(t *testing.T) {
	m := newMachine(t)
	for _, c := range []struct {
		args []string
		code int
	}{{[]string{"--help"}, 0}, {[]string{"--fast"}, 1}, {[]string{"check", "now"}, 1}} {
		if code, out := m.install(t, c.args...); code != c.code || !strings.Contains(out, "usage:") {
			t.Errorf("%q: code %d, want %d and the usage:\n%s", c.args, code, c.code, out)
		}
	}
	m.wantFiles(t)
}

// What the release workflow publishes: four archives, their checksums and the version.
func TestReleaseFiles(t *testing.T) {
	dir := filepath.Join(releases(t), "download", "v1.1.0")
	sums, err := os.ReadFile(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pr-review_darwin_amd64.tar.gz", "pr-review_darwin_arm64.tar.gz", "pr-review_linux_amd64.tar.gz", "pr-review_linux_arm64.tar.gz"} {
		out, err := exec.Command("tar", "-tzf", filepath.Join(dir, name)).Output()
		if err != nil || string(out) != "pr-review\nLICENSE\nREADME.md\n" {
			t.Errorf("%s holds %q, %v", name, out, err)
		}
		if !strings.Contains(string(sums), "  "+name+"\n") {
			t.Errorf("checksums.txt lacks %s:\n%s", name, sums)
		}
	}
	if v, err := os.ReadFile(filepath.Join(dir, "version.txt")); err != nil || string(v) != "v1.1.0\n" {
		t.Errorf("version.txt holds %q, %v", v, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 6 {
		t.Errorf("%d files, want 6", len(entries))
	}
	if out, err := exec.Command("/bin/bash", "build-release.sh").CombinedOutput(); err == nil || !strings.Contains(string(out), "usage:") {
		t.Errorf("without a version: %v, %s", err, out)
	}
}
