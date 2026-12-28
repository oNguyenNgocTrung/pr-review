# 2. A later Round holds back late small Findings

Date: 2026-12-28

## Context

Every Round hunts over the whole change, so a later one may raise anything the earlier ones did not see. Authors fix, push and get new Findings again. In a history of about 700 Reviews, 947 Findings first appeared in Round 2 or later: 731 P2 and 216 P1. 369 of them, 39%, were in a file that had not changed since the Round before. Of 444 later Rounds, 98 raised nothing new.

## Decision

From Round 2, a new P2 is **Held back** when its files are the same as at the commit of the last posted Round. The Review lists it in a folded section and counts it in the verdict line. It gets no inline comment and does not change the Confidence Score. A P0 or a P1 is always raised.

- The severity that counts is the final one, set by the verify call. The hunt's guess decides nothing.
- Files are compared by content and mode, not by history. So a force push that changes nothing in a file leaves it unchanged, and a merge of the base branch that changes it does not.
- A Finding with several places is held back only when none of their files changed.
- A P2 in a file of a Finding that this Round rechecked as fixed is raised. It may be that Finding, found again: the hunt is not told the old id, so it may give it another one.
- When the comparison cannot be made, everything is raised as before. That is so when the commit of the last Round is not recorded, when the pull request has another base branch now, or when that commit cannot be fetched. Only the last one gives a warning. None of them ends the Round.
- What was held back is not tracked. The next Round does not recheck it. It may raise it when its file changes, or hold it back again.

On that history, the rule would have held back 304 of the 947 late Findings, and 173 later Rounds would have raised nothing new instead of 98. The 65 late P1 in unchanged files would still have been raised.

## Alternatives

- **Hunt only in the new commits.** Refused: such a Round could miss a P0 or a P1 that the first Round missed too.
- **Drop these Findings.** Refused: authors later fixed 166 of those 304, so they are worth showing.
- **Hold back a P1 too.** Refused: a real bug that can be reached must not wait until somebody edits its file.
- **Track them, and recheck them in every Round.** Refused: that costs a Claude call for each, for something nobody was asked to fix.
- **An option to turn the rule off.** Refused for now: nobody has asked for one.

## Consequences

- A score of 5 no longer means that nothing small is known. The verdict line counts the Held back for that reason.
- The same small problem can be listed in one Round and not in the next, because each hunt may find other things.
- The record of a posted Round now holds the commit it reviewed. Rounds posted by an older version have none, so the first Round after an update holds nothing back.
- A service that uses this module has to pass on one more value, the last Round's commit and base branch. Without it the rule does nothing.
- The first Round matters more: a small problem that it misses may never get a comment.
