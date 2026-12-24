package main

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

// onSystem makes the command believe it runs on goos, with this
// /etc/os-release; "" is none.
func onSystem(t *testing.T, goos, release string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "os-release")
	if release != "" {
		if err := os.WriteFile(file, []byte(release), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	oldOS, oldFile := systemOS, osReleaseFile
	systemOS, osReleaseFile = goos, file
	t.Cleanup(func() { systemOS, osReleaseFile = oldOS, oldFile })
}

const (
	ubuntu2204 = "NAME=\"Ubuntu\"\nVERSION_ID=\"22.04\"\nID=ubuntu\nID_LIKE=debian\n"
	ubuntu2404 = "NAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\nID=ubuntu\nID_LIKE=debian\n"
	debian12   = "NAME=\"Debian GNU/Linux\"\nVERSION_ID=\"12\"\nID=debian\n"
	fedora     = "NAME=\"Fedora Linux\"\nVERSION_ID=43\nID=fedora\n"
)

// ready is a machine that lacks nothing: it returns the record of the calls to
// claude (see testutil.ReadCalls). Only programs the test puts on PATH are
// there.
func ready(t *testing.T) (record string) {
	t.Helper()
	clearEnv(t)
	onSystem(t, "darwin", "")
	bin, record := testutil.FakeClaudeRecording(t) // before HOME: go build writes there
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PR_REVIEW_MIN_FREE_MB", "1")
	t.Setenv("FAKECLAUDE_AUTH", "")
	t.Setenv("FAKECLAUDE_HELP_WITHOUT", "")
	t.Setenv("GH_TOKEN", "tok-under-test")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{filepath.Dir(bin), filepath.Dir(exe),
		filepath.Dir(script(t, "git", "echo git version 2.45.0")),
		filepath.Dir(script(t, "gh", "exit 1"))}, string(os.PathListSeparator)))
	account(t, http.StatusOK, `{"login":"octocat"}`)
	return record
}

// account makes GitHub answer the read of the token's own account, and fail
// the test on any other request.
func account(t *testing.T, status int, body string) {
	t.Helper()
	fakeGitHub(t, "", func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path != "GET /user" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	})
}

// first puts a program with this script body before all others.
func first(t *testing.T, name, body string) {
	t.Helper()
	t.Setenv("PATH", filepath.Dir(script(t, name, body))+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// without takes the folders that hold the program name off PATH.
func without(t *testing.T, name string) {
	t.Helper()
	var keep []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			keep = append(keep, dir)
		}
	}
	t.Setenv("PATH", strings.Join(keep, string(os.PathListSeparator)))
}

var lineRe = regexp.MustCompile(`(?m)^(ok|MISSING|note) +(\S+(?: \S+)*)  +(.*)$`)

// checks are the lines doctor printed, as "MISSING git" to the rest of the line.
func checks(out string) map[string]string {
	got := map[string]string{}
	for _, m := range lineRe.FindAllStringSubmatch(out, -1) {
		got[m[1]+" "+m[2]] = m[3]
	}
	return got
}

// wantLine fails unless doctor printed line, such as "MISSING git", with a
// text that holds each of parts.
func wantLine(t *testing.T, out, line string, parts ...string) {
	t.Helper()
	text, ok := checks(out)[line]
	if !ok {
		t.Errorf("no line %q:\n%s", line, out)
	}
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("line %q lacks %q:\n%s", line, p, out)
		}
	}
}

func TestDoctorReady(t *testing.T) {
	record := ready(t)
	code, out := command("doctor")
	if code != 0 {
		t.Errorf("code %d, want 0", code)
	}
	wantLine(t, out, "ok git", "2.45")
	wantLine(t, out, "ok Claude Code", "/claude")
	wantLine(t, out, "ok Claude login")
	wantLine(t, out, "ok GitHub token", "octocat", "GH_TOKEN")
	wantLine(t, out, "ok disk space", "513 MB", filepath.Join(os.Getenv("HOME"), ".pr-review"))
	wantLine(t, out, "ok settings")
	wantLine(t, out, "ok PATH")
	if n := len(checks(out)); n != 7 {
		t.Errorf("%d lines, want 7:\n%s", n, out)
	}
	if strings.Contains(out, "tok-under-test") {
		t.Errorf("the token is printed:\n%s", out)
	}
	isEmpty(t, os.Getenv("HOME"))
	// No session, and the token stays out of Claude's environment.
	var calls []string
	for _, c := range testutil.ReadCalls(t, record) {
		calls = append(calls, strings.Join(c.Args, " "))
		if slices.Contains(c.Env, "GH_TOKEN=tok-under-test") {
			t.Error("the token reached the claude process")
		}
	}
	if !slices.Equal(calls, []string{"--help", "auth status --json"}) {
		t.Errorf("calls to claude %q", calls)
	}
}

