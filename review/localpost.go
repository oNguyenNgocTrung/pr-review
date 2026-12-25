package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RoundRecord is what a posted Round leaves for the next one.
type RoundRecord struct {
	// Open are the Findings open after the Round; each has its FirstRound.
	Open      []Finding `json:"open"`
	Fixed     []Settled `json:"fixed"`
	Withdrawn []Settled `json:"withdrawn"`
	// Accepted are the Findings left as is, by this Round or an earlier one.
	Accepted []AcceptedFinding `json:"accepted,omitempty"`
	// Unanswered are the answers of the Round that are not known to be posted.
	Unanswered []Answer `json:"unanswered,omitempty"`
	Score      int      `json:"score"`
	GateOpen   bool     `json:"gate_open"`
	Unverified int      `json:"unverified"` // how many need a human check
	Timing     Timing   `json:"timing"`
	// Base is the pull request's base branch when the Round ran; "" on a
	// Round stored before it was recorded.
	Base string `json:"base,omitempty"`
}

// LocalPoster posts the Review of a Round run by Replay, as the user whose
// token Pub holds.
type LocalPoster struct {
	Pub Publisher
	// OutDir is the Rounds' ReplayConfig.OutDir. Next to each result it keeps
	// <key>.posted.json, the RoundRecord the next Round starts from.
	OutDir string
	// Lang is the ReplayConfig.Lang of a Round run now (see Saved).
	Lang LanguageChoice
	// LeaveAsIs makes Plan look for acceptances and unanswered Replies (see
	// Publisher.Decide). The caller then passes what it finds to Replay, with
	// ReplayConfig.LeaveAsIs, and calls Answer after Post. Without it, Plan
	// gives every previous Finding as open.
	LeaveAsIs bool
	// Warn, when set, gets what went wrong without stopping Post.
	Warn func(string)
}

// PostPlan is what LocalPoster.Plan found on the pull request.
type PostPlan struct {
	Target  Target
	BaseRef string
	// Login is the token's user, who writes the Review.
	Login string
	// Posted is the Review this commit already has, or nil. When set, Round
	// is its Round and there is nothing to do.
	Posted *PostedReview
	Round  int
	// These are for ReplayConfig.
	Prior      []PriorFinding
	Withdrawn  []Settled
	Accepted   []AcceptedFinding
	Refused    []RefusedAcceptance
	Unanswered []UnansweredThread
	Warnings   []string
	// late are answers of the last Round that GitHub did not take, about
	// Findings that this Round does not look at any more.
	late []Answer
	// baseSHA is the pull request's base commit, and fileLanguage reads
	// .github/pr-review.yml there; Saved calls it only when it needs to.
	baseSHA      string
	fileLanguage func() (FileLanguage, error)
}

// postedRecord is the content of <key>.posted.json.
type postedRecord struct {
	Target Target `json:"target"`
	Round  int    `json:"round"`
	// ReviewID is 0 until GitHub's answer to the post is known.
	ReviewID int64       `json:"review_id"`
	Record   RoundRecord `json:"record"`
}

// reviewMarkerRe matches the hidden marker Render ends a Review body with.
var reviewMarkerRe = regexp.MustCompile(`<!-- pr-review:v1 round=([1-9][0-9]{0,5}) head=([0-9a-f]{40}) -->`)

// markedReview is a Review of the Reviewer, with the Round and commit of its
// marker.
type markedReview struct {
	PostedReview
	round int
	sha   string
}

// marked lists the Reviews of t's pull request that carry the Reviewer's
// marker and were written by login or by a Bot (a GitHub App running
// this reviewer), by Round. Anyone
// else's marker is not trusted.
func (p LocalPoster) marked(ctx context.Context, t Target, login string) ([]markedReview, error) {
	reviews, err := p.Pub.Reviews(ctx, t)
	if err != nil {
		return nil, err
	}
	var out []markedReview
	for _, rv := range reviews {
		if rv.AuthorType != "Bot" && !strings.EqualFold(rv.Author, login) {
			continue
		}
		ms := reviewMarkerRe.FindAllStringSubmatch(rv.Body, -1)
		if len(ms) == 0 {
			continue
		}
		m := ms[len(ms)-1]
		n, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		out = append(out, markedReview{PostedReview: rv, round: n, sha: m[2]})
	}
	slices.SortStableFunc(out, func(a, b markedReview) int { return a.round - b.round })
	return out, nil
}

