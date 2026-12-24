// pr-review reviews a pull request at one commit with Claude and writes the
// Review to local files. It posts to GitHub only with run -post.
//
//	pr-review run   <pull request URL> [-sha <sha>] [-round 1] [-observe] [-out <dir>] [-work <dir>] [-mirror <dir>] [-keep] [-post] [-lang <language>] [-companion <owner>/<repo>:<path>]...
//	pr-review cases -repo <owner>/<repo> -bot 'review-bot[bot]' [-since 2026-09-01]
//	pr-review maintain [-out <dir>] [-work <dir>] [-mirror <dir>] [-older-than 6h]
//	pr-review doctor
//	pr-review version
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
// -companion or PR_REVIEW_COMPANIONS. Once a Round was posted from -out, a run
// without -post and -round runs the same next Round -post would, to be read
// first.
//
// -lang sets the Review language: auto (the language of the pull request's
// title and description), or a language by name or code, such as Japanese or
// vi. Without it, language: in the reviewed repository's .github/pr-review.yml
// at the base commit decides, then PR_REVIEW_LANG, then auto. run prints the
// language and what decided it.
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
// Claude session and makes one request to GitHub, which reads the token's own
// account. It exits 1 when anything is MISSING.
//
// version prints the version of the binary: its release, or dev when it was
// built from a clone.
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
// 1 on error.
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

