# Glossary

The words this tool uses in its output, documentation and code. Each has one meaning.

## Reviewing

**Round**: one review of one pull request at one commit. A pull request can have many Rounds, numbered from 1.

**Review**: the result of a Round: a score, the Findings and a summary. It is written to a file, and posted on the pull request only when asked. A posted Review is never edited.

**Candidate**: a claim that something is wrong, made by the hunt and not yet checked. It is not a Finding.

**Finding**: a problem that was confirmed and passed the evidence gate. It has a place in the code and says what breaks. When the same mistake with the same fix is in several places, it is one Finding that names up to 10 other places (one that turns out to need another fix stays with it), and it is fixed only when none of them has the problem any more. When its first place falls away, the first good one of the others takes its place. It stays open until it is fixed, withdrawn or Accepted. One that is Held back is never open.

**Rejected**: a Candidate that is not reported: refuted with a reason, confirmed but rated not worth reporting when the hunt called it P2, or about a Finding already open, withdrawn or Accepted. It is about one of these when it names a place of an open Finding, or has the id of one of the three and is in the same file, where a moved line cannot be told from a new place, or in no file. The id alone is enough when none of that Finding's files is there any more: one may have been renamed. It is not when the hunt calls it more severe than that Finding and the check agrees. A Candidate with other places too goes on with those. `run` prints how many there are as `rejected`; the Review does not list them.

**Unverified**: a claim a person should check, because the tool could not settle it. The Review lists it under "Needs a human check". It does not affect the score. A claim becomes Unverified when:

- its verify call could neither confirm nor refute it, failed, gave an unknown verdict, or refuted it without a reason;
- it was not checked, because the hunt found more Candidates than a Round verifies;
- the verify call confirmed it but rated it not worth reporting, although the hunt called it P0 or P1, unless it was checked only because the hunt called it more severe than a Finding that is known at its places: then it is Rejected;
- its evidence did not pass the evidence gate;
- it is a Finding whose place is inside a loaded Companion or submodule, which is not part of the change.

**Held back**: a new P2 of Round 2 or later whose files, those of all its places, are the same as at the commit of the last posted Round. The Review lists it in a folded section and counts it in the verdict line. It has no inline comment, does not count for the Confidence Score, and is not tracked: the next Round does not recheck it, and may raise it when its file changes. A P0 or P1 is never Held back, nor is a P2 in a file of a Finding that this Round rechecked as fixed: it may be that one, found again under another id. When the files cannot be compared, nothing is Held back.

**Pre-existing**: a problem that was there before the pull request and is not caused by it. It is not a Finding.

**Evidence gate**: the check, done by code and not by Claude, that a Finding quotes text really present in a file of the Workspace. Only differences in white space are ignored. Every quote must be in its file, and at least one must have 8 characters or more, not counting white space. A shorter one that is in its file is set aside: it is not part of the Finding's evidence. The new place in an `open` answer of a Recheck passes the same check, or the Finding stays where it was.

**Recheck**: a check, in a later Round, of a Finding that is still open. The answer is `open`, `fixed` or `withdrawn`. It is `fixed` only when no place of the Finding has the problem; with `open`, the Finding goes on with the places that still have it. It is `withdrawn` only when the Finding was wrong at every place. When in doubt it is `open`.

**Reply**: a comment in the thread of a Finding's inline comment on GitHub, other than an Answer. A recheck reads it as a claim to check; it settles nothing alone, with one exception: an acceptance.

**Accepted**: a Finding, P1 or P2, that a person with write access to the repository decided to leave as is. It is a state beside open, fixed and withdrawn: it does not count for the Confidence Score, the Merge Gate or Escalated, and is neither rechecked nor reported again. A Candidate with its id that is in another file, or is more severe also after its verify call, is another problem, and becomes a Finding with an id made from it. From then on, only what is more severe than those of them in its file, or in a file of neither, is another one again. The Review lists it with the person's login and reason.

**Acceptance**: the comment that asks to leave a Finding as is: a Reply that starts with `Left as is:` followed by a reason or, for a Finding without a thread, a comment on the pull request that quotes the Finding's line and has those words below the quote. It counts, and makes the Finding Accepted, when the Finding is a P1 or a P2, the comment was written after the Review that raised it, for a Finding that was not a P0 or less severe then, and its author is a person whose write access GitHub confirms. It then counts as long as the comment is there with the same text; after any edit, also of the reason only, the comment is looked at anew and GitHub is asked again. An edit does not change when the comment was written. A Finding rechecked as fixed and found again in the same Round is still the one raised before; found again in a later Round, it is a new one.

**Answer**: a comment this tool writes in the thread of an earlier Finding, after somebody wrote a Reply there: the state of the Finding after the Round, and why. It is not a Reply, and carries a hidden marker that tells the two apart.

**Reviewer**: this tool, as the reader of a change and the author of a Review. It is never a person.

