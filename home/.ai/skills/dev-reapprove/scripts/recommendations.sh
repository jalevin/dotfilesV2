#!/usr/bin/env bash
# Print the current gh user's review recommendations on a PR: review summary
# bodies and inline comments (including ```suggestion blocks), with the commit,
# file and line each one was made against. Replies in threads the user started
# are included, because they often refine a recommendation.
#
# Usage: recommendations.sh <owner/repo> <pr>
set -euo pipefail
repo=$1 n=$2
me=$(gh api user -q .login)

echo "## Review bodies"
gh api "repos/$repo/pulls/$n/reviews" --paginate 2>/dev/null -q \
  ".[] | select(.user.login == \"$me\" and (.body // \"\") != \"\") |
   \"### review \(.id) \(.state) @\(.commit_id[0:8]) \(.submitted_at)\n\(.body)\n\""

echo "## Inline comments"
gh api "repos/$repo/pulls/$n/comments" --paginate 2>/dev/null -q \
  ".[] | select(.user.login == \"$me\") |
   \"### comment \(.id) @\(.original_commit_id[0:8]) \(.path):\(.original_start_line // .original_line // \"?\")-\(.original_line // \"?\")\(if .in_reply_to_id then \" (reply to \(.in_reply_to_id))\" else \"\" end)\n\(.body)\n\""
