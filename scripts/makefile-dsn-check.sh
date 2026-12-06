#!/bin/sh
# Walks the Makefile's DSN rule: a DSN never appears in a command make prints, and an
# exported POSTGRES_DSN or MYSQL_DSN never reaches the Makefile. The suite drops tables, and
# a DSN can carry a password.
#
# Every target the help lists is dry-run with sentinel DSNs on the command line, and none
# may print them. Then both are set in the environment, and make must still read its own.
#
# Usage: scripts/makefile-dsn-check.sh [directory holding the Makefile]
set -eu

dir=${1:-.}
pg_sentinel='pg-dsn-sentinel-7c41'
my_sentinel='my-dsn-sentinel-7c41'
# The targets with a help line today. A walk that sees fewer read the help lines wrong.
min_targets=23

# A parent make passes its command-line variables, real DSNs included, through MAKEFLAGS.
unset MAKEFLAGS MFLAGS MAKELEVEL

targets=$(sed -n 's/^\([a-zA-Z0-9_-]*\):.*## .*/\1/p' "$dir/Makefile")
walked=0
for target in $targets; do
	if ! out=$(make -C "$dir" -n --no-print-directory "$target" \
		POSTGRES_DSN="$pg_sentinel" MYSQL_DSN="$my_sentinel" 2>&1); then
		echo "make -n $target failed:"
		printf '%s\n' "$out"
		exit 1
	fi
	if printf '%s\n' "$out" | grep -qE "$pg_sentinel|$my_sentinel"; then
		echo "make -n $target prints a DSN:"
		printf '%s\n' "$out" | grep -E "$pg_sentinel|$my_sentinel"
		exit 1
	fi
	walked=$((walked + 1))
done
if [ "$walked" -lt "$min_targets" ]; then
	echo "walked $walked targets, want at least $min_targets: the help lines were not read"
	exit 1
fi

# The probe target comes in on stdin rather than through --eval, which make 3.81 lacks.
origins=$(printf '%s\n' 'include Makefile' 'dsn-origin: ; @echo $(origin POSTGRES_DSN) $(origin MYSQL_DSN)' |
	env POSTGRES_DSN="$pg_sentinel" MYSQL_DSN="$my_sentinel" make -C "$dir" --no-print-directory -f - dsn-origin)
if [ "$origins" != "file file" ]; then
	echo "an exported POSTGRES_DSN or MYSQL_DSN reaches the Makefile (origin: $origins); assign both with :="
	exit 1
fi

echo "DSNs: $walked targets walked, none printed, none taken from the environment"
