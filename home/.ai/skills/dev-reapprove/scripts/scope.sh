#!/usr/bin/env bash
# Resolve this machine's profile and the repositories it may act on.
#
# The profile comes from the machine-local mise stamp written by the dotfiles
# bootstrap (`~/.config/mise/miserc.toml`, `env = ["grafana"]` or
# `env = ["personal"]`). It is deliberately not overridable by an environment
# variable, so a prompt or another session cannot widen the scope.
#
# The allowlist is private, so it lives outside the (public) dotfiles repo, in
# the per-profile iCloud config folder (~/.config/machine links to it):
#   ~/Library/Mobile Documents/com~apple~CloudDocs/config/<profile>/dev-reapprove/scopes.txt
# It lists one repository glob per line, optionally followed by a policy (auto,
# the default, or review) and a note. See scopes.example.txt in this skill.
#
# Usage: scope.sh                   print "profile <name>" and the scope lines
#        scope.sh --check <o/r>     exit 0 if owner/repo is in scope, 1 if not
#        scope.sh --policy <o/r>    print "<policy> <note>" for an in-scope
#                                   repository; exit 1 if out of scope
# Exits 2, with a message, when the profile or its scope file is missing or
# ambiguous. Callers must stop in that case.
set -euo pipefail
skill=$(cd "$(dirname "$0")/.." && pwd)
icloud="$HOME/Library/Mobile Documents/com~apple~CloudDocs"
stamp="$HOME/.config/mise/miserc.toml"

fail() { echo "dev-reapprove: $*" >&2; exit 2; }

[ -f "$stamp" ] || fail "no machine profile: $stamp is missing (run the dotfiles bootstrap: MISE_ENV=grafana|personal mise run stamp)"
envs=$(sed -nE 's/^[[:space:]]*env[[:space:]]*=[[:space:]]*\[(.*)\].*/\1/p' "$stamp" | tr -d ' "' | tr ',' '\n' | grep -xE 'grafana|personal' || true)
count=$(printf '%s\n' "$envs" | grep -c . || true)
[ "$count" = 1 ] || fail "machine profile must be exactly one of grafana or personal; $stamp has: $(cat "$stamp")"
profile=$envs
[ -d "$icloud" ] || fail "iCloud Drive is not available at $icloud; the allowlist lives there"
scopes="$icloud/config/$profile/dev-reapprove/scopes.txt"
[ -f "$scopes" ] || fail "no allowlist for profile $profile: create $scopes (see $skill/scopes.example.txt)"
lines=$(grep -vE '^[[:space:]]*(#|$)' "$scopes" || true)
[ -n "$lines" ] || fail "scope file $scopes lists no repositories"

case ${1:-} in
  --check | --policy)
    target=$2
    while read -r glob policy note; do
      # shellcheck disable=SC2053
      if [[ $target == $glob ]]; then
        policy=${policy:-auto}
        case $policy in auto | review) ;; *) fail "unknown policy '$policy' for $glob in $scopes" ;; esac
        [ "$1" = --policy ] && echo "$policy $note"
        exit 0
      fi
    done <<<"$lines"
    exit 1 ;;
esac

echo "profile $profile"
echo "$lines"
