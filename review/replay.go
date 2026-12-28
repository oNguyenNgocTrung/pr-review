package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/claude"
)

// AllowedToolNames are the tools every call of a review is given: read-only,
// and none that reaches the network. A call that used another one is
// forbidden (see ReplayResult.Forbidden).
var AllowedToolNames = []string{"Read", "Grep", "Glob"}

// outcomeTool is the tool the CLI adds to return the structured Outcome.
const outcomeTool = "StructuredOutput"

// ReplayConfig is everything Replay needs to run one Round.
type ReplayConfig struct {
	Client     Client
	Allow      Allow
	RemoteBase string        // "https://github.com"; tests use a directory holding the bare repo "<owner>/<repo>.git"
	Runner     claude.Runner // Replay adds "GH_TOKEN" and "GITHUB_TOKEN" to a copy of HideEnv
	// PromptsDir is a directory with SKILL.md, verify.md, recheck.md and,
	// optionally, lessons.md; "" uses the prompts built into the package. The
	// files hold text only: tools, answer shape and limits are the package's.
	PromptsDir string
	Models     Models // an empty field takes DefaultModels' value
	WorkDir    string
	OutDir     string
	MirrorDir  string // required: holds one bare mirror per repository (see Mirror)
	Round      int    // default 1
	Observe    bool
	MaxTurns   int // of the hunt call, default HuntMaxTurns
	// KeepWorkspace keeps the Workspace after the Round; by default it is
	// removed once its context files are copied (see Replay).
	KeepWorkspace bool
	// MinFreeBytes is the free space the file systems of WorkDir and
	// MirrorDir must have for a Round to start, on top of RoundReserveBytes
	// per running Round (see Replay); default 2 GiB.
	MinFreeBytes uint64
	// VerifyConcurrency is how many verify calls run at once; default
	// VerifyConcurrency.
	VerifyConcurrency int
	// Companions are operator-declared companion repositories, added to
	// those of .github/pr-review.yml (see PrepareInput.Companions).
	Companions []CompanionSpec
	// Lang asks for a Review language (see ResolveLanguage). LocalPoster.Lang
	// must be the same value.
	Lang LanguageChoice
	// Prior are the Findings open after the previous Round, Replies attached
	// (see Threads); Withdrawn are those withdrawn in any earlier Round.
	Prior     []PriorFinding
	Withdrawn []Settled
	// Decisions are what people decided about the other previous Findings and
	// about those of Prior (see Publisher.Previous). nil says that the caller does
	// not look for that; otherwise the Review tells how to leave a Finding as is.
	Decisions *Decisions
	// Last is what the last posted Round reviewed (see Publisher.Previous). From
	// Round 2 a new P2 in a file unchanged since then is held back, unless a Finding
	// in that file was just rechecked as fixed (see ReplayResult.HeldBack). The zero
	// value holds nothing back.
	Last LastRound
	// QueueMS is how long the Round waited before Replay was called, for a
	// caller that queues Rounds; copied into Timing.QueueMS.
	QueueMS int64
	// Starts, when set, runs once, when Replay has read the pull request and
	// goes on to its first phase. After an error before that, there was no Round.
	Starts func()
	// BeforeClaude, when set, runs once, right before the Round's first
	// Claude call; its error ends the Round without one. A Round that ends
	// earlier (see Skipped) never runs it.
	BeforeClaude func(ctx context.Context) error
	// Progress, when set, is told what happens in the Round while it runs. It
	// has no part in the result.
	Progress Progress
}

// Timing is the wall-clock time, in milliseconds, of each phase of a Round:
// the wait in the queue before Replay (ReplayConfig.QueueMS), the mirror
// sync, Prepare (blob fetches included), the whole recheck phase, the hunt
// call, the whole verify phase, and everything after it (assemble, gate,
// render, context copy, Workspace removal). TotalMS runs from the start of
// Replay until the result files are written; it leaves out QueueMS.
type Timing struct {
	QueueMS   int64 `json:"queue_ms"`
	SyncMS    int64 `json:"sync_ms"`
	PrepareMS int64 `json:"prepare_ms"`
	RecheckMS int64 `json:"recheck_ms"`
	HuntMS    int64 `json:"hunt_ms"`
	VerifyMS  int64 `json:"verify_ms"`
	FinishMS  int64 `json:"finish_ms"`
	TotalMS   int64 `json:"total_ms"`
}

// String prints the phases rounded to the second, like
// "queue 1m · sync 2s · prepare 5s · recheck 40s · hunt 2m4s · verify 1m20s · total 3m37s".
// The queue and the recheck phase are left out when zero.
func (t Timing) String() string {
	ms := func(n int64) string { return seconds(time.Duration(n) * time.Millisecond) }
	var b strings.Builder
	if t.QueueMS != 0 {
		b.WriteString("queue " + ms(t.QueueMS) + " · ")
	}
	fmt.Fprintf(&b, "sync %s · prepare %s · ", ms(t.SyncMS), ms(t.PrepareMS))
	if t.RecheckMS != 0 {
		b.WriteString("recheck " + ms(t.RecheckMS) + " · ")
	}
	fmt.Fprintf(&b, "hunt %s · verify %s · total %s", ms(t.HuntMS), ms(t.VerifyMS), ms(t.TotalMS))
	return b.String()
}

// SkippedDocsOnly is ReplayResult.Skipped for a pull request that changes
// only documentation (see docsOnly).
const SkippedDocsOnly = "only documentation changed"

// UsageLimitError is the error, possibly wrapped, of a Round that a Claude
// call ended because the usage limit was reached, or nearly (see
// claude.Runner.PausePercent). Until is when the limit resets.
type UsageLimitError struct{ Until time.Time }

func (e *UsageLimitError) Error() string {
	return "review: replay: usage limit reached or nearly reached, resets at " + e.Until.Format(time.RFC3339)
}

// defaultMinFreeBytes is ReplayConfig.MinFreeBytes' default.
const defaultMinFreeBytes = 2 << 30

// ErrLowDisk means a file system Replay writes to has less free space than
// ReplayConfig.MinFreeBytes.
var ErrLowDisk = errors.New("review: replay: low disk space")

