#!/usr/bin/env python3
"""Inventory ktrlr coding sessions and the resources around them, as one JSON document.

Reports each active or stopped ktrlr code session with its age, git state, PR,
transcripts, terminals and Docker Compose projects, plus orphans: terminals no
session owns, compose projects, and transcript folders whose checkout no longer
exists. Transcripts left by the retired Hive session manager count as orphans
too, so old work can still be found.

Read-only. Usage: inventory.py [--stale-days N]
"""

import argparse
import json
import os
import subprocess
from datetime import datetime, timezone
from pathlib import Path

HOME = Path.home()
KTRLR_REPOS = HOME / ".local/share/ktrlr/repos"
# Checkouts of the retired Hive session manager. The folders are gone, but their
# transcripts remain and show up as orphans.
OLD_HIVE_REPOS = HOME / ".local/share/hive/repos"
SESSION_ROOTS = (KTRLR_REPOS, OLD_HIVE_REPOS)
PI_SESSIONS = HOME / ".pi/agent/sessions"
CLAUDE_PROJECTS = HOME / ".claude/projects"
CODEX_SESSIONS = HOME / ".codex/sessions"


def run(cmd, cwd=None):
    try:
        out = subprocess.run(cmd, cwd=cwd, capture_output=True, text=True, timeout=60)
    except (OSError, subprocess.TimeoutExpired):
        return ""
    return out.stdout.strip() if out.returncode == 0 else ""


def pi_dir_for(path):
    return PI_SESSIONS / ("--" + str(path).lstrip("/").replace("/", "-") + "--")


def claude_dir_for(path):
    return CLAUDE_PROJECTS / str(path).replace("/", "-").replace(".", "-")


def codex_index():
    """Map cwd -> codex rollout files. Codex stores sessions by date, not by
    folder, so the cwd comes from each file's first (session_meta) line."""
    index = {}
    for f in CODEX_SESSIONS.rglob("*.jsonl"):
        try:
            with open(f) as fh:
                cwd = json.loads(fh.readline()).get("payload", {}).get("cwd")
        except (OSError, ValueError):
            continue
        if cwd:
            index.setdefault(cwd, []).append(str(f))
    return index


CODEX = codex_index()


def transcripts_for(path):
    found = []
    for d in (pi_dir_for(path), claude_dir_for(path)):
        if d.is_dir():
            found += sorted(str(f) for f in d.glob("*.jsonl"))
    return found + sorted(CODEX.get(str(path), []))


def last_activity(paths):
    times = [os.path.getmtime(p) for p in paths if os.path.exists(p)]
    return datetime.fromtimestamp(max(times), timezone.utc) if times else None


def contains(path, tip, commit):
    """True when commit is tip or an ancestor of it. A tip we haven't fetched
    counts only on an exact match."""
    if tip == commit:
        return True
    r = subprocess.run(["git", "merge-base", "--is-ancestor", commit, tip], cwd=path, capture_output=True)
    return r.returncode == 0


def git_state(path):
    if not Path(path).is_dir():
        return {"exists": False}
    branch = run(["git", "branch", "--show-current"], path)
    default = run(["git", "symbolic-ref", "--short", "refs/remotes/origin/HEAD"], path) or "origin/main"
    upstream = run(["git", "rev-parse", "--abbrev-ref", "@{upstream}"], path)
    ahead_base = run(["git", "rev-list", "--count", f"{default}..HEAD"], path)
    unpushed = run(["git", "rev-list", "--count", f"{upstream}..HEAD"], path) if upstream else ahead_base
    status = run(["git", "status", "--porcelain"], path).splitlines()
    pr = run(["gh", "pr", "view", "--json", "number,state,url,isDraft,title,headRefOid"], path)
    pr = json.loads(pr) if pr else None
    head = run(["git", "rev-parse", "HEAD"], path)
    # Worktrees off a shared clone may have stale origin/* refs, so the counts
    # above can report pushed work as unpushed. Ask the remote instead.
    remote_heads = {line.split("\t")[1]: line.split("\t")[0]
                    for line in run(["git", "ls-remote", "origin", "HEAD", f"refs/heads/{branch}"], path).splitlines()
                    if "\t" in line}
    candidates = [remote_heads.get(f"refs/heads/{branch}"), remote_heads.get("HEAD"), pr and pr.get("headRefOid")]
    on_remote = any(c and contains(path, c, head) for c in candidates)
    return {
        "head": head,
        "head_on_remote": on_remote,
        "exists": True,
        "branch": branch,
        "base": default,
        "upstream": upstream or None,
        "commits_ahead_of_base": int(ahead_base or 0),
        "unpushed_commits": int(unpushed or 0),
        "dirty_files": len(status),
        "untracked_files": sum(1 for s in status if s.startswith("??")),
        "pr": pr,
    }


