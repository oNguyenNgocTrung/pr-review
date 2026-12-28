---
name: verify
description: Run the built pr-review against a fake GitHub and a fake Claude, see what a change does, and try to break it. Use when a change to what the command does is ready, before its pull request; not for a change to documentation or tests alone.
---

# Verify a change by running the command

You are the first person to run the change. Go through the wrapper that `make fakes` makes, `bin/fakes/pr-review`, for every run.

## 1. Start

Run `make fakes` in the background, with its output in a file, and wait for the line that starts with `ready`: `for i in $(seq 60); do grep -q ^ready <file> && break; sleep 1; done`. What it prints names what is in the folder, how to change it, and where the switches of the fake Claude are listed.

It builds the command once. After you edit the code, or to be back at a first Round, stop it and start again.

## 2. Run the changed behaviour

Bring the fakes to the state your change is about: edit the files of the pull request, the answers, the variables. Then run the command as a user would, and read all it printed and, with `-post`, the file in `posted/`.

Done when you have seen the new behaviour itself, not only an exit code of 0, and one case next to it that must have stayed as it was.

Replies, acceptances, merges and failures of GitHub cannot be made by hand here. The Go tests have them: name the test instead.

## 3. Try to break it

Try all five. Leave one out only when the change cannot reach it, and say why in the report.

| Try | Must hold |
| --- | --- |
| A very large change | It ends, and says how much was not read |
| An interrupt halfway | Exit code 1 (0 with `-watch`), no fake Claude left, and the next run succeeds |
| The same Round twice with `-post` | One Review |
| Hostile text, in the answers, in a failure of the hunt, in the files and in the name of one: unclosed backticks, `@name`, HTML, a hidden marker (`<!-- pr-review:… -->`), a newline, control characters | Shown as plain text, in the posted Review and on the terminal. A raw control character in either is a fault |
| A terminal, and output that goes to a file | One status line that rewrites itself; plain lines |

- Large: write many files, such as 500 of 100 lines, which give about 100 Parts. One file over 1 MB is left out whole. The fake Claude reads nothing, so every Part counts as not read.
- Interrupt: in one shell call, start a run with `FAKECLAUDE_SLEEP_MS=30000` and `&`, keep `$!`, wait 3 seconds, `kill -INT` that process and `wait` for its exit code. `pgrep -f "$PWD/[b]in/fakes/tmp"`, from the root of the clone, lists what is still running; run it before the interrupt too, when it must list the run.
- Hostile: a failure of the hunt is `{"status":"failure","summary":"…","error":{"code":"…","message":"…","retryable":false}}` as `hunt.json`. Send output to a file: `cat -v` shows the characters a terminal hides.
- Terminal: your shell is none. `python3 -c 'import os, pty, sys; sys.exit(os.waitstatus_to_exitcode(pty.spawn(sys.argv[1:])))' bin/fakes/pr-review run …` gives the command one, and ends with its exit code. A status line needs a call that lasts: `FAKECLAUDE_SLEEP_MS=3000`.

## 4. Stop

Make the file `bin/fakes/stop`. Done when `make fakes` has ended and `bin/fakes` is gone.

## 5. Report

For the changed behaviour and for each try, give the command you ran and the lines of its output that show the result, copied, or the error. Add every `refused` and `unknown` line that `make fakes` printed, or say that there was none. `doctor` and `update` ask for the latest release, which is always refused; any other `refused` line is a fault. An `unknown` line is a fault only when the command should not have asked: `cases` and another pull request give one too.

A fault you find goes in the report also when your change did not cause it.
