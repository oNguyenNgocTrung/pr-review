package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/claude"
)

// verifyTimeout bounds one verify call, and one recheck call.
const verifyTimeout = 10 * time.Minute

// verifyArgs is the whole prompt of the verify call for candidates/<n>.json.
// The Candidate's text never reaches argv: the agent reads it from the file.
const verifyArgs = "Verify the candidate in " + ContextDir + "/candidates/%d.json"

// recheckArgs is the whole prompt of the recheck call for prior/<n>.json.
// Neither the previous Finding's text nor its Replies reach argv.
const recheckArgs = "Recheck the finding in " + ContextDir + "/prior/%d.json"

// Stage is one Claude call of a Round.
type Stage struct {
	Name       string // "hunt", "recheck-<Finding id>" or "verify-<Candidate id>"
	Model      string
	CostUSD    float64
	DurationMS int64
	NumTurns   int
	Tools      []string // tool names seen in this call's Transcript, sorted, without duplicates
	Transcript string   // path of this call's .jsonl file; empty when none was written
	Err        string   // empty when the call succeeded
}

// stageCall is one call to make.
type stageCall struct {
	name       string
	spec       claude.Spec
	transcript string
	// observe, when set, is given every stream event of the call.
	observe func(json.RawMessage)
	// report is told that the call started and of its events by runStage; the
	// caller tells it how the call ended, once the answer is read.
	report *callReport
}

// runStage makes the call c through r and writes every stream event to
// c.transcript, one JSON object per line, even when the call fails. err says
// why the Result is not a usable Outcome (see runFailure), or that the
// Transcript could not be written; Stage.Err holds the same text. The
// Workspace is marked as in use first (see touchWorkspace).
func runStage(ctx context.Context, r claude.Runner, c stageCall) (Stage, claude.Result, error) {
	st := Stage{Name: c.name, Model: c.spec.Model, Transcript: c.transcript, Tools: []string{}}
	fail := func(err error) error {
		st.Err = err.Error()
		return err
	}
	tf, err := os.Create(c.transcript)
	if err != nil {
		st.Transcript = ""
		c.report.started("")
		return st, claude.Result{}, fail(fmt.Errorf("review: replay: %w", err))
	}
	c.report.started(c.transcript)
	seen := map[string]bool{}
	var writeErr error
	touchWorkspace(c.spec.Workspace)
	res := r.Run(ctx, c.spec, func(line json.RawMessage) {
		if _, err := tf.Write(append(line, '\n')); err != nil && writeErr == nil {
			writeErr = err
		}
		for _, name := range toolUses(line) {
			seen[name] = true
		}
		if c.observe != nil {
			c.observe(line)
		}
		c.report.event(line)
	})
	if err := tf.Close(); err != nil && writeErr == nil {
		writeErr = err
	}
	st.CostUSD, st.DurationMS, st.NumTurns, st.Tools = res.CostUSD, res.DurationMS, res.NumTurns, sortedKeys(seen)
	if err := runFailure(res); err != nil {
		return st, res, fail(err)
	}
	if writeErr != nil {
		return st, res, fail(fmt.Errorf("review: replay: write transcript: %w", writeErr))
	}
	return st, res, nil
}

// writeCandidates writes each Candidate as JSON to
// <ws>/<ContextDir>/candidates/<n>.json, n counting from 1, with the language
// its verify call writes in as review_language.
func writeCandidates(ws string, cands []Candidate, language string) error {
	dir := filepath.Join(ws, ContextDir, "candidates")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("review: replay: %w", err)
	}
	for i, c := range cands {
		b, err := json.MarshalIndent(struct {
			Candidate
			ReviewLanguage string `json:"review_language"`
		}{c, language}, "", "  ")
		if err != nil {
			return fmt.Errorf("review: replay: %w", err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", i+1)), append(b, '\n'), 0o644); err != nil {
			return fmt.Errorf("review: replay: %w", err)
		}
	}
	return nil
}

// writeContextJSON writes v as indented JSON to <ws>/<ContextDir>/<rel>,
// making its directory.
func writeContextJSON(ws, rel string, v any) error {
	p := filepath.Join(ws, ContextDir, rel)
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("review: replay: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("review: replay: %w", err)
	}
	if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("review: replay: %w", err)
	}
	return nil
}

// writeRechecks writes each previous Finding to recheck, Replies included,
// as <ws>/<ContextDir>/prior/<i>.json, i counting from 0, for its recheck
// call, with setting (AutoLanguage or a language) as review_language. A
// Finding's Replies reach the agent only through these files.
func writeRechecks(ws string, prior []PriorFinding, setting string) error {
	for i, p := range prior {
		doc := struct {
			PriorFinding
			ReviewLanguage string `json:"review_language"`
		}{p, setting}
		if err := writeContextJSON(ws, filepath.Join("prior", fmt.Sprintf("%d.json", i)), doc); err != nil {
			return err
		}
	}
	return nil
}

// writePriorJSON writes <ws>/<ContextDir>/prior.json, {"open": open,
// "withdrawn": withdrawn}, when either is not empty: what the hunt call must
// not report again. It holds Findings only, never a Reply.
func writePriorJSON(ws string, open []Finding, withdrawn []Settled) error {
	if len(open) == 0 && len(withdrawn) == 0 {
		return nil
	}
	return writeContextJSON(ws, "prior.json", map[string]any{"open": nonNil(open), "withdrawn": nonNil(withdrawn)})
}

