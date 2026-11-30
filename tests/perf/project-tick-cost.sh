#!/usr/bin/env bash
# Per-call cost of one @og-project-tick run (#1333): `og-project refresh --tick`
# as the 60s -B monitor hook runs it (`sh -c`, bash shim, og-project-bin), on a
# scratch tmux server with a fake `ssh` that answers a canned probe. Reports
# execs per call (strace), wall ms, and probe-ssh / `ssh -G` invocations per
# call, for four cases: unconfigured, hub session only (one configured, cached
# host), declared project on two hosts, and a local probe over N candidate
# repos. The harness fails when a tick exits non-zero or a case sees a probe
# count other than the one it expects. See docs/agents/performance.md.
#
# Usage: tests/perf/project-tick-cost.sh
# Env: OG_PROJECT_BIN (the og-project-bin under test; required),
#      TMUX_BIN (the built wrapper, default ./result/bin/tmux),
#      K (calls per timing run, default 20),
#      N_REPOS (candidate repos in the last case, default 10),
#      REPS (repetitions, default 3).
# Needs strace; run inside the devshell. No real ssh or network is touched.
# Manual: the numbers are timing-dependent, so this is outside `nix flake check`.
set -euo pipefail

command -v strace >/dev/null || {
	echo "project-tick-cost: strace not on PATH" >&2
	exit 1
}
[ -x "${OG_PROJECT_BIN:-}" ] || {
	echo "project-tick-cost: OG_PROJECT_BIN must name an og-project-bin" >&2
	exit 1
}

K="${K:-20}"
REPS="${REPS:-3}"
N_REPOS="${N_REPOS:-10}"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SHIM="$HERE/../../scripts/og-project.sh"
OG_PROJECT_BIN="$(realpath "$OG_PROJECT_BIN")"
export OG_PROJECT_BIN SHIM

TMUX_BIN="$(realpath "${TMUX_BIN:-./result/bin/tmux}")"
WRAP_DIR="$(grep -o '/nix/store/[^ :"'"'"']*-tmux-wrapper-bin/bin' "$TMUX_BIN" | head -n 1)"
[ -n "$WRAP_DIR" ] || {
	echo "project-tick-cost: no *-tmux-wrapper-bin/bin in $TMUX_BIN" >&2
	exit 1
}

R="$(mktemp -d /tmp/og-ptick.XXXX)"
FAKEBIN="$R/bin"
export PATH="$FAKEBIN:$WRAP_DIR:$PATH"
export TMUX_TMPDIR="$R"
export CLAUDE_STATUS_DIR="$R/status"
export XDG_DATA_HOME="$R/data"
export XDG_CACHE_HOME="$R/cache"
export SSH_LOG="$R/ssh.log"
export ERR="$R/tick.err"
unset TMUX TMUX_OG_PROJECTS
mkdir -p "$FAKEBIN" "$CLAUDE_STATUS_DIR" "$XDG_DATA_HOME" "$XDG_CACHE_HOME"
chmod 700 "$CLAUDE_STATUS_DIR"

t() { tmux -L probe "$@"; }
cleanup() {
	t kill-server >/dev/null 2>&1 || true
	rm -rf "$R"
}
trap cleanup EXIT INT TERM

# Fake ssh: log one marker line per call (G for `ssh -G`, PROBE otherwise, so a
# multi-line remote command counts once), answer `ssh -G` with a hostname line
# and any probe with one canned repo (Row protocol, docs/agents/projects.md).
cat >"$FAKEBIN/ssh" <<'EOF'
#!/bin/sh
if [ "${1:-}" = -G ]; then
	printf 'G\n' >>"$SSH_LOG"
	printf 'hostname %s\n' "$2"
	exit 0
fi
printf 'PROBE\n' >>"$SSH_LOG"
printf 'I|id-%s|u\n' "$$"
printf 'R|/srv/r/.git|main|https://github.com/o/r.git\n'
printf 'W|/srv/r/.git|%s|/srv/r|main\n' 0123456789012345678901234567890123456789
printf 'D|/srv/r/.git|0|0|\n'
EOF
chmod +x "$FAKEBIN/ssh"

t -f /dev/null start-server \; set -g default-shell "$(command -v bash)" \; \
	new-session -d -s work -x 200 -y 50 -c "$R"
SPID="$(t display -p '#{pid}')"
export TMUX
TMUX="$(t display -p '#{socket_path}'),$SPID,0"

# The hook's `run-shell` runs its command through `sh -c`; the store shim's
# shebang is a direct bash, so sh execs bash with no extra hop. $SHIM is
# exported and quoted inside, so a path with spaces works.
# shellcheck disable=SC2016  # expanded by the inner shells, not here
LOOP='for ((i = 0; i < N_TICKS; i++)); do sh -c '"'"'bash "$SHIM" refresh --tick'"'"' >/dev/null 2>"$ERR" || { cat "$ERR" >&2; exit 1; }; done'
drive() { N_TICKS="$1" bash -c "$LOOP"; }

