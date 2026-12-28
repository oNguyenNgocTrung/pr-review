package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/claude"
	"github.com/oNguyenNgocTrung/pr-review/review"
)

// How long doctor waits for one program, for GitHub, and for the version of the
// latest release, which is only good to know.
const (
	programTimeout = 30 * time.Second
	githubTimeout  = 15 * time.Second
	releaseTimeout = 3 * time.Second
)

// ghTimeout is how long doctor waits for gh; tests replace it.
var ghTimeout = programTimeout

// doctor prints the checks and remembers whether one found a gap.
type doctor struct {
	out      io.Writer
	system   system
	settings settings
	missing  int
}

func doctorCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if code, ok := newFlags("doctor", stdout, stderr).parseNoArguments(args); !ok {
		return code
	}
	st, wrong := readSettings()
	d := &doctor{out: stdout, system: thisSystem(), settings: st}
	d.tool(ctx)
	d.git(ctx)
	d.claude(ctx)
	d.github(ctx)
	d.disk()
	d.environment(wrong)
	d.path()
	if ctx.Err() != nil {
		return fail(stderr, ctx.Err())
	}
	if d.missing > 0 {
		fmt.Fprintf(stdout, "\n%d missing: a Round cannot start. Fix the above, then run pr-review doctor again.\n", d.missing)
		return 1
	}
	fmt.Fprintln(stdout, "\nA Round can start.")
	return 0
}

func (d *doctor) line(state, check, text string) {
	fmt.Fprintf(d.out, "%-8s %-13s %s\n", state, check, strings.ReplaceAll(text, "\n", "; "))
}

func (d *doctor) ok(check, text string)   { d.line("ok", check, text) }
func (d *doctor) note(check, text string) { d.line("note", check, text) }

// gap prints what err says is missing, and under it the fix.
func (d *doctor) gap(check string, err error) {
	d.missing++
	g := &gap{what: err.Error()}
	errors.As(err, &g)
	d.line("MISSING", check, g.what)
	fix := d.system.fix(g.need, claudeCommand(d.settings.claudeBin))
	if fix == nil && g.hint != "" {
		fix = []string{g.hint}
	}
	for _, l := range fix {
		fmt.Fprintf(d.out, "%9s%s\n", "", l)
	}
}

// tool prints the version of pr-review itself, and whether a newer release is
// out when that can be found out.
func (d *doctor) tool(ctx context.Context) {
	const check = "pr-review"
	have, ok := releasedVersion()
	if !ok {
		d.ok(check, versionText())
		return
	}
	ctx, cancel := context.WithTimeout(ctx, releaseTimeout)
	defer cancel()
	if latest, err := latestRelease(ctx); err == nil && newer(latest, have) {
		d.note(check, isOut(latest, have))
		return
	}
	d.ok(check, have)
}

func (d *doctor) git(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, programTimeout)
	defer cancel()
	if v, err := checkGit(ctx); err != nil {
		d.gap("git", err)
	} else {
		d.ok("git", v)
	}
}

func (d *doctor) claude(ctx context.Context) {
	const code, login = "Claude Code", "Claude login"
	r, err := usableClaude(ctx, d.settings.claudeBin)
	if err != nil {
		d.gap(code, err)
		d.note(login, "not checked: it needs a Claude Code this tool can use")
		return
	}
	d.ok(code, r.Bin)
	ctx, cancel := context.WithTimeout(ctx, programTimeout)
	defer cancel()
	switch in, err := r.LoggedIn(ctx); {
	case err != nil:
		d.note(login, err.Error())
	case !in:
		d.gap(login, &gap{what: "Claude Code is not logged in", need: needClaudeLogin})
	default:
		d.ok(login, "logged in")
	}
}