**Bot**: a GitHub account that belongs to a GitHub App, not to a person. A posted Review counts as the Reviewer's when it carries the hidden marker and was written by the token's user or by a Bot. The bot that `cases -bot` names is another review tool.

**Review language**: the human language the text of a Review is written in. Code, paths, quotes, severities and section headings are not translated.

**Observe**: a mode in which the Review says that its Findings should not hold back a merge. The Findings and the score are the same as without it.

## Results

**P0**, **P1**, **P2**: the severity of a Finding. P0 breaks production, loses or corrupts data, or opens a security hole. P1 is a real bug on a path that can be reached. P2 is real but small.

**Confidence Score**: how safe the pull request is to merge, from 1 to 5, computed from the open Findings. Accepted ones are not among them. It does not say how sure the tool is of each Finding.

**Merge Gate**: closed while a P0 or P1 Finding is open, otherwise open. An Accepted P1 does not close it. The tool only reports it; it does not stop anyone from merging.

**Escalated**: a pull request whose Merge Gate is still closed at the end of Round 3 or later. A person should decide what to do next, and the Review suggests to reconsider the approach instead of making another small fix.

## What the change is compared with

**Checklist**: the reviewed repository's own list of things to check, in `.github/pr-review.md`.

**Spec**: a requirements document in the repository that the pull request's description points to. It says what must be achieved, not how.

**Deviation**: a place where the author says, in the pull request's description, that the change differs from the Spec on purpose. It is a claim to check against the code.

## How a Round runs

**Phase**: a step of a Round that `run` reports while it works: `fetch`, `prepare`, `recheck`, `hunt`, `verify` and `save`. A phase runs no, one or several Stages. Posting comes after the Round and is not a phase; `run -post` shows it in the same way, as `post`.

**Progress**: what is told of a Round while it goes on: that a phase or a Stage started or ended, and the Activity of each Stage. `run` puts it on standard error, as a line for each start and end (for the hunt, those of its only Stage) and signs of life in between, with lines of its own for posting. It is not part of the result.

**Sign of life**: what `run` shows while a phase goes on, to tell work from a standstill: the Activity of the hunt, how many Stages of a recheck or verify phase are done and running, for a phase without Claude calls and for `post`, how long it has taken, or, while a watch waits, what for and when it stops. On a terminal it is the **status line**, which rewrites itself; elsewhere it is a line every 30 seconds.

**Watch**: a run that stays after its Round and starts another for each new head of the pull request, until it has a reason to stop. Each of its Rounds is as one of a run of its own. A Round that ends because a push came, or the pull request was merged or closed, is **stopped**, which is not a failure. One that ends for another reason is not called so: Ctrl-C or a closed terminal **interrupts** it, and at a usage limit it **ends**. A watch gives each head one Round: a head that already has a Review, or whose Round in this watch was done or failed, gets none, nor does one that failed before its Round. A head whose Round was stopped gets a new one when it comes back. One whose saved Review was not posted because the pull request had changed gets it posted then, or a new Round when another Review was posted meanwhile.

**Head**: the last commit of the pull request, which is the one a Round reviews when no other is named.

**Idle time**: how long a watch waits without a push before it stops. It counts from the last push it saw or the end of its last Round, whichever is later.

**Stage**: one Claude call of a Round: the hunt, one verify call or one recheck call.

**Outcome**: the structured answer a Stage must end with: `success` with its data, or `failure` with an error. A Stage that ends without one has failed; its error says `no Outcome` when nothing else explains it.

**Activity**: what a Stage is doing while it runs: its turns so far, the last tool it called and, when that is about a file or folder of the Workspace, its path. Nothing else that Claude writes or reads is shown.

**Transcript**: the record of one Stage, with one JSON event per line.

**Part**: a piece of the diff, small enough for the hunt to read in one go. `run` prints how many there are and how many the hunt did not read; the Review names the files of those.

**Patch position**: the place of a line in a patch file, a Part or the whole diff, counted from the top of that file. It is not the line's number in the source file, which is what a Finding needs.

**Mirror**: the local bare git copy of a repository, kept between Rounds. File contents are fetched only when a Round needs them.

**Workspace**: the temporary folder Claude reads during a Round. It holds source files at the reviewed commit and the files that describe the change. It has no git data and no agent configuration.

**Companion**: another repository the reviewed one works with, such as the server a client calls. Its code is put in the Workspace as context and is not reviewed.

## Setting up

**Doctor**: the command that checks, without starting a Round, all a Round needs on this machine. It only reads.

**Gap**: something a Round cannot start without and this machine lacks. Doctor prints it as `MISSING`, followed by its **Fix**: the commands or the link for this operating system, or a sentence that says what to do. What does not stop a Round is a `note`, not a gap.

**Release**: a published version of this tool, named by its tag, such as `v0.1.0`: one archive for each operating system and architecture, their checksums, and `version.txt`, which holds the tag.