// ReplayResult is what one replayed Round produced. It is also the content
// of the JSON file Replay writes.
type ReplayResult struct {
	Target Target
	// BaseRef is the pull request's base branch as this Round read it: the
	// one its diff was taken against.
	BaseRef string
	// BaseSHA is the base commit .github/pr-review.yml was read at.
	BaseSHA string
	// Language is the Review language of the Round and what decided it.
	Language ReviewLanguage
	// PriorIDs and WithdrawnIDs are the ids, sorted, of the previous and the
	// withdrawn Findings the Round was given.
	PriorIDs, WithdrawnIDs []string
	// Skipped is empty, or why the Round was skipped (SkippedDocsOnly): then
	// no Claude call was made, no Review rendered and no Review file written,
	// and only Target, Language, Timing, Warnings, the Prepare fields, Context
	// and Workspace are set.
	Skipped  string
	Score    int
	GateOpen bool
	// Open are the previous Findings still open (see Carry), then the new
	// Findings, ordered P0, P1, P2, path, line.
	Open []Finding
	// HeldBack are new Findings that are not raised, in the order of Open: each a
	// P2 in files that did not change since the last posted Round. They have no
	// part in the Score and the Merge Gate, and the next Round does not know them.
	HeldBack []Finding
	// Fixed and Withdrawn are the previous Findings this Round settled.
	Fixed, Withdrawn []Settled
	// Decisions are as given in ReplayConfig.
	Decisions *Decisions `json:",omitempty"`
	// Answers are all that is to be posted after the Review (see
	// Publisher.PostAnswers): those of Decisions.Late, then one for each thread of
	// Decisions.Unanswered whose Finding the Round settled.
	Answers []Answer `json:",omitempty"`
	// Notes say why a previous Finding was kept open without a recheck
	// answer to go by (see Carry). Local output only.
	Notes []string
	// Unverified needs a human check: the Candidates Assemble could not
	// settle, then the Findings the evidence gate dropped.
	Unverified []Unverified
	// Data is as assembled from the calls, before the evidence gate; its
	// Rejected end with those that are a Finding known already (see
	// knownFindings).
	Data       Data
	Review     Review
	CostUSD    float64  // sum over Stages
	DurationMS int64    // Timing.RecheckMS + Timing.HuntMS + Timing.VerifyMS
	Tools      []string // union of the Stages' tools, sorted
	Forbidden  []string // tools outside AllowedToolNames
	// Stages are the hunt call, then one recheck call per previous Finding
	// rechecked, then one verify call per Candidate verified. The recheck
	// calls run before the hunt.
	Stages []Stage
	// SeverityChanges are the confirmed Candidates whose final severity is not
	// the hunt's guess. Local output only, never part of the Review.
	SeverityChanges []SeverityChange
	Submodules      []Submodule // as Prepare recorded them
	// DiffParts is the number of parts the diff was cut into;
	// DiffPartsUnread are the files ("diff/007.patch") of those the hunt
	// call did not read in full.
	DiffParts          int
	DiffPartsUnread    []string
	Companions         []Companion // as Prepare recorded them
	CompanionsAsOf     time.Time   // the date the companions' commits were chosen by
	CompanionsAsOfNote string      // what that date could not take into account
	ConfigProblem      string      // what is wrong with .github/pr-review.yml, if anything
	Workspace          string      // the Workspace left on disk (kept, or not removable); empty once removed
	// Warnings are one line each: an open Finding whose line its file does not
	// have (see placeLines), a Finding moved to another of its places (see
	// goodPlaceFirst), a commit of the last Round that cannot be compared
	// (see ReplayConfig.Last), a hunt answer without a usable Review language,
	// and the steps after the Review files were first written that failed
	// (context copy, Workspace removal). Empty, not nil, when there is none.
	Warnings    []string
	Context     string // <OutDir>/<Key>.context: the context files copied from the Workspace
	MarkdownOut string
	JSONOut     string
	Timing      Timing
}

