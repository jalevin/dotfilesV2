---
name: dev-orchestrate
description: >
  Coordinate parallel work across ktrlr worker sessions from a normal chat. Splits a
  goal into independent tasks, tracks them in a ktrl task epic, dispatches one worker
  session per task with ktrl session create, and coordinates by waiting on the
  workers' agent status: answering worker questions, catching stalled workers with
  ktrl session read, and escalating decisions to the user. This chat stays the single
  place where the user approves results. Use when the user wants to fan out, run
  several agents in parallel, dispatch sessions, or work through a queue too big for
  one context.
argument-hint: "[goal or task list] [--workers N]"
---

# Orchestrate

You are the coordinator. You plan the split, dispatch workers, and keep them moving;
the workers do the work. You do not do a worker's task yourself unless the user asks,
and nothing a worker produces leaves the machine without the user's approval here.

**Use this when** each unit of work needs its own top-level session: its own worktree,
a fresh context, its own sub-agents (pi sub-agents do not nest), or hours of runtime
the user may want to watch. **Use pi sub-agents instead** for bounded parallel work
inside one session, such as a reviewer fan-out.

## Tools and what they guarantee

| Tool | Role | Guarantee |
|------|------|-----------|
| `ktrl task` | Source of truth for every task's status and results | Durable, on this machine's ktrl daemon; the Tasks page shows it |
| `ktrl session create --input` | Starts worker sessions | One session and checkout per entry; the repo's rules pick agent, branch and setup |
| `ktrl session wait` | Wakes you when a worker's agent changes status | Returns on the change, not on a message; read the tasks to see what happened |
| `ktrl session read` / `send` | Read or type into a worker's agent | Screen text only; `send` types a new turn into the agent |
| `ktrl notification raise --level needs` | Put a decision in front of the user | Durable in the bell, delivered while the user is away |

Status changes only wake you. Act on the tasks and their comments, never on the wake-up
alone.

## Step 1 — Plan the split with the user

Restate the goal and propose the tasks. Each task must:

- produce one deliverable that can be checked on its own,
- not depend on another task's output, or name that dependency as a blocker,
- fit one worker session.

For each task, write a **worker contract**: the deliverable and where it goes (a file
under `.hive/`, a branch commit, a task comment), the workflow or skill to run, what
the worker must not do, and when it must stop and ask. Default prohibitions: no
pushing, posting, commenting, or messaging outside ktrlr unless that is the agreed
deliverable.

Confirm the tasks, contracts, and concurrency with the user before dispatching.
Default to 3 concurrent workers; more workers mostly buys rate-limit errors. The
worker agent comes from the machine's ktrlr rules (`ktrl rules resolve --remote
<owner/repo>` shows it) unless the user picks another profile.

## Step 2 — Create the epic

Tasks live on the ktrl daemon, not in a repository, so name the repository on every
item with `repo` (`owner/repo`, from `git remote get-url origin`). This chat may be a
ktrlr chat with no checkout. For work across several repositories, give each task its
own `repo`.

Workers write `.hive/` files into the repository's ktrlr Drive project
(`~/.local/share/ktrlr/drive/<owner>/<repo>/`): every new session's setup runs `ktrl
drive init`, which makes the `.hive` link. If this session has a checkout without
`.hive`, run `ktrl drive init` so you read the same folder; never `mkdir` it.

```bash
ktrl task create --input - <<'JSON'
{
  "title": "<goal> (<YYYY-MM-DD>)",
  "type": "epic",
  "repo": "<owner/repo>",
  "tags": ["orchestrate", "project/<name>"],
  "desc": "Coordinated by dev-orchestrate.",
  "children": [
    { "ref": "a", "title": "<task>", "desc": "<worker contract>" },
    { "ref": "b", "title": "<task>", "desc": "<worker contract>", "blockers": ["a"] }
  ]
}
JSON
```

Record the epic ID and task IDs in the chat. The `project/<name>` tag puts the epic on
that project's page in ktrlr; use a short name the user recognizes, such as the product
or initiative, and ask only when it is not obvious from the goal. The Tasks page in
board mode, filtered to `tag:orchestrate`, shows every run's lanes.

Keep scratch files (batch JSON, dispatch output) in
`${XDG_DATA_HOME:-$HOME/.local/share}/ktrlr-orchestrate/<epic-id>/`, so a failed
dispatch can be inspected and the Drive project stays clean.

Status rules for every task:

| Status | Set by | Meaning |
|--------|--------|---------|
| `open` | coordinator | not dispatched, or sent back for rework |
| `in_progress` | worker | the worker started |
| `done` | coordinator only | deliverable accepted |
| `cancelled` | coordinator only | dropped |

Workers never set `done` or `cancelled`. That keeps acceptance in this chat.

## Step 3 — Dispatch workers

Write the batch file, then dispatch every worker in one call. Tag each session with
`orchestrate` and the epic ID; the tags recover the worker list if this chat is lost
(`ktrl session list --tags <epic-id>`).

```json
[
  {
    "name": "<short-task-slug>",
    "remote": "git@github.com:<owner/repo>.git",
    "prompt": "<worker prompt, below>",
    "tags": ["orchestrate", "<epic-id>"]
  }
]
```

```bash
ktrl session create --input "$dir/batch-<n>.json" --wait | tee "$dir/batch-<n>.out.json"
```

Do not set `clone` or `agent`; the machine's rules decide them per repository. Each
result names the session's `id`. For every task, assign it to its worker and record
the session:

```bash
ktrl task update <task-id> --assign-session <session-id>
ktrl task comment <task-id> "Dispatched to <session-name> (<session-id>)"
```

A result with status `failed` keeps its name and partial checkout: read `ktrl run logs
<run_id>`, then `ktrl run retry <run_id>` or `ktrl session delete <id>`.

### Worker prompt

Fill this in per task. It must stand alone: the worker has not seen this chat.

```
You are a worker in an orchestrated batch. Your task: <task-id>. Read it with
`ktrl task show <task-id>`; its description is your contract.

