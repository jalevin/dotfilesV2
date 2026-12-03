#!/usr/bin/env bash
# Print (and create) the per-repository state directory for dev-reapprove.
# Usage: state-dir.sh <owner/repo>
set -euo pipefail
dir="${DEV_REAPPROVE_STATE:-$HOME/.local/state/dev-reapprove}/${1/\//_}"
mkdir -p "$dir"
touch "$dir/deferred.txt" "$dir/skip.txt"
echo "$dir"
