#!/usr/bin/env bash
# Fails when .coverage-floor is lower than at the given base commit or ref. The
# floor rises with the coverage and is never lowered; CI runs this against the
# push's previous commit or the pull request's base.
#
# Usage (from the repository root): coverage-floor-not-lowered.sh <base-sha-or-ref>
set -euo pipefail

base="${1:-}"
if [ -z "$base" ] || [ "$base" = "0000000000000000000000000000000000000000" ]; then
	echo "coverage-floor: no base commit, nothing to compare"
	exit 0
fi

git fetch --quiet --depth=1 origin "$base"
# ls-tree prints nothing for a missing path and fails on a real error, so an error can no
# longer pass as "the base has no floor".
listing=$(git ls-tree --name-only FETCH_HEAD -- .coverage-floor)
if [ -z "$listing" ]; then
	echo "coverage-floor: the base has no floor file, nothing to compare"
	exit 0
fi
old=$(git show FETCH_HEAD:.coverage-floor)
new=$(cat .coverage-floor)
for v in "$old" "$new"; do
	if ! [[ "$v" =~ ^[0-9]+(\.[0-9]+)?$ ]]; then
		echo "coverage-floor: not a number: '$v'" >&2
		exit 2
	fi
done
if awk -v o="$old" -v n="$new" 'BEGIN { exit !(n + 0 >= o + 0) }'; then
	echo "coverage-floor: ${new} (base ${old}): ok"
else
	echo "coverage-floor: lowered from ${old} to ${new}; the floor is never lowered" >&2
	exit 1
fi
