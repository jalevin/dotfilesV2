---
name: plan-to-hc
description: >
  Create a ktrl task epic from the current plan file, inserting the ENTIRE PLAN TEXT
  into the epic and creating subtasks to track all work items.
allowed-tools: "Read,Bash(ktrl task:*),Bash(gh repo view:*),Bash(echo:*),Bash(pbcopy:*),Bash(cat:*)"
disable-model-invocation: true
---

# Plan to ktrl tasks

Converts a Claude Code plan file into a ktrl task epic with subtasks.

## Instructions

When this command is invoked:

1. **Locate the most recent (active) plan file**: Read the current plan file from the plans directory

2. **Extract the plan content**: Get the ENTIRE TEXT of the plan

3. **Create a ktrl task epic with subtasks**: Use the **bulk JSON stdin format** to create the epic and all subtasks in a single command. This avoids shell escaping issues with `--desc`.

   Build a JSON object and pipe it to `ktrl task create`. Set `repo` to the
   current repository (`gh repo view --json nameWithOwner --jq .nameWithOwner`):
   tasks live on the ktrl daemon, not in the repo, so `repo` scopes them.
   ```bash
   cat <<'JSONEOF' | ktrl task create --input -
   {
     "title": "Epic title here",
     "type": "epic",
     "repo": "owner/repo",
     "desc": "Full plan text here (escaped for JSON)",
     "children": [
       {"ref": "s1", "title": "Step 1: ..."},
       {"ref": "s2", "title": "Step 2: ...", "desc": "details", "blockers": ["s1"]}
     ]
   }
   JSONEOF
   ```

   - The epic description must contain the COMPLETE plan text
   - Each major work item becomes a child task
   - Use clear, actionable titles for subtasks

   **CRITICAL**: Do NOT use `--desc` flag for long text. Always use the JSON stdin format to avoid the description being added as a comment instead.

4. **Copy the epic id**: Put the epic id on the clipboard
   - echo <epic id> | pbcopy

## Notes

- **ALWAYS use the JSON stdin format** — never pass plan text via `--desc` flag (it gets added as a comment instead of description)
- The epic description must contain the COMPLETE plan text
- Subtasks should capture all trackable work items from the plan
- Escape the plan text properly for JSON (newlines as `\n`, quotes as `\"`)
- Preserve dependencies or sequential ordering from the plan with `ref` and
  `blockers` (a child's `blockers` lists the refs that must finish first)