// usableClaude is the Claude Code of findClaude, when it has the flags a Round
// passes.
func usableClaude(ctx context.Context, claudeBin string) (claude.Runner, error) {
	bin, err := findClaude(claudeBin)
	if err != nil {
		return claude.Runner{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, programTimeout)
	defer cancel()
	r := review.HideTokens(claude.Runner{Bin: bin})
	switch missing, err := r.MissingFlags(ctx); {
	case err != nil:
		return r, &gap{what: fmt.Sprintf("%s: %v", bin, err), need: needClaudeUpdate}
	case len(missing) > 0:
		return r, &gap{what: fmt.Sprintf("%s is too old: it has no %s", bin, strings.Join(missing, ", ")), need: needClaudeUpdate}
	}
	return r, nil
}

func (d *doctor) github(ctx context.Context) {
	const check = "GitHub token"
	ghCtx, cancel := context.WithTimeout(ctx, ghTimeout)
	defer cancel()
	token, source, err := githubToken(ghCtx)
	if errors.Is(err, context.DeadlineExceeded) {
		err = &gap{what: fmt.Sprintf("gh did not answer within %s: a keychain or login prompt may be waiting", ghTimeout),
			hint: "run gh auth status in this terminal and answer what it asks, or set GH_TOKEN"}
	}
	if err != nil {
		d.gap(check, err)
		return
	}
	ctx, cancel = context.WithTimeout(ctx, githubTimeout)
	defer cancel()
	login, err := review.Publisher{BaseURL: githubAPI,
		TokenFunc: func(context.Context) (string, error) { return token, nil }}.Login(ctx)
	switch {
	case errors.Is(err, review.ErrUnauthorized):
		g := &gap{what: "GitHub refuses the token of " + source, need: needGHLogin}
		switch source {
		case fromGHToken:
			g.need, g.hint = needHint, "set GH_TOKEN to a valid token, or unset it to use the gh login"
		case fromGitHubToken: // gh auth login refuses to run while it is set
			g.need, g.hint = needHint, "unset GITHUB_TOKEN and run gh auth login, or set GH_TOKEN to a valid token"
		}
		d.gap(check, g)
	case err != nil:
		d.note(check, fmt.Sprintf("from %s; its account could not be read (%s)", source, onOneLine(err.Error())))
	default:
		d.ok(check, fmt.Sprintf("from %s, account %s", source, onOneLine(login)))
	}
}

func (d *doctor) disk() {
	const check = "disk space"
	var dirs storage
	root, err := dirs.placeDefaults()
	if err != nil {
		d.gap(check, err)
		return
	}
	writable := dirs.checkWritable()
	if writable != nil {
		d.gap(check, writable)
	}
	minFree := d.settings.minFreeBytes
	if minFree == 0 {
		d.note(check, "not checked: PR_REVIEW_MIN_FREE_MB is wrong")
		return
	}
	if err := review.CheckRoundSpace(minFree, dirs.work, dirs.mirror); err != nil {
		d.gap(check, &gap{what: strings.TrimPrefix(err.Error(), "review: replay: "),
			hint: "free some disk space, or set PR_REVIEW_MIN_FREE_MB to a lower number of megabytes"})
		return
	}
	if writable == nil {
		d.ok(check, fmt.Sprintf("at least %d MB free for %s", (minFree+review.RoundReserveBytes)>>20, root))
	}
}

// environment prints wrong, what readSettings refuses.
func (d *doctor) environment(wrong error) {
	const check = "settings"
	var each settingErrors
	if !errors.As(wrong, &each) {
		d.ok(check, "every environment variable is valid or not set")
		return
	}
	texts := make([]string, len(each))
	for i, e := range each {
		texts[i] = e.Error()
		if !strings.Contains(texts[i], e.variable) {
			texts[i] = e.variable + ": " + texts[i]
		}
	}
	d.gap(check, &gap{what: strings.Join(texts, "\n"), hint: "correct the environment variable, or unset it to use the default"})
}

// path checks that the shell finds the running binary.
func (d *doctor) path() {
	const check = "PATH"
	exe, err := executable()
	if err != nil {
		d.note(check, "not checked: "+err.Error())
		return
	}
	dir := filepath.Dir(exe)
	// A link to the binary, in another folder, is as good.
	if found, err := exec.LookPath(filepath.Base(exe)); err == nil && sameFile(found, exe) {
		d.ok(check, "holds "+filepath.Dir(found))
		return
	}
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if sameFile(p, dir) {
			d.ok(check, "holds "+dir)
			return
		}
	}
	d.note(check, dir+", the folder of this pr-review, is not on your PATH")
}

func sameFile(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}
