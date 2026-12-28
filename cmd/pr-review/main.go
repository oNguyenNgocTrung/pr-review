// pr-review reviews a pull request at one commit with Claude and writes the
// Review to local files. It posts to GitHub only with run -post.
//
//	pr-review run   <pull request URL> [-sha <sha>] [-round 1] [-observe] [-out <dir>] [-work <dir>] [-mirror <dir>] [-keep] [-post] [-quiet] [-watch [-idle 30m] [-max-rounds 5]] [-lang <language>] [-companion <owner>/<repo>:<path>]...
//	pr-review cases -repo <owner>/<repo> -bot 'review-bot[bot]' [-since 2026-09-01]
//	pr-review maintain [-out <dir>] [-work <dir>] [-mirror <dir>] [-older-than 6h]
//	pr-review doctor
//	pr-review update [-check] [-version <tag>]
//	pr-review uninstall [-data] [-yes]
//	pr-review version
//	pr-review help  [<command>]
//
// run takes the URL of the pull request, such as
// https://github.com/acme/app/pull/12, or -repo <owner>/<repo> -pr <n>. Flags
// may come before or after the URL.
//
// run needs Claude Code and git 2.45 or later, and stops before it reaches the
// network when one is missing.
//
// run and maintain keep everything under ~/.pr-review: Reviews, Transcripts
// and the records of posted Rounds in out, Workspaces in work, the
// repositories' bare mirrors in mirrors. -out, -work and -mirror each move
// one part. run prints the path of the Review file it wrote.
//
// run -post posts the Review on the pull request as the token's user (see
// review.LocalPoster). It picks the Round itself, so it excludes -round, and a
// commit it already reviewed gets nothing. A result saved by an earlier run of
// the same commit is posted without calling Claude again, unless it was made
// with another setting of the Review language or companions are given with
// -companion or PR_REVIEW_COMPANIONS. After the Review it answers the replies
// written in the threads of earlier Findings (see review.LocalPoster.Answer).
// Once a Round was posted from -out, a run without -post and -round runs the
// same next Round -post would, to be read first.
//
// -lang sets the Review language: auto (the language of the pull request's
// title and description), or a language by name or code, such as Japanese or
// vi. Without it, language: in the reviewed repository's .github/pr-review.yml
// at the base commit decides, then PR_REVIEW_LANG, then auto. run prints the
// language and what decided it.
//
// While a Round runs, run says on stderr which phase it is in, which Claude
// calls started and ended and, in between, that it is alive: a status line on a
// terminal, a line every 30 seconds elsewhere. -quiet turns that off. stdout is
// the same either way. A Round never waits for a stderr that takes no output;
// the error run ends with does, until stderr takes it or run is interrupted.
//
// run -watch runs a Round on the head, then one on each new head, until the pull
// request is merged or closed, nothing was pushed for -idle, -max-rounds Rounds
// were started, the usage check ended a Round, a tool outside the allowed list
// was used, or it is interrupted (see watch). A head whose Round cannot start
// because of a failure of GitHub that can pass (see review.GitHubError) is tried
// again every minute; any other failure is not tried again.
//
// maintain removes what Rounds and fetches left behind, older than
// -older-than (at least 1h): Workspaces (see review.SweepWorkspaces),
// temporary Review files (review.SweepTempFiles) and, in each mirror,
// leftovers of killed fetches (review.Mirror.RemoveFetchLeftovers); then it
// repacks every mirror (review.Mirror.Repack). It needs no token and
// reaches no network.
//
// run and cases call GitHub with GH_TOKEN when it is set, otherwise with the
// token of the gh login (gh auth token).
//
// cases lists a review bot's inline comments in the repository it is given,
// and reads no other.
//
// doctor checks all run needs, with the code run refuses a start with, and
// prints a line per check: ok, MISSING (run would fail; the lines after it say
// how to fix it on this operating system) or note. It changes nothing, starts no
// Claude session. It makes one request to GitHub's API, which reads the token's
// own account, and one for the version of the latest release. It exits 1 when anything is MISSING.
//
// update replaces the running binary with the latest release, or the one of
// -version, by running the install.sh it carries (see prreview.Installer).
//
// uninstall removes the running binary and, with -data, ~/.pr-review, after a
// question that -yes answers.
//
// version prints the version of the binary: the tag of a release, the module
// version of a build made by go install <module>@<version>, or dev.
//
// PR_REVIEW_DOWNLOAD_BASE is where doctor and update look for releases, as in
// install.sh.
//
// Environment: GH_TOKEN, CLAUDE_BIN (default claude), PR_REVIEW_PROMPTS_DIR (a
// folder with SKILL.md, verify.md, recheck.md and lessons.md, used instead of
// the built-in prompts), PR_REVIEW_MODEL_HUNT, PR_REVIEW_MODEL_VERIFY, PR_REVIEW_REPOS (comma-separated <owner>/<repo> or
// <owner>/*: repositories run may fetch as companions and submodules, besides
// the one under review), PR_REVIEW_MIN_FREE_MB (free space a Round needs on the
// work and mirror file systems, default 2048), PR_REVIEW_VERIFY_CONCURRENCY
// (verify calls at once, 1 to 12, default review.VerifyConcurrency),
// PR_REVIEW_COMPANIONS (comma-separated <owner>/<repo>:<path>, added to the
// -companion flags), PR_REVIEW_LANG (see -lang), USAGE_PAUSE_PERCENT (stop once
// this much of a Claude usage limit is used, or extra usage pays; default 95, 0
// turns it off).
//
// Exit code of run: 0 done, 2 when a tool outside the allowed list was used,
// 1 on error. With -watch: 0 when it stopped for one of the reasons above and
// nothing failed, 1 when a Round failed, a head got none because of an error or
// the watch could not start, 2 as without it.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/claude"
	"github.com/oNguyenNgocTrung/pr-review/review"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), endSignals()...)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// endSignals are the signals that end the command. main cancels the context of