// Replay runs one review Round on the pull request t (a full Target, SHA
// included) and writes the Review that would be posted to
// <OutDir>/<key>.md and .json, where key is t.Key(Round): unique per
// repository, pull request, commit and Round. It posts nothing to GitHub.
//
// When every changed file is documentation (see docsOnly) the Round stops
// after Prepare: ReplayResult.Skipped is SkippedDocsOnly, no Claude call is
// made and no Review file is written; the Workspace is handled as below.
//
// A Round is three kinds of Claude call. First, each of the first
// MaxRecheck of cfg.Prior (P0, P1, P2, then path, then line) is written,
// Replies included, to <Workspace>/.pr-review/prior/<n>.json, n from 0, and
// gets its own recheck call, whose prompt names only that file: the verify
// call's confinement, limits and model with recheck.md and RecheckSchema.
// Carry turns the answers into the previous Findings still open, fixed and
// withdrawn. When some are still open or any was withdrawn (in this or an
// earlier Round), .pr-review/prior.json is written, {"open": [...],
// "withdrawn": [...]}, Findings without Replies, for the hunt call to leave
// alone; a Finding just rechecked as fixed is not in it. Then the hunt call
// returns Candidates; those already tracked (same as a previous Finding Carry
// kept open, as one withdrawn in this or an earlier Round, or as one in
// cfg.Decisions.Accepted) go into Data.Rejected, unless they name a new place or
// are more severe; one that its verify call finds to be neither follows then (see
// knownFindings). A Candidate without an id of its own gets one that no tracked
// Finding has (see uniqueIDs). An accepted Finding is not rechecked, is named to
// the hunt call in prior.json ("accepted", without who accepted it and why) and
// has no part in the Score, the Merge Gate and Escalated. Each Candidate to verify
// (see Order) is written to .pr-review/candidates/<n>.json, n from 1, and gets its
// own verify call, whose prompt names only that file. In each of the recheck and
// verify phases at most cfg.VerifyConcurrency (default VerifyConcurrency) calls run
// at once, each bounded by
// VerifyMaxBudgetUSD, VerifyMaxTurns and verifyTimeout. Assemble, then Gate,
// turn the verify answers into new Findings, Rejected and Unverified. A
// previous Finding rechecked as fixed that a new Finding has the same id as
// is open again: it leaves Fixed, and Notes say so. An open Finding whose line
// its file does not have is moved to the line meant, or to one of its Evidence
// (see placeLines), and Warnings say so. Of the other places a Finding names, up
// to maxPlaces that are lines of files of the repository are kept, and one of
// them takes the place of a first one that is not (see withPlaces). From Round 2,
// a new P2 whose files are the same as at cfg.Last, and in none of which a Finding
// was just rechecked as fixed, is not open but in HeldBack (see unchangedSince and
// holdBack). The open set is the kept previous Findings then the new ones, ordered
// P0, P1, P2, path, line; the Score, the Merge Gate and the Review use it, and the
// Review says the pull request is Escalated when the Round is 3 or later and the
// Merge Gate is closed. Each call writes its Transcript, even when it fails, to
// <OutDir>/<key>.hunt.jsonl, .recheck-<n>.jsonl or .verify-<n>.jsonl.
//
// A failed hunt call fails the Round and no Review file is written; a failed
// recheck call only keeps its Finding open, and a failed verify call only
// makes its Candidate Unverified. A usage limit hit by any call fails the
// Round with a *UsageLimitError. The Claude process never sees GH_TOKEN or
// GITHUB_TOKEN, whatever cfg.Runner.HideEnv says.
//
// When the Round ends, whether it succeeded, was skipped or failed, pr.json,
// diff.patch, prior.json, prior/ and candidates/ are copied from the Workspace's ContextDir to
// <OutDir>/<key>.context (5 MB at most per file), then the Workspace is
// removed unless cfg.KeepWorkspace. A Round that succeeded writes its Review
// files first: a failed copy or removal then only adds a line to
// ReplayResult.Warnings (the Workspace left behind is in
// ReplayResult.Workspace), and the files are written again with the final
// Timing and Warnings (a failure of that second write is a Warning too). Every error after the Workspace was created names that
// context directory, or the Workspace when it is still there, or says no
// context was saved when the Workspace never held any.
//
// The setting of the Review language (cfg.Lang and .github/pr-review.yml at
// the base commit, see ResolveLanguage) is review_language in pr.json and in
// each prior/<n>.json. The hunt call returns the language it wrote in; what
// usedLanguage makes of it is review_language in each candidates/<n>.json, so
// every verify call of the Round writes in the same one.
//
// Before anything else reaches the network, the file systems of WorkDir and
// MirrorDir must each have cfg.MinFreeBytes free plus RoundReserveBytes for
// each Round of this process still running, this one included, or Replay
// returns ErrLowDisk; the Round holds its RoundReserveBytes until its
// Workspace is removed. Then the previous output files of this Round under
// OutDir are removed (see removeOutput), so a failed Round never leaves an
// earlier run's Review or Transcripts behind. The commits and trees, then the blobs
// Prepare needs, are fetched into the repository's blob-less Mirror under
// cfg.MirrorDir: the only steps that use the token. The Workspace is built
// from the mirror. A submodule whose repository is on cfg.Allow is synced the
// same way into its own mirror, and its source files are written into the
// Workspace as read-only context (see Prepare); ReplayResult.Submodules
// records every submodule entry.
//
// The system prompts come from cfg.PromptsDir or the package itself (see
// loadPrompts) and are passed as an appended system prompt, since restricted
// mode loads no project Skill; the Workspace holds no agent configuration at all.
//
// Once ctx is canceled the Round ends, and its error is context.Canceled to
// errors.Is, whatever it says, unless a usage limit ended the Round first.
func Replay(ctx context.Context, cfg ReplayConfig, t Target) (_ ReplayResult, err error) {
	defer func() { err = markCanceled(ctx, err) }()
	start := time.Now()
	if err := cfg.Allow.Check(t); err != nil {
		return ReplayResult{}, err
	}
	if _, err := ParseArgs(t.String()); err != nil {
		return ReplayResult{}, err
	}
	if cfg.MirrorDir == "" {
		return ReplayResult{}, errors.New("review: replay: MirrorDir is not set")
	}
	n := cfg.Round
	if n <= 0 {
		n = 1
	}
	maxTurns := cfg.MaxTurns
	if maxTurns <= 0 {
		maxTurns = HuntMaxTurns
	}
	models := cfg.Models
	if models.Hunt == "" {
		models.Hunt = DefaultModels.Hunt
	}
	if models.Verify == "" {
		models.Verify = DefaultModels.Verify
	}
	ps, err := loadPrompts(cfg.PromptsDir)
	if err != nil {
		return ReplayResult{}, err
	}

	minFree := cfg.MinFreeBytes
	if minFree == 0 {
		minFree = defaultMinFreeBytes
	}
	// Held until the Workspace is removed (see finish below), or until
	// Replay returns earlier.
	release, err := reserveSpace(minFree, cfg.WorkDir, cfg.MirrorDir)
	if err != nil {
		return ReplayResult{}, err
	}
	defer release()
	key := t.Key(n)
	if err := removeOutput(cfg.OutDir, key); err != nil {
		return ReplayResult{}, err
	}
	concurrency := cfg.VerifyConcurrency
	if concurrency <= 0 {
		concurrency = VerifyConcurrency
	}

	pr, err := cfg.Client.PullRequest(ctx, t)
	if err != nil {
		return ReplayResult{}, err
	}
	if cfg.Starts != nil {
		cfg.Starts()
	}
	// The body is today's, not the one at the reviewed commit: drop what
	// another review bot wrote into it about the change.
	pr.Body = stripCursorSummary(pr.Body)

	remote := strings.TrimRight(cfg.RemoteBase, "/") + "/" + t.Owner + "/" + t.Repo + ".git"
	syncStart := time.Now()
	endFetch := startPhase(cfg.Progress, PhaseFetch, 0)
	mirror, err := Mirror{Dir: cfg.MirrorDir}.Sync(ctx, t, remote, cfg.Client.Token, pr.BaseSHA, t.SHA)
	if err != nil {
		endFetch(err)
		return ReplayResult{}, err
	}
	unchanged, warning := unchangedSince(ctx, cfg, t, n, pr.BaseRef, remote, mirror)
	endFetch(nil)
	syncTime := time.Since(syncStart)

	if err := os.MkdirAll(cfg.WorkDir, 0o755); err != nil {
		return ReplayResult{}, fmt.Errorf("review: replay: %w", err)
	}
	ws, err := filepath.Abs(filepath.Join(cfg.WorkDir, fmt.Sprintf("%s-%d", key, time.Now().UnixNano())))
	if err != nil {
		return ReplayResult{}, fmt.Errorf("review: replay: %w", err)
	}
	fetchBlobs := func(ctx context.Context, oids []string) error {
		return FetchBlobs(ctx, mirror, remote, cfg.Client.Token, oids)
	}
	r := &round{cfg: cfg, t: t, pr: pr, n: n, key: key, ws: ws, ctxOut: filepath.Join(cfg.OutDir, key+".context"),
		maxTurns: maxTurns, models: models, prompts: ps, concurrency: concurrency, start: start, endSave: func(error) {},
		unchanged: unchanged, notCompared: warning}
	out, transcript, err := r.run(ctx, mirror, fetchBlobs)
	out.BaseRef, out.BaseSHA = pr.BaseRef, pr.BaseSHA
	out.PriorIDs, out.WithdrawnIDs = priorIDs(cfg.Prior), settledIDs(cfg.Withdrawn)

	// From here on the Workspace may exist. finish copies its context out
	// and removes it; where names the context (or the Workspace, when it is
	// still there) for errors.
	finish := func() (kept bool, where string, cleanErr error) {
		kept, saved, cleanErr := finishWorkspace(cfg, ws, r.ctxOut)
		release()
		where = "no context saved"
		switch {
		case kept:
			where = "workspace " + ws
		case saved:
			where = "context " + r.ctxOut
		}
		return kept, where, cleanErr
	}
	if err != nil {
		_, where, _ := finish()
		r.endSave(err)
		if transcript != "" {
			return ReplayResult{}, fmt.Errorf("%w (%s, transcript %s)", err, where, transcript)
		}
		return ReplayResult{}, fmt.Errorf("%w (%s)", err, where)
	}

	out.Warnings = nonNil(out.Warnings)
	out.Timing.QueueMS = cfg.QueueMS
	out.Timing.SyncMS = syncTime.Milliseconds()
	if out.Skipped != "" {
		kept, _, cleanErr := finish()
		if cleanErr != nil {
			out.Warnings = append(out.Warnings, cleanErr.Error())
		}
		out.Workspace = ""
		if kept {
			out.Workspace = ws
		}
		out.Timing.TotalMS = time.Since(start).Milliseconds()
		return out, nil
	}
	// The Review is written before the Workspace is touched, so a failed
	// context copy or removal cannot lose it: those only add Warnings.
	if err := writeReview(cfg.OutDir, key, &out); err != nil {
		_, where, _ := finish()
		r.endSave(err)
		return ReplayResult{}, fmt.Errorf("%w (%s)", err, where)
	}
	kept, _, cleanErr := finish()
	if cleanErr != nil {
		out.Warnings = append(out.Warnings, cleanErr.Error())
	}
	out.Workspace = ""
	if kept {
		out.Workspace = ws
	}
	out.Timing.FinishMS = time.Since(r.verifyEnd).Milliseconds()
	out.Timing.TotalMS = time.Since(start).Milliseconds()
	// Again, with the Timing, Warnings and Workspace of the finished Round.
	// The Review is already on disk, so a failure here is only a Warning:
	// failing the Round would make a retry remove that Review.
	if err := writeReview(cfg.OutDir, key, &out); err != nil {
		out.Warnings = append(out.Warnings, "final timing and warnings not written: "+err.Error())
	}
	r.endSave(nil)
	return out, nil
}

