package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

// subcommand is one command of pr-review. Its flags are described where it defines
// them, and nowhere else: its help prints them from there.
type subcommand struct {
	name    string
	summary string   // its line in the list of commands
	usage   []string // what follows the name; one entry for each form
	about   string
	example string // what follows "pr-review "
	// environment lists the variables the command reads; "" is none to tell.
	environment string
	run         func(ctx context.Context, args []string, stdout, stderr io.Writer) int
}

func commands() []subcommand {
	return []subcommand{
		{"run", "review a pull request", []string{"[flags] <pull request URL>", "[flags] -repo <owner>/<repo> -pr <n>",
			"-watch [-idle 30m] [-max-rounds 5] [flags] <pull request URL>"},
			`Reviews the pull request at one commit, with your own Claude Code and GitHub
login, and prints the path of the Review. It posts nothing without -post.
While it works, it says on standard error which phase and which Claude calls
start and end and, in between, that it is alive: on a terminal in one line that
is rewritten, elsewhere in a line every 30 seconds. -quiet turns that off.

With -watch it then stays, and reviews each new head once nothing more is pushed
for a minute, with the same flags. A push during a Round stops that Round. The
watch ends when the pull request is merged or closed, when nothing is pushed for
the time of -idle, after -max-rounds Rounds, at a Claude usage limit, when
Claude used a tool outside the allowed list, on Ctrl-C, or when the terminal
closes. While GitHub cannot be reached it tries again every minute; what GitHub
refuses before a Round is not tried again. Each Round uses your Claude plan as a
run of its own does.`,
			"run https://github.com/acme/app/pull/12", runSettings, runCmd},
		{"cases", "list the inline comments of another review bot", []string{"-repo <owner>/<repo> -bot <login> [flags]"},
			"Prints one comment a line: pull request, commit, path, line, title and URL,\nseparated by tabs.",
			"cases -repo acme/app -bot 'review-bot[bot]' -since 2026-09-01", "", casesCmd},
		{"maintain", "clean up after killed runs and repack the mirrors", []string{"[flags]"},
			"Needs no token and no network.", "maintain -older-than 24h", "", maintainCmd},
		{"doctor", "check that this machine has all a Round needs", nil,
			"Prints how to get what is missing. It changes nothing and costs nothing. Exits\nwith 0 when a Round can start.", "doctor", doctorSettings, doctorCmd},
		{"update", "replace this pr-review with the latest release", []string{"[flags]"},
			"Downloads the release, checks it against its published checksum and replaces the\nbinary that runs. When anything fails, the old one stays.", "update -check", updateSettings, updateCmd},
		{"uninstall", "remove this pr-review", []string{"[flags]"},
			"Removes the binary that runs and keeps what Rounds saved, unless -data is given.\nClaude Code, the GitHub CLI, git and the files of your shell are left alone.", "uninstall", "", uninstallCmd},
		{"version", "print the version", nil, "Prints the tag of a release, the module version of a build made by\ngo install <module>@<version>, or dev for any other build.", "version", "", versionCmd},
		{"help", "print this list, or the help of one command", []string{"[<command>]"}, "Without a command, prints the list of commands.", "help run", "", helpCmd},
	}
}

func findCommand(name string) (subcommand, bool) {
	for _, c := range commands() {
		if c.name == name {
			return c, true
		}
	}
	return subcommand{}, false
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printCommands(stderr)
		return 1
	}
	name := args[0]
	switch {
	case isHelpFlag(name):
		name = "help"
	case name == "-version" || name == "--version":
		name = "version"
	}
	c, ok := findCommand(name)
	if !ok {
		return unknownCommand(stderr, name)
	}
	return c.run(ctx, args[1:], stdout, stderr)
}

func unknownCommand(stderr io.Writer, name string) int {
	fmt.Fprintf(stderr, "unknown command %q\nRun pr-review help for the list of commands.\n", name)
	return 1
}

func helpCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("help", stdout, stderr)
	// help <command> -h is help <command>.
	if len(args) == 2 && isHelpFlag(args[1]) {
		args = args[:1]
	}
	rest, code, ok := fs.parse(args)
	switch {
	case !ok:
		return code
	case len(rest) > 1:
		return fs.bad("help takes one command")
	case len(rest) == 0:
		printCommands(stdout)
		return 0
	}
	c, ok := findCommand(rest[0])
	if !ok {
		return unknownCommand(stderr, rest[0])
	}
	return c.run(ctx, []string{"-h"}, stdout, stderr)
}

