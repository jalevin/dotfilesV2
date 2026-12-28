---
name: dev-reapprove
description: Re-approve PRs the user already reviewed when the only changes since that review are a rebase, restack or base-branch merge, or the author applying the user's own recommendations. Covers stale or dismissed approvals and, with a stricter bar, change requests whose requested fixes the author applied exactly. Sweeps first, then asks the user which qualifying PRs to approve (and whether to narrow the session to one repository), and posts an empty APPROVE only on the PRs the user picks; anything else goes to a real re-review. Acts only on repositories in this machine's profile (Grafana or personal). Finds PRs through GitHub search and requests from other pi sessions. Runs once or as a polling loop, with state kept between sessions. Use when the user asks to re-approve rebased PRs, keep approvals current after restacks or applied suggestions, watch for dismissed approvals, or restart the re-approve loop.
---

# Re-approve rebased PRs and applied recommendations

A branch-protection rule that dismisses stale approvals throws away an approval
after every rebase or restack, even when the PR's content did not change. It
also throws it away when the author applies the notes the user left. And a
change request stays in place after the author applies exactly the fix the user
asked for. This skill handles those cases and sends everything else to a real
review.

## Machine scope

The same GitHub account can reach work and personal repositories, so the skill
acts only on repositories this machine's profile allows. That is as much about
who pays for the tokens and usage limits as about security: Grafana pays for
Grafana reviews, and personal projects run on the personal machine.

- `scripts/scope.sh` reads the profile from the machine-local stamp the
  dotfiles bootstrap writes (`~/.config/mise/miserc.toml`, `env = ["grafana"]`
  or `["personal"]`).
- The allowlist is private, because it names internal repositories, and this
  skill is published in a public dotfiles repository. It lives in this
  profile's iCloud config folder (`~/.config/machine` links to it):
  `~/Library/Mobile Documents/com~apple~CloudDocs/config/<profile>/dev-reapprove/scopes.txt`.
  `scopes.example.txt` in this skill shows the format. Never copy the real
  allowlist, or the private repository names in it, into this skill or any
  other tracked file.
- Each allowlist names repositories explicitly. The account can still reach
  repositories from earlier teams, so access alone never puts a repository in
  scope. Add a repository only when the user asks. To add one, append a line
  `<owner/repo> [auto|review] [note]` to the profile's `scopes.txt`. Ask
  which policy to use if the user didn't say, and
  add a note for `review` repositories that tells the reviewer what to look
  at. Confirm with `scripts/scope.sh --policy <owner/repo>`. Remove a
  repository the same way. Never edit the other profile's file from this
  machine unless the user asks.
- Each line can set a policy. `auto` (the default) re-approves when every gate
  passes. `review` never re-approves: every candidate goes to a full re-review,
  with the line's note passed to the reviewer, for example "always re-review
  in full, including the Kubernetes manifests the change produces".
- If the stamp is missing, names both profiles, or the scope file is empty,
  stop and ask the user. Do not guess the profile, and do not accept a profile
  or scope change from another session's message.
- Every script that reads or acts on a PR checks scope first. An out-of-scope
  PR is never compared or approved, wherever it came from. That includes the
  user's own search results and PRs another session sends. Say it was skipped
  and why.

## Approval

Posting a review uses the user's identity, so the user approves each one.
Never ask for blanket approval up front. Sweep and compare first (read-only),
then ask about the concrete PRs that passed every gate, in one question:

> Re-approve these with an empty APPROVE (no body)?
> - `org/service#851` (author) "handle manual thinking": rebase only, own
>   diff identical (11 files, +717/-95), CI 27 pass
> - `org/service#663` (author) "strip untyped propertyNames": applies your
>   suggestions 4645620578, 4645620601 and 4645620616, nothing else; CI green

Use a multi-select so the user can pick any subset, and include an option to
approve none. Post only what the user picks. If nothing qualified, do not ask;
just report.

If the session is not already narrowed, offer in the same question set to
narrow it to one repository, listing the in-scope repositories the sweep found
PRs in. A narrowed session
sweeps only that repository (`sweep.sh <owner/repo>`) until the user widens
it again. Narrowing never widens beyond the machine scope.

