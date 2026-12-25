package main

import (
	"bytes"
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// streams runs the command line and returns its exit code and what it printed
// on each stream.
func streams(args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = run(context.Background(), args, &out, &errs)
	return code, out.String(), errs.String()
}

// everyCommand is each command with each flag it accepts.
var everyCommand = map[string][]string{
	"run":       {"companion", "idle", "keep", "lang", "max-rounds", "mirror", "observe", "out", "post", "pr", "quiet", "repo", "round", "sha", "watch", "work"},
	"cases":     {"bot", "repo", "since"},
	"maintain":  {"mirror", "older-than", "out", "work"},
	"doctor":    nil,
	"update":    {"check", "version"},
	"uninstall": {"data", "yes"},
	"version":   nil,
	"help":      nil,
}

var (
	commandLineRe = regexp.MustCompile(`(?m)^  ([a-z]+)  +\S`)
	flagLineRe    = regexp.MustCompile(`(?m)^  -([a-z-]+)(?: .*|$)`)
)

func found(re *regexp.Regexp, s string) (names []string) {
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		names = append(names, m[1])
	}
	slices.Sort(names)
	return names
}

func TestHelpListsEveryCommand(t *testing.T) {
	var want []string
	for name := range everyCommand {
		want = append(want, name)
	}
	slices.Sort(want)
	_, list, _ := streams("help")
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}} {
		code, stdout, stderr := streams(args...)
		if code != 0 || stderr != "" || stdout != list || !strings.Contains(stdout, "pr-review help <command>") {
			t.Errorf("%q: code %d, stderr %q, want 0 and the list on stdout:\n%s", args, code, stderr, stdout)
		}
	}
	if got := found(commandLineRe, list); !slices.Equal(got, want) {
		t.Errorf("lists %q, want %q", got, want)
	}
	if code, stdout, stderr := streams(); code != 1 || stdout != "" || stderr != list {
		t.Errorf("no arguments: code %d, stdout %q, want 1 and the list on stderr:\n%s", code, stdout, stderr)
	}
}

// The flags in a command's help are printed from those it accepts, so a flag
// missing here means that this table, not the help, is behind.
func TestHelpOfEveryCommand(t *testing.T) {
	for name, flags := range everyCommand {
		_, help, _ := streams("help", name)
		for _, args := range [][]string{{"help", name}, {name, "-h"}, {name, "--help"}, {"help", name, "-h"}} {
			if code, stdout, stderr := streams(args...); code != 0 || stderr != "" || stdout != help {
				t.Errorf("%q: code %d, stderr %q, want 0 and the help on stdout:\n%s", args, code, stderr, stdout)
			}
		}
		if !strings.HasPrefix(help, "usage: pr-review "+name) || !strings.Contains(help, "\nexample:\n  pr-review "+name) {
			t.Errorf("%s: no usage line or no example:\n%s", name, help)
		}
		if got := found(flagLineRe, help); !slices.Equal(got, flags) {
			t.Errorf("%s: help names the flags %q, want %q", name, got, flags)
		}
	}
}

// The example of uninstall is the one that keeps the saved Reviews.
func TestHelpOfUninstallShowsThePlainCommand(t *testing.T) {
	if _, help, _ := streams("help", "uninstall"); !strings.HasSuffix(help, "\nexample:\n  pr-review uninstall\n") {
		t.Errorf("another example:\n%s", help)
	}
}

func TestHelpAfterAnArgument(t *testing.T) {
	_, help, _ := streams("help", "run")
	if code, stdout, _ := streams("run", prURL, "-post", "-h"); code != 0 || stdout != help {
		t.Errorf("code %d, want 0 and the help:\n%s", code, stdout)
	}
}

func TestUnknownCommand(t *testing.T) {
	for _, args := range [][]string{{"x"}, {"help", "x"}, {"-x"}} {
		code, stdout, stderr := streams(args...)
		if want := `unknown command "` + args[len(args)-1] + `"`; code != 1 || stdout != "" || !strings.Contains(stderr, want) ||
			!strings.Contains(stderr, "pr-review help") || strings.Contains(stderr, "commands:") {
			t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}
	if code, _, stderr := streams("help", "run", "cases"); code != 1 || !strings.Contains(stderr, "one command") {
		t.Errorf("help of two commands: code %d, %q", code, stderr)
	}
}

// A wrong flag or argument gives the error and the help of that command only.
func TestWrongFlagPrintsTheCommandsHelp(t *testing.T) {
	for name := range everyCommand {
		_, help, _ := streams("help", name)
		for _, arg := range []string{"-no-such-flag", "no-such-argument"} {
			if name == "help" && arg == "no-such-argument" {
				continue // an unknown command: TestUnknownCommand
			}
			code, stdout, stderr := streams(name, arg)
			if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "error: ") || !strings.HasSuffix(stderr, "\n\n"+help) || strings.Count(stderr, "error: ") != 1 {
				t.Errorf("%s %s: code %d, stdout %q, want 1, one error and the help on stderr:\n%s", name, arg, code, stdout, stderr)
			}
		}
	}
}

func TestVersionFlag(t *testing.T) {
	_, want, _ := streams("version")
	if code, stdout, _ := streams("--version"); code != 0 || stdout != want {
		t.Errorf("code %d, %q, want 0 and %q", code, stdout, want)
	}
}

// Every command that downloads names where from.
func TestHelpNamesTheDownloadBase(t *testing.T) {
	for _, name := range []string{"update", "doctor"} {
		if _, help, _ := streams("help", name); !strings.Contains(help, "PR_REVIEW_DOWNLOAD_BASE") {
			t.Errorf("%s:\n%s", name, help)
		}
	}
}

func TestHelpOfRunNamesTheSettings(t *testing.T) {
	_, help, _ := streams("help", "run")
	for _, v := range []string{"GH_TOKEN", "CLAUDE_BIN", "PR_REVIEW_PROMPTS_DIR", "PR_REVIEW_MODEL_HUNT", "PR_REVIEW_MODEL_VERIFY", "PR_REVIEW_REPOS",
		"PR_REVIEW_COMPANIONS", "PR_REVIEW_LANG", "PR_REVIEW_MIN_FREE_MB", "PR_REVIEW_VERIFY_CONCURRENCY", "USAGE_PAUSE_PERCENT"} {
		if !strings.Contains(help, v) {
			t.Errorf("lacks %s:\n%s", v, help)
		}
	}
}