func TestDoctorTokenOfTheGhLogin(t *testing.T) {
	ready(t)
	t.Setenv("GH_TOKEN", "")
	first(t, "gh", "echo from-gh")
	code, out := command("doctor")
	if code != 0 {
		t.Errorf("code %d, want 0", code)
	}
	wantLine(t, out, "ok GitHub token", "octocat", "gh login")
}

// Each gap alone: its line, its fix, exit 1, and every other check still ok.
func TestDoctorOneGap(t *testing.T) {
	for name, c := range map[string]struct {
		break_ func(t *testing.T)
		line   string
		text   string
		fix    string
		hidden int // checks that cannot be made because of the gap
	}{
		"no git":     {func(t *testing.T) { without(t, "git") }, "git", "git is not installed", "brew install git", 0},
		"old git":    {func(t *testing.T) { first(t, "git", "echo git version 2.43.0") }, "git", "git 2.43 is too old", "brew install git", 0},
		"no claude":  {func(t *testing.T) { without(t, "claude") }, "Claude Code", `cannot run "claude"`, "brew install --cask claude-code", 1},
		"bad path":   {func(t *testing.T) { t.Setenv("CLAUDE_BIN", "/nonexistent/claude") }, "Claude Code", "/nonexistent/claude", "CLAUDE_BIN", 1},
		"old claude": {func(t *testing.T) { t.Setenv("FAKECLAUDE_HELP_WITHOUT", "--restricted") }, "Claude Code", "--restricted", "claude update", 1},
		// --allowedTools is not --tools.
		"older claude":  {func(t *testing.T) { t.Setenv("FAKECLAUDE_HELP_WITHOUT", "--tools") }, "Claude Code", "--tools", "claude update", 1},
		"broken claude": {func(t *testing.T) { first(t, "claude", "exit 3") }, "Claude Code", "--help", "claude update", 1},
		"claude logged out": {func(t *testing.T) { t.Setenv("FAKECLAUDE_AUTH", `{"loggedIn": false}`) },
			"Claude login", "not logged in", "claude auth login", 0},
		"no gh": {func(t *testing.T) { t.Setenv("GH_TOKEN", ""); without(t, "gh") },
			"GitHub token", "gh is not installed", "brew install gh", 0},
		"gh logged out": {func(t *testing.T) { t.Setenv("GH_TOKEN", "") }, "GitHub token", "GH_TOKEN is not set", "gh auth login", 0},
		"old gh": {func(t *testing.T) {
			t.Setenv("GH_TOKEN", "")
			first(t, "gh", "echo 'unknown flag: --hostname' >&2; exit 1")
		}, "GitHub token", "gh is too old", "brew upgrade gh", 0},
		"refused token": {func(t *testing.T) { account(t, 401, `{"message":"Bad credentials"}`) },
			"GitHub token", "GitHub refuses the token of GH_TOKEN", "unset it", 0},
		"refused gh login": {func(t *testing.T) {
			t.Setenv("GH_TOKEN", "")
			first(t, "gh", "echo revoked")
			account(t, 401, `{"message":"Bad credentials"}`)
		}, "GitHub token", "GitHub refuses the token of the gh login", "gh auth login", 0},
		"full disk": {func(t *testing.T) { t.Setenv("PR_REVIEW_MIN_FREE_MB", "1000000000000") },
			"disk space", "bytes free", "PR_REVIEW_MIN_FREE_MB", 0},
		"no home":     {func(t *testing.T) { t.Setenv("HOME", "") }, "disk space", "no home directory", "set HOME", 0},
		"bad setting": {func(t *testing.T) { t.Setenv("PR_REVIEW_VERIFY_CONCURRENCY", "99") }, "settings", "PR_REVIEW_VERIFY_CONCURRENCY", "unset", 0},
		"bad pause":   {func(t *testing.T) { t.Setenv("USAGE_PAUSE_PERCENT", "lots") }, "settings", "USAGE_PAUSE_PERCENT", "unset", 0},
		"bad lang":    {func(t *testing.T) { t.Setenv("PR_REVIEW_LANG", "v1") }, "settings", "PR_REVIEW_LANG", "unset", 0},
		"no prompts":  {func(t *testing.T) { t.Setenv("PR_REVIEW_PROMPTS_DIR", t.TempDir()) }, "settings", "PR_REVIEW_PROMPTS_DIR", "unset", 0},
	} {
		t.Run(name, func(t *testing.T) {
			ready(t)
			c.break_(t)
			code, out := command("doctor")
			if code != 1 {
				t.Errorf("code %d, want 1", code)
			}
			wantLine(t, out, "MISSING "+c.line, c.text)
			_, after, _ := strings.Cut(out, "MISSING  "+c.line)
			_, after, _ = strings.Cut(after, "\n")
			if fix, _, _ := strings.Cut(after, "\n"); !strings.HasPrefix(fix, "         ") || !strings.Contains(after, c.fix) {
				t.Errorf("the line is not followed by the fix %q:\n%s", c.fix, out)
			}
			ok := 0
			for line := range checks(out) {
				if strings.HasPrefix(line, "ok ") {
					ok++
				}
			}
			if ok != 6-c.hidden {
				t.Errorf("%d checks ok, want %d:\n%s", ok, 6-c.hidden, out)
			}
		})
	}
}

