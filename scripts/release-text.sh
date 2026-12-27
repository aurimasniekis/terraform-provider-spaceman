#!/usr/bin/env bash
# Usage: release-text.sh <tag> <notes file>. Checks that the published GitHub release of <tag> has a text; an empty one is
# replaced with the notes file, and the script fails when the release still has none.
set -euo pipefail

tag="$1"
notes="$2"

has_text() {
  local body
  if ! body="$(gh release view "$tag" --json body --jq .body)"; then
    echo "::error::could not read the release of $tag"
    exit 1
  fi
  [[ "$body" =~ [^[:space:]] ]]
}

if has_text; then
  exit 0
fi
echo "::warning::the release of $tag was published without its text; setting it from the CHANGELOG.md section"
gh release edit "$tag" --notes-file "$notes"
if ! has_text; then
  echo "::error::the release of $tag still has no text"
  exit 1
fi
