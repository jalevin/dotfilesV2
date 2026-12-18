#!/usr/bin/env python3
"""Preserve a worktree's unmerged work into a graveyard entry.

Builds the entry in a temp staging folder, runs gitleaks over it and over the
commits being bundled, and moves it into the graveyard only when both scans
are clean. On findings it prints the report path and leaves the staging
folder for review, exiting 2. Never prints secret values.

Entry layout (the agent writes record.md into it afterwards):
  code/git.json            branch, base, HEAD, remote, PR
  code/branch.bundle       commits base..HEAD (restore: git fetch <bundle> <branch>)
  code/uncommitted.patch   tracked changes vs HEAD, binary-safe
  code/untracked/...       untracked, non-ignored files, minus secret-looking names
  docs/...                 copies of the --doc files (path under .hive/ kept)
  data/...                 copies of the --data files or folders (by name)

Usage: preserve.py --path WORKTREE --dest ENTRY_DIR [--doc P ...] [--data P ...]
                   [--exclude GLOB ...] [--pr JSON]

--exclude drops untracked paths matching a glob (e.g. '.mise/*', 'mise.lock').
--local marks an entry that stays on this machine (internal data under
~/graveyard-local). Findings don't block; they are summarized by rule and
file, without values, in SCAN.md inside the entry.
"""

import argparse
import fnmatch
import json
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

GITLEAKS = ["mise", "exec", "gitleaks@8.30.1", "--", "gitleaks"]
SECRET_NAMES = [".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "id_rsa*", "id_ed25519*",
                "credentials*", "*.kubeconfig", "kubeconfig", ".npmrc", ".netrc", "*.tfstate*",
                "service-account*.json", "*-sa.json", ".pypirc"]


def git(path, *args, check=True):
    r = subprocess.run(["git", *args], cwd=path, capture_output=True)
    if check and r.returncode != 0:
        sys.exit(f"git {' '.join(args)} failed: {r.stderr.decode().strip()}")
    return r.stdout


def looks_secret(rel):
    name = Path(rel).name
    return any(fnmatch.fnmatch(name, pat) for pat in SECRET_NAMES)


def scan(cmd, report):
    r = subprocess.run(GITLEAKS + cmd + ["--no-banner", "--redact", "--exit-code", "3",
                                         "--report-format", "json", "--report-path", str(report)],
                       capture_output=True, text=True)
    if r.returncode not in (0, 3):
        sys.exit(f"gitleaks failed to run: {r.stderr.strip()[-500:]}")
    return r.returncode == 0