// An old Claude Code takes "auth status" for a prompt, so it is not asked.
func TestDoctorAsksOldClaudeNothing(t *testing.T) {
	record := ready(t)
	t.Setenv("FAKECLAUDE_HELP_WITHOUT", "--json-schema")
	_, out := command("doctor")
	wantLine(t, out, "note Claude login", "not checked")
	if calls := testutil.ReadCalls(t, record); len(calls) != 1 || !slices.Equal(calls[0].Args, []string{"--help"}) {
		t.Errorf("calls to claude %+v, want --help only", calls)
	}
}

func TestDoctorListsAllGaps(t *testing.T) {
	ready(t)
	first(t, "git", "echo git version 2.43.0")
	t.Setenv("FAKECLAUDE_AUTH", `{"loggedIn": false}`)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PR_REVIEW_MIN_FREE_MB", "none")
	t.Setenv("PR_REVIEW_COMPANIONS", "acme")
	code, out := command("doctor")
	if code != 1 {
		t.Errorf("code %d, want 1", code)
	}
	for _, line := range []string{"MISSING git", "ok Claude Code", "MISSING Claude login", "MISSING GitHub token", "note disk space"} {
		wantLine(t, out, line)
	}
	wantLine(t, out, "MISSING settings", "PR_REVIEW_MIN_FREE_MB", "PR_REVIEW_COMPANIONS")
}

// What does not stop a Round is a note, and the exit code stays 0.
func TestDoctorNotes(t *testing.T) {
	for name, c := range map[string]struct {
		change func(t *testing.T)
		line   string
		text   string
	}{
		"auth status unreadable": {func(t *testing.T) { t.Setenv("FAKECLAUDE_AUTH", "error: unknown command") }, "Claude login", "claude auth status"},
		"auth status without the answer": {func(t *testing.T) { t.Setenv("FAKECLAUDE_AUTH", "{}") },
			"Claude login", "claude auth status"},
		"GitHub down": {func(t *testing.T) { account(t, 503, "") }, "GitHub token", "503"},
		// The token of a GitHub App has no account, and can read all the same.
		"no account": {func(t *testing.T) { account(t, 403, "Resource not accessible by integration") }, "GitHub token", "403"},
		"GitHub unreachable": {func(t *testing.T) {
			old := githubAPI
			githubAPI = "http://127.0.0.1:1"
			t.Cleanup(func() { githubAPI = old })
		}, "GitHub token", "GH_TOKEN"},
		"folder not on PATH": {func(t *testing.T) { without(t, filepath.Base(os.Args[0])) }, "PATH", "is not on your PATH"},
	} {
		t.Run(name, func(t *testing.T) {
			ready(t)
			c.change(t)
			code, out := command("doctor")
			if code != 0 || strings.Contains(out, "MISSING") {
				t.Errorf("code %d, want 0 and nothing missing:\n%s", code, out)
			}
			wantLine(t, out, "note "+c.line, c.text)
		})
	}
}