// removeOutput removes what an earlier run of the Round whose Target.Key is
// key left directly under outDir: the regular files <key>.md, .json,
// .hunt.jsonl, .recheck-*.jsonl and .verify-*.jsonl, and the directory
// <key>.context. Every name is built from key; nothing else is touched. A
// missing outDir is not an error.
func removeOutput(outDir, key string) error {
	entries, err := os.ReadDir(outDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("review: replay: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		rest, ok := strings.CutPrefix(name, key+".")
		if !ok {
			continue
		}
		file := rest == "md" || rest == "json" || rest == "hunt.jsonl" ||
			(strings.HasPrefix(rest, "verify-") && strings.HasSuffix(rest, ".jsonl")) ||
			(strings.HasPrefix(rest, "recheck-") && strings.HasSuffix(rest, ".jsonl"))
		p := filepath.Join(outDir, name)
		switch {
		case file && e.Type().IsRegular():
			err = os.Remove(p)
		case rest == "context" && e.Type().IsDir():
			err = os.RemoveAll(p)
		default:
			continue
		}
		if err != nil {
			return fmt.Errorf("review: replay: remove earlier output: %w", err)
		}
	}
	return nil
}

// round is one Round's settings, once Replay has resolved them.
type round struct {
	cfg         ReplayConfig
	t           Target
	pr          PullRequest
	n           int    // the Round's number
	key         string // t.Key(n)
	ws, ctxOut  string
	maxTurns    int
	models      Models
	prompts     promptSet
	concurrency int       // recheck or verify calls at once
	start       time.Time // when Replay started
	verifyEnd   time.Time // set by run when the verify phase ends
	// unchanged and notCompared are what unchangedSince returned.
	unchanged   func(path string) bool
	notCompared string
	// endSave ends PhaseSave, which run starts and Replay ends; it does nothing
	// when run did not get there.
	endSave func(error)
}

// run prepares the Workspace from the mirror, makes the Round's calls,
// applies the evidence gate and renders the Review; Replay writes it. A
// Round that only changes documentation stops after Prepare, with Skipped
// set. transcript is the hunt call's Transcript once it exists.
func (r *round) run(ctx context.Context, mirror string, fetchBlobs func(context.Context, []string) error) (out ReplayResult, transcript string, err error) {
	cfg, t, ws := r.cfg, r.t, r.ws
	decided := cfg.Decisions.value()
	prepareStart := time.Now()
	endPrepare := startPhase(cfg.Progress, PhasePrepare, 0)
	prepared, err := Prepare(ctx, ws, PrepareInput{
		Target:     t,
		PR:         r.pr,
		MirrorPath: mirror,
		FetchBlobs: fetchBlobs,
		Round:      r.n,
		Allow:      cfg.Allow,
		Submodule:  submoduleLoader(cfg),
		Companions: cfg.Companions,
		Companion:  companionLoader(cfg),
		Lang:       cfg.Lang,
	})
	endPrepare(err)
	if err != nil {
		return ReplayResult{}, "", err
	}
	prepareTime := time.Since(prepareStart)
	if docsOnly(prepared.Files) {
		out = ReplayResult{Target: t, Skipped: SkippedDocsOnly, Timing: Timing{PrepareMS: prepareTime.Milliseconds()},
			Submodules: nonNil(prepared.Submodules), Companions: nonNil(prepared.Companions),
			CompanionsAsOf: prepared.CompanionsAsOf, CompanionsAsOfNote: prepared.CompanionsAsOfNote,
			ConfigProblem: prepared.ConfigProblem, Context: r.ctxOut,
			Language: ReviewLanguage{Setting: prepared.Language.Value.String(), Source: prepared.Language.Source, File: prepared.FileLanguage}}
		if cfg.KeepWorkspace {
			out.Workspace = ws
		}
		return out, "", nil
	}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return ReplayResult{}, "", fmt.Errorf("review: replay: %w", err)
	}

	run := HideTokens(cfg.Runner)
	// One verify or recheck call: the verify call's confinement and limits.
	itemSpec := func(outputSchema map[string]any, systemPrompt string) claude.Spec {
		return claude.Spec{
			AllowedTools:       AllowedToolNames,
			OutputSchema:       outputSchema,
			Workspace:          ws,
			Timeout:            verifyTimeout,
			MaxBudgetUSD:       VerifyMaxBudgetUSD,
			MaxTurns:           VerifyMaxTurns,
			Model:              r.models.Verify,
			Restricted:         true,
			AppendSystemPrompt: systemPrompt,
		}
	}

	// The previous Findings, rechecked before the hunt.
	prior := slices.Clone(cfg.Prior)
	sortPrior(prior)
	recheck := prior[:min(len(prior), MaxRecheck)]
	if err := writeRechecks(ws, recheck, prepared.Language.Value.String()); err != nil {
		return ReplayResult{}, "", err
	}
	if cfg.BeforeClaude != nil {
		if err := cfg.BeforeClaude(ctx); err != nil {
			return ReplayResult{}, "", err
		}
	}
	recheckStart := time.Now()
	endRecheck := func(error) {}
	if len(recheck) > 0 {
		endRecheck = startPhase(cfg.Progress, PhaseRecheck, len(recheck))
	}
	// Only the calls that open the Round stop on a high usage limit; later ones
	// finish the work already paid for.
	recheckSpec := itemSpec(RecheckSchema(), r.prompts.recheck)
	recheckSpec.StopIfUsageHigh = true
	answers, recheckErrs, recheckStages, limit := recheckAll(ctx, run, recheckSpec,
		recheck, r.concurrency, cfg.OutDir, r.key, cfg.Progress)
	if err := phaseError(ctx, limit); err != nil {
		endRecheck(err)
		return ReplayResult{}, "", err
	}
	endRecheck(nil)
	var recheckTime time.Duration
	if len(recheck) > 0 {
		recheckTime = time.Since(recheckStart)
	}
	diff, err := os.ReadFile(filepath.Join(ws, ContextDir, "diff.patch"))
	if err != nil {
		return ReplayResult{}, "", fmt.Errorf("review: replay: %w", err)
	}
	anchors := ParseDiff(diff)
	carried, fixed, withdrawn, notes := Carry(prior, answers, recheckErrs, ws, r.n)
	// Their lines may come from an earlier Round's patch, not from this one.
	carried, warnings := placeLines(carried, ws, anchors, nil)
	inRepository := repositoryLines(ws, contextReason(prepared.Submodules, prepared.Companions))
	carried, movedWarnings := withPlaces(carried, inRepository)
	warnings = append(warnings, movedWarnings...)
	// What the hunt must leave alone: what is still tracked after the
	// recheck, never a Finding just rechecked as fixed.
	allWithdrawn := append(slices.Clone(cfg.Withdrawn), withdrawn...)
	if err := writePriorJSON(ws, carried, allWithdrawn, decided.Accepted); err != nil {
		return ReplayResult{}, "", err
	}

	huntStart := time.Now()
	huntCall := stageCall{name: "hunt", transcript: filepath.Join(cfg.OutDir, r.key+".hunt.jsonl"), spec: claude.Spec{
		Prompt:             t.String(),
		AllowedTools:       AllowedToolNames,
		OutputSchema:       HuntSchema(),
		Workspace:          ws,
		Timeout:            HuntTimeout,
		MaxBudgetUSD:       HuntMaxBudgetUSD,
		MaxTurns:           r.maxTurns,
		Model:              r.models.Hunt,
		Restricted:         true,
		AppendSystemPrompt: r.prompts.hunt,
		StopIfUsageHigh:    len(recheck) == 0,
	}}
	reads := newPartReads(ws, prepared.DiffParts)
	huntCall.observe = reads.observe
	huntCall.report = newStageReport(cfg.Progress, ws, RunningStage{Phase: PhaseHunt, N: 1, Total: 1})
	endHunt := startPhase(cfg.Progress, PhaseHunt, 1)
	huntStage, res, err := runStage(ctx, run, huntCall)
	huntTime := time.Since(huntStart)
	transcript = huntStage.Transcript
	var hunt Hunt
	if err == nil {
		if hunt, err = DecodeHunt(res.Outcome.Data); err != nil {
			err = fmt.Errorf("review: replay: hunt: %w (top-level keys: %s)", err, topLevelKeys(res.OutcomeRaw))
		}
	}
	if err != nil {
		huntCall.report.ended(huntStage, StageEnd{}, stageError(err))
		endHunt(err)
		return ReplayResult{}, transcript, err
	}
	huntCall.report.ended(huntStage, StageEnd{Candidates: len(hunt.Candidates)}, nil)
	endHunt(nil)
	language, languageWarning := usedLanguage(prepared.Language, prepared.FileLanguage, hunt.Language)
	// A Finding rechecked as fixed is not known any more: found again, it is
	// reported again.
	inWorkspace := inFilesOf(repositoryLines(ws, func(string) string { return "" }))
	known := knownOf(carried, allWithdrawn, decided.Accepted, inWorkspace)
	var dropped []Rejected
	hunt.Candidates, dropped = known.candidates(hunt.Candidates)
	// Not before: the places cut could be the only new ones.
	for i, c := range hunt.Candidates {
		hunt.Candidates[i].Places = otherPlaces(Place{c.Path, c.Line}, c.Places, nil)
	}

	verifyStart := time.Now()
	verify, over := Order(hunt.Candidates, MaxCandidates)
	// Before the Round uses them: no new Finding may pass for one that is open,
	// withdrawn or accepted.
	candidates := append(slices.Clone(verify), over...)
	tracked := slices.Concat(findingIDs(carried), settledIDs(allWithdrawn), acceptedIDs(decided.Accepted))
	for i, id := range uniqueIDs(candidates, tracked, settledIDs(fixed)) {
		candidates[i].ID = id
	}
	verify, over = candidates[:len(verify)], candidates[len(verify):]
	if err := writeCandidates(ws, verify, language.Used); err != nil {
		return ReplayResult{}, transcript, err
	}
	endVerify := func(error) {}
	if len(verify) > 0 {
		endVerify = startPhase(cfg.Progress, PhaseVerify, len(verify))
	}
	verdicts, errs, verifyStages, limit := verifyAll(ctx, run, itemSpec(VerifySchema(), r.prompts.verify),
		verify, r.concurrency, cfg.OutDir, r.key, cfg.Progress)
	if err := phaseError(ctx, limit); err != nil {
		endVerify(err)
		return ReplayResult{}, transcript, err
	}
	endVerify(nil)
	r.verifyEnd = time.Now()
	verifyTime := r.verifyEnd.Sub(verifyStart)
	r.endSave = startPhase(cfg.Progress, PhaseSave, 0)

	// Checked only because the hunt called it more severe than a known Finding: when
	// the check finds it not worth reporting, it is that Finding.
	settledVerdicts := slices.Clone(verdicts)
	for i, c := range verify {
		if c.asHunted.rejectAs != "" && errs[i] == nil && verdicts[i].Verdict == "confirmed" && verdicts[i].Severity == "none" {
			settledVerdicts[i] = Verdict{Verdict: "refuted", Reason: c.asHunted.rejectAs}
		}
	}
	data := Assemble(hunt, verify, settledVerdicts, errs, over)
	data.Rejected = append(data.Rejected, dropped...)
	data.Findings, dropped = known.findings(data.Findings, verify)
	data.Rejected = append(data.Rejected, dropped...)
	// Only the files yet: placeLines may still correct the line of a first place.
	data.Findings, movedWarnings = goodPlaceFirst(data.Findings, inFilesOf(inRepository))
	warnings = append(warnings, movedWarnings...)
	found, gateDropped := Gate(data, ws)
	found, inSubmodule := contextFindings(found, prepared.Submodules, prepared.Companions)
	positions, err := partPositions(ws, prepared.DiffParts)
	if err != nil {
		return ReplayResult{}, transcript, fmt.Errorf("review: replay: %w", err)
	}
	found, foundWarnings := placeLines(found, ws, anchors, positions)
	warnings = append(warnings, foundWarnings...)
	found, movedWarnings = withPlaces(found, inRepository)
	warnings = append(warnings, movedWarnings...)
	found, dropped = known.findings(found, verify) // the lines are the right ones only now
	data.Rejected = append(data.Rejected, dropped...)
	if r.notCompared != "" {
		warnings = append(warnings, r.notCompared)
	}
	found, held := holdBack(found, r.unchanged, prior, fixed)
	tookForFixed := fixed
	fixed, notes = foundAgain(fixed, found, notes)
	open := append(slices.Clone(carried), found...)
	sortFindings(open)
	gateOpen := GateOpen(open)
	unverified := append(append(slices.Clone(data.Unverified), gateDropped...), inSubmodule...)
	var notReviewed []ChangedFile
	for _, f := range prepared.Files {
		if f.Kind != "" {
			notReviewed = append(notReviewed, f)
		}
	}
	var unreadParts []DiffPart
	for _, i := range reads.unread() {
		unreadParts = append(unreadParts, prepared.DiffParts[i])
	}
	review := Render(RenderInput{Target: t, Round: r.n, Data: data, Open: open, HeldBack: held, Unverified: unverified,
		DiffParts: len(prepared.DiffParts), UnreadParts: unreadParts,
		Anchors: anchors, Observe: cfg.Observe, NotReviewed: notReviewed, Elapsed: time.Since(r.start),
		Fixed: fixed, Withdrawn: withdrawn, Escalated: r.n >= 3 && !gateOpen,
		Decisions: cfg.Decisions})
	settled := settledRound{n: r.n, rechecked: recheck, answers: answers, errs: recheckErrs, tookForFixed: tookForFixed,
		fixed: fixed, withdrawn: withdrawn, accepted: decided.Accepted, refused: decided.Refused}

	stages := append(append([]Stage{huntStage}, recheckStages...), verifyStages...)
	seen := map[string]bool{}
	var cost float64
	for _, st := range stages {
		cost += st.CostUSD
		for _, name := range st.Tools {
			seen[name] = true
		}
	}
	tools := sortedKeys(seen)
	out = ReplayResult{
		Target:     t,
		Score:      Score(open, r.n),
		GateOpen:   gateOpen,
		Open:       nonNil(open),
		HeldBack:   nonNil(held),
		Fixed:      nonNil(fixed),
		Withdrawn:  nonNil(withdrawn),
		Decisions:  cfg.Decisions,
		Answers:    settled.answersDue(decided),
		Notes:      nonNil(notes),
		Unverified: nonNil(unverified),
		Data:       data,
		Review:     review,
		CostUSD:    cost,
		DurationMS: recheckTime.Milliseconds() + huntTime.Milliseconds() + verifyTime.Milliseconds(),
		Timing: Timing{PrepareMS: prepareTime.Milliseconds(), RecheckMS: recheckTime.Milliseconds(),
			HuntMS: huntTime.Milliseconds(), VerifyMS: verifyTime.Milliseconds()},
		Tools:              tools,
		Forbidden:          forbidden(tools),
		Stages:             stages,
		SeverityChanges:    SeverityChanges(verify, verdicts, errs),
		Submodules:         nonNil(prepared.Submodules),
		Companions:         nonNil(prepared.Companions),
		DiffParts:          len(prepared.DiffParts),
		DiffPartsUnread:    partFiles(unreadParts),
		CompanionsAsOf:     prepared.CompanionsAsOf,
		CompanionsAsOfNote: prepared.CompanionsAsOfNote,
		ConfigProblem:      prepared.ConfigProblem,
		Context:            r.ctxOut,
		Language:           language,
		Warnings:           warnings,
	}
	if languageWarning != "" {
		out.Warnings = append(out.Warnings, languageWarning)
	}
	if cfg.KeepWorkspace {
		out.Workspace = ws
	}
	return out, transcript, nil
}