// the command on each, which stops its Claude calls and fetches. A hangup, sent
// when the terminal closes, is one of them unless it was ignored at the start, as
// under nohup: asking to be notified of it would end that.
func endSignals() []os.Signal {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	return signals
}

// fail prints err on one line, whatever it holds of an answer of GitHub or
// Claude, and returns the exit code.
func fail(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "error:", onOneLine(err.Error()))
	return 1
}

// warn prints a warning that a Round goes on after, on one line as fail does.
func warn(stdout io.Writer, text string) {
	fmt.Fprintf(stdout, "warning   %s\n", onOneLine(text))
}

// splitRepo parses "owner/repo"; ok is false when GitHub could have no
// repository of that name.
func splitRepo(s string) (owner, repo string, ok bool) {
	t, err := review.ParseArgs(s + "#1@" + strings.Repeat("0", 40))
	return t.Owner, t.Repo, err == nil
}

// githubAPI ("" is the real one) and remoteBase are replaced by tests.
var githubAPI, remoteBase = "", "https://github.com"

func runCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("run", stdout, stderr)
	repoFlag := fs.String("repo", "", "the repository, as `<owner>/<repo>`, with -pr instead of the URL")
	pr := fs.Int("pr", 0, "number `<n>` of the pull request, with -repo")
	sha := fs.String("sha", "", "the commit to review, as a full `<sha>` (default: the pull request's head)")
	round := fs.Int("round", 1, "Round number `<n>`, not with -post (default: the next after one you posted, otherwise 1)")
	observe := fs.Bool("observe", false, "say in the Review that its Findings should not hold back a merge")
	dirs := storageFlags(fs.FlagSet)
	keep := fs.Bool("keep", false, "keep the Workspace after the Round")
	post := fs.Bool("post", false, "post the Review, and answers to replies, on the pull request as the token's user")
	lang := fs.String("lang", "", "Review `<language>`: auto, or a name or code such as Japanese or vi")
	quiet := fs.Bool("quiet", false, "do not show on standard error what the Round is doing")
	watching := fs.Bool("watch", false, "after the Round, wait for pushes and review each new head")
	idle := fs.Duration("idle", defaultIdle, "with -watch: stop when nothing is pushed for this `<duration>`")
	maxRounds := fs.Int("max-rounds", defaultMaxRounds, "with -watch: stop after this many Rounds, `<n>`")
	var companions []review.CompanionSpec
	fs.Func("companion", "load another repository as context: `<owner>/<repo>:<path>` (repeatable)", func(v string) error {
		c, err := review.ParseCompanionFlag(v)
		if err == nil {
			companions = append(companions, c)
		}
		return err
	})
	urls, code, ok := fs.parse(args)
	if !ok {
		return code
	}
	st, err := readSettings()
	if err != nil {
		return fs.bad(err.Error())
	}
	companions = append(companions, st.companions...)
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	t, err := namedPullRequest(urls, *repoFlag, *pr, set["repo"], set["pr"])
	if err != nil {
		return fs.bad(err.Error())
	}
	if t.Number <= 0 || *round <= 0 {
		return fs.bad("-pr and -round must be positive")
	}
	if *post && set["round"] {
		return fs.bad("-post picks the Round itself; leave out -round")
	}
	switch {
	case *watching && (set["sha"] || set["round"]):
		return fs.bad("-watch reviews each head of the pull request; leave out -sha and -round")
	case !*watching && (set["idle"] || set["max-rounds"]):
		return fs.bad("-idle and -max-rounds go with -watch")
	case *idle <= 0:
		return fs.bad("-idle must be positive")
	case *maxRounds <= 0:
		return fs.bad("-max-rounds must be positive")
	}
	language, err := languageChoice(*lang, set["lang"], st.language)
	if err != nil {
		return fs.bad(err.Error())
	}
	if err := dirs.fillDefaults(); err != nil {
		return fail(stderr, err)
	}
	claudeBin, err := findClaude(st.claudeBin)
	if err != nil {
		return fail(stderr, err)
	}
	if _, err := checkGit(ctx); err != nil {
		return fail(stderr, err)
	}
	c, err := client(ctx)
	if err != nil {
		return fail(stderr, err)
	}

	t.SHA = *sha
	if t.SHA == "" && !*watching {
		p, err := c.PullRequest(ctx, t)
		if err != nil {
			return fail(stderr, err)
		}
		t.SHA = p.HeadSHA
	}
	if _, err := review.ParseArgs(t.String()); err != nil && !*watching {
		return fs.bad("-sha must be a full 40-character lowercase commit sha")
	}

	var shown *progress // nil: progress is off
	if !*quiet {
		shown = startProgress(ctx, stderr)
		defer shown.stop()
		stdout, stderr = shown.beside(stdout), shown.errors(stderr)
	}
	r := &rounds{
		replay: review.ReplayConfig{
			Client:     c,
			Allow:      st.allowed(t.Owner, t.Repo),
			RemoteBase: remoteBase,
			Runner:     claude.Runner{Bin: claudeBin, PausePercent: st.pausePercent},
			PromptsDir: st.promptsDir,
			Models:     st.models,
			WorkDir:    dirs.work,
			OutDir:     dirs.out,
			MirrorDir:  dirs.mirror,
			Observe:    *observe,

			KeepWorkspace:     *keep,
			MinFreeBytes:      st.minFreeBytes,
			VerifyConcurrency: st.verifyConcurrency,
			Companions:        companions,
			Lang:              language,
			Progress:          shown.observer(),
		},
		poster: review.LocalPoster{OutDir: dirs.out, Lang: language, LeaveAsIs: true, Warn: func(text string) { warn(stdout, text) }, Pub: review.Publisher{
			BaseURL: githubAPI, TokenFunc: func(context.Context) (string, error) { return c.Token, nil }}},
		post:   *post,
		stdout: stdout,
		shown:  shown,
	}
	if set["round"] {
		r.number = *round
	}
	if *watching {
		w := &watch{rounds: r, target: t, idle: *idle, maxRounds: *maxRounds, clock: watchClock, shown: shown, stderr: stderr}
		return w.run(ctx)
	}
	u := r.run(ctx, t, func(int) {})
	if u.err != nil {
		fail(stderr, u.err)
	}
	return u.exitCode()
}

