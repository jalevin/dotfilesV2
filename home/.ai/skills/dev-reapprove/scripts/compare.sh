#!/usr/bin/env bash
# Compare a PR's own changes at the approved commit and at the current head, and
# summarize CI on the head. Run from a checkout of the repository.
#
# Usage: compare.sh <owner/repo> <pr> <approved-sha> <head-sha> [parent-pr]
#
# "Own changes" means the diff from the commit the branch was built on to the
# tip. For the head, that is its merge base with the default branch. For the
# approved commit, it is the newer of its merge base with the default branch
# and the newest commit of [parent-pr] it contains. Pass parent-pr when the PR
# was stacked on another PR at approval time, or the parent's changes will look
# like the PR's own.
#
# Set SHOW_INTERDIFF=1 to print, for each changed file, how its added and
# removed lines differ between the approved commit and the head ("<" approved
# only, ">" head only). Use it to map each difference to a recommendation.
#
# Output ends with two lines:
#   VERDICT identical|changed
#   CI green|pending|failing|blocked
# "blocked" means workflow runs on the head wait for a maintainer to approve
# them (typical for fork PRs). Those runs do not appear in `gh pr checks`.
# Exit status: 0 when identical and green, 1 otherwise.
set -uo pipefail

repo=$1 n=$2 old=$3 new=$4 parent=${5:-}
"$(dirname "$0")/scope.sh" --check "$repo" || { echo "dev-reapprove: $repo is outside this machine's scope" >&2; exit 2; }
url="https://github.com/$repo.git"
default=$(gh api "repos/$repo" -q .default_branch)

fetch() {
  # Prefer the configured remote; fall back to anonymous HTTPS (public repos)
  # with the global config disabled, which avoids insteadOf rewrites to SSH
  # when the SSH agent cannot sign.
  git fetch -q origin "$@" 2>/dev/null ||
    GIT_CONFIG_GLOBAL=/dev/null git fetch -q "$url" "$@"
}
fetch "+refs/heads/$default:refs/remotes/origin/$default" "+refs/pull/$n/head:refs/remotes/pr/$n"
git cat-file -e "$old^{commit}" 2>/dev/null || fetch "$old"
main=$(git rev-parse "refs/remotes/origin/$default")

old_base=$(git merge-base "$old" "$main")
if [ -n "$parent" ]; then
  for c in $(gh api "repos/$repo/pulls/$parent/commits" --paginate -q '.[].sha' 2>/dev/null | awk '{a[NR]=$0} END {for (i = NR; i > 0; i--) print a[i]}'); do
    git cat-file -e "$c^{commit}" 2>/dev/null || fetch "$c" 2>/dev/null || continue
    if git merge-base --is-ancestor "$c" "$old"; then
      git merge-base --is-ancestor "$old_base" "$c" && old_base=$c
      break
    fi
  done
fi
new_base=$(git merge-base "$new" "$main")

echo "approved: ${old:0:8} on ${old_base:0:8}: $(git diff --shortstat "$old_base" "$old")"
echo "head:     ${new:0:8} on ${new_base:0:8}: $(git diff --shortstat "$new_base" "$new")"

changed=0
old_files=$(git diff --name-only "$old_base" "$old" | sort)
new_files=$(git diff --name-only "$new_base" "$new" | sort)
if [ "$old_files" != "$new_files" ]; then
  echo "file set differs (< approved, > head):"
  diff <(echo "$old_files") <(echo "$new_files") | grep -E '^[<>]'
  changed=1
fi
# Compare only added and removed lines so moved hunks and new blob hashes from
# the rebase do not count as changes.
for f in $new_files; do
  a=$(git diff "$old_base" "$old" -- "$f" | grep -E '^[+-]' | grep -vE '^(\+\+\+|---) ')
  b=$(git diff "$new_base" "$new" -- "$f" | grep -E '^[+-]' | grep -vE '^(\+\+\+|---) ')
  if [ "$a" != "$b" ]; then
    echo "changed: $f"; changed=1
    if [ "${SHOW_INTERDIFF:-}" = 1 ]; then
      diff <(echo "$a") <(echo "$b") | grep -E '^[<>]' | sed 's/^/    /'
    fi
  fi
done
echo "commits on head not in approved commit:"
git log --oneline "$old..$new" --not "$main" | sed 's/^/  /'

checks=$(gh pr checks "$n" --repo "$repo" 2>/dev/null | awk -F'\t' '{print $2}')
echo "checks: $(echo "$checks" | sort | uniq -c | tr -s ' \n' ' ')"
blocked_runs=$(gh api "repos/$repo/actions/runs?head_sha=$new&per_page=100" 2>/dev/null \
  -q '[.workflow_runs[] | select(.conclusion == "action_required")] | length')
[ "${blocked_runs:-0}" -gt 0 ] && echo "workflow runs awaiting maintainer approval: $blocked_runs"
if echo "$checks" | grep -qx fail; then ci=failing
elif [ "${blocked_runs:-0}" -gt 0 ]; then ci=blocked
elif echo "$checks" | grep -qvxE 'pass|skipping'; then ci=pending
else ci=green; fi

if [ $changed = 0 ]; then echo "VERDICT identical"; else echo "VERDICT changed"; fi
echo "CI $ci"
[ $changed = 0 ] && [ $ci = green ]
