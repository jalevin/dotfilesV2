#!/usr/bin/env bash
# Link this machine's private config from iCloud Drive.
#
# Private, machine-specific config lives in iCloud, one folder per profile:
#   iCloud Drive/config/<profile>/        -> ~/.config/machine
#   iCloud Drive/config/<profile>/hive/   -> ~/.config/hive
#   iCloud Drive/config/<profile>/ktrlr/<file> -> ~/.config/ktrlr/<file>
# Links point from the home directory into iCloud, never the other way: iCloud
# Drive does not reliably sync symlinks stored inside it.
#
# Whole-directory links, not per-file: Hive Desktop saves by
# temp-file-plus-rename, which replaces a per-file symlink with a real file and
# silently detaches it. A directory-level link is written through.
#
# Every failure path exits 0 on purpose: this runs inside [tasks.bootstrap],
# and a hard failure would abort the whole converge because iCloud had not
# finished syncing. It reports loudly and moves on; run it again later.
set -euo pipefail

ICLOUD="$HOME/Library/Mobile Documents/com~apple~CloudDocs"
ROOT="$ICLOUD/config"

if [ -z "${MISE_ENV:-}" ]; then
  echo "icloud-config-link: MISE_ENV is not set; run \`mise run stamp\` first" >&2
  exit 0
fi

# MISE_ENV may be a comma-separated list; take the first that has a folder.
env=""
for e in ${MISE_ENV//,/ }; do
  if [ -d "$ROOT/$e" ]; then env=$e; break; fi
done
if [ -z "$env" ]; then
  echo "icloud-config-link: no iCloud config folder for MISE_ENV=$MISE_ENV under $ROOT" >&2
  echo "  create it (or wait for iCloud to sync), then: mise run icloud-config-link" >&2
  exit 0
fi

link_dir() {
  local link=$1 target=$2 name
  name=${link/#$HOME/\~}
  if [ -L "$link" ]; then
    local current
    current=$(readlink "$link")
    if [ "$current" = "$target" ]; then echo "icloud-config-link: $name already -> $target"; return; fi
    ln -sfn "$target" "$link"
    echo "icloud-config-link: repointed $name -> $target (was $current)"
    return
  fi
  # A real directory here holds live config we must not clobber.
  if [ -e "$link" ]; then
    echo "icloud-config-link: $name exists and is not a symlink; refusing to replace it" >&2
    echo "  move it aside, then re-run:  mv \"$link\" \"$link.bak\"" >&2
    return
  fi
  mkdir -p "$(dirname "$link")"
  ln -s "$target" "$link"
  echo "icloud-config-link: linked $name -> $target"
}

# Ktrlr's home also holds its socket, telemetry and generated files, so only
# the config files are linked, one by one. Ktrlr and ktrl write these through
# the link rather than replacing it.
link_file() {
  local link=$1 target=$2 name
  name=${link/#$HOME/\~}
  if [ -L "$link" ] && [ "$(readlink "$link")" = "$target" ]; then
    echo "icloud-config-link: $name already -> $target"; return
  fi
  if [ -e "$link" ] && [ ! -L "$link" ]; then
    echo "icloud-config-link: $name exists and is not a symlink; refusing to replace it" >&2
    echo "  compare it with $target, move it aside, then re-run" >&2
    return
  fi
  mkdir -p "$(dirname "$link")"
  ln -sfn "$target" "$link"
  echo "icloud-config-link: linked $name -> $target"
}

link_dir "$HOME/.config/machine" "$ROOT/$env"

if [ -d "$ROOT/$env/ktrlr" ]; then
  for f in daemon.json settings.json keys.json AGENTS.local.md; do
    if [ -f "$ROOT/$env/ktrlr/$f" ]; then
      link_file "$HOME/.config/ktrlr/$f" "$ROOT/$env/ktrlr/$f"
    fi
  done
fi

if [ -d "$ROOT/$env/hive" ]; then
  link_dir "$HOME/.config/hive" "$ROOT/$env/hive"
elif [ -d "$ICLOUD/hive/$env" ]; then
  echo "icloud-config-link: hive config is still at the old iCloud location ($ICLOUD/hive/$env)" >&2
  echo "  leaving ~/.config/hive alone; move it with: APPLY=1 mise run icloud-config-migrate" >&2
else
  echo "icloud-config-link: no hive config in $ROOT/$env/hive; leaving ~/.config/hive alone" >&2
fi
