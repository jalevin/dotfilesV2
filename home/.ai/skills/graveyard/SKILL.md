---
name: graveyard
description: Close out stale or parked coding sessions. For each session, reads the agent transcript (pi, Claude Code or Codex), then what is on disk, and recommends where the work should go - finish it (commit, PR, done), commit it into the repo as history, archive it to the iCloud graveyard (partial research, datasets), or drop it - and what happens to the session (close, park, keep). Asks before acting, then stops the ktrlr session and its Docker Compose containers. Also sweeps orphans left by deleted sessions. Use when the user says graveyard, close out sessions, clean up sessions, park or bury work, or has too many half-finished sessions.
---

# Graveyard

The goal is to make stopping work cheap. Each session's work ends up
somewhere you can find it again: in the repo, or in the graveyard. After
that, the session, its containers, and its worktree can go.

The session manager is ktrlr: `ktrl session` manages sessions, and their
terminals run in herdr-core.

Scripts live in this skill's `scripts/` folder. Call it `$S` below.

## Two decisions per session

**Where the work goes**

| Outcome | When | What happens |
| --- | --- | --- |
| **finish** | The work is done or close to it, and it belongs in the repo. | Commit what's there and push. Open a PR or update the existing one. Use the `dev-pr` skill when it's available. |
| **repo-history** | The work isn't finished, but the repo is a good home for it. This usually means a private or small repo with a few people, or a branch you'll come back to soon. | Commit it as it is, plans and research docs included, to the branch. Push and open a draft PR, or commit directly when the repo's norms allow it. Mark it clearly as WIP in the commit and PR. |
| **graveyard** | Partial research, datasets or processed data, exploratory work, or anything that would be noise in a shared repo. | Run `preserve.py` to copy the code, docs, and data into the iCloud graveyard, then write `record.md`. |
| **drop** | Nothing worth keeping: the work already merged, or it was a throwaway. | Nothing to save. Still add an INDEX line so the session can be accounted for. |

One session can split across outcomes. For example, the code can go to a PR
while the dataset goes to the graveyard.

A session can also cross a repo boundary the user cares about. Example: in a
generic tool's repo, only the generic design goes in a PR (an ADR, say). The
Grafana-specific part goes to the graveyard. Check the transcript for
boundaries like that before recommending repo-history.

**What happens to the session**

| Session | Effect |
| --- | --- |
| **close** | `docker compose -p P down` on the session's compose projects, keeping volumes unless the user says otherwise. Then `ktrl session delete <id>`, which ends its terminals and removes the checkout ktrlr made (an adopted `--path` folder, `owned: false`, stays). It refuses work at risk (`ktrl session risk <id>`); use `--force` only after the session's work landed: pushed, preserved, or confirmed as drop. |
| **park** | `docker compose -p P stop`, `ktrl session stop <id>` (ends its terminals, keeps the checkout), and `ktrl session update <id> --add-tag parked`. `ktrl session start <id>` resumes. |
| **keep** | No change. |

Never close or merge PRs, delete remote branches, or force-push. Before any
push, follow the repo's and the org's secret-check rules, and show the user
the commit and PR text before it goes out.

## Graveyard location and index

```
GY="$HOME/Library/Mobile Documents/com~apple~CloudDocs/graveyard"
$GY/INDEX.md                               one line per closed-out session, every outcome
$GY/<repo>/<YYYY-MM-DD>-<slug>/            graveyard outcome only
  record.md   code/   data/   docs/
```

`<YYYY-MM-DD>` is the day of the session's last activity. INDEX.md is the one
place to search for any old session, including ones that went to a PR. So
every outcome gets a line there. Keep INDEX sorted by date, newest first.

**Internal data stays local.** Some entries hold company source, PR diffs,
incident IDs, infra sizing, or datasets built from them. For those:

- Put the entry in `~/graveyard-local/<repo>/<date>-<slug>/` with
  `preserve.py --local`. Scanner findings don't block in that mode; they go
  into `SCAN.md`, redacted.
- Keep `record.md` in iCloud, with `local_data:` pointing at the local
  entry. Leave the sensitive details out of the record itself.
- When there's a dataset, add a `DATA.md` to the local entry: what each
  folder is, how it was produced, the headline numbers, and how to rerun it.

## Workflow

### 0. Inventory

```sh
$S/inventory.py --stale-days 7 > /tmp/graveyard-inventory.json
```

This lists active and stopped ktrlr code sessions with their idle days, git
state, PR, transcripts, terminals, and compose projects. It also lists orphans. Show a compact overview, then
handle the sessions the user names, or the stale ones oldest first.

### 1. Read the conversation first

```sh
$S/digest.py <transcripts...>             # add --max-chars 400 if output > ~60KB
```

Work out what the session was for, how far it got, what was decided, what
was left open, and which files and data it produced. Don't decide anything
from git status alone. The transcript tells you whether a dirty file is the
point of the session or a stray.

### 2. Then look at what's on disk

In the worktree:

- Check whether the work is pushed with the inventory's `git.head_on_remote`,
  which compares HEAD with the remote branch, the remote default branch, and
  the PR head through `ls-remote`.
  - Worktrees off a shared clone can have stale `origin/*` refs, so
    `unpushed_commits` can over-report unpushed work. Use `--force` only
    after `head_on_remote` is true, or after `git ls-remote origin <branch>`
    matches HEAD.
- `git log --oneline <base>..HEAD` and `git status --short`
- `git diff --stat`, plus the untracked files with their sizes
  (`git ls-files --others --exclude-standard | xargs du -sh`)
