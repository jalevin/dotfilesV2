#!/usr/bin/env bash
# Find PRs whose latest review by the current gh user (an approval or a change
# request, including ones GitHub dismissed after a push) is on a commit that is
# no longer the head.
#
# Usage: sweep.sh              PRs from discover.sh (search + watch list)
#        sweep.sh owner/repo   every open PR in one repository
# Either way, only repositories in this machine's scope are checked.
# Output (one line per candidate):
#   <owner/repo> <pr> <reviewed-sha> <head-sha> <base-ref> <approved|changes_requested> <auto|review>
#
# PRs listed in the repository's state directory are skipped:
#   deferred.txt  "<pr> <reviewed-sha>"  handed off for a real re-review; skipped
#                                        until the user reviews a newer commit.
#   skip.txt      "<pr> <head-sha>"      judged not eligible at this head;
#                                        skipped until the head moves.
set -euo pipefail
here=$(dirname "$0")
me=$(gh api user -q .login)

if [ -n "${1:-}" ]; then
  "$here/scope.sh" --check "$1" || { echo "dev-reapprove: $1 is outside this machine's scope" >&2; exit 2; }
  items=$(gh api "repos/$1/pulls?state=open&per_page=100" --paginate -q ".[] | \"$1#\(.number)\"" 2>/dev/null)
else
  items=$("$here/discover.sh")
fi

for item in $items; do
  repo=${item%#*} n=${item#*#}
  info=$(gh api "repos/$repo/pulls/$n" -q 'select(.state == "open" and .draft == false) | "\(.head.sha) \(.base.ref)"' 2>/dev/null || true)
  [ -n "$info" ] || continue
  read -r head base <<<"$info"
  last=$(gh api "repos/$repo/pulls/$n/reviews" --paginate 2>/dev/null \
    -q "[.[] | select(.user.login == \"$me\" and (.state == \"APPROVED\" or .state == \"DISMISSED\" or .state == \"CHANGES_REQUESTED\"))] | last | select(. != null) | \"\(.id) \(.state) \(.commit_id)\"" || true)
  [ -n "$last" ] || continue
  read -r id rstate sha <<<"$last"
  [ "$sha" = "$head" ] && continue
  case $rstate in
    APPROVED) kind=approved ;;
    CHANGES_REQUESTED) kind=changes_requested ;;
    DISMISSED)
      # The reviews API reports only DISMISSED; the timeline keeps the original state.
      kind=$(gh api "repos/$repo/issues/$n/timeline" --paginate 2>/dev/null \
        -q ".[] | select(.event == \"review_dismissed\" and .dismissed_review.review_id == $id) | .dismissed_review.state" | tail -1)
      [ "$kind" = approved ] || [ "$kind" = changes_requested ] || continue ;;
  esac
  state=$("$here/state-dir.sh" "$repo")
  grep -qx "$n $sha" "$state/deferred.txt" 2>/dev/null && continue
  grep -qx "$n $head" "$state/skip.txt" 2>/dev/null && continue
  policy=$("$here/scope.sh" --policy "$repo")
  echo "$repo $n $sha $head $base $kind ${policy%% *}"
done
