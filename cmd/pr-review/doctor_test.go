package main

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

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
	wantLine(t, out, "ok pr-review", "dev")
	wantLine(t, out, "ok git", "2.45")
	wantLine(t, out, "ok Claude Code", "/claude")
	wantLine(t, out, "ok Claude login")
	wantLine(t, out, "ok GitHub token", "octocat", "GH_TOKEN")
	wantLine(t, out, "ok disk space", "513 MB", filepath.Join(os.Getenv("HOME"), ".pr-review"))
	wantLine(t, out, "ok settings")
	wantLine(t, out, "ok PATH")
	if n := len(checks(out)); n != 8 {
		t.Errorf("%d lines, want 8:\n%s", n, out)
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
			if ok != 7-c.hidden {
				t.Errorf("%d checks ok, want %d:\n%s", ok, 7-c.hidden, out)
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

// The whole table of fixes: what to type, or where to read on, for each need
// on each system. Two versions of Ubuntu are there to show that they do not
// differ.
func TestDoctorFixTable(t *testing.T) {
	const (
		aptUpdate  = "sudo apt update"
		claudeCurl = "curl -fsSL https://claude.ai/install.sh | bash"
		claudeDocs = "see https://code.claude.com/docs/en/setup"
		ghDocs     = "see https://github.com/cli/cli#installation"
	)
	// The commands of https://github.com/cli/cli/blob/trunk/docs/install_linux.md.
	aptGH := []string{
		"sudo mkdir -p -m 755 /etc/apt/keyrings",
		"curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg | sudo tee /etc/apt/keyrings/githubcli-archive-keyring.gpg > /dev/null",
		"sudo chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg",
		`echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" | sudo tee /etc/apt/sources.list.d/github-cli.list > /dev/null`,
		aptUpdate, "sudo apt install gh"}
	ubuntuGit := []string{"sudo add-apt-repository ppa:git-core/ppa", aptUpdate, "sudo apt install git"}
	then := func(commands []string, last string) []string { return append(slices.Clone(commands), last) }

	systems := []struct{ name, goos, release string }{
		{"macOS", "darwin", ""}, {"Ubuntu 22.04", "linux", ubuntu2204}, {"Ubuntu 24.04", "linux", ubuntu2404},
		{"Debian 12", "linux", debian12}, {"Fedora", "linux", fedora}, {"no os-release", "linux", ""},
	}
	// The columns are those of systems; no os-release is as Fedora.
	needs := []struct {
		name  string
		lack  func(t *testing.T)
		check string
		macOS []string
		u2204 []string
		u2404 []string
		deb   []string // the PPA is built for Ubuntu only
		other []string
	}{
		{"git", func(t *testing.T) { without(t, "git") }, "git",
			[]string{"brew install git"}, ubuntuGit, ubuntuGit,
			[]string{aptUpdate, "sudo apt install git", "if that git is older than 2.45, see https://git-scm.com/downloads/linux"},
			[]string{"see https://git-scm.com/downloads/linux"}},
		{"Claude Code", func(t *testing.T) { without(t, "claude") }, "Claude Code",
			[]string{"brew install --cask claude-code", "claude auth login"},
			[]string{claudeCurl, "claude auth login"}, []string{claudeCurl, "claude auth login"}, []string{claudeCurl, "claude auth login"},
			[]string{claudeDocs, "claude auth login"}},
		{"newer Claude Code", func(t *testing.T) { t.Setenv("FAKECLAUDE_HELP_WITHOUT", "--restricted") }, "Claude Code",
			// Of https://code.claude.com/docs/en/setup: claude update changes nothing on a Homebrew install.
			[]string{"if it is the Homebrew cask claude-code: brew upgrade claude-code",
				"if it is the Homebrew cask claude-code@latest: brew upgrade claude-code@latest",
				"if it is a native install: claude update"},
			[]string{"claude update"}, []string{"claude update"}, []string{"claude update"}, []string{claudeDocs}},
		{"Claude login", func(t *testing.T) { t.Setenv("FAKECLAUDE_AUTH", `{"loggedIn": false}`) }, "Claude login",
			[]string{"claude auth login"}, []string{"claude auth login"}, []string{"claude auth login"}, []string{"claude auth login"},
			[]string{"claude auth login"}},
		{"gh", func(t *testing.T) { t.Setenv("GH_TOKEN", ""); without(t, "gh") }, "GitHub token",
			[]string{"brew install gh", "gh auth login"},
			then(aptGH, "gh auth login"), then(aptGH, "gh auth login"), then(aptGH, "gh auth login"),
			[]string{ghDocs, "gh auth login"}},
		{"newer gh", func(t *testing.T) {
			t.Setenv("GH_TOKEN", "")
			first(t, "gh", "echo 'unknown command \"token\" for \"gh auth\"' >&2; exit 1")
		}, "GitHub token",
			[]string{"brew upgrade gh"}, aptGH, aptGH, aptGH, []string{ghDocs}},
		{"gh login", func(t *testing.T) { t.Setenv("GH_TOKEN", "") }, "GitHub token",
			[]string{"gh auth login"}, []string{"gh auth login"}, []string{"gh auth login"}, []string{"gh auth login"},
			[]string{"gh auth login"}},
	}
	for _, n := range needs {
		for i, want := range [][]string{n.macOS, n.u2204, n.u2404, n.deb, n.other, n.other} {
			sys := systems[i]
			t.Run(n.name+"/"+sys.name, func(t *testing.T) {
				ready(t)
				onSystem(t, sys.goos, sys.release)
				n.lack(t)
				_, out := command("doctor")
				if got := fixOf(out, n.check); !slices.Equal(got, want) {
					t.Errorf("fix\n%q, want\n%q", got, want)
				}
			})
		}
	}
}

// The commands name the Claude Code that CLAUDE_BIN does.
func TestDoctorFixNamesClaudeBin(t *testing.T) {
	ready(t)
	bin := testutil.FakeClaude(t)
	t.Setenv("CLAUDE_BIN", bin)
	t.Setenv("FAKECLAUDE_AUTH", `{"loggedIn": false}`)
	_, out := command("doctor")
	if got := fixOf(out, "Claude login"); !slices.Equal(got, []string{bin + " auth login"}) {
		t.Errorf("fix %q", got)
	}
}

// fixOf is the lines doctor printed under a check that is MISSING.
func fixOf(out, check string) (fix []string) {
	under := false
	for _, l := range strings.Split(out, "\n") {
		if text, ok := strings.CutPrefix(l, "         "); ok {
			if under {
				fix = append(fix, text)
			}
			continue
		}
		under = strings.HasPrefix(l, "MISSING  "+check+" ")
	}
	return fix
}

// gh hands out GITHUB_TOKEN before its login, and refuses to log in while it
// is set.
func TestDoctorTokenGhReadsFromTheEnvironment(t *testing.T) {
	ready(t)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "from-actions")
	first(t, "gh", `echo "$GITHUB_TOKEN"`)
	code, out := command("doctor")
	if code != 0 {
		t.Errorf("code %d, want 0", code)
	}
	wantLine(t, out, "ok GitHub token", "from GITHUB_TOKEN (read by gh)", "octocat")

	account(t, 401, `{"message":"Bad credentials"}`)
	if code, out = command("doctor"); code != 1 {
		t.Errorf("refused: code %d, want 1", code)
	}
	wantLine(t, out, "MISSING GitHub token", "GitHub refuses the token of GITHUB_TOKEN (read by gh)")
	if fix := strings.Join(fixOf(out, "GitHub token"), "\n"); !strings.Contains(fix, "unset GITHUB_TOKEN") {
		t.Errorf("fix %q, want it to unset GITHUB_TOKEN", fix)
	}
}

// A keychain or a login prompt can keep gh waiting for ever.
func TestDoctorGhDoesNotAnswer(t *testing.T) {
	sleep := pathWith(t, "sleep")
	ready(t)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+sleep)
	first(t, "gh", "sleep 20; echo late")
	old := ghTimeout
	ghTimeout = 200 * time.Millisecond
	t.Cleanup(func() { ghTimeout = old })
	start := time.Now()
	code, out := command("doctor")
	if code != 1 || time.Since(start) > 10*time.Second {
		t.Errorf("code %d after %s, want 1 and no wait for gh", code, time.Since(start))
	}
	wantLine(t, out, "MISSING GitHub token", "gh did not answer", "keychain")
	if fix := strings.Join(fixOf(out, "GitHub token"), "\n"); !strings.Contains(fix, "gh auth status") || !strings.Contains(fix, "GH_TOKEN") {
		t.Errorf("fix %q", fix)
	}
}

