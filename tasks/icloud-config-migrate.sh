#!/usr/bin/env bash
# One-time move of hive's iCloud config from the old layout to the new one:
#   iCloud Drive/hive/<profile>/  ->  iCloud Drive/config/<profile>/hive/
#
# Dry run by default; APPLY=1 makes changes. Safe to run on both machines:
#   - The first machine moves the folders. iCloud syncs the move as a move, so
#     the second machine finds them already in place.
#   - Each machine rewrites the old absolute paths in its own local app state
#     (Codex trust entries, ~/.claude.json projects) and relinks ~/.config/hive.
#
# Refuses to move while Hive Desktop runs or any process has its working
# directory under the old folder: those processes would keep writing to paths
# that no longer exist. Hive's own databases also record absolute paths
# (session working directories, flow files). They are reported, not edited;
# sessions rooted in an old workspace path may need to be recreated in Hive.
set -euo pipefail

APPLY="${APPLY:-}"
ICLOUD="$HOME/Library/Mobile Documents/com~apple~CloudDocs"
OLD="$ICLOUD/hive"
ROOT="$ICLOUD/config"
stamp=$(date +%Y%m%d-%H%M%S)
# Backups stay outside iCloud, so they neither sync nor get rescanned.
backups="$HOME/.local/state/icloud-config-migrate/$stamp"

run() { if [ -n "$APPLY" ]; then "$@"; else printf '  would run:'; printf ' %q' "$@"; echo; fi; }

# 1. Folder moves (only where the old folder still exists).
moves=()
for env in grafana personal; do
  if [ -d "$OLD/$env" ]; then
    if [ -e "$ROOT/$env/hive" ]; then
      echo "icloud-config-migrate: both $OLD/$env and $ROOT/$env/hive exist; resolve by hand" >&2
      exit 1
    fi
    moves+=("$env")
  fi
done

if [ ${#moves[@]} -gt 0 ]; then
  blockers=0
  if pgrep -x hive-desktop >/dev/null; then
    echo "icloud-config-migrate: Hive Desktop is running; quit it first" >&2
    blockers=1
  fi
  busy=$(lsof -d cwd 2>/dev/null | awk -v dir="$OLD/" 'index($0, dir) {print $2}' | sort -u)
  if [ -n "$busy" ]; then
    echo "icloud-config-migrate: these processes have a working directory under $OLD:" >&2
    for pid in $busy; do printf '  %s %s\n' "$pid" "$(ps -o args= -p "$pid" | cut -c1-100)" >&2; done
    echo "  stop them (Hive agent sessions: tmux kill-session -t agentws-...), then re-run" >&2
    blockers=1
  fi
  if [ $blockers = 1 ]; then
    [ -z "$APPLY" ] || exit 1
    echo "(dry run continues; APPLY=1 will refuse until these are stopped)" >&2
  fi
  for env in "${moves[@]}"; do
    echo "move $OLD/$env -> $ROOT/$env/hive"
    run mkdir -p "$ROOT/$env"
    run mv "$OLD/$env" "$ROOT/$env/hive"
  done
  # Remove the old parent once only Finder metadata is left.
  if [ -n "$APPLY" ] && [ -z "$(find "$OLD" -mindepth 1 ! -name .DS_Store -print -quit 2>/dev/null)" ]; then
    rm -rf "$OLD"; echo "removed empty $OLD"
  fi
else
  echo "icloud-config-migrate: hive folders already in $ROOT/<profile>/hive"
fi

# 2. Absolute paths that point into the old layout.
rewrite() {
  local file=$1
  [ -f "$file" ] || return 0
  grep -qF "$OLD/" "$file" || return 0
  local n
  n=$(grep -oF "$OLD/" "$file" | wc -l | tr -d ' ')
  echo "rewrite $n old path(s) in ${file/#$HOME/\~}"
  [ -n "$APPLY" ] || return 0
  local backup="$backups/${file#"$HOME"/}"
  mkdir -p "$(dirname "$backup")"
  cp -p "$file" "$backup"
  OLD="$OLD" ROOT="$ROOT" python3 - "$file" <<'PY'
import os, re, sys
path = sys.argv[1]
old, root = os.environ["OLD"], os.environ["ROOT"]
text = open(path).read()
# .../hive/<profile>/rest -> .../config/<profile>/hive/rest
text = re.sub(re.escape(old) + r"/(grafana|personal)(?=/|\"|'|\]|\s|$)",
              lambda m: f"{root}/{m.group(1)}/hive", text)
open(path, "w").write(text)
PY
}

# Local app state on this machine.
rewrite "$HOME/.codex/config.toml"
rewrite "$HOME/.claude.json"
# Files inside the synced config that hardcode their own absolute path (for
# example a flow's script command). Rewriting is idempotent, so the second
# machine finds nothing left to change.
for dir in "$ROOT" "$OLD"; do
  [ -d "$dir" ] || continue
  while IFS= read -r -d '' f; do rewrite "$f"; done < <(grep -rlIF --null "$OLD/" "$dir" 2>/dev/null || true)
done

# 3. Report, do not edit, Hive's databases.
for db in "$HOME/.local/share/hive/hive.db" "$HOME/.local/share/hive/desktop/desktop-pipeline.db"; do
  [ -f "$db" ] || continue
  n=$(LC_ALL=C grep -a -oF "$OLD/" "$db" 2>/dev/null | wc -l | tr -d ' ')
  [ "$n" = 0 ] || echo "note: ${db/#$HOME/\~} still records $n old path(s); recreate affected Hive sessions if they fail to open"
done

# 4. Relink.
if [ -n "$APPLY" ]; then
  [ -d "$backups" ] && echo "backups of rewritten files: ${backups/#$HOME/\~}"
  bash "$(dirname "$0")/icloud-config-link.sh"
else
  echo "dry run; re-run with APPLY=1 to make these changes"
fi
