#!/usr/bin/env bash
# Post an empty APPROVE review pinned to a specific head commit, after checking
# that the repository is in this machine's scope and the head has not moved.
#
# Usage: approve.sh <owner/repo> <pr> <head-sha>
set -euo pipefail
here=$(dirname "$0")
repo=$1 n=$2 head=$3

policy=$("$here/scope.sh" --policy "$repo") || { echo "dev-reapprove: refusing to approve $repo#$n: outside this machine's scope" >&2; exit 2; }
[ "${policy%% *}" = auto ] || { echo "dev-reapprove: refusing to approve $repo#$n: policy is ${policy%% *}; hand it off for a full re-review" >&2; exit 2; }
current=$(gh api "repos/$repo/pulls/$n" -q .head.sha)
[ "$current" = "$head" ] || { echo "dev-reapprove: $repo#$n head moved to $current; re-check before approving" >&2; exit 1; }
gh api -X POST "repos/$repo/pulls/$n/reviews" -f commit_id="$head" -f event=APPROVE \
  -q '"\(.state) \(.commit_id[0:8]) \(.html_url)"'
