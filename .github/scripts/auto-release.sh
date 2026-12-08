#!/usr/bin/env bash
# Cut the next vX.Y.Z release from the commits since the last tag.
#
# Version: continues from the highest existing semver tag, prefixed ones
# included (v1.2.3, tool-v1.2.3). Bump: breaking (type!: or BREAKING CHANGE)
# -> major (minor before 1.0), feat -> minor, anything else -> patch.
# No commits since the last tag -> no release.
#
# Env: BUMP=auto|patch|minor|major (default auto), DRY_RUN=1 to only print.
# Needs GH_TOKEN with contents: write unless DRY_RUN=1.
set -euo pipefail

BUMP="${BUMP:-auto}"
semver='^(.*-)?v?([0-9]+)\.([0-9]+)\.([0-9]+)$'

last_tag=""
last_ver="0.0.0"
while read -r t; do
  [[ "$t" =~ $semver ]] || continue
  v="${BASH_REMATCH[2]}.${BASH_REMATCH[3]}.${BASH_REMATCH[4]}"
  if [ -z "$last_tag" ] || [ "$(printf '%s\n%s\n' "$last_ver" "$v" | sort -V | tail -1)" = "$v" ]; then
    last_tag="$t"; last_ver="$v"
  fi
done < <(git tag --list)

range="HEAD"; [ -n "$last_tag" ] && range="${last_tag}..HEAD"
# Release-bot commits are not changes.
log="$(git log --no-merges --format='%H%x09%s' "$range" | grep -v -E $'\t''chore(\(.*\))?: release' || true)"
if [ -z "$log" ]; then
  echo "No commits since ${last_tag:-the start}; nothing to release."
  exit 0
fi

IFS=. read -r major minor patch <<<"$last_ver"
kind="$BUMP"
if [ "$kind" = auto ]; then
  kind=patch
  if git log --no-merges --format='%B' "$range" | grep -q -E '^BREAKING[ -]CHANGE' \
     || cut -f2 <<<"$log" | grep -q -E '^[a-z]+(\([^)]*\))?!:'; then
    kind=major
  elif cut -f2 <<<"$log" | grep -q -E '^feat(\([^)]*\))?:'; then
    kind=minor
  fi
fi
[ "$kind" = major ] && [ "$major" = 0 ] && kind=minor
if [ -z "$last_tag" ]; then
  next="0.1.0"
else
  case "$kind" in
    major) next="$((major + 1)).0.0" ;;
    minor) next="${major}.$((minor + 1)).0" ;;
    patch) next="${major}.${minor}.$((patch + 1))" ;;
    *) echo "BUMP must be auto, patch, minor or major" >&2; exit 2 ;;
  esac
fi
tag="v${next}"

breaking="" feats="" fixes="" other=""
while IFS=$'\t' read -r sha subj; do
  line="- ${subj} (${sha:0:7})"$'\n'
  if [[ "$subj" =~ ^[a-z]+(\([^\)]*\))?!: ]]; then breaking+="$line"
  elif [[ "$subj" =~ ^feat(\([^\)]*\))?: ]]; then feats+="$line"
  elif [[ "$subj" =~ ^(fix|perf)(\([^\)]*\))?: ]]; then fixes+="$line"
  else other+="$line"; fi
done <<<"$log"

section() { # title, lines; keeps a long first release readable
  [ -n "$2" ] || return 0
  local n; n="$(printf '%s' "$2" | wc -l)"
  printf '### %s\n\n' "$1"
  printf '%s' "$2" | head -40
  [ "$n" -gt 40 ] && printf -- '- …and %s more\n' "$((n - 40))"
  printf '\n'
}
notes="$(mktemp)"
{
  section "Breaking changes" "$breaking"
  section "Features" "$feats"
  section "Fixes" "$fixes"
  section "Other changes" "$other"
  if [ -n "$last_tag" ] && [ -n "${GITHUB_REPOSITORY:-}" ]; then
    echo "**Full changelog:** https://github.com/${GITHUB_REPOSITORY}/compare/${last_tag}...${tag}"
  fi
} >"$notes"

echo "Last: ${last_tag:-none} -> next: ${tag} (${kind}, $(wc -l <<<"$log") commits)"
if [ "${DRY_RUN:-0}" = 1 ]; then cat "$notes"; exit 0; fi

gh release create "$tag" --target "$(git rev-parse HEAD)" --title "$tag" --notes-file "$notes"
if [ -n "${GITHUB_OUTPUT:-}" ]; then echo "tag=${tag}" >>"$GITHUB_OUTPUT"; fi
echo "Released ${tag}"