func isHelpFlag(arg string) bool { return arg == "-h" || arg == "-help" || arg == "--help" }

func printCommands(w io.Writer) {
	fmt.Fprint(w, "usage: pr-review <command> [flags]\n\ncommands:\n")
	for _, c := range commands() {
		fmt.Fprintf(w, "  %-10s %s\n", c.name, c.summary)
	}
	fmt.Fprint(w, "\nRun pr-review help <command> for its flags and an example.\n")
}

// flags are the flags of one command, and where that command prints.
type flags struct {
	*flag.FlagSet
	stdout, stderr io.Writer
}

func newFlags(name string, stdout, stderr io.Writer) flags {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // parse prints the errors
	return flags{fs, stdout, stderr}
}

// parse returns the arguments that are not flags; flags may come before or
// after them. When ok is false the command ends with code: its help was asked
// for, or a flag is wrong.
func (f flags) parse(args []string) (rest []string, code int, ok bool) {
	rest, err := parseMixed(f.FlagSet, args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		f.printHelp(f.stdout)
		return nil, 0, false
	case err != nil:
		return nil, f.bad(err.Error()), false
	}
	return rest, 0, true
}

// parseNoArguments is parse for a command that takes flags only.
func (f flags) parseNoArguments(args []string) (code int, ok bool) {
	rest, code, ok := f.parse(args)
	if ok && len(rest) > 0 {
		return f.bad(f.Name() + " takes no arguments"), false
	}
	return code, ok
}

// bad reports a wrong flag, argument or setting, with the command's help.
func (f flags) bad(msg string) int {
	fmt.Fprintf(f.stderr, "error: %s\n\n", msg)
	f.printHelp(f.stderr)
	return 1
}

func (f flags) printHelp(w io.Writer) {
	c, _ := findCommand(f.Name())
	forms := c.usage
	if forms == nil {
		forms = []string{""}
	}
	for i, form := range forms {
		lead := "usage:"
		if i > 0 {
			lead = "      "
		}
		fmt.Fprintln(w, strings.TrimRight(lead+" pr-review "+c.name+" "+form, " "))
	}
	fmt.Fprintf(w, "\n%s\n", c.about)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	first := true
	f.VisitAll(func(fl *flag.Flag) {
		if first {
			fmt.Fprint(tw, "\nflags:\n")
			first = false
		}
		value, text := flag.UnquoteUsage(fl)
		if !strings.Contains(text, "(default") && fl.DefValue != "" && fl.DefValue != "0" && fl.DefValue != "false" {
			text += " (default " + fl.DefValue + ")"
		}
		fmt.Fprintf(tw, "  %s\t%s\n", strings.TrimRight("-"+fl.Name+" "+value, " "), text)
	})
	tw.Flush()
	fmt.Fprint(w, c.environment)
	fmt.Fprintf(w, "\nexample:\n  pr-review %s\n", c.example)
}

const (
	updateSettings = `
environment:
  PR_REVIEW_DOWNLOAD_BASE  where the releases are, when not on GitHub
`
	doctorSettings = `
environment: that of run, which it checks (see pr-review help run), and
  PR_REVIEW_DOWNLOAD_BASE  where the releases are, when not on GitHub
`
)

// runSettings is the part of run's help about the environment.
const runSettings = `
environment:
  GH_TOKEN                      GitHub token (default: that of the gh login)
  CLAUDE_BIN                    the Claude Code to run (default claude)
  PR_REVIEW_REPOS               other repositories that may be fetched: <owner>/<repo> or
                                <owner>/*, separated by commas
  PR_REVIEW_COMPANIONS          companions, as -companion takes them, separated by commas
  PR_REVIEW_LANG                Review language when neither -lang nor the repository sets it
  PR_REVIEW_MODEL_HUNT          model of the hunt
  PR_REVIEW_MODEL_VERIFY        model of the verify and recheck calls
  PR_REVIEW_VERIFY_CONCURRENCY  verify calls at once, 1 to 12 (default 6)
  PR_REVIEW_MIN_FREE_MB         free disk space a Round needs (default 2048)
  PR_REVIEW_PROMPTS_DIR         prompts to use instead of the built-in ones
  USAGE_PAUSE_PERCENT           stop at this much of a Claude usage limit (default 95, 0 never)
`
