#!/usr/bin/env bash
# Print the Nix expression nix-fast-build takes as --select for one build
# shard: the shard's slice of checks.<system> plus the pkg-* package targets.
# Targets are balanced by longest-processing-time over the seconds in
# check-weights.json; a check without a weight counts as the system's median.
# The pkg-* targets are pinned to shard 1, which owns the package push, and
# shard 1 starts at 90s for its `nix flake check --no-build`. Every shard
# computes the same partition, so the shards' union is the whole target set.
# Per-shard loads and members go to stderr.
set -euo pipefail

usage() {
	echo "usage: $0 SYSTEM SHARD COUNT (1 <= SHARD <= COUNT)" >&2
	exit 2
}

[ "$#" -eq 3 ] || usage
system=$1
shard=$2
count=$3
[[ $system =~ ^[a-z0-9_]+-[a-z0-9_]+$ ]] || usage
[[ $shard =~ ^[0-9]+$ && $count =~ ^[0-9]+$ ]] || usage
((shard >= 1 && shard <= count)) || usage

weights="$(dirname "${BASH_SOURCE[0]}")/check-weights.json"
names=$(nix eval --json ".#checks.$system" --apply builtins.attrNames --accept-flake-config)

# Single quotes: the Nix `${n}` below must not be expanded by bash.
out=$(jq -n -r \
	--argjson names "$names" \
	--slurpfile w "$weights" \
	--arg sys "$system" \
	--argjson count "$count" \
	--argjson shard "$shard" '
	($names + ["pkg-default", "pkg-go-tools", "pkg-tmux-remux"]) as $targets
	| if ($targets | all(test("\\A[A-Za-z0-9_-]+\\z"))) then . else error("unsafe target name") end
	| ($w[0][$sys] // {}) as $ws
	| ($ws | [.[]] | sort) as $vals
	| (if ($vals | length) == 0 then 1 else $vals[($vals | length - 1) / 2 | floor] end) as $median
	| ($targets | map(select(startswith("pkg-")))) as $pkgs
	| ($targets - $pkgs | sort_by([-($ws[.] // $median), .])) as $rest
	| (reduce $rest[] as $n (
		{load: ([90] + [range(1; $count) | 0]), list: [range(0; $count)] | map([])};
		(.load | index(min)) as $i
		| .load[$i] += ($ws[$n] // $median)
		| .list[$i] += [$n]
	  ) | .list[0] = $pkgs + .list[0]) as $res
	| ($res.list | add | sort) as $union
	| if $union == ($targets | sort) and ($res.list | map(length) | add) == ($targets | length)
	  then . else error("partition does not cover the target set") end
	| ($res.list[$shard - 1] | map("\"" + . + "\"") | join(" ")) as $quoted
	| (range(0; $count) | "shard \(. + 1)/\($count): load \($res.load[.])s, \($res.list[.] | length) targets: \($res.list[.] | join(" "))" | "E\t" + .),
	  "O\tf: let t = f.checks.\($sys) // { pkg-default = f.packages.\($sys).default; pkg-go-tools = f.packages.\($sys).go-tools; pkg-tmux-remux = f.packages.\($sys).tmux-remux; }; in builtins.listToAttrs (map (n: { name = n; value = t.${n}; }) [ \($quoted) ])"
')

while IFS=$'\t' read -r kind line; do
	if [ "$kind" = E ]; then echo "$line" >&2; else echo "$line"; fi
done <<<"$out"
