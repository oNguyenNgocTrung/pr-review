// fakeclaude imitates `claude -p --output-format stream-json` for tests.
// The behaviour is picked from a prompt that starts with "/", by the text after
// its first space ("/fake <mode>"):
//
//	success            -> success Outcome
//	fail               -> failure Outcome, retryable=false
//	fail-retryable     -> failure Outcome, retryable=true
//	is-error           -> result with is_error=true
//	crash              -> exit 1 without a result
//	sleep:<dur>        -> sleep, then success (use for timeout/kill/interrupt)
//	limit              -> rate limit rejected, then error result
//	usage:<steps>      -> one rate_limit_event per step, 200 ms apart, then
//	                      success (see usageSteps)
//	two-results        -> a success result (summary "first"), then a second
//	                      success result (summary "second"), as when the agent
//	                      answers again after its subagents finish
//	two-results-error  -> a success result, then an is_error result without an Outcome
//
// In the two-results modes duration_ms and num_turns are per result (100 ms,
// 30 turns, then 20 ms, 3 turns) and total_cost_usd is cumulative (1.0, then
// 1.5), as the real CLI reports them.
//
// Any other prompt, as the reviewer sends them, runs the default mode: a
// success Outcome.
//
// These variables apply to any run, whatever the prompt's shape:
//
//	FAKECLAUDE_OUTCOME_FILE=<path>  the file's content is the Outcome of the
//	                                default, success, sleep and usage modes
//	FAKECLAUDE_TOOLS=Read,Bash      one assistant message with a tool_use per
//	                                name, before the result
//	FAKECLAUDE_EVENTS_FILE=<path>   the file's content is printed before those
//	                                tools: stream events, one per line. $WORKSPACE
//	                                in it is the working directory, without links,
//	                                as the real CLI names files
//	FAKECLAUDE_SLEEP_MS=<n>         sleeps n milliseconds after the events of all
//	                                these variables, before those of the mode
//	FAKECLAUDE_MARK_DIR=<dir>       appends "start <pid>" to <dir>/marks when the
//	                                fake starts and "end <pid>" just before it exits
//
// One more is for the reviewer's kinds of call:
//
//	FAKECLAUDE_OUTCOME_DIR=<dir>    takes precedence over FAKECLAUDE_OUTCOME_FILE.
//	                                A prompt that is exactly "Verify the candidate
//	                                in .pr-review/candidates/<n>.json" answers with
//	                                <dir>/verify-<n>.json (missing: exit 1), or hits
//	                                the usage limit when <dir>/verify-<n>.limit
//	                                exists. A prompt that is exactly "Recheck the
//	                                finding in .pr-review/prior/<n>.json" does the
//	                                same with <dir>/recheck-<n>.json and
//	                                <dir>/recheck-<n>.limit. A .limit file holding
//	                                a Unix time makes that the reset time (default:
//	                                an hour from now). Any other prompt answers with
//	                                <dir>/hunt.json. A file beside the answer, named
//	                                like it but ending in .usage, holds usageSteps to
//	                                emit before answering.
//
// The Outcome files are used verbatim as structured_output, whatever JSON they
// hold: the fake checks no schema, so a test can answer with a malformed
// envelope (say, the payload beside "data" instead of inside it).
//
// Two calls start no session and answer at once:
//
//	--help              -> some of the flags the reviewer passes, without the one
//	                       named by FAKECLAUDE_HELP_WITHOUT
//	auth status --json  -> FAKECLAUDE_AUTH verbatim, exit 1 when it is not
//	                       logged in; default a login
//
// It also writes its argv to $FAKECLAUDE_ARGS_FILE when set. With a file named
// "record-to" next to the executable, argv goes to the path that file holds
// too, and each run writes {"args", "cwd", "env"} as JSON to its own file in
// <path>.calls/, so concurrent runs do not overwrite each other.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// callPrompts are the prompts of the reviewer's per-item calls, each with the
// prefix of its answer files in FAKECLAUDE_OUTCOME_DIR.
var callPrompts = []struct {
	re     *regexp.Regexp
	prefix string
}{
	{regexp.MustCompile(`^Verify the candidate in \.pr-review/candidates/([0-9]+)\.json$`), "verify-"},
	{regexp.MustCompile(`^Recheck the finding in \.pr-review/prior/([0-9]+)\.json$`), "recheck-"},
}