// report prints the summary of res.
func report(stdout io.Writer, res review.ReplayResult, keep bool) int {
	if res.Skipped != "" {
		fmt.Fprintf(stdout, "target    %s\n", res.Target)
		fmt.Fprintf(stdout, "language  %s\n", languageText(res.Language))
		fmt.Fprintf(stdout, "skipped   %s: no review\n", res.Skipped)
		fmt.Fprintf(stdout, "timing    %s\n", res.Timing)
		fmt.Fprintf(stdout, "context   %s\n", res.Context)
		if keep || res.Workspace != "" {
			fmt.Fprintf(stdout, "workspace %s\n", res.Workspace)
		}
		for _, w := range res.Warnings {
			warn(stdout, w)
		}
		return 0
	}
	gate := "open"
	if !res.GateOpen {
		gate = "closed"
	}
	p0, p1, p2 := review.Count(res.Open)
	fmt.Fprintf(stdout, "target    %s\n", res.Target)
	fmt.Fprintf(stdout, "language  %s\n", languageText(res.Language))
	fmt.Fprintf(stdout, "score     %d/5\n", res.Score)
	fmt.Fprintf(stdout, "diff      %d parts, %d not read\n", res.DiffParts, len(res.DiffPartsUnread))
	fmt.Fprintf(stdout, "gate      %s\n", gate)
	fmt.Fprintf(stdout, "findings  %d open (P0 %d, P1 %d, P2 %d), %d rejected, %d inline\n",
		len(res.Open), p0, p1, p2, len(res.Data.Rejected), len(res.Review.Comments))
	accepted := 0
	if res.Decisions != nil {
		accepted = len(res.Decisions.Accepted)
	}
	fmt.Fprintf(stdout, "accepted  %d left as is\n", accepted)
	fmt.Fprintf(stdout, "held back %d small findings in files unchanged since the last posted round\n", len(res.HeldBack))
	fmt.Fprintf(stdout, "unverified %d need a human check\n", len(res.Unverified))
	failed, rechecks := 0, 0
	for _, st := range res.Stages {
		if strings.HasPrefix(st.Name, "recheck-") {
			rechecks++
		}
		if st.Err != "" {
			failed++
		}
	}
	fmt.Fprintf(stdout, "stages    %d (1 hunt, %d recheck, %d verify), %d failed\n", len(res.Stages), rechecks, len(res.Stages)-1-rechecks, failed)
	fmt.Fprintf(stdout, "cost      $%.4f in total, %s\n", res.CostUSD, time.Duration(res.DurationMS)*time.Millisecond)
	fmt.Fprintf(stdout, "timing    %s\n", res.Timing)
	fmt.Fprintf(stdout, "markdown  %s\n", res.MarkdownOut)
	fmt.Fprintf(stdout, "json      %s\n", res.JSONOut)
	fmt.Fprintf(stdout, "context   %s\n", res.Context)
	if res.ConfigProblem != "" {
		fmt.Fprintf(stdout, "config    %q\n", res.ConfigProblem)
	}
	for _, c := range res.Companions {
		if c.Loaded {
			asOf := res.CompanionsAsOf.UTC().Format(time.RFC3339)
			if res.CompanionsAsOfNote != "" {
				asOf += "; " + res.CompanionsAsOfNote
			}
			fmt.Fprintf(stdout, "companion %q %s@%.7s loaded %d files (as of %s)\n", c.Path, c.Repo, c.SHA, c.Files, asOf)
		} else {
			fmt.Fprintf(stdout, "companion %q not loaded: %q\n", c.Path, c.Reason)
		}
	}
	for _, s := range res.Submodules {
		branch, changed := "not-on-default-branch", ""
		if s.OnDefaultBranch {
			branch = "default-branch"
		}
		if s.Changed {
			changed = " changed"
		}
		if s.Loaded {
			fmt.Fprintf(stdout, "submodule %q %s@%.7s loaded %d files %s%s\n", s.Path, s.Repo, s.SHA, s.Files, branch, changed)
		} else {
			fmt.Fprintf(stdout, "submodule %q not loaded%s: %q\n", s.Path, changed, s.Reason)
		}
	}
	if keep || res.Workspace != "" {
		fmt.Fprintf(stdout, "workspace %s\n", res.Workspace)
	}
	for _, w := range res.Warnings {
		warn(stdout, w)
	}
	if len(res.Stages) > 0 {
		fmt.Fprintf(stdout, "transcripts %s\n", strings.TrimSuffix(res.Stages[0].Transcript, ".hunt.jsonl")+".{hunt,recheck-<n>,verify-<n>}.jsonl")
	}
	if len(res.Forbidden) > 0 {
		fmt.Fprintf(stdout, "WARNING: tools outside the allowed list were used: %s\n", onOneLine(strings.Join(res.Forbidden, ", ")))
		return 2
	}
	return 0
}

func casesCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("cases", stdout, stderr)
	repoFlag := fs.String("repo", "", "the repository, as `<owner>/<repo>` (required)")
	bot := fs.String("bot", "", "`<login>` of the review bot whose comments to list (required)")
	sinceFlag := fs.String("since", "", "only comments created on or after this `<date>` (YYYY-MM-DD)")
	rest, code, ok := fs.parse(args)
	if !ok {
		return code
	}
	owner, repo, ok := splitRepo(*repoFlag)
	if !ok || len(rest) > 0 {
		return fs.bad("-repo must be owner/repo")
	}
	if strings.TrimSpace(*bot) == "" {
		return fs.bad("-bot is required: give the login of the review bot whose comments to list, such as 'review-bot[bot]'")
	}
	var since time.Time
	if *sinceFlag != "" {
		var err error
		if since, err = time.Parse("2006-01-02", *sinceFlag); err != nil {
			return fs.bad("-since must be YYYY-MM-DD")
		}
	}
	c, err := client(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	comments, err := c.BotComments(ctx, owner, repo, *bot, since)
	if err != nil {
		return fail(stderr, err)
	}
	for _, bc := range comments {
		fmt.Fprintf(stdout, "%d\t%s\t%s\t%d\t%s\t%s\n",
			bc.PR, onOneLine(bc.CommitSHA), onOneLine(bc.Path), bc.Line, onOneLine(bc.Title), onOneLine(bc.URL))
	}
	return 0
}