const usage = `usage:
  pr-review run   <pull request URL> [-sha <sha>] [-round 1] [-observe] [-out <dir>] [-work <dir>] [-mirror <dir>] [-keep] [-post] [-lang <language>] [-companion <owner>/<repo>:<path>]...
  pr-review cases -repo <owner>/<repo> -bot 'review-bot[bot]' [-since 2026-09-01]
  pr-review maintain [-out <dir>] [-work <dir>] [-mirror <dir>] [-older-than 6h]
  pr-review doctor
  pr-review version

doctor says whether this machine has all a Round needs, and how to get what is
missing. It changes nothing.
run also takes -repo <owner>/<repo> -pr <n> instead of the URL. It needs Claude
Code and git 2.45 or later.
Everything is kept under ~/.pr-review: Reviews in out (-out), Workspaces in work
(-work), repositories in mirrors (-mirror).
-lang is auto or a language, such as vi or Japanese; it comes before language: in
the repository's .github/pr-review.yml, then PR_REVIEW_LANG, then auto.

environment: GH_TOKEN (for run and cases; not set, they use the token of the gh
login), CLAUDE_BIN (default claude),
PR_REVIEW_PROMPTS_DIR (instead of the built-in prompts),
PR_REVIEW_MODEL_HUNT, PR_REVIEW_MODEL_VERIFY,
PR_REVIEW_REPOS (comma-separated <owner>/<repo> or <owner>/*, repositories that
may be loaded besides the one under review),
PR_REVIEW_COMPANIONS (comma-separated <owner>/<repo>:<path>),
PR_REVIEW_LANG (Review language when neither -lang nor the repository sets it),
PR_REVIEW_MIN_FREE_MB (default 2048), PR_REVIEW_VERIFY_CONCURRENCY (1 to 12, default 6),
USAGE_PAUSE_PERCENT (default 95, 0 turns it off)
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 1
	}
	switch args[0] {
	case "run":
		return runCmd(ctx, args[1:], stdout, stderr)
	case "cases":
		return casesCmd(ctx, args[1:], stdout, stderr)
	case "maintain":
		return maintainCmd(ctx, args[1:], stdout, stderr)
	case "doctor":
		return doctorCmd(ctx, args[1:], stdout, stderr)
	case "version":
		return versionCmd(args[1:], stdout, stderr)
	default:
		fmt.Fprint(stderr, usage)
		return 1
	}
}

func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	return fs
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "error:", err)
	return 1
}

func bad(stderr io.Writer, msg string) int {
	fmt.Fprintf(stderr, "error: %s\n\n%s", msg, usage)
	return 1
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
	fs := newFlags("run", stderr)
	repoFlag := fs.String("repo", "", "owner/repo")
	pr := fs.Int("pr", 0, "pull request number")
	sha := fs.String("sha", "", "commit to review (default: the pull request's head)")
	round := fs.Int("round", 1, "Round number")
	observe := fs.Bool("observe", false, "Observe mode")
	dirs := storageFlags(fs)
	keep := fs.Bool("keep", false, "keep the Workspace after the Round")
	post := fs.Bool("post", false, "post the Review on the pull request as the token's user")
	lang := fs.String("lang", "", "Review language: auto, or a name or code such as vi")
	var companions []review.CompanionSpec
	fs.Func("companion", "companion repository <owner>/<repo>:<path> (repeatable)", func(v string) error {
		c, err := review.ParseCompanionFlag(v)
		if err == nil {
			companions = append(companions, c)
		}
		return err
	})
	urls, err := parseMixed(fs, args)
	if err != nil {
		return 1
	}
	tn, err := loadTuning()
	if err != nil {
		return bad(stderr, err.Error())
	}
	companions = append(companions, tn.companions...)
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	t, err := namedPullRequest(urls, *repoFlag, *pr, set["repo"], set["pr"])
	if err != nil {
		return bad(stderr, err.Error())
	}
	if t.Number <= 0 || *round <= 0 {
		return bad(stderr, "-pr and -round must be positive")
	}
	roundSet := set["round"]
	if *post && roundSet {
		return bad(stderr, "-post picks the Round itself; leave out -round")
	}
	language, err := languageChoice(*lang, set["lang"], os.Getenv("PR_REVIEW_LANG"))
	if err != nil {
		return bad(stderr, err.Error())
	}
	if err := dirs.fillDefaults(); err != nil {
		return fail(stderr, err)
	}
	claudeBin, err := findClaude()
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
	if t.SHA == "" {
		p, err := c.PullRequest(ctx, t)
		if err != nil {
			return fail(stderr, err)
		}
		t.SHA = p.HeadSHA
	}
	if _, err := review.ParseArgs(t.String()); err != nil {
		return bad(stderr, "-sha must be a full 40-character lowercase commit sha")
	}

	poster := review.LocalPoster{OutDir: dirs.out, Lang: language, Warn: func(w string) { fmt.Fprintf(stdout, "warning   %s\n", w) }, Pub: review.Publisher{
		BaseURL: githubAPI, TokenFunc: func(context.Context) (string, error) { return c.Token, nil }}}
	var plan review.PostPlan
	if *post {
		if plan, err = poster.Plan(ctx, t); err != nil {
			return fail(stderr, err)
		}
		for _, w := range plan.Warnings {
			fmt.Fprintf(stdout, "warning   %s\n", w)
		}
		if plan.Posted != nil {
			fmt.Fprintf(stdout, "posted    already, round %d: %s\n", plan.Round, plan.Posted.URL)
			return 0
		}
		*round = plan.Round
		if len(companions) == 0 {
			saved, err := poster.Saved(plan, *observe)
			if err != nil {
				return fail(stderr, err)
			}
			if saved != nil {
				fmt.Fprintf(stdout, "saved     %s: posting it, no new review\n", saved.JSONOut)
				fmt.Fprintf(stdout, "language  %s\n", languageText(saved.Language))
				return postReview(ctx, poster, plan, *saved, *observe, stdout, stderr)
			}
		}
		fmt.Fprintf(stdout, "round     %d: no saved result, reviewing now and posting\n", plan.Round)
	} else if !roundSet && poster.HasRecords(t) {
		// The Round -post would run, so that its result can be read first.
		next, err := poster.Plan(ctx, t)
		switch {
		case err != nil:
			fmt.Fprintf(stdout, "warning   reviewing as round 1, without earlier rounds: %v\n", err)
		case next.Posted != nil:
			fmt.Fprintf(stdout, "posted    already, round %d: %s\n", next.Round, next.Posted.URL)
			return 0
		default:
			plan, *round = next, next.Round
			for _, w := range plan.Warnings {
				fmt.Fprintf(stdout, "warning   %s\n", w)
			}
			fmt.Fprintf(stdout, "round     %d: %d earlier findings to recheck\n", plan.Round, len(plan.Prior))
		}
	}

	pausePercent, err := usagePausePercent()
	if err != nil {
		return fail(stderr, err)
	}
	res, err := review.Replay(ctx, review.ReplayConfig{
		Client:     c,
		Allow:      tn.allowed(t.Owner, t.Repo),
		RemoteBase: remoteBase,
		Runner:     claude.Runner{Bin: claudeBin, PausePercent: pausePercent},
		PromptsDir: env("PR_REVIEW_PROMPTS_DIR", ""),
		Models:     tn.models,
		WorkDir:    dirs.work,
		OutDir:     dirs.out,
		MirrorDir:  dirs.mirror,
		Round:      *round,
		Observe:    *observe,

		KeepWorkspace:     *keep,
		MinFreeBytes:      tn.minFreeBytes,
		VerifyConcurrency: tn.verifyConcurrency,
		Companions:        companions,
		Lang:              language,
		Prior:             plan.Prior,
		Withdrawn:         plan.Withdrawn,
	}, t)
	if err != nil {
		return fail(stderr, err)
	}

	code := report(stdout, res, *keep)
	if !*post || res.Skipped != "" || code != 0 {
		return code
	}
	return postReview(ctx, poster, plan, res, *observe, stdout, stderr)
}

// postReview posts res and prints where it is.
func postReview(ctx context.Context, p review.LocalPoster, plan review.PostPlan, res review.ReplayResult, observe bool, stdout, stderr io.Writer) int {
	rv, err := p.Post(ctx, plan, res, observe)
	if err != nil {
		return fail(stderr, fmt.Errorf("review not posted: %w", err))
	}
	fmt.Fprintf(stdout, "posted    round %d as %s: %s\n", plan.Round, plan.Login, rv.URL)
	return 0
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
			fmt.Fprintf(stdout, "warning   %s\n", w)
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
		fmt.Fprintf(stdout, "warning   %s\n", w)
	}
	if len(res.Stages) > 0 {
		fmt.Fprintf(stdout, "transcripts %s\n", strings.TrimSuffix(res.Stages[0].Transcript, ".hunt.jsonl")+".{hunt,recheck-<n>,verify-<n>}.jsonl")
	}
	if len(res.Forbidden) > 0 {
		fmt.Fprintf(stdout, "WARNING: tools outside the allowed list were used: %s\n", strings.Join(res.Forbidden, ", "))
		return 2
	}
	return 0
}

func casesCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("cases", stderr)
	repoFlag := fs.String("repo", "", "owner/repo")
	bot := fs.String("bot", "", "login of the review bot whose comments to list (required)")
	sinceFlag := fs.String("since", "", "only comments created on or after this date (YYYY-MM-DD)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	owner, repo, ok := splitRepo(*repoFlag)
	if !ok || fs.NArg() > 0 {
		return bad(stderr, "-repo must be owner/repo")
	}
	if strings.TrimSpace(*bot) == "" {
		return bad(stderr, "-bot is required: give the login of the review bot whose comments to list, such as 'review-bot[bot]'")
	}
	var since time.Time
	if *sinceFlag != "" {
		var err error
		if since, err = time.Parse("2006-01-02", *sinceFlag); err != nil {
			return bad(stderr, "-since must be YYYY-MM-DD")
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
			bc.PR, tsv(bc.CommitSHA), tsv(bc.Path), bc.Line, tsv(bc.Title), tsv(bc.URL))
	}
	return 0
}

// maintainCmd removes the Workspaces left behind under -work and the
// temporary Review files under -out, then, for each mirror under -mirror,
// removes the leftovers of killed fetches and repacks it, printing each
// thing it did. It goes on after a failure and returns 1 when anything
// failed.
func maintainCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("maintain", stderr)
	dirs := storageFlags(fs)
	olderThan := fs.Duration("older-than", 6*time.Hour, "remove what was not modified for this long (at least 1h)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if fs.NArg() > 0 {
		return bad(stderr, "maintain takes no arguments")
	}
	if *olderThan < review.MinSweepAge {
		return bad(stderr, fmt.Sprintf("-older-than must be at least %s: a running Round may leave its Workspace unchanged for up to %s", review.MinSweepAge, review.HuntTimeout))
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

// tsv keeps a field on one line and in one column.
func tsv(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\t' || r == '\n' || r == '\r' }), " ")
}