// usageSteps emits one rate_limit_event per step of spec and waits 200 ms
// after each, so a reader that must stop the run gets to do so. Steps are
// separated by ";", each "<five_hour>,<seven_day>" (utilization, 0 to 1), with
// ",overage" when extra usage pays (",rejected-overage": with the plan limit
// reported as rejected). The five-hour window resets in an hour,
// the weekly one in a day.
func usageSteps(spec string) {
	now := time.Now()
	five, seven := now.Add(time.Hour).Unix(), now.Add(24*time.Hour).Unix()
	for _, step := range strings.Split(strings.TrimSpace(spec), ";") {
		f := strings.Split(step, ",")
		for len(f) < 3 {
			f = append(f, "")
		}
		u5, _ := strconv.ParseFloat(f[0], 64)
		u7, _ := strconv.ParseFloat(f[1], 64)
		status := "allowed"
		if f[2] == "rejected-overage" {
			status = "rejected"
		}
		emit(map[string]any{"type": "rate_limit_event", "rate_limit_info": map[string]any{
			"status": status, "resetsAt": five, "rateLimitType": "five_hour",
			"overageStatus": "allowed", "isUsingOverage": strings.HasSuffix(f[2], "overage"),
			"unifiedWindows": map[string]any{
				"five_hour": map[string]any{"utilization": u5, "resetsAt": five, "status": "allowed"},
				"seven_day": map[string]any{"utilization": u7, "resetsAt": seven, "status": "allowed"},
			}}})
		time.Sleep(200 * time.Millisecond)
	}
}

func emit(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func result(isError bool, outcome any, text string) {
	emit(map[string]any{"type": "result", "subtype": "success", "is_error": isError, "result": text,
		"structured_output": outcome, "total_cost_usd": 0.01, "num_turns": 2, "duration_ms": 5, "session_id": "fake-session"})
}

// segmentResult emits a result event with explicit per-segment numbers.
func segmentResult(isError bool, outcome any, text string, cost float64, turns int, ms int64) {
	emit(map[string]any{"type": "result", "subtype": "success", "is_error": isError, "result": text,
		"structured_output": outcome, "total_cost_usd": cost, "num_turns": turns, "duration_ms": ms, "session_id": "fake-session"})
}

func main() {
	mark("start")
	code := run()
	mark("end")
	os.Exit(code)
}

// mark appends "<what> <pid>" to $FAKECLAUDE_MARK_DIR/marks.
func mark(what string) {
	dir := os.Getenv("FAKECLAUDE_MARK_DIR")
	if dir == "" {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "marks"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %d\n", what, os.Getpid())
}

// outcome returns the Outcome of the default and success modes, or false
// when the fake must exit 1. limitAt, when not zero, is the Unix reset time
// of a verify or recheck call that must hit the usage limit.
func outcome(prompt, mode string) (ok any, limitAt int64, good bool) {
	ok = map[string]any{"status": "success", "summary": "done", "data": map[string]any{"mode": mode}}
	file, name := os.Getenv("FAKECLAUDE_OUTCOME_FILE"), "FAKECLAUDE_OUTCOME_FILE"
	if dir := os.Getenv("FAKECLAUDE_OUTCOME_DIR"); dir != "" {
		file, name = filepath.Join(dir, "hunt.json"), "FAKECLAUDE_OUTCOME_DIR"
		for _, c := range callPrompts {
			m := c.re.FindStringSubmatch(prompt)
			if m == nil {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(dir, c.prefix+m[1]+".limit")); err == nil {
				at, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
				if err != nil || at <= 0 {
					at = time.Now().Add(time.Hour).Unix()
				}
				return nil, at, true
			}
			file = filepath.Join(dir, c.prefix+m[1]+".json")
		}
		if b, err := os.ReadFile(strings.TrimSuffix(file, ".json") + ".usage"); err == nil {
			usageSteps(string(b))
		}
	}
	if file == "" {
		return ok, 0, true
	}
	b, err := os.ReadFile(file)
	if err != nil || !json.Valid(b) {
		fmt.Fprintf(os.Stderr, "%s: %s is not readable JSON\n", name, file)
		return nil, 0, false
	}
	return json.RawMessage(b), 0, true
}

func run() int {
	if f := os.Getenv("FAKECLAUDE_ARGS_FILE"); f != "" {
		_ = os.WriteFile(f, []byte(strings.Join(os.Args[1:], "\n")), 0o644)
	}
	record()
	switch strings.Join(os.Args[1:], " ") {
	case "--help":
		help()
		return 0
	case "auth status --json":
		return authStatus()
	}
	prompt := ""
	for i, a := range os.Args {
		if a == "-p" && i+1 < len(os.Args) {
			prompt = os.Args[i+1]
		}
	}
	var mode string
	if strings.HasPrefix(prompt, "/") {
		_, mode, _ = strings.Cut(prompt, " ")
	}
	emit(map[string]any{"type": "system", "subtype": "init", "session_id": "fake-session"})
	emit(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "working"}}}})

	ok, limitAt, good := outcome(prompt, mode)
	if !good {
		return 1
	}
	if limitAt != 0 {
		mode = "limit"
	} else {
		limitAt = time.Now().Add(time.Hour).Unix()
	}
	if f := os.Getenv("FAKECLAUDE_EVENTS_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, "FAKECLAUDE_EVENTS_FILE:", err)
			return 1
		}
		wd, _ := os.Getwd()
		if real, err := filepath.EvalSymlinks(wd); err == nil {
			wd = real
		}
		fmt.Print(strings.ReplaceAll(string(b), "$WORKSPACE", wd))
	}
	if names := os.Getenv("FAKECLAUDE_TOOLS"); names != "" {
		var content []any
		for i, n := range strings.Split(names, ",") {
			content = append(content, map[string]any{"type": "tool_use", "id": fmt.Sprintf("ft%d", i), "name": n, "input": map[string]any{}})
		}
		emit(map[string]any{"type": "assistant", "message": map[string]any{"content": content}})
	}
	if ms, err := strconv.Atoi(os.Getenv("FAKECLAUDE_SLEEP_MS")); err == nil && ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	switch {
	case mode == "success":
		result(false, ok, "")
	case mode == "fail":
		result(false, map[string]any{"status": "failure", "summary": "nope",
			"error": map[string]any{"code": "NOT_FOUND", "message": "missing", "retryable": false}}, "")
	case mode == "fail-retryable":
		result(false, map[string]any{"status": "failure", "summary": "later",
			"error": map[string]any{"code": "UPSTREAM", "message": "try later", "retryable": true}}, "")
	case mode == "is-error":
		result(true, nil, "API Error: overloaded")
	case mode == "crash":
		fmt.Fprintln(os.Stderr, "boom")
		return 1
	case strings.HasPrefix(mode, "sleep:"):
		d, _ := time.ParseDuration(strings.TrimPrefix(mode, "sleep:"))
		time.Sleep(d)
		result(false, ok, "")
	case mode == "limit":
		emit(map[string]any{"type": "rate_limit_event", "rate_limit_info": map[string]any{"status": "rejected",
			"resetsAt": limitAt}})
		result(true, nil, "usage limit reached")
	case strings.HasPrefix(mode, "usage:"):
		usageSteps(strings.TrimPrefix(mode, "usage:"))
		result(false, ok, "")
	case mode == "two-results", mode == "two-results-error":
		segmentResult(false, map[string]any{"status": "success", "summary": "first"}, "", 1.0, 30, 100)
		emit(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "subagents done"}}}})
		if mode == "two-results" {
			segmentResult(false, map[string]any{"status": "success", "summary": "second"}, "", 1.5, 3, 20)
		} else {
			segmentResult(true, nil, "API Error: overloaded", 1.5, 3, 20)
		}
	default:
		result(false, ok, "")
	}
	return 0
}