func (p LocalPoster) recordPath(t Target, round int) string {
	return filepath.Join(p.OutDir, t.Key(round)+".posted.json")
}

// record reads the RoundRecord kept for rv, posted on at; ok is false when
// there is none. A record whose ReviewID is not known counts only for a
// Review of login: it may be left from a post that failed before someone
// else posted that Round.
func (p LocalPoster) record(at Target, rv markedReview, login string) (rec RoundRecord, ok bool, err error) {
	path := p.recordPath(at, rv.round)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return rec, false, nil
	}
	if err != nil {
		return rec, false, fmt.Errorf("review: post: %w", err)
	}
	var pr postedRecord
	if err := json.Unmarshal(b, &pr); err != nil {
		return rec, false, fmt.Errorf("review: post: %s: %w", path, err)
	}
	if pr.ReviewID != rv.ID && (pr.ReviewID != 0 || !strings.EqualFold(rv.Author, login)) {
		return rec, false, nil
	}
	return pr.Record, true, nil
}

func (p LocalPoster) writeRecord(r postedRecord) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err == nil {
		err = writeFileAtomic(p.recordPath(r.Target, r.Round), append(b, '\n'))
	}
	if err != nil {
		return fmt.Errorf("review: post: %w", err)
	}
	return nil
}

// HasRecords says whether a Round of t's pull request was posted from OutDir.
func (p LocalPoster) HasRecords(t Target) bool {
	entries, _ := os.ReadDir(p.OutDir)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".posted.json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(p.OutDir, e.Name()))
		var r postedRecord
		if err == nil && json.Unmarshal(b, &r) == nil && r.Target.Number == t.Number &&
			strings.EqualFold(r.Target.Owner, t.Owner) && strings.EqualFold(r.Target.Repo, t.Repo) {
			return true
		}
	}
	return false
}

// NotHeadError refuses to post on a commit, or to plan its Round, because the
// pull request is no longer open or has another head.
type NotHeadError struct{ why string }

func (e *NotHeadError) Error() string { return "review: post: " + e.why }

// MaybePostedError is why Post was canceled while it posted a Review: GitHub may
// have taken it. If so, the next Plan finds it and its record.
type MaybePostedError struct{ err error }

func (e *MaybePostedError) Error() string { return e.err.Error() }
func (e *MaybePostedError) Unwrap() error { return e.err }

// checkOpen reads t's pull request and refuses one that is closed or whose
// head is not t.SHA, with a *NotHeadError.
func (p LocalPoster) checkOpen(ctx context.Context, t Target) (PullRequest, error) {
	c := p.Pub.client()
	c.TokenFunc = p.Pub.TokenFunc
	pr, err := c.PullRequest(ctx, t)
	switch {
	case err != nil:
		return pr, err
	case pr.State != "open":
		return pr, &NotHeadError{"the pull request is not open"}
	case !strings.EqualFold(pr.HeadSHA, t.SHA):
		return pr, &NotHeadError{fmt.Sprintf("%.7s is not the pull request's head (%.7s)", t.SHA, pr.HeadSHA)}
	}
	return pr, nil
}