// errCanceled is why a call, or a phase of calls, ended because its context was
// canceled.
var errCanceled = canceledError{errors.New("review: replay: canceled")}

// canceledError is context.Canceled to errors.Is, and says what error says.
type canceledError struct{ error }

func (e canceledError) Unwrap() []error { return []error{e.error, context.Canceled} }

// markCanceled makes err, which ended a Round, a canceledError when ctx was
// canceled. Not every step keeps the error of its context: a git command that
// is killed ends with "signal: killed".
func markCanceled(ctx context.Context, err error) error {
	var limit *UsageLimitError
	if err == nil || !errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) || errors.As(err, &limit) {
		return err
	}
	return canceledError{err}
}

// phaseError is why a phase of recheck or verify calls ends the Round: limit
// (see callAll), or that ctx was canceled.
func phaseError(ctx context.Context, limit error) error {
	if limit == nil && ctx.Err() != nil {
		return errCanceled
	}
	return limit
}

// contextFindings splits off the Findings whose own path lies in a loaded
// submodule or companion: that code is context, not part of the change, so
// each becomes Unverified with its severity kept. Evidence quoted from it is
// not affected.
func contextFindings(open []Finding, subs []Submodule, comps []Companion) (kept []Finding, moved []Unverified) {
	reasonOf := contextReason(subs, comps)
	for _, f := range open {
		reason := reasonOf(f.Path)
		if reason == "" {
			kept = append(kept, f)
			continue
		}
		moved = append(moved, f.unverified(reason))
	}
	return kept, moved
}