// run cannot start when it cannot make the folder it keeps its files in, or
// write there. doctor says so, and makes nothing.
func TestDoctorFolderCannotBeMade(t *testing.T) {
	root := func() string { return filepath.Join(os.Getenv("HOME"), ".pr-review") }
	readOnly := func(t *testing.T, dir string) {
		t.Helper()
		if os.Getuid() == 0 {
			t.Skip("root may write anywhere")
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o755) })
	}
	file := func(t *testing.T, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, spoil := range map[string]func(t *testing.T){
		"a file is there":    func(t *testing.T) { file(t, root()) },
		"home not writable":  func(t *testing.T) { readOnly(t, os.Getenv("HOME")) },
		"home not there":     func(t *testing.T) { readOnly(t, os.Getenv("HOME")); t.Setenv("HOME", os.Getenv("HOME")+"/me") },
		"home is a file":     func(t *testing.T) { file(t, os.Getenv("HOME")+"/me"); t.Setenv("HOME", os.Getenv("HOME")+"/me") },
		"folder read-only":   func(t *testing.T) { readOnly(t, root()) },
		"a file for a part":  func(t *testing.T) { file(t, filepath.Join(root(), "work")) },
		"a link to nowhere":  func(t *testing.T) { os.Symlink("nowhere", root()) },
		"mirrors read-only":  func(t *testing.T) { readOnly(t, filepath.Join(root(), "mirrors")) },
		"out is a dead link": func(t *testing.T) { os.Mkdir(root(), 0o755); os.Symlink("nowhere", filepath.Join(root(), "out")) },
	} {
		t.Run(name, func(t *testing.T) {
			ready(t)
			home := os.Getenv("HOME")
			spoil(t)
			before := tree(t, home)
			code, out := command("doctor")
			if code != 1 || strings.Contains(out, "A Round can start") {
				t.Errorf("code %d, want 1:\n%s", code, out)
			}
			wantLine(t, out, "MISSING disk space", ".pr-review")
			if len(fixOf(out, "disk space")) == 0 {
				t.Errorf("no fix:\n%s", out)
			}
			if after := tree(t, home); !slices.Equal(after, before) {
				t.Errorf("the home folder holds %q, before %q", after, before)
			}
		})
	}
}

// tree lists all that is under dir.
func tree(t *testing.T, dir string) (paths []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		paths = append(paths, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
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
