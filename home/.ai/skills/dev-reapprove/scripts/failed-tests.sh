#!/usr/bin/env bash
# Summarize failing GitHub Actions jobs: job name, URL, and the failing Go
# tests, panics, races and proxy/connection errors from the job log.
#
# Usage: failed-tests.sh <owner/repo> <pr>          failing checks on the PR head
#        failed-tests.sh <owner/repo> --job <job-id>  one job
# Output per job:
#   job <name> <url>
#     <failure signature lines>
set -uo pipefail
repo=$1

signatures() {
  # `gh run view --log-failed` can return another attempt's log without the
  # test output; the jobs API returns this job's log.
  gh api --allow-escape-sequences "repos/$repo/actions/jobs/$1/logs" 2>/dev/null |
    sed -E 's/^[^ ]*[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z //' |
    grep -E -- '--- FAIL|^panic:|^FAIL[[:space:]]|WARNING: DATA RACE|use of closed|test timed out|##\[error\]' |
    awk '!seen[$0]++' | head -25 | sed 's/^/  /'
}

if [ "${2:-}" = --job ]; then
  job=$3
  gh api "repos/$repo/actions/jobs/$job" -q '"job \(.name) \(.html_url) (\(.conclusion))"'
  signatures "$job"
  exit 0
fi

gh pr checks "$2" --repo "$repo" 2>/dev/null | awk -F'\t' '$2 == "fail" {print $1 "\t" $4}' |
while IFS=$'\t' read -r name url; do
  echo "job $name $url"
  job=$(echo "$url" | sed -nE 's#.*/job/([0-9]+).*#\1#p')
  if [ -z "$job" ]; then echo "  (not a GitHub Actions job; open the URL)"; continue; fi
  signatures "$job"
done