// help prints an excerpt of the real CLI's --help.
func help() {
	fmt.Println("Usage: claude [options] [command] [prompt]\n\nOptions:")
	for _, l := range [][2]string{
		{"--allowedTools, --allowed-tools <tools...>", "Tool names to allow"},
		{"--json-schema <schema>", "JSON Schema for structured output"},
		{"--restricted", "Restricted mode"},
		{"--tools <tools...>", "Built-in tools to make available"},
	} {
		if name, _, _ := strings.Cut(l[0], " "); name != os.Getenv("FAKECLAUDE_HELP_WITHOUT") {
			fmt.Printf("  %-45s %s\n", l[0], l[1])
		}
	}
}

func authStatus() int {
	answer := os.Getenv("FAKECLAUDE_AUTH")
	if answer == "" {
		answer = `{"loggedIn": true, "authMethod": "claude.ai"}`
	}
	fmt.Println(answer)
	if strings.Contains(answer, `"loggedIn": true`) {
		return 0
	}
	return 1
}

func record() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	target, err := os.ReadFile(filepath.Join(filepath.Dir(exe), "record-to"))
	if err != nil {
		return
	}
	base := strings.TrimSpace(string(target))
	_ = os.WriteFile(base, []byte(strings.Join(os.Args[1:], "\n")), 0o644)
	wd, _ := os.Getwd()
	call, _ := json.Marshal(map[string]any{"args": os.Args[1:], "cwd": wd, "env": os.Environ()})
	if os.MkdirAll(base+".calls", 0o755) == nil {
		_ = os.WriteFile(filepath.Join(base+".calls", fmt.Sprintf("%d-%d.json", os.Getpid(), time.Now().UnixNano())), call, 0o644)
	}
}