- the PR: `gh pr view --json number,state,isDraft,title,url,mergeable`
- the repo's visibility and size: `gh repo view --json visibility,isPrivate`,
  and the contributor count from `gh api repos/{o}/{r}/contributors --jq length`
- the `.hive/` docs the transcript wrote. `.hive` is a symlink to the repo's
  ktrlr Drive project, a space shared by every session of the repo, so take
  only this session's files. Agents often write
  research through scripts, not edit tools, so the digest's file list is
  incomplete. Also list `.hive/` files modified during the session's dates
  (`ls -lt`), and match them to topics in the transcript.
- `/tmp` paths the transcript mentions. Save them first, because they don't
  survive a reboot.
- data: large or generated files (`*.json`, `*.csv`, `*.parquet`, output
  folders). Note where any raw inputs live outside the worktree, such as
  `/tmp`.
- `ktrl session read <id>` (the agent's screen) and the inventory's terminal
  `status`. Don't act on a session whose agent is `working` or `blocked`
  without saying so first.

### 3. Recommend and ask

Show the user a short card:

```
<name> · <repo> (<visibility>, <n> contributors) · idle <n>d
Goal:       ...
State:      <commits ahead / unpushed / dirty / PR>
Unfinished: ...
Recommend:  <outcome(s)> + <session action>, because ...
  code → finish | repo-history | graveyard | drop
  docs → ...
  data → ...
```

Then use `ask_user_question`, or plain questions if that tool isn't there.
Put the recommended option first, and keep the outcome and session questions
separate. Wait for an answer for each session before doing anything to it.

### 4. Act

- **finish / repo-history:**
  - Use `dev-pr` if available. Otherwise commit with a clear message, run the
    repo's checks, and secret-scan the outgoing commits
    (`mise exec gitleaks@8.30.1 -- gitleaks git --log-opts <upstream>..HEAD`).
  - Show the user the commit and PR text, then push.
  - For repo-history, mark the work WIP in the commit message and open a
    draft PR.
  - If the user's instructions say to babysit after a push, do that, but
    let it run after the close-out batch.
- **graveyard:**
  - Run `$S/preserve.py --path <worktree> --dest "$GY/<repo>/<date>-<slug>"`,
    with `--doc <file-or-dir>` for each doc, `--data <file-or-dir>` for each
    dataset (including paths outside the worktree), and `--pr '<pr json>'`.
  - Exit code 2 means gitleaks found something. Report the rule IDs and file
    paths, never the values. Let the user decide: exclude the file, or treat
    it as a false positive. To copy a confirmed false positive by hand, the
    user must say so explicitly, and the record notes it.
  - Write `record.md` from the template below.
- **drop:** say plainly what will be lost if anything is uncommitted, and get
  a yes.
- Every outcome: add an INDEX line. Then do the session action.
- When the transcript holds decisions that exist nowhere else, for example
  question-and-answer rounds, write a decision log into the entry's `docs/`.
  A summary in the record is not enough.

### 5. Orphans

- **Terminals of a session that no longer exists:** the inventory lists their
  address and folder. If a folder holds a git worktree with unmerged work,
  treat it as a session, starting at step 1. Otherwise end the ones the user
  picks (`ktrlr do terminal.kill --terminal <address>`, or close the pane).
- **Compose projects whose working_dir is gone:** run `docker compose -p P
  down` for the ones the user picks. Use `docker rm -f` if compose can't find
  the project.
- **Loose containers:** show the image and creation time. Leave shared
  infrastructure alone, such as `shared-mysql` and `traefik-proxy`.
- **Orphan transcripts:** page through them about 10 at a time. Show the
  first user message and the last assistant message, then let the user pick
  which get a graveyard record. Look for the branch in the repo's shared clone
  under `~/.local/share/ktrlr/repos/` or on the remote. Transcripts whose
  folder names contain `hive-repos` come from the retired Hive session manager;
  its checkouts are deleted, so the remote is the only place left to look.

### 6. Report

End with:
- the outcome per session, with links to the PRs and entries
- the sessions closed or parked
- the containers and terminals stopped
- disk freed
- anything skipped

## record.md template (graveyard outcome)

```markdown
---
name: <session name>
repo: <repo>
remote: <git remote>
branch: <branch>
pr: <url or none> (<state>)
status: graveyard | graveyard + repo-history
local_data: <~/graveyard-local/... path, when the entry holds internal data>
session: ktrlr:<id>
worktree: <path> (deleted|kept)
last_activity: <iso date>
archived_at: <iso date>
tags: [<topic tags for search>]
transcripts:
  - <path>
---

# <session name>

## Goal
## Where it got to
## Unfinished
## Decisions and dead ends
## Artifacts
- code/branch.bundle: N commits on <branch>
- code/uncommitted.patch, code/untracked/
- data/...: what it is, how it was produced, and what the raw source was
- docs/...: one line each

## Resume
In a fresh clone or worktree:

    git fetch <entry>/code/branch.bundle <branch>:<branch> && git switch <branch>
    git apply <entry>/code/uncommitted.patch
    cp -R <entry>/code/untracked/. .

> <a self-contained prompt for the next agent: the goal, current state,
> files to read first, and the next step>
```

INDEX line:
`- <date> · <repo> · <name> · <outcome> → <PR url | [record](<repo>/<date>-<slug>/record.md) | dropped> · <one line on why it stopped>`

## Finding work again

```sh
rg -i "<topic>" "$GY/INDEX.md" "$GY" --glob '*.md'
```