// Plan works out the Round to run for t, whose SHA must be the head of an
// open pull request. The Reviews on GitHub say which Rounds were posted; the
// records in OutDir give their Findings. A Round posted from elsewhere has no
// record here: Plan warns and goes on without its Findings.
func (p LocalPoster) Plan(ctx context.Context, t Target) (PostPlan, error) {
	pr, err := p.checkOpen(ctx, t)
	if err != nil {
		return PostPlan{}, err
	}
	login, err := p.Pub.Login(ctx)
	if err != nil {
		return PostPlan{}, err
	}
	plan := PostPlan{Target: t, BaseRef: pr.BaseRef, Login: login, Round: 1, baseSHA: pr.BaseSHA}
	plan.fileLanguage = func() (FileLanguage, error) {
		c := p.Pub.client()
		c.TokenFunc = p.Pub.TokenFunc
		b, err := c.file(ctx, t, pr.BaseSHA, path.Dir(companionConfigPath), path.Base(companionConfigPath))
		return parseConfigLanguage(b), err
	}
	reviews, err := p.marked(ctx, t, login)
	if err != nil {
		return PostPlan{}, err
	}
	var latest RoundRecord
	var ids []int64
	rounds := map[int64]int{}
	for _, rv := range reviews {
		at := t
		at.SHA = rv.sha
		rec, ok, err := p.record(at, rv, login)
		if err != nil {
			return PostPlan{}, err
		}
		// The same commit against another base branch is another diff.
		if rv.sha == t.SHA && (rec.Base == "" || rec.Base == pr.BaseRef) {
			plan.Posted, plan.Round = &rv.PostedReview, rv.round
			return plan, nil
		}
		if !ok {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf(
				"round %d was not posted from this output directory: its findings are not rechecked", rv.round))
		}
		plan.Round = rv.round + 1
		plan.Withdrawn = append(plan.Withdrawn, rec.Withdrawn...)
		ids = append(ids, rv.ID)
		rounds[rv.ID] = rv.round
		latest = rec
	}
	tracked := append(findingIDs(latest.Open), acceptedIDs(latest.Accepted)...)
	for _, a := range latest.Unanswered {
		if !slices.Contains(tracked, a.FindingID) {
			plan.late = append(plan.late, a)
		}
	}
	if len(tracked) == 0 {
		return plan, nil
	}
	comments, err := p.Pub.ReviewComments(ctx, t)
	if err != nil {
		return PostPlan{}, err
	}
	d := Decisions{Open: slices.Clone(latest.Open)}
	if p.LeaveAsIs {
		d, err = p.Pub.Decide(ctx, t, Discussion{Open: latest.Open, Accepted: latest.Accepted, Reviews: rounds, Comments: comments, Login: login})
		if err != nil {
			return PostPlan{}, err
		}
	} else {
		for _, a := range latest.Accepted {
			d.Open = append(d.Open, a.Finding)
		}
	}
	for _, f := range d.Open {
		plan.Prior = append(plan.Prior, PriorFinding{Finding: f})
	}
	plan.Prior = Threads(plan.Prior, Replies(comments, login), ids)
	plan.Accepted, plan.Refused, plan.Unanswered = d.Accepted, d.Refused, d.Unanswered
	return plan, nil
}

// Saved returns the result an earlier Replay left in OutDir for plan's Round,
// when it can be posted as it is: same commit, base branch and mode, run with
// the same previous Findings, accepted or not, and the same withdrawn ones, no
// forbidden tool used, and the setting of the Review language it was made with is what p.Lang and the
// reviewed repository's file give now; Language.Source of the returned result
// says what decides it now. A Reply written or deleted since does not count,
// nor does an acceptance: what was read is what is posted. nil means the Round must be run.
func (p LocalPoster) Saved(plan PostPlan, observe bool) (*ReplayResult, error) {
	key := plan.Target.Key(plan.Round)
	path := filepath.Join(p.OutDir, key+".json")
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("review: post: %w", err)
	}
	var res ReplayResult
	if err := json.Unmarshal(b, &res); err != nil {
		return nil, fmt.Errorf("review: post: %s: %w", path, err)
	}
	if !sameTarget(res.Target, plan.Target) || res.BaseRef != plan.BaseRef || res.Review.Body == "" ||
		strings.Contains(res.Review.Body, observeNote) != observe {
		return nil, nil
	}
	given := sortedIDs(res.PriorIDs, acceptedIDs(res.Accepted))
	if len(res.Forbidden) > 0 || !slices.Equal(given, sortedIDs(priorIDs(plan.Prior), acceptedIDs(plan.Accepted))) ||
		!slices.Equal(res.WithdrawnIDs, settledIDs(plan.Withdrawn)) {
		return nil, nil
	}
	set, file, err := p.languageNow(plan, res)
	if err != nil || !strings.EqualFold(set.Value.String(), res.Language.Setting) {
		return nil, err
	}
	res.Language.Source, res.Language.File = set.Source, file
	return &res, nil
}