def summarize_findings(stage):
    """Write SCAN.md: finding counts by rule and top-level path, no values."""
    counts = {}
    for report in stage.glob("gitleaks-*.json"):
        for f in json.loads(report.read_text() or "[]"):
            rel = Path(f["File"]).resolve()
            try:
                rel = rel.relative_to(stage.resolve())
            except ValueError:
                pass
            where = "/".join(Path(rel).parts[:3]) if report.name.endswith("files.json") else f"commit {f.get('Commit', '')[:8]}"
            counts[(f["RuleID"], where)] = counts.get((f["RuleID"], where), 0) + 1
    lines = ["# Secret scan (gitleaks, redacted)\n",
             "This entry stays on this machine, so findings were recorded, not blocking.",
             "Review before moving or sharing any of it.\n",
             "| count | rule | where |", "|---:|---|---|"]
    lines += [f"| {n} | {rule} | {where} |" for (rule, where), n in sorted(counts.items(), key=lambda kv: -kv[1])]
    (stage / "SCAN.md").write_text("\n".join(lines) + "\n" if counts else "# Secret scan\n\nNo findings.\n")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--path", required=True)
    ap.add_argument("--dest", required=True)
    ap.add_argument("--doc", action="append", default=[])
    ap.add_argument("--data", action="append", default=[])
    ap.add_argument("--exclude", action="append", default=[])
    ap.add_argument("--local", action="store_true")
    ap.add_argument("--pr", default="null", help="PR JSON from the inventory, recorded in git.json")
    a = ap.parse_args()

    wt, dest = Path(a.path), Path(a.dest)
    if dest.exists():
        sys.exit(f"{dest} already exists; pick another entry name")
    stage = Path(tempfile.mkdtemp(prefix="graveyard-"))
    code = stage / "code"
    code.mkdir()
    skipped = []

    if wt.is_dir():
        branch = git(wt, "branch", "--show-current").decode().strip()
        base_ref = git(wt, "symbolic-ref", "--short", "refs/remotes/origin/HEAD", check=False).decode().strip() or "origin/main"
        base = git(wt, "merge-base", base_ref, "HEAD").decode().strip()
        head = git(wt, "rev-parse", "HEAD").decode().strip()
        ahead = int(git(wt, "rev-list", "--count", f"{base}..HEAD").decode().strip())
        (code / "git.json").write_text(json.dumps({
            "branch": branch, "base_ref": base_ref, "base_sha": base, "head_sha": head,
            "commits_ahead": ahead,
            "remote": git(wt, "remote", "get-url", "origin", check=False).decode().strip(),
            "pr": json.loads(a.pr),
        }, indent=2))

        if ahead:
            if not scan(["git", "--log-opts", f"{base}..HEAD", str(wt)], stage / "gitleaks-commits.json") and not a.local:
                print(f"SECRETS FOUND in commits {base[:8]}..HEAD. Report: {stage / 'gitleaks-commits.json'}")
                sys.exit(2)
            ref = branch or "HEAD"
            git(wt, "bundle", "create", str(code / "branch.bundle"), ref, f"^{base}")

        diff = git(wt, "diff", "HEAD", "--binary")
        if diff:
            (code / "uncommitted.patch").write_bytes(diff)

        for rel in git(wt, "ls-files", "--others", "--exclude-standard", "-z").decode().split("\0"):
            if not rel:
                continue
            if any(fnmatch.fnmatch(rel, pat) for pat in a.exclude):
                continue
            if looks_secret(rel):
                skipped.append(rel)
                continue
            src, dst = wt / rel, code / "untracked" / rel
            if src.is_file() and src.stat().st_size < 20_000_000:
                dst.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(src, dst)
            else:
                skipped.append(rel)

    for doc in a.doc:
        src = Path(doc).resolve()
        if not src.exists():
            skipped.append(doc)
            continue
        # Keep the path under .hive/ (plans/x.md, research/y/...) so docs stay grouped.
        parts = Path(doc).parts
        rel = Path(*parts[parts.index(".hive") + 1:]) if ".hive" in parts else Path(src.name)
        dst = stage / "docs" / rel
        dst.parent.mkdir(parents=True, exist_ok=True)
        (shutil.copytree if src.is_dir() else shutil.copy2)(src, dst)

    for item in a.data:
        src = Path(item).expanduser().resolve()
        if not src.exists():
            skipped.append(item)
            continue
        dst = stage / "data" / src.name
        dst.parent.mkdir(parents=True, exist_ok=True)
        (shutil.copytree if src.is_dir() else shutil.copy2)(src, dst)

    clean = scan(["dir", str(stage)], stage / "gitleaks-files.json")
    if a.local:
        summarize_findings(stage)
    elif not clean:
        print(f"SECRETS FOUND in staged files. Report: {stage / 'gitleaks-files.json'}  Staging: {stage}")
        sys.exit(2)
    for r in stage.glob("gitleaks-*.json"):
        r.unlink()

    dest.parent.mkdir(parents=True, exist_ok=True)
    shutil.move(str(stage), str(dest))
    print(json.dumps({"entry": str(dest), "skipped": skipped,
                      "files": sorted(str(p.relative_to(dest)) for p in dest.rglob("*") if p.is_file())}, indent=2))


if __name__ == "__main__":
    main()
