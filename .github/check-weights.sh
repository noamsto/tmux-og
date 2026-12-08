#!/usr/bin/env bash
# Print per-check build durations as JSON {system: {attr: seconds}}, the lower
# median over the given CI runs that built it. Reads each run's
# aarch64-darwin / x86_64-linux job logs and parses the `✔ attr (1m29s)`
# group lines nix-fast-build prints.
# Rerun: .github/check-weights.sh RUN_ID... > .github/check-weights.json
# The CI shard planner .github/shard-checks.sh consumes the output.
set -euo pipefail

# stdin: one job log. stdout: `attr<TAB>seconds` per result line (0 for a
# substituted check); nothing for a log with no result lines (gate job).
parse_log() {
	sed 's/\x1b\[[0-9;]*[a-zA-Z]//g' |
		{ grep -oE '\[group\](✔|✘) +[^ ]+ \(([0-9]+m)?[0-9]+s\)' || true; } |
		awk '{
			t = $3
			gsub(/[()s]/, "", t)
			m = 0
			if (index(t, "m")) {
				split(t, p, "m")
				m = p[1]
				t = p[2]
			}
			printf "%s\t%d\n", $2, m * 60 + t
		}'
}

[ "$#" -gt 0 ] || {
	echo "usage: ${0##*/} RUN_ID..." >&2
	exit 2
}

repo=$(gh repo view --json nameWithOwner -q .nameWithOwner)

tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
for id in "$@"; do
	gh api "repos/$repo/actions/runs/$id/jobs" --paginate \
		--jq '.jobs[] | select(.conclusion != "skipped" and .conclusion != "cancelled") | [.id, .name] | @tsv' |
		while IFS=$'\t' read -r jid name; do
			case $name in
			*aarch64-darwin*) system=aarch64-darwin ;;
			*x86_64-linux*) system=x86_64-linux ;;
			*) continue ;;
			esac
			gh api --allow-escape-sequences "repos/$repo/actions/jobs/$jid/logs" |
				parse_log |
				awk -v s="$system" '{ print s "\t" $0 }'
		done
done >"$tmp"

# A 0s line is a substituted check, not a build: it would drag the median to 0.
jq -Rn '
	[inputs | select(length > 0) | split("\t") | {system: .[0], attr: .[1], secs: (.[2] | tonumber)}]
	| map(select(.secs > 0))
	| group_by(.system)
	| map({
		key: .[0].system,
		value: (
			group_by(.attr)
			| map({
				key: .[0].attr,
				value: (map(.secs) | sort | .[(length - 1) / 2 | floor])
			})
			| from_entries
		)
	})
	| from_entries
' <"$tmp"
