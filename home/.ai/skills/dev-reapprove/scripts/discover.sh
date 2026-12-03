#!/usr/bin/env bash
# List open, non-draft PRs to check, as "owner/repo#number", from two sources:
#   1. GitHub search for open PRs the current gh user has reviewed.
#   2. The watch list (watch.txt in the global state directory), where PRs that
#      other sessions ask this one to monitor are recorded.
# Only PRs in this machine's scope (scope.sh) are printed. Out-of-scope entries
# are reported on stderr and never printed.
#
# Usage: discover.sh
set -euo pipefail
here=$(dirname "$0")
"$here/scope.sh" >/dev/null # stop here if the profile is missing or ambiguous
watch="${DEV_REAPPROVE_STATE:-$HOME/.local/state/dev-reapprove}/watch.txt"
mkdir -p "$(dirname "$watch")"; touch "$watch"

{
  gh search prs --reviewed-by=@me --state=open --limit 300 \
    --json repository,number,isDraft 2>/dev/null \
    -q '.[] | select(.isDraft | not) | "\(.repository.nameWithOwner)#\(.number)"'
  grep -oE '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[0-9]+' "$watch" || true
} | sort -u | while read -r item; do
  repo=${item%#*}
  if "$here/scope.sh" --check "$repo"; then
    echo "$item"
  else
    echo "out of scope, skipped: $item" >&2
  fi
done
