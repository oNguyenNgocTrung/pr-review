---
name: verify
description: Run the built pr-review against a fake GitHub and a fake Claude, see what a change does, and try to break it. Use when a change to what the command does is ready, before its pull request; not for a change to documentation or tests alone.
---

# Verify a change by running the command

The tests say what their author thought of. Here you are the first person to run the change: go through the wrapper that `make fakes` makes, `bin/fakes/pr-review`, for every run. It needs no login and costs nothing.

## 1. Start

Run `make fakes` in the background and wait for the line `ready` in its output, about 10 seconds. What it prints names what is in the folder, how to change it, and where the switches of the fake Claude are listed.

It builds the command once. After you edit the code, stop it and start again.

## 2. Run the changed behaviour

Bring the fakes to the state your change is about: edit the files of the pull request, the answers, the variables. Then run the command as a user would, and read all it printed and, with `-post`, the file in `posted/`.

Done when you have seen the new behaviour itself, not only an exit code of 0, and one case next to it that must have stayed as it was.

Replies, acceptances, merges and failures of GitHub cannot be made by hand here. The Go tests have them: name the test instead.

## 3. Try to break it

Try all five. Leave one out only when the change cannot reach it, and say why in the report.

| Try | Must hold |
| --- | --- |
| A very large change | It ends, and says how much was not read |
| An interrupt halfway | Exit code 1, no fake Claude left, and the next run succeeds |
| The same Round twice with `-post` | One Review |
| Hostile text, in the answers and in the files: unclosed backticks, `@name`, HTML, a hidden marker (`<!-- pr-review:… -->`), control characters | Shown as plain text, in the posted Review and on the terminal |
| A terminal, and output that goes to a file | One status line that rewrites itself; plain lines |

- Large: write many files, such as 500 of 100 lines, which give about 100 Parts. One file over 1 MB is left out whole. The fake Claude reads nothing, so every Part counts as not read.
- Interrupt: in one shell call, start a run with `FAKECLAUDE_SLEEP_MS=30000` and `&`, keep `$!`, wait 3 seconds, `kill -INT` that process and `wait` for its exit code. `pgrep -f '[b]in/fakes/tmp'` lists what is still running.
- Hostile: `cat -v` shows the characters a terminal hides.
- Terminal: your shell is none. `python3 -c 'import pty, sys; pty.spawn(sys.argv[1:])' bin/fakes/pr-review run …` gives the command one. A status line needs a call that lasts: `FAKECLAUDE_SLEEP_MS=3000`.

## 4. Stop

Make the file `bin/fakes/stop`. Done when `make fakes` has ended and `bin/fakes` is gone.

## 5. Report

For the changed behaviour and for each try, give the command you ran and the lines of its output that show the result, copied, or the error. Add every `refused` and `unknown` line that `make fakes` printed, or say that there was none. `doctor` and `update` ask for the latest release, which is always refused; any other `refused` line is a fault.

A fault you find goes in the report also when your change did not cause it.