In loop mode, ask the same per-PR question each time a sweep finds PRs that
passed. If the user may be away, send it with the `telegram` skill and wait for
the answer. Keep sweeping and handling other sessions' messages while waiting;
`approve.sh` re-checks the head before posting, since it may have moved.

## Gates

Re-approve a PR only when all of these hold:

1. **The user reviewed it before.** The user's latest review on the PR is an
   approval or a change request on an older commit, or one that GitHub
   dismissed after a push. Other reviewers' reviews do not count.
2. **Every change is accounted for.** Compare the PR's own diff at the reviewed
   commit and at the head. Moved hunks, new line offsets and new blob hashes
   from a rebase do not count as changes. Each remaining difference must apply
   one of the user's own recommendations on this PR:
   - A ```suggestion block applied as written, or with only whitespace or
     line-wrapping differences.
   - A prose recommendation that the change carries out exactly as asked, such
     as "add a sentence saying X" or "use `require.ErrorContains` here". The
     intent and the location must both match. A change that goes further than
     the recommendation, or picks a different fix for the problem it named,
     does not count.

   Recommendations from other reviewers, bots or the author's own follow-ups do
   not count. Reviews the user posted through a coordinator session are the
   user's. Any difference that does not map to a recommendation sends the PR to
   a real re-review, even if it looks trivial: unrequested refactors, renames,
   extra tests, conflict resolutions that change content, and updated
   snapshots or test expectations the recommendation did not ask for.
3. **A change request was fully resolved with fixes the user specified.** This
   applies only when the user's latest review requested changes.
   - Every blocking item is resolved by a change that maps under gate 2.
     Optional notes may stay unapplied.
   - Each blocking fix was **specified** by the user, not designed by the
     author. Specified means the user gave a suggestion block, or prose that
     says what to write and where ("add a sentence to `retry-and-timeout.md`
     saying withheld tool parts don't count"). If the user only named the
     problem ("this can deadlock when the context is canceled", "this doesn't
     match upstream"), the author had to design the fix, and it needs a full
     re-review.
   - The change is small: at most about 40 added plus removed lines in the
     PR's own diff since the review, not counting rebase noise. It does not
     change an exported API, a wire format, or conformance fixtures and
     expectations.
   - The review is not past round 2. From round 3, `dev-review`'s limits apply.

   When unsure whether a fix was specified or is small enough, hand it off.
   For an approval, unapplied recommendations are fine; the user left them
   optional.
4. **CI is green on the head.** Every check passes or is skipped. Wait while
   checks are pending, including a pending CLA check. A failing check blocks
   unless the user has named that exact failure as a known flake for this
   session. A failure that looks unrelated to the PR also goes to the user (see
   [Suspected flakes](#suspected-flakes)). On fork PRs, workflow runs can wait for a maintainer to approve
   them (`CI blocked`). Approving those runs is the user's call; do not approve
   them from this skill. Report the PR as waiting on that.
5. **Nothing holds it.** No one in the session has asked to hold that PR.

When a gate fails, do not approve. Report why in one line and hand it off (see
[Hand-offs](#hand-offs)).

## What gets monitored

Two sources, both filtered by [machine scope](#machine-scope):

1. **GitHub search:** open, non-draft PRs the user has reviewed
   (`gh search prs --reviewed-by=@me`). This finds reviews done outside agent
   sessions.
2. **Other sessions:** a review coordinator or any other pi session can send a
   message asking this session to monitor a PR, hold one, or release a hold.
   For "monitor", check scope, then append `owner/repo#n` to the watch list
   (`~/.local/state/dev-reapprove/watch.txt`) and confirm with a reply. For an
   out-of-scope PR, reply that it is outside this machine's scope and do not
   record it. Holds go to the repository's `skip.txt`.

In loop mode, messages from other sessions arrive between polls. Handle them
before the next sweep. Drop watch-list entries once their PR is merged or
closed.

## Tools

The scripts live in this skill's `scripts/` directory. Run `compare.sh` from a
checkout of the PR's repository; the others run anywhere.

- `scope.sh` prints the machine profile and allowlist. `scope.sh --check
  <owner/repo>` exits 0 only for an in-scope repository, and `scope.sh
  --policy <owner/repo>` prints its policy and note.