// sameTarget compares a and b, owner and repository in any letter case, as
// GitHub names are.
func sameTarget(a, b Target) bool {
	return strings.EqualFold(a.Owner, b.Owner) && strings.EqualFold(a.Repo, b.Repo) && a.Number == b.Number && a.SHA == b.SHA
}

// languageNow is the setting of the Review language a Round run now would
// have, and what the repository's file says. The file is read again only when
// it can matter: no Override, and another base commit than that of res, a
// result whose setting is recorded.
func (p LocalPoster) languageNow(plan PostPlan, res ReplayResult) (set LanguageSetting, file FileLanguage, err error) {
	file = res.Language.File
	if p.Lang.Override == (Language{}) && res.BaseSHA != plan.baseSHA && plan.fileLanguage != nil && res.Language.Setting != "" {
		if file, err = plan.fileLanguage(); err != nil {
			return set, file, fmt.Errorf("review: post: read %s: %w", companionConfigPath, err)
		}
	}
	set, _ = ResolveLanguage(p.Lang, file)
	return set, file, nil
}

func priorIDs(ps []PriorFinding) []string {
	var ids []string
	for _, p := range ps {
		ids = append(ids, p.ID)
	}
	slices.Sort(ids)
	return ids
}

func findingIDs(fs []Finding) []string {
	var ids []string
	for _, f := range fs {
		ids = append(ids, f.ID)
	}
	return ids
}

func acceptedIDs(as []AcceptedFinding) []string {
	var ids []string
	for _, a := range as {
		ids = append(ids, a.ID)
	}
	return ids
}

func sortedIDs(a, b []string) []string {
	ids := slices.Concat(a, b)
	slices.Sort(ids)
	return ids
}

func settledIDs(ss []Settled) []string {
	var ids []string
	for _, s := range ss {
		ids = append(ids, s.ID)
	}
	slices.Sort(ids)
	return ids
}

// Post posts res, the result of plan's Round, unless the pull request was
// closed or moved to another commit meanwhile, or a tool outside
// AllowedToolNames was used. A Review of the same Round and commit already
// there is returned instead of posting a second one.
func (p LocalPoster) Post(ctx context.Context, plan PostPlan, res ReplayResult, observe bool) (PostedReview, error) {
	t, n := plan.Target, plan.Round
	if len(res.Forbidden) > 0 {
		return PostedReview{}, fmt.Errorf("review: post: tools outside the allowed list were used: %s",
			strings.Join(res.Forbidden, ", "))
	}
	if _, err := p.checkOpen(ctx, t); err != nil {
		return PostedReview{}, err
	}
	reviews, err := p.marked(ctx, t, plan.Login)
	if err != nil {
		return PostedReview{}, err
	}
	for _, rv := range reviews {
		if rv.round == n && rv.sha == t.SHA {
			return rv.PostedReview, nil
		}
	}
	// Written before posting: should GitHub's answer be lost, the next Plan
	// finds the Review there and its record here. Without the Review on
	// GitHub the record counts for nothing.
	kept := postedRecord{Target: t, Round: n, Record: newRoundRecord(n, res)}
	kept.Record.Unanswered = answersDue(plan, res)
	if err := p.writeRecord(kept); err != nil {
		return PostedReview{}, err
	}
	rv, err := p.Pub.CreateReview(ctx, t, res.Review)
	if errors.Is(err, ErrUnprocessable) {
		notReviewed, nerr := readNotReviewed(filepath.Join(p.OutDir, t.Key(n)+".context"))
		if nerr != nil {
			p.warn("the Review lists no unreviewed files: " + nerr.Error())
		}
		rv, err = p.Pub.CreateReview(ctx, t, foldedReview(t, n, res, observe, notReviewed))
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			err = &MaybePostedError{err}
		}
		return PostedReview{}, err
	}
	kept.ReviewID = rv.ID
	if err := p.writeRecord(kept); err != nil {
		p.warn(err.Error()) // the first record still serves
	}
	return rv, nil
}

