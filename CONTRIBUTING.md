# Contributing

## Build and test

You need Go 1.25 or later and git 2.45 or later. The tests also use `curl`, `tar`, `gzip`, `pgrep` and `sha256sum` or `shasum`. The scripts are checked with [ShellCheck](https://www.shellcheck.net).

```bash
make check                           # go vet and gofmt
shellcheck install.sh scripts/*.sh   # the scripts
make test                            # the tests
```

A pull request must pass all three: run them before you open it.

To try your build, run the command from the clone:

```bash
go run ./cmd/pr-review
```

To install your build in `~/.local/bin` instead, run `./install.sh --from-source`; `pr-review version` then prints `dev`.

With no arguments it prints its usage. `pr-review run` on a real pull request uses your Claude plan; [`make fakes`](#try-a-change-by-hand) does not.

## Try a change by hand

```bash
make fakes
```

This builds the command against a fake GitHub with one pull request and a fake Claude, so a run needs no login and costs nothing. Once it prints `ready`, use `bin/fakes/pr-review` in another terminal in place of `pr-review`. What it prints says how to change the files of the pull request and what Claude answers, where a posted Review goes, and how to stop. A request to any other host is refused and shown.

Do this when you change what the command does, before you open the pull request, and also try to break it. The skill in [`.claude/skills/verify/SKILL.md`](.claude/skills/verify/SKILL.md), which Claude Code uses by itself, lists five ways and what must hold for each.

## Tests

- Tests never call Claude or GitHub, so they cost nothing and need no login. They use a fake Claude, a fake GitHub API and local git repositories. Keep it that way in new tests.
- Test what a user sees: files written, lines printed, requests made, and exit codes. Prefer running the command with arguments over testing its internals.
- The comment at the top of `internal/testutil/fakeclaude/main.go` lists what the fake Claude can do. With `FAKECLAUDE_EVENTS_FILE`, for example, it prints the stream events of a file.
- Do not wait for the real intervals of [progress](README.md#progress), such as the 30 seconds between two lines or the minute before `no output for`. They are variables: `signsOfLife` in `cmd/pr-review/progress_test.go` shortens them for one test. Nor for those of [a watch](README.md#watch-a-pull-request), whose clock is a variable too.
- To test a watch, start with `watchable` in `cmd/pr-review/watch_test.go`. It gives a fake GitHub and a `fakeClock` on which no wait takes time. The test puts what happens in each wait in two lists: `between` for the waits between Rounds, `during` for those while a Round runs. After its last step, a wait between Rounds just passes, and a wait during a Round lasts until that Round ends.
- The fake GitHub (`pullRequest7` in `cmd/pr-review/round_test.go`) can change while a command runs: `push` makes a new head, `state` and `merged` close the pull request, `down` makes every read of it fail, `broken` fails one kind of request, and `onPost` can hold back the answer to a post. Set such a field inside `change`, which holds the lock. What people write on the pull request, and who may write to the repository, is its `discussion`; `replies` and `deletes` in `cmd/pr-review/accept_test.go` write and delete a reply in a thread. Its clock is the number of the comment: what is written later has a later time, Reviews included.
- When a test must wait for something real, such as a Claude call that has started, let it look for that and give up after a bounded time, as `huntRuns` and `shows` do.
- A bug fix comes with a test that fails without it.
- `install.sh` is tested as a program, in a scratch home folder, against archives that `scripts/build-release.sh` builds. It must run on bash 3.2, the one of macOS.

## Release

A maintainer tags a commit of `main` and pushes the tag:

```bash
git tag v1.2.3
git push origin v1.2.3
```

The [release workflow](.github/workflows/release.yml) stops unless the tag is `vX.Y.Z` or `vX.Y.Z-<pre-release>` and its commit is on `main`. It then runs the checks and the tests, builds the archives, `checksums.txt` and `version.txt` with `scripts/build-release.sh`, and publishes them as a GitHub release. Never build or upload a release by hand. A tag with a hyphen, such as `v1.2.3-rc.1`, becomes a pre-release, which `install.sh` installs only when `PR_REVIEW_VERSION` names it.

`install.sh` and `pr-review update` read these files by name. Released versions keep reading the old names, so do not change them.

`pr-review update` runs the `install.sh` that was built into the binary, with `--replace`.

## Rules

- Write everything in English: code, comments, documentation, test names, commit messages and pull requests. The one exception is test data that needs another language, for example to test the Review language.
- Never use the name of a real repository, organisation or person in fixtures or examples. Use placeholders such as `acme/app` and `acme/api`.
- Never commit a token, a real Transcript or code from another repository.
- Use the words in [CONTEXT.md](CONTEXT.md) with the meanings given there. When you add a term, add it there too.
- When you change a flag, a setting or a default, change [README.md](README.md) in the same pull request. The help of a command is printed from its flag definitions: describe a flag there.
- When `run` starts to need something more, let `pr-review doctor` check it with the same code, and add it to the README's Requirements.
- Print text that comes from outside, such as an error of GitHub or Claude, a login, a title or the name of a tool, through `onOneLine` in `cmd/pr-review/main.go`, unless `%q` already quotes it: it could change the terminal or add a line that looks like one of the command.