// maintainCmd removes the Workspaces left behind under -work and the
// temporary Review files under -out, then, for each mirror under -mirror,
// removes the leftovers of killed fetches and repacks it, printing each
// thing it did. It goes on after a failure and returns 1 when anything
// failed.
func maintainCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("maintain", stdout, stderr)
	dirs := storageFlags(fs.FlagSet)
	olderThan := fs.Duration("older-than", 6*time.Hour, "remove what was not modified for this `<duration>`, at least 1h")
	if code, ok := fs.parseNoArguments(args); !ok {
		return code
	}
	if *olderThan < review.MinSweepAge {
		return fs.bad(fmt.Sprintf("-older-than must be at least %s: a running Round may leave its Workspace unchanged for up to %s", review.MinSweepAge, review.HuntTimeout))
	}
	if err := dirs.fillDefaults(); err != nil {
		return fail(stderr, err)
	}
	code := 0
	now := time.Now()
	printRemoved := func(removed []string, err error) {
		for _, p := range removed {
			fmt.Fprintf(stdout, "removed   %s\n", p)
		}
		if err != nil {
			code = fail(stderr, err)
		}
	}
	printRemoved(review.SweepWorkspaces(dirs.work, *olderThan, now))
	printRemoved(review.SweepTempFiles(dirs.out, *olderThan, now))
	targets, err := review.Mirror{Dir: dirs.mirror}.Targets()
	if err != nil {
		code = fail(stderr, err)
	}
	for _, t := range targets {
		m := review.Mirror{Dir: dirs.mirror}
		printRemoved(m.RemoveFetchLeftovers(ctx, t, *olderThan, now))
		if err := m.Repack(ctx, t); err != nil {
			code = fail(stderr, err)
			continue
		}
		fmt.Fprintf(stdout, "repacked  %s/%s\n", t.Owner, t.Repo)
	}
	return code
}

// onOneLine is text from outside, such as an error of GitHub or a name in a
// Transcript, as the command prints it: within its line and its column, and
// without what could change the terminal. See review.Printable.
func onOneLine(s string) string {
	words := strings.FieldsFunc(s, func(r rune) bool { return r == '\t' || r == '\n' || r == '\r' })
	return review.Printable(strings.Join(words, " "))
}