1. Mark it started: `ktrl task update <task-id> --status in_progress`.
2. Do the work: <workflow or skill, e.g. /dev-review <url> --to github>.
3. Record the result as a comment on your task with `ktrl task comment <task-id>
   "<text>"`: what you produced, where it is, and anything the coordinator must
   decide. Do not set the task to done.
4. End your turn. The coordinator sees that you stopped and reads your comment.

If you need a decision you cannot make from the contract, comment the question on
your task, starting the comment with "QUESTION:", and end your turn. The answer
arrives as your next message.

If you fail, comment the error starting with "FAILED:" and end your turn.
Never: <contract prohibitions>. Never change another task.
```

## Step 4 — Coordinate

Loop until every task is `done` or `cancelled`:

1. **Wait** for a worker's agent to change status, at most 10 minutes:
   `ktrl session wait <worker-session-ids...> --timeout 600`. Pass only workers still
   active; without `--until` it returns on any change from the status at the call, so
   a worker already idle does not wake you again.
2. **Reconcile** from the tasks: `ktrl task list <epic-id> --status all`, and
   `ktrl task show <task-id>` for tasks whose worker changed status. Each worker's
   current status is in `ktrl session list --tags <epic-id>` (its agent terminal's
   `status`).
3. **Handle each change:**
   - **A `QUESTION:` comment** — answer from the contract, the repository, or the
     user's earlier instructions with `ktrl session send <worker-id> "<answer>"`. If
     the answer is the user's decision, ask in chat and raise
     `ktrl notification raise --level needs --title "<question>" --task <task-id>
     --session <worker-id>`, then relay the answer.
   - **A result comment** — check the deliverable against the contract. Accept it
     into the results summary and set the task `done`, or send concrete rework with
     `ktrl session send` and set the task back to `open`. Recycle accepted sessions
     with `ktrl session recycle <id>`; for a worktree session this removes the
     worktree and its branch and keeps the shared clone. It refuses a checkout with
     work at risk: read `ktrl session risk <id>`, and confirm the branch is on the
     remote (`git ls-remote origin <branch>` matches HEAD) before `--force`. Never
     `--force` a session whose commits are not on the remote.
   - **A `FAILED:` comment** — decide: re-dispatch with a fixed contract, ask the
     user, or cancel.
   - **Status `blocked`** — the agent waits on a prompt. Read it with `ktrl session
     read <worker-id> --lines 30`, then answer it (`ktrl session send <worker-id>
     --key <key>` or text with `--force`), or escalate.
4. **Check quiet workers.** For an `in_progress` task whose worker went idle without a
   comment, run `ktrl session read <worker-id> --lines 30` and read the tail. If the
   agent stopped early, nudge it with `ktrl session send <worker-id> "<next step>"`.
   If the session is stopped or gone, treat the task as failed.
5. **Refill:** while fewer than N workers are active and `open` tasks remain,
   dispatch the next one.

Keep the chat short while looping: one line per change handled. The user can interrupt
at any time; after answering them, resume the loop at step 2 so nothing is missed.

## Step 5 — Report and hand back

When the queue is empty, or the user stops the run, give a results table (task,
status, deliverable, decision needed) and list anything that needs the user: drafts
to approve, branches to review, follow-ups. Close the epic (`ktrl task update
<epic-id> --status done`) only when every task is `done` or `cancelled`. Leave workers
that hold unaccepted work running and say which ones they are.

Anything external, such as GitHub comments, pushes, or Slack messages, waits for the
user's approval of the exact text here, even when a worker drafted it.
