# 1. A person can leave a Finding as is

Date: 2026-12-26

## Context

The Merge Gate and the Confidence Score are computed from the open Findings, and until now only code could change them: a Finding left the list when a recheck quoted code that shows it fixed or wrong. A person who decided to live with a Finding had no way to say so. It came back in every Round, kept the Merge Gate closed and led to Escalated, mixed with the new Findings that still needed a decision.

## Decision

A person with write access to the repository can take a P1 or a P2 out of the score, the Merge Gate and Escalated with words, without a change to the code: a Reply that starts with `Left as is:` and gives a reason. The Finding is then **Accepted**.

- Code decides it before the first Claude call, from the comment's text and GitHub's answer about the person's permission. Claude is not asked, so no text can talk it into an acceptance.
- It needs `write` or `admin`, the permission that a merge needs. The author of the pull request gets no special treatment: one without write access cannot settle its Findings, one with it can, also when working alone.
- When GitHub refuses to tell the permission, the acceptance does not count, and the Review says so.
- When GitHub cannot answer now, the run ends before the Round, also without `-post`: a Round that knows no earlier ones would raise again what is settled.
- It is about one Finding, and only from the time that Finding was raised: an older comment that quotes a Finding with the same title does not count, nor does one in the thread of an earlier Finding with the same id, whenever it was written. A Finding rechecked as fixed and found again in the same Round was never gone, so what was written about it before still counts, unless it was a P0 or less severe then.
- It lasts until the pull request ends, or until the comment is deleted or the words are edited away. After any other edit GitHub is asked again. The comment still counts as written when it was first written.
- Every Review lists the Accepted Findings with who accepted them and why.

## Alternatives

- **A P0 too.** Refused: a P0 loses data, opens a security hole or breaks production. It has to be fixed, or shown to be wrong by the code.
- **A reaction, or resolving the thread.** Refused: neither gives a reason, and people use both for other things, such as "I have read this". Who may resolve a thread is not a question of write access either: the author of the pull request may.
- **Letting the recheck weigh the reply.** Refused: a Reply stays a claim to check. `fixed` and `withdrawn` still need a quote from the code.
- **A list of accepted Findings in the repository.** Refused: it is a change to the code for a decision about one pull request, and it needs upkeep.

## Consequences

- Nobody looks at an Accepted Finding again. It is not rechecked, and its place is not kept up to date, also when the code around it changes and the problem gets worse. The hunt is told not to report it, and a Candidate with its id is dropped, unless it is more severe, or in another file while the Finding's own is still there: then it is another problem, and is checked under an id of its own. When that check finds it no more severe than what is known under the id in that file, it is dropped too. One with another id at the same place is still checked too.
- An open Merge Gate no longer means that no P1 is known. The verdict line counts the Accepted Findings for that reason.
- Everyone with write access can do this for everyone's pull requests, and so can a program that writes with such a person's account.
- An acceptance takes effect in the next Round, not when it is written.
- `run` now makes requests about the permission of people, which GitHub answers only for a token with push access.