def compose_projects():
    """Map compose project -> working_dir, status and container names."""
    fmt = '{{.Names}}\t{{.Label "com.docker.compose.project"}}\t{{.Label "com.docker.compose.project.working_dir"}}\t{{.State}}'
    projects, loose = {}, []
    for line in run(["docker", "ps", "-a", "--format", fmt]).splitlines():
        name, project, wd, state = (line.split("\t") + ["", "", ""])[:4]
        if not project:
            loose.append({"name": name, "state": state})
            continue
        p = projects.setdefault(project, {"project": project, "working_dir": wd, "containers": []})
        p["containers"].append({"name": name, "state": state})
    return projects, loose


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--stale-days", type=int, default=7)
    args = ap.parse_args()
    now = datetime.now(timezone.utc)

    sessions = []
    for state in ("active", "stopped"):
        listed = run(["ktrl", "session", "list", "--state", state])
        sessions += [x for x in (json.loads(listed)["sessions"] if listed else []) if x.get("kind") == "code"]
    listed = run(["ktrl", "terminal", "list"])
    terminals = json.loads(listed)["terminals"] if listed else []
    projects, loose = compose_projects()

    claimed_projects, claimed_transcript_dirs = set(), set()
    session_ids = set()
    out_sessions = []
    for s in sessions:
        path = s["path"]
        session_ids |= {s["id"], s["id"].split("/", 1)[-1]}
        ts = transcripts_for(path)
        claimed_transcript_dirs |= {str(pi_dir_for(path)), str(claude_dir_for(path))}
        act = last_activity(ts) or datetime.fromisoformat(s["updated_at"].replace("Z", "+00:00"))
        compose = [p for p in projects.values() if p["working_dir"] and p["working_dir"].startswith(path)]
        claimed_projects |= {p["project"] for p in compose}
        days = (now - act).days
        out_sessions.append({
            "id": s["id"], "name": s["name"], "slug": s["slug"], "repo": s["repo"],
            "remote": s["remote"], "path": path, "tags": s["tags"], "state": s["state"],
            # owned: ktrlr made the checkout, so delete removes it. An adopted
            # folder (--path) is never touched by recycle or delete.
            "owned": s.get("owned"),
            "last_activity": act.isoformat(), "idle_days": days, "stale": days >= args.stale_days,
            "terminals": [{"name": t["name"], "status": t.get("status")} for t in s.get("terminals", [])],
            "git": git_state(path), "transcripts": ts, "compose_projects": compose,
        })

    # Plain terminals (the Terminals space) are the person's own shells, not
    # orphans; only terminals labeled for a session that no longer exists are.
    orphan_terminals = sorted(
        ({"address": t["address"], "cwd": t.get("cwd"), "space": t["labels"].get("ktrlr.space")}
         for t in terminals
         if t["labels"].get("ktrlr.space", "terminals") not in ("terminals", "")
         and t["labels"]["ktrlr.space"] not in session_ids
         and t["labels"].get("ktrlr.session", t["labels"]["ktrlr.space"]) not in session_ids),
        key=lambda t: t["address"])

    orphan_projects = []
    for name, p in projects.items():
        if name in claimed_projects:
            continue
        wd = p["working_dir"]
        p["worktree_exists"] = bool(wd) and Path(wd).is_dir()
        p["session_checkout"] = any(wd.startswith(str(r)) for r in SESSION_ROOTS)
        orphan_projects.append(p)

    orphan_transcripts = []
    dirs = [d for pat in ("*hive-repos*", "*ktrlr-repos*") for root in (PI_SESSIONS, CLAUDE_PROJECTS) for d in root.glob(pat)]
    for d in dirs:
        if str(d) in claimed_transcript_dirs or ".bare" in d.name or "-bare-" in d.name:
            continue
        files = sorted(d.glob("*.jsonl"))
        if not files:
            continue
        orphan_transcripts.append({
            "dir": str(d), "files": [str(f) for f in files],
            "last_activity": last_activity(files).isoformat(),
            "bytes": sum(f.stat().st_size for f in files),
        })
    live_paths = {s["path"] for s in sessions}
    for cwd, files in CODEX.items():
        if any(cwd.startswith(str(r)) for r in SESSION_ROOTS) and cwd not in live_paths:
            orphan_transcripts.append({
                "dir": cwd + " (codex)", "files": sorted(files),
                "last_activity": last_activity(files).isoformat(),
                "bytes": sum(os.path.getsize(f) for f in files),
            })
    orphan_transcripts.sort(key=lambda o: o["last_activity"], reverse=True)

    print(json.dumps({
        "generated_at": now.isoformat(), "stale_days": args.stale_days,
        "sessions": sorted(out_sessions, key=lambda s: -s["idle_days"]),
        "orphans": {
            "terminals": orphan_terminals,
            "compose_projects": orphan_projects,
            "loose_containers": loose,
            "transcript_dirs": orphan_transcripts,
        },
    }, indent=2))


if __name__ == "__main__":
    main()