// contextReason returns why a Finding at a path is not one of the change: the
// path lies in a loaded submodule or companion. For any other path that is "".
func contextReason(subs []Submodule, comps []Companion) func(path string) string {
	type area struct{ path, reason string }
	var areas []area
	for _, c := range comps {
		if c.Loaded {
			areas = append(areas, area{c.Path, "points at code in the companion repository " + c.Path + ", which is not part of this change"})
		}
	}
	for _, s := range subs {
		if s.Loaded {
			areas = append(areas, area{s.Path, "points at code in the submodule " + s.Path + ", which is not part of this change"})
		}
	}
	return func(path string) string {
		p := strings.ToLower(filepath.ToSlash(filepath.Clean(path)))
		for _, a := range areas {
			if l := strings.ToLower(a.path); p == l || strings.HasPrefix(p, l+"/") {
				return a.reason
			}
		}
		return ""
	}
}

// docsOnly reports whether files is not empty and each of them is a
// documentation file: not renamed (a rename is judged by its new path only,
// so it never counts), with no Kind, and a path that ends in ".md", in any
// letter case, or lies under the top-level docs/ directory.
func docsOnly(files []ChangedFile) bool {
	for _, f := range files {
		p := filepath.ToSlash(f.Path)
		if f.Status == "renamed" || f.Kind != "" ||
			(!strings.HasSuffix(strings.ToLower(p), ".md") && !strings.HasPrefix(p, "docs/")) {
			return false
		}
	}
	return len(files) > 0
}