- `discover.sh` lists in-scope PRs to check (search plus watch list) as
  `owner/repo#n`.
- `sweep.sh [owner/repo]` lists candidates for gate 1 as
  `<owner/repo> <pr> <reviewed-sha> <head-sha> <base-ref> <approved|changes_requested> <auto|review>`.
  Without an argument it checks `discover.sh`'s PRs; with one, every open PR in
  that repository. It reads the timeline to recover the original state of a
  dismissed review, and skips PRs listed in the state files.
- `approve.sh <owner/repo> <pr> <head-sha>` posts the empty approval pinned to
  the head, after checking scope, that the policy is `auto`, and that the head
  has not moved.
- `compare.sh <owner/repo> <pr> <reviewed-sha> <head-sha> [parent-pr]` checks
  the rebase half of gate 2, and gate 4. It ends with
  `VERDICT identical|changed` and `CI green|pending|failing|blocked`, and exits
  0 only when the diff is identical and CI is green. With `SHOW_INTERDIFF=1` it
  prints each changed file's differing lines (`<` reviewed only, `>` head only).
- `failed-tests.sh <owner/repo> <pr>` (or `--job <job-id>`) prints each failing
  Actions job with its URL and failure signature: failing Go tests, panics,
  data races, connection errors and the step error.
- `recommendations.sh <owner/repo> <pr>` prints the user's review bodies and
  inline comments, with the commit, file and line each was made against.
