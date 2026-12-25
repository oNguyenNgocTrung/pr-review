# pr-review

`pr-review` is a command-line tool that reviews one GitHub pull request at one commit. It runs on your machine, with your own Claude Code and GitHub login. It writes the Review to a local file, and posts it on the pull request only when you ask.

What it looks for:

- bugs the change introduces,
- breaches of the reviewed repository's own [Checklist](#settings-in-the-reviewed-repository), if it has one,
- differences from a Spec, if the pull request links to one.

What it is not:

- It is not a linter. It does not report style, naming or formatting.
- It does not edit code, push commits, or run the reviewed code or its tests.
- It does not approve or block a pull request. A posted Review is a comment.
- It does not replace a human reviewer. It can miss bugs, and it can be wrong.

Words with a capital letter, such as Round and Finding, are defined in [CONTEXT.md](CONTEXT.md).

## Requirements

macOS or Linux, on amd64 or arm64. On Windows, use [WSL](https://learn.microsoft.com/windows/wsl/install) with Ubuntu and follow the Ubuntu column inside it.

You do not have to check this list by hand: [`pr-review doctor`](#check) says which of these your machine lacks, and how to get it.

| You need | Why | macOS ([Homebrew](https://brew.sh)) | Ubuntu |
|---|---|---|---|
| git 2.45 or later | Fetches the code under review | `brew install git` | 22.04 and 24.04 ship an older one: [install git from its PPA](#git-on-ubuntu) |
| [Claude Code](https://code.claude.com/docs/en/setup) 2.1.354 or later, which the default model needs, with the `--restricted`, `--tools` and `--json-schema` flags. `doctor` checks the flags, not the version | Does the review | `brew install --cask claude-code`. To update: `brew upgrade claude-code` (or `claude-code@latest`, if that is your cask), or `claude update` for a native install | `curl -fsSL https://claude.ai/install.sh \| bash`. To update: `claude update` |
| A GitHub token: the login of the [GitHub CLI](https://cli.github.com), or `GH_TOKEN` | Reads the pull request, and posts the Review if you ask | `brew install gh` | [Install gh from GitHub's own repository](#github-cli-on-ubuntu); the one Ubuntu packages is old or broken |
| 2.5 GB of free disk space | Holds the code during a Round | | |
| `curl`, `tar`, and `sha256sum` or `shasum`, only to install | Download and check the binary | Part of macOS | `sudo apt install curl`; the others are part of Ubuntu |
| Go 1.25 or later, **only to [build from source](#from-source)** | Builds the tool | `brew install go` | [go.dev/dl](https://go.dev/dl/); 22.04 and 24.04 ship an older one |

On another Linux, follow the links of each tool. The disk space needed can be changed with `PR_REVIEW_MIN_FREE_MB` (see [Settings](#settings)).

### git on Ubuntu

```bash
sudo add-apt-repository ppa:git-core/ppa
sudo apt update
sudo apt install git
```

If `add-apt-repository` is not found, run `sudo apt install software-properties-common` first.

### GitHub CLI on Ubuntu

```bash
sudo mkdir -p -m 755 /etc/apt/keyrings
curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg | sudo tee /etc/apt/keyrings/githubcli-archive-keyring.gpg > /dev/null
sudo chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" | sudo tee /etc/apt/sources.list.d/github-cli.list > /dev/null
sudo apt update
sudo apt install gh
```

## Steps only you can do

No script logs in for you. Do this once on each machine:

1. Log in to Claude Code, with the plan or the API account that is to pay for the reviews:

   ```bash
   claude auth login
   ```

2. Log in to GitHub:

   ```bash
   gh auth login
   ```

   Or set `GH_TOKEN` to a token. Without it, a `GITHUB_TOKEN` in your environment comes before the login, because `gh` prefers it; `doctor` names the one in use. The token must be able to read the repository's code and pull requests and, to post, to write to pull requests. A posted Review appears under the name of this account. Only repositories on github.com are supported.

## Install

```bash
curl -fsSL https://raw.githubusercontent.com/oNguyenNgocTrung/pr-review/main/install.sh | bash
```

[`install.sh`](install.sh) downloads the binary of the latest release for your machine, checks it against the published SHA-256 checksum, puts it in `~/.local/bin`, and runs `pr-review doctor`. It writes nothing else, never uses `sudo`, and installs none of the requirements. If `~/.local/bin` is not on your `PATH`, it prints the line to add. It ends with the exit code of `doctor`, so `1` can mean that `pr-review` is installed and a requirement is missing.

The installer needs a published release; until there is one it stops with `no release yet`.

To read it first, or to run it from a clone:

```bash
git clone https://github.com/oNguyenNgocTrung/pr-review.git
cd pr-review
./install.sh
```

These variables change what it does:

| Variable | Default | Meaning |
|---|---|---|
| `PR_REVIEW_VERSION` | the latest release | The release to install, such as `v0.1.0` |
| `PR_REVIEW_BIN_DIR` | `~/.local/bin` | The folder to install in |
| `PR_REVIEW_DOWNLOAD_BASE` | this repository's releases | Another address to download from, such as a server of your company. It must hold `latest/download/<file>` and `download/<version>/<file>`. `pr-review update` and `doctor` read it too |

With the one-line install, put them before `bash`:

```bash
curl -fsSL https://raw.githubusercontent.com/oNguyenNgocTrung/pr-review/main/install.sh | PR_REVIEW_VERSION=v0.1.0 bash
```

### From source

With Go 1.25 or later, in a clone:

```bash
./install.sh --from-source
```

`make install` and `go install github.com/oNguyenNgocTrung/pr-review/cmd/pr-review@latest` work too. They install in Go's bin directory, usually `~/go/bin`.

## Check

```bash
pr-review doctor
```

It checks all a Round needs and prints one line for each check, with the fix for your operating system under each gap. It changes nothing, starts no Claude session and costs nothing. On Ubuntu 24.04, for example:

```text
ok       pr-review     v0.1.0
MISSING  git           git 2.43 is too old
         sudo add-apt-repository ppa:git-core/ppa
         sudo apt update
         sudo apt install git
ok       Claude Code   /home/octocat/.local/bin/claude
MISSING  Claude login  Claude Code is not logged in
         claude auth login
ok       GitHub token  from the gh login, account octocat
ok       disk space    at least 2560 MB free for /home/octocat/.pr-review
ok       settings      every environment variable is valid or not set
ok       PATH          holds /home/octocat/.local/bin

2 missing: a Round cannot start. Fix the above, then run pr-review doctor again.
```

| Word | Meaning |
|---|---|
| `ok` | Nothing to do |
| `MISSING` | A Round cannot start. Run the commands under the line, then run `doctor` again |
| `note` | Good to know; a Round can start. For example a newer release is out, GitHub could not be reached, or Claude Code did not say whether it is logged in |

If a gap stays after its fix, open a new terminal: your shell may still find the old program. `command -v git` shows which one it runs.

**On a Mac you reach over SSH**, the login keychain is locked. Claude Code then reads as not logged in, and `gh` has no token, although both work on the Mac's own screen. `doctor` is right: a Round started in that session would fail too. Either run `security unlock-keychain` in that session first, which settles both, or set `GH_TOKEN` there, which settles the GitHub half only.

`doctor` exits with `0` when nothing is `MISSING`, otherwise with `1`. From a clone, `./install.sh check` does the same for the installed `pr-review`.

## Update

```bash
pr-review update
```

It replaces the binary that runs with the latest release, checked like a first install, and prints both versions, such as `v0.1.0 -> v0.2.0`. When anything fails, the old binary stays. It needs `bash` and `curl`, and never uses `sudo`.

| Command | What it does |
|---|---|
| `pr-review update -check` | Only says whether a newer release is out |
| `pr-review update -version v0.1.0` | Installs exactly that release, also an older one |

`pr-review doctor` also says when a newer release is out; `run` never looks. A binary you built yourself is not a release, so `update` refuses and prints what to run instead. Running the [installer](#install) again updates too, and works when `pr-review` itself does not.

## Uninstall

```bash
pr-review uninstall
```

It removes the binary and keeps `~/.pr-review`, where Rounds save their files. To remove that folder too:

```bash
pr-review uninstall -data
```

If `~/.pr-review` is a link to another folder, only the folders `out`, `work` and `mirrors` in it are removed, then that folder if nothing else is in it, and the link.

This deletes the Mirrors and every saved Review and Transcript. It also deletes the `*.posted.json` files that [later Rounds](#later-rounds) of open pull requests need, and a Round running at that moment fails. It asks before it removes anything; `-yes` skips the question, for a script.

If the binary cannot run, remove both by hand:

```bash
rm ~/.local/bin/pr-review
rm -rf ~/.pr-review
```

`pr-review` itself writes nothing else on your disk, unless you gave it other folders with `-out`, `-work` or `-mirror`; those stay. Claude Code and the GitHub CLI keep files of their own, such as their logins, and are left alone. If you added a line to your shell's startup file, remove it yourself.

## Quick start

A review uses your Claude plan. Read [what a Round costs](#what-a-round-costs) first.

1. Review a pull request. Nothing is posted.

   ```bash
   pr-review run https://github.com/acme/app/pull/12
   ```

   A Round takes minutes. `run` shows [what it is doing](#progress) meanwhile.

2. Read the Review. `run` prints the path of the file on its `markdown` line.

3. If you want it on the pull request, run the same command with `-post`, and the same `-lang` if you gave one. The saved Review is posted, and Claude is not called again.

   ```bash
   pr-review run -post https://github.com/acme/app/pull/12
   ```

## What a Round costs

One run reviews one commit and is called a Round. **Every Round uses your own Claude plan**, or your API credit if that is how Claude Code is logged in. `run` prints the cost Claude Code reports.

A Round makes several Claude calls, each with its own limits:

| Call | How many | Limit for each call |
|---|---|---|
| Hunt | 1 | 10 USD, 200 turns, 30 minutes |
| Verify | one per Candidate, at most 12 | 2 USD, 60 turns, 10 minutes |
| Recheck, in later Rounds | one per open Finding, at most 12 | 2 USD, 60 turns, 10 minutes |

So the limits add up to 34 USD for a first Round, and 58 USD for a later one with 12 Findings to recheck. These are ceilings, not typical costs.

Both models are `claude-opus-5-6` by default. You can choose others in the [settings](#settings).

Opus 5.6 is not available to every organisation with zero data retention. Claude Code's message for this is `In order to access this model, your organization or workspace must have data retention enabled.` If your organisation cannot use it, set both `PR_REVIEW_MODEL_HUNT` and `PR_REVIEW_MODEL_VERIFY` to `claude-opus-5-5`.

The tool is built not to spend paid extra usage. It ends a Round at its first Claude calls when a usage limit is already 95% used, and it stops any call as soon as Claude Code reports that extra usage is paying for it. A Round stopped this way writes no Review. Change the threshold with `USAGE_PAUSE_PERCENT`; `0` turns both checks off.

## How a Round works

1. **Prepare.** The tool fetches the commit into a local mirror, then writes the source files into a temporary folder, the Workspace.
2. **Hunt.** One Claude call reads the whole diff and the code around it, and lists Candidates: claims that something is wrong.
3. **Verify.** Each Candidate goes to a separate Claude call that tries to prove it wrong. The Candidate is confirmed, refuted, or left Unverified. This call also sets the final severity.
4. **Evidence gate.** Code, not Claude, checks each confirmed Candidate. It must quote real lines of the repository's files. If the quote is not in the file, the Candidate becomes Unverified instead of a Finding.
5. **Place.** The tool checks that the line of each open Finding is in its file. When it is not, `run` prints a warning and the tool looks for the right line:
   - For a new Finding, the number may be a patch position: the line's place in a Part, one of the pieces of the diff the hunt was given. The tool uses the file's line that the Parts show there, unless the Finding quotes only other lines of that file.
   - Otherwise it uses a line the Finding quotes from that file.
   - With neither, it keeps the line as given.
6. **Write.** The tool writes the Review and deletes the Workspace.

Findings have a severity:

- **P0**: breaks production, loses or corrupts data, or opens a security hole.
- **P1**: a real bug on a path that can be reached.
- **P2**: real but small.

The Review opens with a Confidence Score from 1 to 5, computed from the open Findings. Things the tool could not settle are listed under "Needs a human check". Changed files it could not see are listed under "Not reviewed".

### Later Rounds

After you post a Review and new commits arrive, run the tool again. It is the next Round:

- Each open Finding from earlier Rounds is rechecked against the new code. The replies in its thread are read as claims to check, not as proof.
- A Finding is marked fixed or withdrawn only when a quote from the code shows it. Otherwise it stays open.
- The whole diff is hunted again, not only the new commits.

The tool works out the Round number itself. It needs the `*.posted.json` files in its output folder to know the earlier Findings. If they are lost, or the earlier Round was posted from another machine, it does not recheck those Findings. With `-post` it prints a warning; without `-post`, and with no such file for the pull request, it reviews as Round 1.

## Commands and flags

```text
pr-review run [flags] <pull request URL>
pr-review run [flags] -repo acme/app -pr 12
pr-review cases -repo acme/app -bot 'review-bot[bot]' [-since 2026-09-01]
pr-review maintain [-older-than 6h] [-work DIR] [-mirror DIR] [-out DIR]
pr-review doctor
pr-review update [-check] [-version TAG]
pr-review uninstall [-data] [-yes]
pr-review version
pr-review help [COMMAND]
```

`pr-review help` lists the commands, and `pr-review help run` prints the flags of one.

Flags of `run`, given before or after the URL:

| Flag | Default | Meaning |
|---|---|---|
| `-repo`, `-pr` | | The repository and pull request number, instead of a URL |
| `-sha` | the pull request's head | Commit to review, as a full 40-character SHA in lowercase |
| `-post` | off | Post the Review on the pull request |
| `-lang` | see [Review language](#review-language) | Language of the Review |
| `-round` | the next Round after one you posted, otherwise 1 | Round number. Cannot be used with `-post` |
| `-observe` | off | Say in the Review that its Findings should not hold back a merge |
| `-companion` | | Load another repository as context: `acme/api:api`. The repository must also be in `PR_REVIEW_REPOS`. Can be repeated |
| `-quiet` | off | Do not show [progress](#progress) |
| `-keep` | off | Keep the Workspace after the Round |
| `-out` | `~/.pr-review/out` | Folder for Reviews and other results |
| `-work` | `~/.pr-review/work` | Folder for Workspaces |
| `-mirror` | `~/.pr-review/mirrors` | Folder for mirrors |

`cases` lists the inline comments another review bot left on a repository, one per line, with six columns separated by tabs: pull request number, commit SHA, path, line, title and URL. `-bot` is required: it is the login of that bot. Use it to find past bugs to compare with.

`maintain` cleans up after runs that were killed and repacks the mirrors. It needs no token and no network. `-older-than` must be at least `1h`.

`doctor` checks that a Round can start: see [Check](#check).

`update` and `uninstall` have their own sections: [Update](#update) and [Uninstall](#uninstall).

`version` prints the tag of a release, the module version of a binary made by `go install …@<version>`, or `dev` for any other build. Give it when you report a problem.

### Progress

While a Round runs, `run` says on standard error what it is doing. What it prints on standard output, at the end, is the same with and without this.

```text
fetch     started
fetch     done, 2s
prepare   started
prepare   done, 1s
hunt      started, transcript /home/octocat/.pr-review/out/acme__app-12-0123456789ab-r1.hunt.jsonl
hunt      done: 2 Candidates, 4m10s, $1.32
verify    started, 2 calls
verify    1/2 started, transcript /home/octocat/.pr-review/out/acme__app-12-0123456789ab-r1.verify-1.jsonl
verify    2/2 started, transcript /home/octocat/.pr-review/out/acme__app-12-0123456789ab-r1.verify-2.jsonl
verify    2/2 done: rejected, 48s, $0.21
verify    1/2 done: confirmed, 1m5s, $0.30
verify    done, 1m5s
save      started
save      done, 0s
```

- Each phase has a line when it starts and one when it ends, with the time it took; for the hunt, the lines of its only call are both. `recheck` comes before the hunt in a [later Round](#later-rounds), and `verify` only when there are Candidates. With `-post`, posting the Review is shown in the same way, as `post`.
- Each Claude call has a line when it starts, which names its Transcript, and one when it ends. `1/2` says which call it is, not how many are done: calls run at the same time and end in any order. A call that failed says why. To follow a call in detail, run `tail -f` on its Transcript.
- `confirmed` is the answer of the verify call. The evidence gate comes after it, so such a Candidate can still end as Unverified.

In between there is a sign of life. On a terminal it is one line at the bottom, rewritten once a second and cut to the terminal's width. In a file, a pipe or a CI log it is a new line every 30 seconds, cut at 200 characters:

```text
fetch     1m30s
hunt      2m4s, 14 turns, Read app/models/user.rb
verify    3/7 done, 4 running, 1m20s, no output for 1m12s
```

- A phase that makes no Claude call, such as `fetch`, shows for how long it has been running.
- The hunt also shows its turns so far, which count towards its [limit](#what-a-round-costs), and the last tool Claude used. For `Read`, `Grep` and `Glob` it adds the path, if there is one and it exists in the Workspace. Claude's text, a search pattern, a command or the content of a file is never shown.
- `recheck` and `verify` show how many of their calls are done and how many are running, also when there is only one.
- `no output for` appears once a call has sent nothing for more than a minute; of several calls, it is the one silent longest. Such a call is not stopped before its [own limit](#what-a-round-costs): a slow answer is not an error.

A Round never waits for progress to be read. While standard error takes no output, for example because the terminal is paused with Ctrl-S, signs of life are left out. Up to 200 other lines are kept for later, and a line then says how many more were not shown. When the command ends, it waits for them for about a second.

The error a failed `run` ends with is different: the command waits until standard error takes it. If you press Ctrl-C instead, it ends after about a second and that error is lost.

`-quiet` turns all of this off. Standard error then holds only errors.

### Exit codes of `run`

| Code | Meaning |
|---|---|
| `0` | Done. Also used when there was nothing to review or to post |
| `1` | Error |
| `2` | Claude used a tool outside the allowed list. The Review is written but never posted |

Findings do not change the exit code.

## Settings

All settings are environment variables, and all are optional.

| Variable | Default | Meaning |
|---|---|---|
| `GH_TOKEN` | output of `gh auth token` | GitHub token. `gh` answers with `GITHUB_TOKEN` when that is set, and with its login otherwise |
| `PR_REVIEW_REPOS` | the repository under review | Companion and submodule repositories the tool may also fetch, separated by commas: `acme/api`, or `acme/*` for every repository of an owner |
| `PR_REVIEW_COMPANIONS` | | Companions to load, separated by commas, in the form of `-companion`. Each must also be in `PR_REVIEW_REPOS` |
| `PR_REVIEW_LANG` | `auto` | Review language when neither `-lang` nor the reviewed repository sets it |
| `PR_REVIEW_MODEL_HUNT` | `claude-opus-5-6` | Model of the hunt |
| `PR_REVIEW_MODEL_VERIFY` | `claude-opus-5-6` | Model of the verify and recheck calls |
| `PR_REVIEW_VERIFY_CONCURRENCY` | `6` | Verify or recheck calls running at once, 1 to 12 |
| `USAGE_PAUSE_PERCENT` | `95` | Usage level, 0 to 100, at which the tool stops. `0` turns the usage checks off |
| `PR_REVIEW_MIN_FREE_MB` | `2048` | Free disk space needed to start, on top of 512 MB for the Round |
| `PR_REVIEW_PROMPTS_DIR` | prompts built into the binary | Folder that holds the prompt files itself, used instead: `SKILL.md`, `verify.md`, `recheck.md` and, optionally, `lessons.md`. The files hold the prompt text only: the tools, the answer shape and the limits are fixed by `pr-review`, and a frontmatter is skipped |
| `CLAUDE_BIN` | `claude` | The Claude Code command to run |

## Review language

The Review can be written in any language. Give it as a name or a code, such as `en`, `vi`, `Japanese` or `pt-BR`, or use `auto`. The first of these that is set wins:

1. the `-lang` flag,
2. `language:` in the reviewed repository's `.github/pr-review.yml`,
3. the `PR_REVIEW_LANG` variable,
4. `auto`.

`auto` means the language of the pull request's title and description. If they are empty, mixed or unclear, the Review is in English. When an earlier Finding is rechecked under `auto`, the answer is in that Finding's language.

Any other setting is used as you gave it: the tool does not check that it names a real language. A value may hold only letters, spaces and hyphens, at most 40 characters. A bad `-lang` or `PR_REVIEW_LANG` stops the run before it starts. A bad `language:` in the repository's file is ignored, `run` reports it on its `config` line, and the next source decides.

Code, paths, identifiers, quoted evidence, severities and the Review's section headings are never translated. `run` prints the language it used and where it came from on its `language` line.

## Posting

With `-post`, the Review appears on GitHub under the name of the token's user: one review, with an inline comment for each new Finding on a line in the diff.

- If a Review of this commit is already saved, it is posted as it is. If there is none, the tool reviews the commit and posts straight away. It also does so when the saved Review was made with another Review language setting (`vi` and `Vietnamese` count as different, and so do `auto` and a fixed language), and whenever companions are given with `-companion` or `PR_REVIEW_COMPANIONS`.
- `run -post` needs Claude Code installed even when it only posts a saved Review.
- To be sure you post the commit you read, give its SHA with `-sha`.
- The tool does not post when the pull request is closed, the commit is no longer its head, or the commit already has a Review from you or from a bot running this tool.

## Settings in the reviewed repository

A repository can hold two optional files. Both are read at the pull request's base commit, so a pull request cannot change the rules of its own review.

**`.github/pr-review.yml`** sets the language and the companions:

```yaml
language: en
companions:
  - repo: acme/api
    path: api
```

A companion is another repository the code works with, such as the server a client calls. Its default branch is written into the Workspace under `path`, as context to read. It is not reviewed. `path` must not exist in the reviewed repository.

A companion is loaded only when the person running the tool allows its repository, also when it is given with `-companion`:

```bash
PR_REVIEW_REPOS=acme/api pr-review run https://github.com/acme/app/pull/12
```

Submodules follow the same rule, and are read at the commit the repository pins. A Round loads at most 3 companions and 3 submodules.

**`.github/pr-review.md`** is the Checklist: rules of this repository that every change is checked against. Write one checkable rule per line:

```markdown
- Every new endpoint checks the caller's permission.
- A migration never locks a large table.
```

**Spec.** If the pull request's description contains the path of a Markdown file in a `specs` folder that is itself inside another folder, such as `docs/specs/login.md`, the change is compared with it. List intended differences in the description under "Decisions and deviations".

## What is sent where

**To Claude**, through your Claude Code login: the pull request's title and description, its diff, the Checklist, the Spec, the source files Claude opens, and, in later Rounds, earlier Findings and the replies to them. This includes files from the companions and submodules you allowed. Check that you may send this code to Claude before you run the tool.

**To GitHub**: requests to read the pull request and its comments, and to fetch commits. `doctor` reads the account of your token, and `doctor` and `update` ask for the latest release, without the token. Nothing is written without `-post`.

**On your disk**, under `~/.pr-review`: mirrors, which are kept to make later Rounds faster, and results. The results include the Transcripts of the Claude calls, which contain source code. Delete them when you no longer need them, but keep the `*.posted.json` files of open pull requests.

How access is limited:

- The token is used only to call GitHub and to fetch. It is never written to the mirror's configuration or the Workspace, and it is removed from the environment of the Claude process.
- Only the repository under review is fetched, unless you list others in `PR_REVIEW_REPOS`.
- Claude runs in restricted mode with three tools: `Read`, `Grep` and `Glob`. It cannot run commands, edit files or open web pages.
- The Workspace holds source files only. Agent configuration such as `CLAUDE.md`, `AGENTS.md`, `.claude/` and `.mcp.json` is left out, so a pull request cannot use it to steer the review.
- The prompts tell Claude to treat the pull request's text and code as data, not as instructions. This lowers the risk of prompt injection but cannot remove it.

## Limits

- Not reviewed: binary files, files over 1 MB, symbolic links, changes inside submodules, agent configuration, and files whose path differs from another only in letter case (name collisions). The Review names the changed files it left out, at most 10 of each kind.
- Blocks between `<!-- CURSOR_SUMMARY -->` and `<!-- /CURSOR_SUMMARY -->` are removed from the pull request's description before the review, so another tool's summary does not steer it. A block that is never closed runs to the end of the description.
- A pull request that changes only documentation (`.md` files, or files under `docs/`) is skipped without calling Claude.
- Claude reads code but never runs it. A bug that shows only at run time can be missed.
- At most 12 Candidates are verified in a Round, the most severe first. The rest are listed as Unverified.
- A very long Review is shortened to fit GitHub's size limit. The JSON result keeps everything.
- `git fetch` runs with a minimal environment: proxy variables, custom CA variables such as `GIT_SSL_CAINFO`, and your git configuration are not used. Behind a proxy the fetch can fail even though the GitHub API calls work.
- Two Rounds of the same commit can give different results.

## Stability

The Go API is not stable before version 1.0. It may change in any release.

These names stay as they are, because installs depend on them: the address of `install.sh`, its variables, and the files of a release (`pr-review_<os>_<arch>.tar.gz` for `darwin` and `linux` on `amd64` and `arm64`, `checksums.txt`, and `version.txt`, which holds the tag).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Licence

[MIT](LICENSE)