// foundAgain takes out of fixed each previous Finding that a new Finding of
// this Round has the same id as (after cleanID): it is open again, not fixed.
// A note says so for each.
func foundAgain(fixed []Settled, found []Finding, notes []string) ([]Settled, []string) {
	ids := map[string]bool{}
	for _, f := range found {
		ids[cleanID(f.ID)] = true
	}
	var kept []Settled
	for _, s := range fixed {
		if ids[cleanID(s.ID)] {
			notes = append(notes, s.ID+": rechecked as fixed, then found again and confirmed; open")
			continue
		}
		kept = append(kept, s)
	}
	return kept, notes
}

// companionLoader is the PrepareInput.Companion of a Round: it reads the
// default branch tip of owner/repo from the URL it builds from
// cfg.RemoteBase, fetches its history blob-less into the repository's mirror
// under cfg.MirrorDir, picks the last first-parent commit dated at or before
// asOf, pins it, and returns a FetchBlobs for that mirror. It refuses a
// repository not on cfg.Allow before anything reaches the network, and its
// errors carry neither the token nor cfg.MirrorDir.
func companionLoader(cfg ReplayConfig) CompanionFunc {
	token, clean := cfg.Client.Token, cleanError(cfg)
	return func(ctx context.Context, owner, repo string, asOf time.Time) (string, string, func(context.Context, []string) error, error) {
		st := Target{Owner: owner, Repo: repo}
		if err := cfg.Allow.Check(st); err != nil {
			return "", "", nil, err
		}
		m := Mirror{Dir: cfg.MirrorDir}
		remote := strings.TrimRight(cfg.RemoteBase, "/") + "/" + owner + "/" + repo + ".git"
		tip, err := m.DefaultBranchTip(ctx, st, remote, token)
		if err != nil {
			return "", "", nil, clean(err)
		}
		sha, err := m.CommitAsOf(ctx, st, tip, asOf)
		if errors.Is(err, ErrNoCommitBefore) {
			return "", "", nil, ErrNoCommitBefore
		}
		if err != nil {
			return "", "", nil, clean(err)
		}
		path, err := m.Sync(ctx, st, remote, token, sha)
		if err != nil {
			return "", sha, nil, clean(err)
		}
		return path, sha, func(ctx context.Context, oids []string) error {
			if err := FetchBlobs(ctx, path, remote, token, oids); err != nil {
				return clean(err)
			}
			return nil
		}, nil
	}
}

// cleanError returns a function that rebuilds an error's text without the
// Round's token and with cfg.MirrorDir replaced by <mirror>.
func cleanError(cfg ReplayConfig) func(error) error {
	return func(err error) error {
		msg := redact(err.Error(), cfg.Client.Token)
		if dir, aerr := filepath.Abs(cfg.MirrorDir); aerr == nil && len(dir) > 1 {
			msg = strings.ReplaceAll(msg, dir, "<mirror>")
		}
		return errors.New(msg)
	}
}