// verifyAll makes one verify call per Candidate (base with a Prompt naming
// candidates/<n>.json, n from 1), at most concurrency at a time (see
// callAll). verdicts, errs and stages are indexed like cands.
func verifyAll(ctx context.Context, r claude.Runner, base claude.Spec, cands []Candidate, concurrency int, outDir, key string, progress Progress) (verdicts []Verdict, errs []error, stages []Stage, limit error) {
	names := verifyStageNames(cands)
	calls := make([]stageCall, len(cands))
	for i := range cands {
		sp := base
		sp.Prompt = fmt.Sprintf(verifyArgs, i+1)
		calls[i] = stageCall{name: names[i], spec: sp, transcript: filepath.Join(outDir, fmt.Sprintf("%s.verify-%d.jsonl", key, i+1)),
			report: newCallReport(progress, Call{Phase: PhaseVerify, N: i + 1, Total: len(cands), Workspace: base.Workspace})}
	}
	return callAll(ctx, r, calls, concurrency, DecodeVerdict,
		func(i int, v Verdict) string { return settledCandidate(cands[i], v) })
}

// recheckAll makes one recheck call per previous Finding (base with a Prompt
// naming prior/<n>.json, n from 0), at most concurrency at a time (see
// callAll). answers, errs and stages are indexed like prior.
func recheckAll(ctx context.Context, r claude.Runner, base claude.Spec, prior []PriorFinding, concurrency int, outDir, key string, progress Progress) (answers []Recheck, errs []error, stages []Stage, limit error) {
	ids := make([]string, len(prior))
	for i, p := range prior {
		ids[i] = p.ID
	}
	names := itemStageNames("recheck-", ids, 0)
	calls := make([]stageCall, len(prior))
	for i := range prior {
		sp := base
		sp.Prompt = fmt.Sprintf(recheckArgs, i)
		calls[i] = stageCall{name: names[i], spec: sp, transcript: filepath.Join(outDir, fmt.Sprintf("%s.recheck-%d.jsonl", key, i)),
			report: newCallReport(progress, Call{Phase: PhaseRecheck, N: i + 1, Total: len(prior), Workspace: base.Workspace})}
	}
	return callAll(ctx, r, calls, concurrency, DecodeRecheck,
		func(i int, a Recheck) string { return settledFinding(prior[i], a, base.Workspace) })
}

// callAll makes the calls, at most concurrency at a time, and decodes the
// data of each usable Outcome with decode. out, errs and stages are indexed
// like calls. A failed call, or data decode refuses, only sets errs[i]. When
// a call hits the usage limit the calls not finished yet are canceled and
// limit is that call's error (a *UsageLimitError). settled is CallEnd.Settled
// of calls[i] and its answer, asked for only when the call has a report.
func callAll[T any](ctx context.Context, r claude.Runner, calls []stageCall, concurrency int, decode func(json.RawMessage) (T, error), settled func(i int, answer T) string) (out []T, errs []error, stages []Stage, limit error) {
	out, errs, stages = make([]T, len(calls)), make([]error, len(calls)), make([]Stage, len(calls))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, max(concurrency, 1))
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i, c := range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			canceled := func() {
				stages[i] = Stage{Name: c.name, Model: c.spec.Model, Tools: []string{}, Err: "review: replay: canceled"}
				errs[i] = errors.New("canceled")
			}
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				canceled()
				return
			}
			if ctx.Err() != nil {
				canceled()
				return
			}
			st, res, err := runStage(ctx, r, c)
			if res.LimitedUntil != nil {
				mu.Lock()
				if limit == nil {
					limit = err
				}
				mu.Unlock()
				cancel()
			}
			if err == nil {
				if out[i], err = decode(res.Outcome.Data); err != nil {
					err = fmt.Errorf("review: replay: %w", err)
					st.Err = err.Error()
				}
			}
			stages[i] = st
			var end CallEnd
			switch {
			case err != nil:
				err = stageError(err)
				errs[i] = err
			case c.report != nil:
				end.Settled = settled(i, out[i])
			}
			c.report.ended(st, end, err)
		}()
	}
	wg.Wait()
	return out, errs, stages, limit
}

// verifyStageNames returns the Stage name of each Candidate's verify call
// (see itemStageNames), numbered from 1.
func verifyStageNames(cands []Candidate) []string {
	ids := make([]string, len(cands))
	for i, c := range cands {
		ids[i] = c.ID
	}
	return itemStageNames("verify-", ids, 1)
}

// itemStageNames returns the Stage name of each per-item call: prefix + the
// item's id with every character outside [A-Za-z0-9._-] replaced by "-", or
// + its number n (counting from first) when the id is empty. A name an
// earlier item already has gets "-<n>" appended.
func itemStageNames(prefix string, ids []string, first int) []string {
	names := make([]string, len(ids))
	used := map[string]bool{}
	for i, raw := range ids {
		n := strconv.Itoa(i + first)
		id := idBadRe.ReplaceAllString(raw, "-")
		if id == "" {
			id = n
		}
		name := prefix + id
		for used[name] {
			name += "-" + n
		}
		used[name] = true
		names[i] = name
	}
	return names
}

// toolUses returns the tool names called in an assistant event, whether the
// main agent or a subagent made the call.
func toolUses(line json.RawMessage) []string {
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "assistant" {
		return nil
	}
	var names []string
	for _, c := range ev.Message.Content {
		if c.Type == "tool_use" && c.Name != "" {
			names = append(names, c.Name)
		}
	}
	return names
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
