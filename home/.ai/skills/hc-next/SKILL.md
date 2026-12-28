---
name: hc-next
description: Start the next ktrl task, prioritizing work related to current branch
---

# Next - Start Working

Find and start the next task, prioritizing current work context.

## Workflow

1. **Check current branch**: `git branch --show-current`
2. **Find related work** (in order of priority):
   - In-progress tasks for this repo: `ktrl task list --status in_progress --repo <owner/repo>`
   - Ready tasks with no blockers: `ktrl task next <epic-id> --assign`
3. **Load the task**: `ktrl task show <task-id>` for full context
4. **Start working**: Mark as in-progress if needed, then begin implementation

## Output

Report which task you're starting and why, then get to work.