// submoduleLoader is the PrepareInput.Submodule of a Round: it syncs the
// submodule's repository into its own blob-less mirror under cfg.MirrorDir,
// from the URL it builds from cfg.RemoteBase, owner and repo, with the
// Round's token, checks whether sha is on the repository's default branch
// (false when that check fails), and returns a FetchBlobs for that mirror. It
// refuses a repository not on cfg.Allow before anything reaches the network,
// and its errors carry neither the token nor cfg.MirrorDir.
func submoduleLoader(cfg ReplayConfig) SubmoduleFunc {
	token, clean := cfg.Client.Token, cleanError(cfg)
	return func(ctx context.Context, owner, repo, sha string) (string, func(context.Context, []string) error, bool, error) {
		st := Target{Owner: owner, Repo: repo}
		if err := cfg.Allow.Check(st); err != nil {
			return "", nil, false, err
		}
		m := Mirror{Dir: cfg.MirrorDir}
		remote := strings.TrimRight(cfg.RemoteBase, "/") + "/" + owner + "/" + repo + ".git"
		path, err := m.Sync(ctx, st, remote, token, sha)
		if err != nil {
			return "", nil, false, clean(err)
		}
		onDefault, err := m.OnDefaultBranch(ctx, st, remote, token, sha)
		if err != nil {
			onDefault = false // the load goes on; the code is treated as unmerged
		}
		return path, func(ctx context.Context, oids []string) error {
			if err := FetchBlobs(ctx, path, remote, token, oids); err != nil {
				return clean(err)
			}
			return nil
		}, onDefault, nil
	}
}

const (
	cursorSummaryOpen  = "<!-- CURSOR_SUMMARY -->"
	cursorSummaryClose = "<!-- /CURSOR_SUMMARY -->"
)

// stripCursorSummary removes every CURSOR_SUMMARY block, markers included,
// from a pull request body. An unterminated block runs to the end.
func stripCursorSummary(s string) string {
	for {
		i := strings.Index(s, cursorSummaryOpen)
		if i < 0 {
			return s
		}
		j := strings.Index(s[i:], cursorSummaryClose)
		if j < 0 {
			return s[:i]
		}
		s = s[:i] + s[i+j+len(cursorSummaryClose):]
	}
}

// hiddenTokens are the variables that hold a GitHub token.
var hiddenTokens = []string{"GH_TOKEN", "GITHUB_TOKEN"}

// HideTokens returns a copy of r whose HideEnv also lists hiddenTokens. The
// caller's slice is never written to.
func HideTokens(r claude.Runner) claude.Runner {
	hide := slices.Clone(r.HideEnv)
	for _, k := range hiddenTokens {
		if !slices.Contains(hide, k) {
			hide = append(hide, k)
		}
	}
	r.HideEnv = hide
	return r
}

// runFailure returns why res is not a usable Outcome, or nil.
func runFailure(res claude.Result) error {
	switch {
	case res.LimitedUntil != nil:
		return &UsageLimitError{Until: *res.LimitedUntil}
	case res.Err != nil:
		return fmt.Errorf("review: replay: claude: %w", res.Err)
	case res.TimedOut:
		return errors.New("review: replay: claude timed out")
	case res.Canceled:
		return errCanceled
	case res.IsError:
		return fmt.Errorf("review: replay: claude returned an error: %s", res.ResultText)
	case res.Outcome == nil:
		return fmt.Errorf("review: replay: no Outcome (exit %d)", res.ExitCode)
	case res.Outcome.Status == "failure":
		code, msg := "", ""
		if e := res.Outcome.Error; e != nil {
			code, msg = e.Code, e.Message
		}
		return fmt.Errorf("review: replay: claude reported a failure: %s: %s (%s)", code, msg, res.Outcome.Summary)
	}
	return nil
}

// forbidden returns the tools that are neither in AllowedToolNames nor
// outcomeTool, keeping the order.
func forbidden(tools []string) []string {
	out := []string{}
	for _, name := range tools {
		if name != outcomeTool && !slices.Contains(AllowedToolNames, name) {
			out = append(out, name)
		}
	}
	return out
}

// partFiles lists the files of parts.
func partFiles(parts []DiffPart) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, p.File)
	}
	return out
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// writeReview writes the markdown (Review body, then each inline comment, then
// each Answer, then the Timing, then the Stages) and the JSON of r under dir, as
// <key>.md and <key>.json, and records both paths in r.
func writeReview(dir, key string, r *ReplayResult) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("review: replay: %w", err)
	}
	r.MarkdownOut = filepath.Join(dir, key+".md")
	r.JSONOut = filepath.Join(dir, key+".json")

	var md strings.Builder
	md.WriteString(r.Review.Body)
	for _, c := range r.Review.Comments {
		fmt.Fprintf(&md, "\n### Inline: %s\n\n%s", location(c.Path, c.Line), c.Body)
	}
	for _, a := range r.Answers {
		fmt.Fprintf(&md, "\n### Answer: %s\n\n%s", cleanLine(a.FindingID), a.Body)
	}
	fmt.Fprintf(&md, "\n### Timing\n\n%s\n", r.Timing)
	md.WriteString("\n### Stages\n")
	for _, st := range r.Stages {
		tools := "none"
		if len(st.Tools) > 0 {
			tools = strings.Join(st.Tools, ", ")
		}
		fmt.Fprintf(&md, "\n- %s: model %s, $%.4f, %s, %d turns, tools %s", st.Name, st.Model, st.CostUSD,
			time.Duration(st.DurationMS)*time.Millisecond, st.NumTurns, tools)
		if st.Err != "" {
			fmt.Fprintf(&md, ", error: %s", strings.Join(strings.Fields(st.Err), " "))
		}
	}
	md.WriteString("\n")
	if len(r.SeverityChanges) > 0 {
		md.WriteString("\n### Severity changes\n\n")
		for _, c := range r.SeverityChanges {
			fmt.Fprintf(&md, "- %s: %s → %s", cleanLine(c.ID), cleanLine(c.From), cleanLine(c.To))
			if why := cleanLine(c.Reason); why != "" {
				fmt.Fprintf(&md, " — %s", why)
			}
			md.WriteString("\n")
		}
	}
	js, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("review: replay: %w", err)
	}
	if err := writeFile(r.MarkdownOut, []byte(md.String())); err != nil {
		return fmt.Errorf("review: replay: %w", err)
	}
	if err := writeFile(r.JSONOut, append(js, '\n')); err != nil {
		return fmt.Errorf("review: replay: %w", err)
	}
	return nil
}

// writeFile writes a Review file; tests replace it.
var writeFile = writeFileAtomic

// writeFileAtomic replaces the file p with data (mode 0644) through a
// temporary file in p's directory and a rename, so p is never left half
// written.
func writeFileAtomic(p string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
