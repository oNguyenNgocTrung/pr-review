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

- macOS or Linux. On Windows, use WSL.
- Go 1.25 or later, to build it.
- git 2.45 or later.
- [Claude Code](https://code.claude.com/docs) 2.1.354 or later, logged in. The default model needs that version. The tool also uses the `--restricted`, `--tools` and `--json-schema` flags (see `claude --help`).
- A GitHub login: either `GH_TOKEN`, or the [GitHub CLI](https://cli.github.com) logged in with `gh auth login`.
- 2.5 GB of free disk space (see `PR_REVIEW_MIN_FREE_MB`).

The token must be able to read the repository's code and pull requests. To post, it must also be able to write to pull requests. Only repositories on github.com are supported.

## Install

From a clone:

```bash
git clone https://github.com/oNguyenNgocTrung/pr-review.git
cd pr-review
make install
```

Or, once this repository is public:

```bash
go install github.com/oNguyenNgocTrung/pr-review/cmd/pr-review@latest
```

If your shell cannot find `pr-review`, add Go's bin directory (usually `~/go/bin`) to your `PATH`.

## Quick start

A review uses your Claude plan. Read [what a Round costs](#what-a-round-costs) first.

1. Review a pull request. Nothing is posted.

   ```bash
   pr-review run https://github.com/acme/app/pull/12
   ```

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
```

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
| `-keep` | off | Keep the Workspace after the Round |
| `-out` | `~/.pr-review/out` | Folder for Reviews and other results |
| `-work` | `~/.pr-review/work` | Folder for Workspaces |
| `-mirror` | `~/.pr-review/mirrors` | Folder for mirrors |

`cases` lists the inline comments another review bot left on a repository, one per line, with six columns separated by tabs: pull request number, commit SHA, path, line, title and URL. `-bot` is required: it is the login of that bot. Use it to find past bugs to compare with.

`maintain` cleans up after runs that were killed and repacks the mirrors. It needs no token and no network. `-older-than` must be at least `1h`.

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
| `GH_TOKEN` | output of `gh auth token` | GitHub token |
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

**To GitHub**: requests to read the pull request and its comments, and to fetch commits. Nothing is written without `-post`.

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

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Licence

[MIT](LICENSE)
