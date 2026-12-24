# Glossary

The words this tool uses in its output, documentation and code. Each has one meaning.

## Reviewing

**Round**: one review of one pull request at one commit. A pull request can have many Rounds, numbered from 1.

**Review**: the result of a Round: a score, the Findings and a summary. It is written to a file, and posted on the pull request only when asked. A posted Review is never edited.

**Candidate**: a claim that something is wrong, made by the hunt and not yet checked. It is not a Finding.

**Finding**: a problem that was confirmed and passed the evidence gate. It has a place in the code and says what breaks. It stays open until it is fixed or withdrawn.

**Unverified**: a Candidate that could be neither confirmed nor refuted from the code in the Workspace, that was not checked, or whose evidence did not pass the evidence gate. The Review lists it under "Needs a human check". It does not affect the score.

**Pre-existing**: a problem that was there before the pull request and is not caused by it. It is not a Finding.

**Evidence gate**: the check, done by code and not by Claude, that a Finding quotes text really present in a file of the Workspace. Only differences in white space are ignored.

**Recheck**: a check, in a later Round, of a Finding that is still open. The answer is `open`, `fixed` or `withdrawn`. When in doubt it is `open`.

**Review language**: the human language the text of a Review is written in. Code, paths, quotes, severities and section headings are not translated.

**Observe**: a mode in which the Review says that its Findings should not hold back a merge. The Findings and the score are the same as without it.

## Results

**P0**, **P1**, **P2**: the severity of a Finding. P0 breaks production, loses or corrupts data, or opens a security hole. P1 is a real bug on a path that can be reached. P2 is real but small.

**Confidence Score**: how safe the pull request is to merge, from 1 to 5, computed from the open Findings. It does not say how sure the tool is of each Finding.

**Merge Gate**: closed while a P0 or P1 Finding is open, otherwise open. The tool only reports it; it does not stop anyone from merging.

**Escalated**: a pull request whose Merge Gate is still closed at the end of Round 3 or later. A person should decide what to do next.

## What the change is compared with

**Checklist**: the reviewed repository's own list of things to check, in `.github/pr-review.md`.

**Spec**: a requirements document in the repository that the pull request's description points to. It says what must be achieved, not how.

**Deviation**: a place where the author says, in the pull request's description, that the change differs from the Spec on purpose. It is a claim to check against the code.

## How a Round runs

**Stage**: one Claude call of a Round: the hunt, one verify call or one recheck call.

**Transcript**: the record of one Stage, with one JSON event per line.

**Mirror**: the local bare git copy of a repository, kept between Rounds. File contents are fetched only when a Round needs them.

**Workspace**: the temporary folder Claude reads during a Round. It holds source files at the reviewed commit and the files that describe the change. It has no git data and no agent configuration.

**Companion**: another repository the reviewed one works with, such as the server a client calls. Its code is put in the Workspace as context and is not reviewed.