func (p LocalPoster) warn(s string) {
	if p.Warn != nil {
		p.Warn(s)
	}
}

// answersDue are the answers to post with res: its own, and the late ones about
// a Finding that did not come up again.
func answersDue(plan PostPlan, res ReplayResult) []Answer {
	open := findingIDs(res.Open)
	late := slices.DeleteFunc(slices.Clone(plan.late), func(a Answer) bool { return slices.Contains(open, a.FindingID) })
	return append(late, res.Answers...)
}

// Answer posts the answers of res, whose Review Post has posted, in the threads
// of the previous Findings, and returns how many. What goes wrong is only
// warned of: the next Round posts what is still due.
func (p LocalPoster) Answer(ctx context.Context, plan PostPlan, res ReplayResult) int {
	due := answersDue(plan, res)
	if len(due) == 0 {
		return 0
	}
	posted, failed, errs := p.Pub.PostAnswers(ctx, plan.Target, plan.Login, due)
	for _, err := range errs {
		p.warn("a reply was not answered, the next round does it: " + err.Error())
	}
	b, err := os.ReadFile(p.recordPath(plan.Target, plan.Round))
	var kept postedRecord
	if err == nil {
		err = json.Unmarshal(b, &kept)
	}
	if err == nil {
		kept.Record.Unanswered = failed
		err = p.writeRecord(kept)
	}
	if err != nil {
		p.warn(err.Error()) // the threads tell the next Round what is answered
	}
	return posted
}

// newRoundRecord is what Round n with result res leaves for the next one.
func newRoundRecord(n int, res ReplayResult) RoundRecord {
	open := slices.Clone(res.Open)
	for i := range open {
		if open[i].FirstRound == 0 {
			open[i].FirstRound = n
		}
	}
	return RoundRecord{Open: nonNil(open), Fixed: nonNil(res.Fixed), Withdrawn: nonNil(res.Withdrawn), Accepted: res.Accepted, Score: res.Score,
		GateOpen: res.GateOpen, Unverified: len(res.Unverified), Timing: res.Timing, Base: res.BaseRef}
}

// foldedReview renders Round n's Review again without inline comments, for
// when GitHub refuses them: every Finding's details are in the body.
func foldedReview(t Target, n int, res ReplayResult, observe bool, notReviewed []ChangedFile) Review {
	return Render(RenderInput{Target: t, Round: n, Data: res.Data, Open: res.Open, Unverified: res.Unverified,
		Anchors: Anchors{}, Observe: observe, NotReviewed: notReviewed,
		Elapsed: time.Duration(res.Timing.TotalMS) * time.Millisecond, Fixed: res.Fixed, Withdrawn: res.Withdrawn,
		Accepted: res.Accepted, Refused: res.Refused, LeaveAsIs: res.LeaveAsIs,
		Escalated: n >= 3 && !res.GateOpen})
}

// readNotReviewed reads the changed files the reviewer could not see from the
// pr.json copied to a Round's context directory.
func readNotReviewed(contextDir string) ([]ChangedFile, error) {
	if contextDir == "" {
		return nil, errors.New("no context directory")
	}
	b, err := os.ReadFile(filepath.Join(contextDir, "pr.json"))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Files []ChangedFile `json:"files"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	var out []ChangedFile
	for _, f := range doc.Files {
		if f.Kind != "" {
			out = append(out, f)
		}
	}
	return out, nil
}