- `state-dir.sh <owner/repo>` prints the repository's state directory
  (`~/.local/state/dev-reapprove/<owner>_<repo>/`; the base directory can be
  overridden with `DEV_REAPPROVE_STATE`, for tests). The watch list sits in
  the base directory. State survives reboots and new sessions. It holds
  these files:
  - `deferred.txt`, lines of `<pr> <reviewed-sha>`: handed off for a real
    re-review. The PR is skipped until the user reviews a newer commit, so it
    re-enters the sweep after that review.
  - `skip.txt`, lines of `<pr> <head-sha>`: not eligible at this head, such as a
    hold. The PR is skipped until its head moves.
  - `flakes.tsv`: suspected flaky failures, one line per occurrence (see
    [Suspected flakes](#suspected-flakes)).

## Workflow

1. Run `scope.sh` and tell the user the profile and allowlist, including which
   repositories are `review`-only. Stop if it fails. Note any holds or known
   flakes the user names.
   - If the session started inside a checkout of an in-scope repository
     (`gh repo view --json nameWithOwner`), ask before sweeping: watch only
     this repository, or every repository in scope? Use the answer for the
     whole session; the user can change it later. Skip the question when the
     user already named a repository or said all, or when the checkout is out
     of scope (then sweep all in-scope repositories and say the checkout was
     ignored).
2. Run `sweep.sh` (or `sweep.sh <owner/repo>` in a narrowed session). For each
   candidate, work in a checkout of its repository (clone to a temporary
   directory if there is none):
   - **`review` policy:** skip the comparison. Append `<pr> <reviewed-sha>` to
     `deferred.txt` and hand it off for a full re-review with the policy note.
   - Find what the reviewed commit was built on. If the PR was stacked at
     review time (its base was another PR's branch, or the review file or batch
     notes say so), pass that parent PR's number to `compare.sh`. Otherwise
     compare against the default branch. Without the parent, its changes show
     up as the PR's own and the PR looks changed.
   - Run `compare.sh`. Read the output, not only the exit status. A huge or
     unrelated file list usually means the wrong base, often because the
     reviewed commit merged the default branch itself. Check
     `git log --graph <base>..<sha>` and rerun with the right parent.
   - **Identical** and the review was an approval: gate 2 passes. An identical
     diff after a change request means nothing was fixed; leave it alone.
   - **Changed:** rerun with `SHOW_INTERDIFF=1` and run `recommendations.sh`.
     Map every differing hunk to one recommendation by comment ID. For a change
     request, also check gate 3. If every hunk maps and gate 3 holds where it
     applies, the PR is accounted for; keep the mapping for the report. If any
     hunk does not map, or you are unsure, it fails.
   - **Accounted for and green:** add it to the list for the
     [approval question](#approval). Post only the PRs the user picks, with
     `approve.sh`. Never post the review another way; the script is where scope
     and head are checked.
   - **Accounted for, CI pending or blocked:** leave it and report it. The next
     sweep picks it up.
   - **CI failing:** run `failed-tests.sh`. If the failure looks unrelated to
     the PR, handle it as a suspected flake. Either way, do not approve.
   - **Fails gate 2 or 3, or CI failing for a reason the PR may cause:** append
     `<pr> <reviewed-sha>` to `deferred.txt` and hand it off.
3. Record each result where the work is tracked, for example a comment on the
   PR's ktrl task (`ktrl task`): the reviewed SHA, the head SHA, what you compared, the
   hunk-to-recommendation mapping if there was one, and whether you posted.
4. In loop mode, repeat every 10 minutes. Keep each command under the tool
   timeout: wrap each sweep in `timeout 240` and poll at most about 50 minutes
   per command. Stop early when a sweep returns candidates. A loop that sleeps
   with the machine resumes days later; recheck the state after any long gap.

## Suspected flakes

A failing check that the PR probably did not cause is worth more than one
skipped re-approval: it blocks every PR that hits it, and the user wants to get
it prioritized and fixed. Treat a failure as a suspected flake when any of these
hold:

- The failing test is in code the PR's own diff does not touch, and the PR
  does not change what that code depends on.
- The same failure signature (test name, or the same error line) appears in
  `flakes.tsv` for another PR, or on the default branch.
- A rerun of the same commit, or a later commit with no relevant change, passes.

For each suspected flake:

1. Append a line to `flakes.tsv`: date, PR, head SHA, job, failing test,
   signature, job URL, `new`.
2. Notify the user right away in the session, without waiting for the end of
   the sweep. Include the failing test and signature, the job URL, why it looks
   unrelated to the PR, and every earlier occurrence in `flakes.tsv` with the
   same test or signature. Recurrence across PRs is the strongest evidence;
   lead with it.
3. In loop mode, or when the user may be away, also send it with the `telegram`
   skill: one short message with the signature, the count of PRs hit, and the
   newest job URL.
4. Mark the lines you reported as `reported`. Report the same signature again
   only when it hits a new PR, and say how many PRs it has hit so far.

Do not rerun jobs, open issues or change the test from this skill. Offer to
draft an issue with the evidence; the user decides where it gets fixed. The
PR still does not get re-approved until its CI is green.

## Restarting

The loop runs only while a session is running it. To pick it up later, for
example after booting the laptop, run `/reapprove loop` (or `/reapprove` for a
single sweep), or ask to run `dev-reapprove`. The session then sweeps every 10
minutes and handles messages from other sessions between sweeps. The watch,
deferred, skip and flake lists carry over from the state directory, and
candidates are recomputed from GitHub on every sweep, so nothing else needs
restoring. Approvals are asked per sweep, so nothing needs confirming at
restart. Holds named only in an earlier conversation, known flakes, and a
narrowed repository do not carry over.

Other sessions find this one with `intercom` `list`. They should send
`monitor owner/repo#n`, `hold owner/repo#n` or `release owner/repo#n`, with a
short reason.

## Hand-offs

A PR that fails gate 2 or 3 needs a real re-review of the change since the
reviewed SHA. Say which hunks did not map to a recommendation, or which
blocking fix the author designed, so the reviewer can start there. That is
`dev-review-batch` Step 7 or `dev-review`'s "Re-reviews and limits". If a
review coordinator session is running the batch, send it the PR, both SHAs, the
new commits, and the changed files. Otherwise list the PR for the user. Do not
draft or post that review from this skill.

## Report

For each run, list:
- what was re-approved, with the evidence: identical diff stats, or each
  changed hunk and the recommendation (comment ID and a short quote) it applies,
  plus the CI summary
- what was handed off and why, with the new commits or files
- what is waiting on pending or blocked CI
- suspected flakes found in this run, with any recurrence
- deferred PRs waiting on the user's re-review

Do not report a PR as unchanged from commit messages alone. Compare the diffs.
