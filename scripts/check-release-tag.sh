#!/bin/bash
# Fails unless a release may be made from <tag>, which is checked out: the tag
# is vX.Y.Z or vX.Y.Z-<pre-release>, and its commit is on main.
#
#   scripts/check-release-tag.sh <tag>
set -euo pipefail

tag=${1:-}
number='(0|[1-9][0-9]*)'
if ! [[ $tag =~ ^v$number\.$number\.$number(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$ ]]; then
  echo "error: \"$tag\" is not a version tag: it must look like v1.2.3 or v1.2.3-rc.1" >&2
  exit 1
fi
if ! git merge-base --is-ancestor HEAD origin/main; then
  echo "error: the commit of $tag is not on main" >&2
  exit 1
fi