# ssh_counts -- "<probe> <-G>" from the fake ssh log of the last call.
ssh_counts() {
	[ -f "$SSH_LOG" ] || {
		echo "0 0"
		return
	}
	awk '$1 == "G" { g++; next } $1 == "PROBE" { p++ } END { printf "%d %d\n", p, g }' "$SSH_LOG"
}

# execs_per_call -- successful execs of one tick, minus the traced `bash -c`.
# -ff writes one file per pid: with a single -o file, overlapping execves split
# into "<unfinished ...>" and "<... resumed>" lines that a `= 0$` match misses.
execs_per_call() {
	local out="$R/strace.out"
	rm -f "$out".* "$SSH_LOG"
	N_TICKS=1 strace -ff -qq -e trace=execve -o "$out" bash -c "$LOOP" >/dev/null || return 1
	echo "$(($(cat "$out".* | grep -c 'execve(.*= 0$') - 1))"
}

# run_case <label> <want_probes> -- one table row per rep, then the mean.
run_case() {
	local label=$1 want=$2 ex wall probe g
	: >"$R/rows"
	drive 2 # warm the page cache and, for hosts, the cache files
	for ((rep = 0; rep < REPS; rep++)); do
		ex="$(execs_per_call)" || exit 1
		read -r probe g < <(ssh_counts)
		if [ "$probe" != "$want" ]; then
			echo "project-tick-cost: $label: observed $probe probe ssh calls, wanted $want" >&2
			exit 1
		fi
		rm -f "$SSH_LOG"
		local w0="$EPOCHREALTIME"
		drive "$K"
		wall="$(awk -v a="$w0" -v b="$EPOCHREALTIME" -v k="$K" 'BEGIN { printf "%.1f", (b - a) * 1000 / k }')"
		echo "$ex $probe $g $wall" >>"$R/rows"
		printf '| %s | %s | %s | %s | %s |\n' "$label" "$ex" "$probe" "$g" "$wall"
	done
	awk -v l="$label" '{ for (i = 1; i <= 4; i++) a[i] += $i }
		END { printf "| %s mean | %.1f | %.1f | %.1f | %.1f |\n", l, a[1] / NR, a[2] / NR, a[3] / NR, a[4] / NR }' "$R/rows"
}

echo "| case | execs/tick | ssh probes/tick | ssh -G/tick | wall ms |"
echo "|---|---|---|---|---|"

# (1) no registry, no hub session: the tick returns before any probe.
export TMUX_OG_PROJECTS="$R/none.json"
printf '{}\n' >"$TMUX_OG_PROJECTS"
run_case unconfigured 0

# (2) hub session only: the tick probes local plus every configured host whose
# cache holds a good snapshot. box1 is a configured (bridgeHosts) host, and one
# manual refresh seeds its cache.
printf '{"bridgeHosts":["box1"]}\n' >"$TMUX_OG_PROJECTS"
t new-session -d -s hub -c "$R"
t set -t hub @og_project github.com/o/r
"$SHIM" refresh --host box1 >/dev/null
run_case hub-only 1

# (3) declared project on two hosts.
rm -rf "$XDG_CACHE_HOME/tmux-og"
t kill-session -t hub
cat >"$R/projects.json" <<'EOF'
{"projects":{"widget":{"remote":"github.com/o/r","hosts":{"box1":{"path":"/srv/r"},"box2":{"path":"/srv/r"}}}}}
EOF
export TMUX_OG_PROJECTS="$R/projects.json"
run_case declared-2-hosts 2

# (4) local probe over candidates: hub session, no remote host, first with no
# candidate repo (the baseline), then N_REPOS windows whose @git_root names a
# small real repo with an origin. The per-candidate cost is the difference.
export TMUX_OG_PROJECTS="$R/none.json"
rm -rf "$XDG_CACHE_HOME/tmux-og"
t new-session -d -s hub -c "$R"
t set -t hub @og_project github.com/o/r
run_case local-0-candidates 0
for ((n = 0; n < N_REPOS; n++)); do
	repo="$R/repos/r$n"
	git init -q "$repo"
	git -C "$repo" remote add origin "https://github.com/o/r$n.git"
	wid="$(t new-window -d -P -F '#{window_id}' -t work -c "$repo")"
	t set-option -w -t "$wid" @git_root "$repo"
done
rm -rf "$XDG_CACHE_HOME/tmux-og"
run_case "local-$N_REPOS-candidates" 0
rows="$(cat "$XDG_CACHE_HOME"/tmux-og/projects/*.json | grep -o '"key"' | wc -l)"
if [ "$rows" != "$N_REPOS" ]; then
	echo "project-tick-cost: local-$N_REPOS-candidates: cache holds $rows repo rows, wanted $N_REPOS" >&2
	exit 1
fi