// The fixes are those of the operating system, whatever the test runs on.
func TestDoctorFixesPerSystem(t *testing.T) {
	ppa := []string{"sudo add-apt-repository ppa:git-core/ppa", "sudo apt update", "sudo apt install git"}
	for name, c := range map[string]struct {
		goos, release string
		want          []string
		not           []string
	}{
		"macOS": {"darwin", "", []string{"brew install git", "brew install --cask claude-code", "brew install gh", "gh auth login"},
			[]string{"apt", "sudo"}},
		"Ubuntu 24.04": {"linux", ubuntu2404, append(ppa, "curl -fsSL https://claude.ai/install.sh | bash", "sudo apt install gh", "gh auth login"),
			[]string{"brew", "cli.github.com/packages"}},
		// Its own gh has no gh auth token.
		"Ubuntu 22.04": {"linux", ubuntu2204, append(ppa, "https://cli.github.com/packages stable main", "sudo apt install gh"), []string{"brew"}},
		// The PPA is built for Ubuntu only.
		"Debian": {"linux", debian12, []string{"sudo apt install git", "https://git-scm.com/downloads/linux", "sudo apt install gh"},
			[]string{"brew", "ppa:"}},
		"other Linux": {"linux", fedora, []string{"https://git-scm.com/downloads/linux", "https://code.claude.com/docs/en/setup",
			"https://github.com/cli/cli#installation", "gh auth login"}, []string{"brew", "apt"}},
		"no os-release": {"linux", "", []string{"https://git-scm.com/downloads/linux"}, []string{"brew", "apt"}},
	} {
		t.Run(name, func(t *testing.T) {
			ready(t)
			onSystem(t, c.goos, c.release)
			for _, p := range []string{"git", "claude", "gh"} {
				without(t, p)
			}
			t.Setenv("GH_TOKEN", "")
			code, out := command("doctor")
			if code != 1 {
				t.Errorf("code %d, want 1", code)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("lacks %q:\n%s", w, out)
				}
			}
			for _, n := range c.not {
				if strings.Contains(out, n) {
					t.Errorf("holds %q:\n%s", n, out)
				}
			}
		})
	}
}

func TestDoctorTakesNoArguments(t *testing.T) {
	ready(t)
	if code, out := command("doctor", "now"); code != 1 || !strings.Contains(out, "doctor takes no arguments") || !strings.Contains(out, "usage:") {
		t.Errorf("code %d, want 1 and the usage:\n%s", code, out)
	}
}

// run and doctor refuse the same things, in the same words.
func TestDoctorAgreesWithRun(t *testing.T) {
	for name, break_ := range map[string]func(t *testing.T){
		"git":      func(t *testing.T) { first(t, "git", "echo git version 2.44.9") },
		"claude":   func(t *testing.T) { without(t, "claude") },
		"token":    func(t *testing.T) { t.Setenv("GH_TOKEN", "") },
		"disk":     func(t *testing.T) { t.Setenv("PR_REVIEW_MIN_FREE_MB", "1000000000000") },
		"settings": func(t *testing.T) { t.Setenv("PR_REVIEW_MIN_FREE_MB", "0") },
	} {
		t.Run(name, func(t *testing.T) {
			ready(t)
			break_(t)
			_, doctor := command("doctor")
			code, run := command("run", prURL, "-sha", strings.Repeat("a", 40))
			if code != 1 {
				t.Errorf("run: code %d, want 1", code)
			}
			for line, text := range checks(doctor) {
				// Free space may change between the two.
				text, _, _ = strings.Cut(text, " has ")
				if strings.HasPrefix(line, "MISSING ") && !strings.Contains(run, text) {
					t.Errorf("doctor: %s %s\nrun: %s", line, text, run)
				}
			}
			if !strings.Contains(doctor, "MISSING") {
				t.Errorf("doctor misses nothing:\n%s", doctor)
			}
		})
	}

}
