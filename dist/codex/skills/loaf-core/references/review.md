# Review

The reviewer's side of a review. The ship skill's Review section owns how much review a change gets, what blocks it, and when review stops; read it for the blocking rule when your brief does not quote it.

## Scope

Review the candidate you were given: its base, head, purpose, and completion criteria. When none was named, review the current branch against its merge-base with the default branch, or in a `trunk` project the commits not yet on the remote default branch, plus any uncommitted changes.

Read the complete diff, enough surrounding code to judge it, and the project instructions that cover the changed paths. Stay read-only: no edits, commits, pushes, or posted comments unless the brief asks for them.

## Findings

Report a finding only after you verified it, by reproducing it or tracing the exact code path. Leave out what a linter or formatter reports and anything you could not verify.

Mark each finding Blocking or Non-blocking by the ship skill's rule. A problem that predates the change, sits in lines it does not touch, or needs an input or state nobody has shown the system can reach is Non-blocking, however real it looks.

When you check a fix after an earlier review, check only the fix: whether it removes each blocking finding and whether the fix itself breaks something. Do not reopen lines unchanged since the full review.

## Report

1. **Verdict:** Approve, or Request changes when at least one Blocking finding exists, with the exact head you reviewed. Blocked when you could not review it.
2. **Findings:** numbered, each marked Blocking or Non-blocking, with file and line, the evidence, and the smallest fix. Write "None" when there are none.
3. **Checks:** what you ran and what it showed.
