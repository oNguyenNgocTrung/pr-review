// Package claude runs one headless call of the Claude CLI: it builds the
// command line, streams the Transcript and reports what happened, and stops a
// call before it spends extra usage (see Runner.PausePercent).
package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// OutcomeSchema returns the JSON Schema every call must answer with; data is
// the schema of its "data" (nil: anything).
// No top-level key besides status, summary, data and error is allowed, so the
// CLI rejects a payload written beside data instead of inside it and the
// model gets to correct it.
func OutcomeSchema(data map[string]any) map[string]any {
	if data == nil {
		data = map[string]any{}
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"status":  map[string]any{"type": "string", "enum": []string{"success", "failure"}},
			"summary": map[string]any{"type": "string"},
			"data":    data,
			"error": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code":      map[string]any{"type": "string"},
					"message":   map[string]any{"type": "string"},
					"retryable": map[string]any{"type": "boolean"},
				},
				"required": []string{"code", "message", "retryable"},
			},
		},
		"required":             []string{"status", "summary"},
		"additionalProperties": false,
	}
}

// Outcome is the structured answer of a call.
type Outcome struct {
	Status  string          `json:"status"`
	Summary string          `json:"summary"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   *OutcomeError   `json:"error,omitempty"`
}

type OutcomeError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// Spec describes one call.
type Spec struct {
	Prompt string
	// AllowedTools are the tools the call may use, as --allowedTools takes
	// them; no other tool is offered (see BaseTools).
	AllowedTools []string
	OutputSchema map[string]any // schema of Outcome.Data; nil = any
	Workspace    string         // working directory
	Timeout      time.Duration
	MaxBudgetUSD float64
	MaxTurns     int
	Model        string
	// Restricted adds --restricted to the command line: Claude then loads no
	// settings file and no project Skill, whatever the Workspace holds.
	Restricted bool
	// AppendSystemPrompt, when set, is passed as --append-system-prompt.
	AppendSystemPrompt string
	// StopIfUsageHigh stops the run at its first rate_limit_event when a usage
	// limit has already reached Runner.PausePercent (see Result.UsageStopped).
	StopIfUsageHigh bool
}

// Result is what the Claude process produced.
type Result struct {
	ExitCode     int
	TimedOut     bool
	Canceled     bool       // context canceled for a reason other than timeout (kill / shutdown)
	LimitedUntil *time.Time // usage limit hit; no call can run until then
	// UsageStopped: Claude would have gone on, the Runner stopped it to spend no
	// extra usage. LimitedUntil is set too.
	UsageStopped bool
	IsError      bool
	Outcome      *Outcome
	OutcomeRaw   json.RawMessage
	ResultText   string
	CostUSD      float64
	NumTurns     int
	DurationMS   int64
	SessionID    string
	Err          error // failure to start/read, not a failure Outcome
}

// Runner starts the Claude CLI.
type Runner struct {
	Bin string // the claude binary
	// HideEnv lists variables removed from the Claude process environment.
	HideEnv []string
	// PausePercent is how much of a usage limit, in percent, may be used before
	// OnUsageHigh is called. When it is set, a run that extra usage pays for is
	// stopped. 0 turns both off.
	PausePercent float64
	// OnUsageHigh, when set, is told as soon as a limit has reached PausePercent
	// or extra usage pays, with the time the limit resets. Concurrent runs call
	// it concurrently, and one run may call it often.
	OnUsageHigh func(until time.Time)
}

// BaseTools strips permission patterns ("Bash(git:*)" -> "Bash") for --tools.
func BaseTools(allowed []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range allowed {
		if i := strings.IndexByte(t, '('); i > 0 {
			t = t[:i]
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// Args is the command line of the call sp.
func (r Runner) Args(sp Spec) ([]string, error) {
	schema, err := json.Marshal(OutcomeSchema(sp.OutputSchema))
	if err != nil {
		return nil, err
	}
	args := []string{
		"-p", strings.TrimSpace(sp.Prompt),
		"--output-format", "stream-json", "--verbose",
		"--setting-sources", "project",
		"--strict-mcp-config",
		"--tools", strings.Join(BaseTools(sp.AllowedTools), ","),
		"--allowedTools", strings.Join(sp.AllowedTools, ","),
		"--permission-mode", "dontAsk",
		"--json-schema", string(schema),
	}
	if sp.MaxTurns > 0 {
		args = append(args, "--max-turns", fmt.Sprint(sp.MaxTurns))
	}
	if sp.MaxBudgetUSD > 0 {
		args = append(args, "--max-budget-usd", fmt.Sprintf("%.2f", sp.MaxBudgetUSD))
	}
	if sp.Model != "" {
		args = append(args, "--model", sp.Model)
	}
	if sp.Restricted {
		args = append(args, "--restricted")
	}
	if sp.AppendSystemPrompt != "" {
		args = append(args, "--append-system-prompt", sp.AppendSystemPrompt)
	}
	return args, nil
}

// Run makes the call sp. onEvent, when not nil, receives every stream-json line.
func (r Runner) Run(ctx context.Context, sp Spec, onEvent func(json.RawMessage)) Result {
	args, err := r.Args(sp)
	if err != nil {
		return Result{Err: err}
	}
	runCtx, cancel := context.WithTimeout(ctx, sp.Timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, r.Bin, args...)
	cmd.Dir = sp.Workspace
	cmd.Env = r.env()
	cmd.Stdin = nil // /dev/null
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{Err: err}
	}
	var stderr strings.Builder
	cmd.Stderr = &limitedWriter{w: &stderr, n: 8 << 10}

	if err := cmd.Start(); err != nil {
		return Result{Err: fmt.Errorf("start claude: %w", err)}
	}
	pid := cmd.Process.Pid

	var res Result
	usageSeen := false
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		if len(line) == 0 || !json.Valid(line) {
			continue
		}
		if onEvent != nil {
			onEvent(line)
		}
		if u, ok := parseUsage(line, r.PausePercent, time.Now()); ok {
			first := !usageSeen
			usageSeen = true
			if (u.high || u.overage) && r.OnUsageHigh != nil {
				r.OnUsageHigh(u.until)
			}
			// Extra usage first: it can pay for a run whose plan limit is rejected.
			if u.overage || (!u.rejected && u.high && first && sp.StopIfUsageHigh) {
				res.LimitedUntil, res.UsageStopped = &u.until, true
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				break
			}
			if u.rejected {
				res.LimitedUntil = &u.until
			}
		}
		parseEvent(line, &res)
	}
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	// Make sure no grandchild survives (tools started by Claude).
	_ = syscall.Kill(-pid, syscall.SIGKILL)

	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	}
	switch {
	case res.UsageStopped:
		return res
	case errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
		res.TimedOut = true
	case ctx.Err() != nil:
		res.Canceled = true
	case waitErr != nil && res.ExitCode == 0:
		res.Err = waitErr
	}
	if res.ExitCode != 0 && res.Err == nil && !res.TimedOut && !res.Canceled && res.ResultText == "" {
		res.Err = fmt.Errorf("claude exited %d: %s", res.ExitCode, strings.TrimSpace(stderr.String()))
	}
	return res
}

func parseEvent(line []byte, res *Result) {
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &head) != nil {
		return
	}
	switch head.Type {
	case "result":
		var ev struct {
			IsError          bool            `json:"is_error"`
			Result           string          `json:"result"`
			StructuredOutput json.RawMessage `json:"structured_output"`
			TotalCostUSD     float64         `json:"total_cost_usd"`
			NumTurns         int             `json:"num_turns"`
			DurationMS       int64           `json:"duration_ms"`
			SessionID        string          `json:"session_id"`
		}
		// A run can emit several results: the agent answers, then answers
		// again after its subagents finish. The last result wins as a whole,
		// so an earlier Outcome never survives next to a later error.
		res.IsError, res.ResultText, res.Outcome, res.OutcomeRaw = false, "", nil, nil
		if json.Unmarshal(line, &ev) != nil {
			return
		}
		res.IsError = ev.IsError
		res.ResultText = ev.Result
		res.CostUSD = ev.TotalCostUSD // cumulative over the session
		res.NumTurns += ev.NumTurns   // per result
		res.DurationMS += ev.DurationMS
		res.SessionID = ev.SessionID
		raw := ev.StructuredOutput
		if len(raw) == 0 || string(raw) == "null" {
			raw = json.RawMessage(ev.Result)
		}
		var o Outcome
		if json.Valid(raw) && json.Unmarshal(raw, &o) == nil && (o.Status == "success" || o.Status == "failure") {
			res.Outcome = &o
			res.OutcomeRaw = raw
		}
	}
}

func (r Runner) env() []string {
	hide := map[string]bool{}
	for _, k := range r.HideEnv {
		hide[k] = true
	}
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !hide[k] {
			out = append(out, kv)
		}
	}
	return out
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		l.n -= k
		_, _ = l.w.Write(p[:k])
	}
	return len(p), nil
}
