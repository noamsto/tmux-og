#!/usr/bin/env bash
# tmux-reflow-windows: Compute window layout and set status-format lines
# Handles split points, dynamic padding, icon caching, and status line count (2-4).
# Called by hooks on window add/remove/resize, NOT every status-interval.
#
# Key design: icon and text are separated for alignment.
# Icons have variable char-to-display-width ratios,
# so padding only the text portion (ASCII branch/dir names) gives
# consistent column alignment regardless of icon encoding.

# shellcheck source=/dev/null  # Nix store path substituted at build time
source @lib_icons@
# shellcheck source=/dev/null
source @lib_enrich@
# shellcheck source=/dev/null
source @lib_log@
# shellcheck source=/dev/null
source @lib_reflow@

# Accept --force (cache bypass, used by enrich scripts after writing vars) and
# --debounce (coalesce a resize burst, see below).
FORCE=0
DEBOUNCE=0
AWAIT_LOCK=0
pos=()
for a in "$@"; do
	case "$a" in
	--force) FORCE=1 ;;
	--debounce) DEBOUNCE=1 ;;
	--await-lock) AWAIT_LOCK=1 ;;
	*) pos+=("$a") ;;
	esac
done
set -- "${pos[@]}"

# Accept session/width as args (from hooks) or fall back to display-message.
# The width fallback is targeted at SESSION, not the caller's current client:
# the bridge daemon forces a reflow of its mirror session from outside any
# client, where an untargeted #{client_width} expands to nothing.
SESSION=${1:-$(tmux display-message -p '#{session_name}')}
# A bare name given to a pane-target command (display-message -t, set -t) is
# looked up in the job's current session (the one holding TMUX_PANE, else the
# most recently active) first, as a pane, then a window index, exact name,
# unique prefix or glob, and only then as a session name. The window-unlinked
# hook passes the session that lost the window, which is not the current one.
# The trailing colon forces session resolution for every `-t "$SESSION"` below
# (#1510); `$N` ids and `name:` forms are already session targets. The lock and
# debounce files key on the bare name.
[[ $SESSION == *:* || $SESSION == \$* ]] || SESSION+=":"
SESSION_KEY=${SESSION%:}
WIDTH=${2:-$(tmux display-message -t "$SESSION" -p '#{client_width}')}
MAX_ICONS=@MAX_ICONS@

# Scratch sessions manage their own status bar (hints bar); skip reflow.
case "$SESSION" in
scratch-*) exit 0 ;;
esac

# Empty/non-numeric width: no attached or size-neutral client expanded
# #{client_width} to nothing. Stamping "N:" poisons the cache and lets a
# later real reflow look like a no-op hit (issue #235).
if [[ ! $WIDTH =~ ^[1-9][0-9]*$ ]]; then
	log_enabled && log_event reflow event skip_empty_width width "$WIDTH" sess "$SESSION"
	exit 0
fi

# Debounce a resize burst: client-resized fires once per drag step, and every
# distinct width misses the cache below → a full O(N) recompute each time. The
# hook backgrounds this (-b), so the sleep is off the server's command queue.
# Each invocation stamps a token and waits out the burst; only the last one to
# stamp (the final width) survives the token check and reflows — the rest bail.
# The stamp is keyed per user AND per tmux server (#1266): $TMPDIR keeps an
# isolated (test) base private, $UID separates users that share /tmp, and the
# $TMUX socket path separates servers; when TMUX is unset the socket field is
# empty. A symlinked stamp is never followed, and a stamp this invocation
# cannot write fails OPEN — logged when debug logging is on — so the miss falls
# through to the reflow instead of silencing it. `2>/dev/null` sits before the
# `>` so bash's own "cannot create" message is swallowed too.
if ((DEBOUNCE)); then
	sock=""
	[[ -n ${TMUX:-} ]] && sock=${TMUX%,*,*}
	stamp="${TMPDIR:-/tmp}/og-reflow-debounce.${UID}.${sock//\//_}.${SESSION_KEY//\//_}"
	token=$EPOCHREALTIME
	if [[ ! -L $stamp ]] && printf '%s' "$token" 2>/dev/null >"$stamp"; then
		sleep 0.12
		last=""
		[[ -f $stamp ]] && last=$(<"$stamp")
		[[ $last == "$token" ]] || exit 0
	else
		log_enabled && log_event reflow event debounce_failopen sess "$SESSION"
	fi
fi

# Fast-path: skip if window count + size unchanged since last reflow. Layout
# (detail mode + column widths + row cap) depends only on the window set and the
# client size, not on which window is active — focus only changes the active
# tab's color, which tmux re-renders on its own without a reflow.
# One display-message fetches the window count, the stored key, the height, and
# the bridge nudge path (the fast path runs on every reflow, so keeping its
# forks down matters).
# '|'-delimited, not newline: tmux rewrites a newline in a format to "_" for any
# client without a UTF-8 locale, exactly as it does a tab (#373) — which
# collapsed all three fields into win_count, so prev_key was always empty (cache
# never hit) and HEIGHT always 0 (the 4th status row could never unlock).
# @icon_remote (the placed-window host badge's glyph, read once per pass) and
# @remote_bridge_hosts (the host-colour palette order, '|' squashed) sit ahead of
# @bridge_nudge for the same reason; @bridge_nudge is last so a '|' in the path
# stays inside that field.
# @og_status_folded (prefix+Z, tmux-status-fold) is a closed token, as is
# @og_side_status (the generator's global side-status marker: left|right|off,
# unset on a tmux without side-status). The session's live side-status and its
# width follow it so a lost marker can still leave a drawn sidebar (#1361); all
# three are closed tokens and sit ahead of @bridge_nudge too.
IFS='|' read -r win_count ATTACHED prev_key HEIGHT FOLDED ICON_REMOTE BRIDGE_HOSTS SIDE LIVE_SIDE SIDE_W NUDGE < <(tmux display-message -t "$SESSION" -p '#{session_windows}|#{session_attached}|#{@reflow_key}|#{client_height}|#{@og_status_folded}|#{@icon_remote}|#{s/[|]/ /:@remote_bridge_hosts}|#{@og_side_status}|#{side-status}|#{side-status-width}|#{@bridge_nudge}' 2>/dev/null)
# Height only gates the extra window row, so a size-neutral client (empty
# client_height) falls back to the baseline cap instead of skipping the reflow
# the way an empty width has to. Resolve it before it reaches the cache key so
# the key can never be stamped with a trailing blank field.
[[ $HEIGHT =~ ^[1-9][0-9]*$ ]] || HEIGHT=0
# Every attached client renders the session's layout, so size it for the
# narrowest real client. Control clients (the bridge) report a width but are not
# a terminal. The passed width may be a control client's or another session's,
# so it is only the fallback for a session with no real client attached (the
# bridge daemon reflows its mirror session from outside any client).
# The widest real client gates the sidebar: tmux refuses it for a client no
# wider than side-status-width, and the top bar is session-wide. session_attached
# gates the fork: only list clients when one is attached.
client_has=0
client_max_cw=
if [[ $ATTACHED =~ ^[1-9][0-9]*$ ]]; then
	min_cw=
	while IFS='|' read -r cw ctl; do
		[[ $ctl == 1 || ! $cw =~ ^[1-9][0-9]*$ ]] && continue
		client_has=1
		if [[ -z $min_cw ]] || ((cw < min_cw)); then min_cw=$cw; fi
		if [[ -z $client_max_cw ]] || ((cw > client_max_cw)); then client_max_cw=$cw; fi
	done < <(tmux list-clients -t "$SESSION" -F '#{client_width}|#{client_control_mode}' 2>/dev/null)
	[[ -n $min_cw ]] && WIDTH=$min_cw
fi
# Effective side-status and whether tmux draws the sidebar (#1361); see
# reflow_pick_side for the rule. Every SIDEBAR consumer below uses this decision.
reflow_pick_side "$SIDE" "$LIVE_SIDE" "$client_has" "$client_max_cw" "$SIDE_W"
EFFECTIVE_SIDE=$REPLY_SIDE
SIDEBAR=$REPLY_SIDEBAR
# Remote-bridge resize nudge (#433): a mirror session carries @bridge_nudge —
# the file its daemon's watcher stats each tick instead of forking a size
# query — and this pass touches it on the way through, a cache hit included, so
# the watcher sees the event even when nothing renders. It cannot live in a
# session-scoped hook: one replaces the session's view of the global array
# (#647) and would shadow the hooks that reach this script (#820). Set by the
# bridge as a session option; absent everywhere else, where the touch costs
# nothing.
if [[ -n $NUDGE ]]; then
	touch -- "$NUDGE" 2>/dev/null || true
fi
# The key adds the mode only where it can change: a tmux without side-status
# stays N:W:H, a bare marker `off` keeps N:W:H:off, and an effective left/right
# keys the drawn side and the width gate (so a divergence misses the cache
# instead of pinning a stale grid). The activation reflow is not forced, so a
# placement change must change the key to reach a running session.
cache_key="${win_count}:${WIDTH}:${HEIGHT}"
if [[ $EFFECTIVE_SIDE == left || $EFFECTIVE_SIDE == right ]]; then
	cache_key+=":${EFFECTIVE_SIDE}:${SIDEBAR}"
elif [[ $SIDE == off ]]; then
	cache_key+=":off"
fi
if ((! FORCE)) && [[ $cache_key == "$prev_key" ]]; then
	log_enabled && log_event reflow event cache_hit wins "$win_count" width "$WIDTH" height "$HEIGHT" sess "$SESSION"
	exit 0
fi

# Serialize compute+write across concurrent reflows; every read below happens
# inside the lock, so whoever renders last renders the freshest state. Some
# hooks run this synchronously, so the foreground waits ~2s at most — by the
# clock, not a retry count: each failed acquire spawns processes, and macOS
# forks stretched 40 retries past 5s. Never write unlocked: the batched option
# writes and the separate status-format sets would tear against another
# invocation's. When the budget runs out, a detached waiter owes the render and
# waits past the stale window, so a dead holder's lock is stolen; --force so a
# coincidentally matching key can't skip the render it exists to do.
reflow_lock="${TMPDIR:-/tmp}/og-reflow.lock.${SESSION_KEY//\//_}"
locked=0
lock_deadline=$((${EPOCHREALTIME/[^0-9]/} + 2000000))
while :; do
	acquire_lock "$reflow_lock" && {
		locked=1
		break
	}
	((${EPOCHREALTIME/[^0-9]/} < lock_deadline)) || break
	sleep 0.05
done
if ((! locked && AWAIT_LOCK)); then
	deadline=$((SECONDS + OG_LOCK_STALE_SECONDS + 5))
	while ((SECONDS < deadline)); do
		acquire_lock "$reflow_lock" && {
			locked=1
			break
		}
		sleep 0.5
	done
fi
if ((! locked)); then
	((AWAIT_LOCK)) || detach "$0" --await-lock --force "$SESSION" "$WIDTH"
	exit 0
fi

# A forced pass (prefix + Z) re-reads the fold flag now that it owns the lock:
# an overtaking press may have flipped it since the fast-path read above.
if ((FORCE)); then
	FOLDED=$(tmux display-message -t "$SESSION" -p '#{@og_status_folded}' 2>/dev/null)
fi

# An auto-owned fold (#1191) is a no-op to undo in sidebar mode (tmux-status-autofold
# exits there), so a session left auto-folded by the previous placement would stay
# folded with its sidebar hidden. A manual fold (marker 0) stands.
if ((SIDEBAR)) && [[ $FOLDED == 1 ]] &&
	[[ $(tmux display-message -t "$SESSION" -p '#{@og_status_autofolded}' 2>/dev/null) == 1 ]]; then
	tmux set-option -t "$SESSION" -u @og_status_autofolded \; set-option -t "$SESSION" -u @og_status_folded 2>/dev/null
	FOLDED=
fi

PREFIX_WIDTH=5 # " ├─ " or " ╰─ "

# --- Single pass: collect window data ---
declare -a indices
declare -A win_wid
total=0
has_zoom=0

# read drops any extra delimiters into the final field, so nothing after a
# field can shift the columns before it. @window_task is free-form text that
# may contain '|' and is NOT sanitized, so it must be last to stay protected.
# @window_label_clipped (#885, the last reflow's stamp, read back only to skip an
# unchanged write) is a closed "1"/"" token and sits second, ahead of the
# free-form @branch/pane_current_path/@issue_title, which can contain '|'.
# @window_bridge_name is always daemon-sanitized (never contains '|'), so it's
# safe placed just before @window_task.
# @window_ai_name is sanitized (kebab, no '|') so it sits safely before that.
# @crew_name (agent codename, stamped by an external fan-out harness) is
# token-safe (no '|'). Its @crew_color pairs with it but is read straight from the
# window option in the template, so only the name is pulled here (for width).
# @crew_dispatcher_host (the short host of a remote-owning dispatcher; empty when
# local) is read beside it, '|' squashed, and suffixed to the badge as "⇄<host>".
# @window_has_agent (#671) is a closed "1"/"" token, same shape, so it sits
# right beside @crew_name — it gates the non-bridge crew badge below.
# @window_manual_name and automatic-rename (#1157) are closed tokens too and
# follow it. @bridge_win/window_name sit after them: bridge_win is "1" or
# empty. window_name is the label of a manually renamed window, so it is
# s/[|]/ /-wrapped to keep the trailing @window_bridge_name/@window_task fields
# in place; the bridge arm's bwname fallback sees the sanitized value too.
# @bridge_host is read only for a @bridge_placed window (a mirror placed into a
# local session): every other window yields an empty field, so a '|' in a stray
# window-scoped value cannot shift the columns after it.
# The repo-tag field (#1216) follows it, evaluated with the same predicate as
# status-format[1]'s crewRepoTag (generator/render/status.go: @crew_repo, or the
# short name of @bridge_repo on a @bridge_placed mirror) so a hidden tag
# reads empty and its width is charged only when the tag is drawn; '|' squashed.
# The four @bridge_* label fields between them are daemon-sanitized (never
# contain '|'). Only these four are pulled here: the seven @bridge_* colour/state
# values are read live by the format fragments below, so naming them would only
# add unused variables.
FMT='#{window_index}|#{window_id}|#{@window_label_clipped}|#{@branch}|#{pane_current_path}|#{window_zoomed_flag}|#{@issue_provider}|#{@issue_id}|#{@issue_title}|#{@pr_number}|#{@pr_glyph}|#{@issue_branch}|#{@crew_name}|#{s/[|]/ /:@crew_dispatcher_host}|#{@window_has_agent}|#{@window_manual_name}|#{automatic-rename}|#{@window_ai_name}|#{@bridge_win}|#{@bridge_label_id}|#{@bridge_label_rest_long}|#{@bridge_pr_plain}|#{@bridge_crew_name}|#{?#{@bridge_placed},#{@bridge_host},}|#{?#{&&:#{?#{@bridge_placed},#{?#{@bridge_repo},#{b:@bridge_repo},},#{@crew_repo}},#{!=:#{?#{@bridge_placed},#{?#{@bridge_repo},#{b:@bridge_repo},},#{@crew_repo}},#{b:session_path}}},#{s/[|]/ /:#{?#{@bridge_placed},#{?#{@bridge_repo},#{b:@bridge_repo},},#{@crew_repo}}},}|#{s/[|]/ /:window_name}|#{@window_bridge_name}|#{@window_task}'
declare -A win_short win_short_dw win_long_dw
declare -A win_id win_id_dw win_rest_short win_rest_long win_pr win_pr_dw
declare -A win_crew win_crew_dw win_crew_disp win_zoom_dw win_clip_prev
declare -A win_host win_host_dw win_host_disp win_bhost win_repo win_repo_dw win_repo_disp
repo_any=0
host_any=0         # 1 when some window is placed (gates the badge fragment in ENTRY)
CREW_HOST_ICON='⇄' # plain Unicode (not a Nerd Font glyph); nerd alt: nf-md-remote
crew_colw=0        # widest codename → shared agent-badge column (0 when no window is tagged)
while IFS='|' read -r idx wid wclip branch pane_path zoomed iprov iid ititle prnum prglyph ibranch crew chost hasagent wmanual wrename wai bridge bid brest bpr bcrew bhost crepo wname bname wtask; do
	indices+=("$idx")
	win_wid[$idx]="$wid"
	win_clip_prev[$idx]="$wclip"
	# The zoom marker (" 󰁌", 2 cells) is emitted inline by LABEL_Z on zoomed
	# windows; carve it from that window's label budget so its grid slot stays
	# colw wide (mirrors the crew badge). has_zoom reserves the same 2 cells in
	# the single-line fit test, where the marker is appended to the full label.
	win_zoom_dw[$idx]=0
	((zoomed)) && has_zoom=1 && win_zoom_dw[$idx]=2

	# Remote-bridge mirror window (#167 @bridge_win opt-out): its identity comes
	# from the daemon's @bridge_* copies of the remote window's own label state.
	# Local enrichment is skipped entirely — the issue/PR/branch context here
	# belongs to the launcher's repo, not the remote window this mirrors.
	collapse=0
	if [[ $bridge == 1 ]]; then
		win_id[$idx]="$bid"
		win_rest_long[$idx]="$brest"
		win_pr[$idx]="$bpr"
		crew="$bcrew"
		chost=""
		# Short mode drops the remainder for an id-bearing window, matching
		# build_window_label (which sets REPLY_REST only in its long arm).
		# Without that, total_short == total_long and a mirror-heavy narrow
		# session goes multiline earlier than the equivalent local one.
		win_rest_short[$idx]=""
		[[ -n $bid ]] || win_rest_short[$idx]="$brest"
		# Before the daemon's first label write, fall back to the daemon-owned
		# remote name (@window_bridge_name, NOT #{window_name} — the latter is
		# clobbered by automatic-rename on the real config, #196). Only when the
		# bridge carries neither id nor rest: an empty id alone still leaves the
		# rest as the identity of a remote branch with no detected issue.
		if [[ -z $bid && -z $brest ]]; then
			bwname="${bname:-$wname}"
			win_rest_short[$idx]="$bwname"
			win_rest_long[$idx]="$bwname"
			collapse=1
		fi
	else
		# Stamp belongs to the branch it was written for. If the pane has since
		# cd'd to a different branch, build the label from the current branch
		# instead — the stamp stays on the window and reappears on cd back. Two
		# absences are no such evidence. An unset @issue_branch: tmux-issue-stamp
		# always writes the two together, so an id without one is hand-set or
		# predates the field, and dropping it would be permanent (the backfill
		# needs a branch to even consider a window). An empty @branch:
		# update-icons writes "" whenever `git branch` fails for the pane path or
		# the pane sits outside any repo, and that state persists; dropping the id
		# there leaves the label as the worktree directory's basename.
		if [[ -n $iid && -n $ibranch && -n $branch && $ibranch != "$branch" ]]; then
			iprov="" iid="" ititle=""
			prnum="" prglyph=""
		fi

		build_window_label short "$iprov" "$iid" "$ititle" "$prnum" "$prglyph" "$branch" "$pane_path" "$wtask" "$wai"
		win_id[$idx]="$REPLY_ID"
		win_rest_short[$idx]="$REPLY_REST"
		# shellcheck disable=SC2153 # REPLY_PR set by build_window_label (sourced lib)
		win_pr[$idx]="$REPLY_PR"

		# Long mode only changes the remainder (title / full branch); the id and
		# PR segments are mode-independent.
		build_window_label long "$iprov" "$iid" "$ititle" "$prnum" "$prglyph" "$branch" "$pane_path" "$wtask" "$wai"
		win_rest_long[$idx]="$REPLY_REST"

		# A typed rename (#1157) is the label: no id column, raw name, PR segment kept.
		if [[ $wmanual == 1 && $wrename == 0 && -n $wname ]]; then
			win_id[$idx]=""
			win_rest_short[$idx]="$wname"
			win_rest_long[$idx]="$wname"
		fi

		# Crew badge (#671): once a local window's last agent has exited,
		# @window_has_agent goes empty and the badge must stop rendering here too
		# — an empty crew suppresses it below (mirrors are daemon-owned and
		# unconditional, left alone in the bridge arm above).
		[[ $hasagent == 1 ]] || crew=""
	fi

	# Both arms fall through here, so every width input the fit math reads is
	# filled identically on either path. An arm that skips it leaves crew_colw
	# at 0, which suppresses the badge fragment outright.
	# The composed label is id + rest, which is what build_window_label's REPLY
	# is on the local path.
	win_short[$idx]="${win_id[$idx]}${win_rest_short[$idx]}"
	short_m="${win_short[$idx]}"
	long_m="${win_id[$idx]}${win_rest_long[$idx]}"
	# The daemon stores @window_bridge_name with every '#' doubled, and a
	# '#{@opt}' read hands that back verbatim — but the status line draws it
	# collapsed. Measure what will be drawn, or a '#' in a remote name buys the
	# column a cell it never uses. Only that fallback speaks the doubled dialect
	# and it is all-or-nothing, so one flag decides it for the whole label.
	if ((collapse)); then
		short_m="${short_m//##/#}"
		long_m="${long_m//##/#}"
	fi
	measure_display_width "$short_m"
	win_short_dw[$idx]=$REPLY_DW
	measure_display_width "$long_m"
	win_long_dw[$idx]=$REPLY_DW
	measure_display_width "${win_id[$idx]}"
	win_id_dw[$idx]=$REPLY_DW
	# The badge is drawn as split_pr_badge splits it, with ENRICH_ICON_PR in place
	# of its '#': measure that, not the stored form.
	pr_drawn="${win_pr[$idx]}"
	[[ -z $pr_drawn ]] || pr_drawn="${pr_drawn%#*}${ENRICH_ICON_PR}${pr_drawn##*#}"
	measure_display_width "$pr_drawn"
	win_pr_dw[$idx]=$REPLY_DW

	# Agent codename badge (external fan-out harness stamps @crew_name/@crew_color;
	# a mirror carries the remote's through @bridge_crew_name). Rendered inline off
	# the window's own label, so it is charged per-window in both the single-line
	# fit test and the grid column floor below — never a shared column of its own.
	# The trailing separator space is folded into the segment so the width math is
	# exact.
	if [[ -n $crew ]]; then
		[[ -n $chost ]] && crew="${crew} ${CREW_HOST_ICON}${chost}"
		win_crew[$idx]="${crew} "
		measure_display_width "${win_crew[$idx]}"
		win_crew_dw[$idx]=$REPLY_DW
		((win_crew_dw[$idx] > crew_colw)) && crew_colw=${win_crew_dw[$idx]}
	else
		win_crew[$idx]=""
		win_crew_dw[$idx]=0
	fi

	# Host badge: "<icon> <host> " on a placed mirror window, so it reads as a
	# remote tab among local ones. Charged beside the crew badge everywhere (fit
	# totals, column floor) and dropped with it when a column overflows.
	if [[ -n $bhost ]]; then
		win_host[$idx]="${ICON_REMOTE} ${bhost} "
		win_bhost[$idx]="$bhost"
		measure_display_width "${win_host[$idx]}"
		win_host_dw[$idx]=$REPLY_DW
		host_any=1
	else
		win_host[$idx]=""
		win_host_dw[$idx]=0
		win_bhost[$idx]=""
	fi

	# Repo tag "<repo> " (#1216): charged in the fit totals and the grid floor
	# below; the grid draws it from the @window_repo_disp stamp.
	if [[ -n $crepo ]]; then
		win_repo[$idx]="$crepo"
		measure_display_width "${crepo} "
		win_repo_dw[$idx]=$REPLY_DW
		repo_any=1
	else
		win_repo[$idx]=""
		win_repo_dw[$idx]=0
	fi

	((total++))
done < <(tmux list-windows -t "$SESSION" -F "$FMT")

[[ $total -eq 0 ]] && exit 0

# Stamp the key for this invocation's render (the post-lock count), not the
# pre-lock snapshot: otherwise a later reflow at the stale count cache-hits on
# content drawn for a different window set.
applied_key="${total}:${WIDTH}:${HEIGHT}"
if [[ $EFFECTIVE_SIDE == left || $EFFECTIVE_SIDE == right ]]; then
	applied_key+=":${EFFECTIVE_SIDE}:${SIDEBAR}"
elif [[ $SIDE == off ]]; then
	applied_key+=":off"
fi

# Fixed icon-column width for the slot math below. The icon *content*
# (@window_icon_padded) is owned solely by tmux-update-icons — don't write it
# here too: this script can't source lib-claude, so it would drop the colored
# claude glyph on every --force reflow, flickering it out until the next tick.
max_icon_width=$((MAX_ICONS * 3 + 2))

# --- Layout: pick label detail (long/short) + column widths, then pack ---
# Slot = idx_width + ": "(2) + name + pr + " "(1) + icon column.
# The PR segment carries its own leading space, so no PR adds nothing.
# The pr column is charged inside reflow_fit_columns, per grid column rather
# than per window (#688) — single-line entries are unpadded, so the one-row fit
# charges each window its own PR width instead.
last_idx=${indices[$((total - 1))]}
idx_width=${#last_idx}
# Fixed ago column in the multi-line slot: the value ticks between reflows and
# flips empty↔set on Claude state changes without triggering a reflow, so a
# live-width column would drift. 1 space + 3 right-aligned cells = 4.
AGO_W=4
slot_overhead=$((idx_width + 3 + max_icon_width)) # ": " + trailing space + icons
overhead=$((slot_overhead + AGO_W))               # + ago col (the pr column is per grid column, the crew badge per window — carved from the label below)

available=$((WIDTH - PREFIX_WIDTH))
zoom_extra=0
((has_zoom)) && zoom_extra=2
SEP_WIDTH=3 # " │ "
# tmux renders at most 5 status lines: the global line plus up to 4 window rows.
# Spending the 5th is only worth it when the terminal has the height to give, so
# the extra row unlocks above TALL_CLIENT_ROWS — a 5-line status bar is an eighth
# of the screen there, against a fifth of an 80x25 at the baseline 3 rows.
MAX_WIN_LINES=3
TALL_CLIENT_ROWS=40
((HEIGHT >= TALL_CLIENT_ROWS)) && MAX_WIN_LINES=4
# Floor for rung 2.5 (long labels in starved columns): keep it only while a
# starved column can still show the id + ~12 chars of branch (≈24 for typical
# 8-char issue ids). Below it the grid degrades to illegible slivers, so fall
# through to short.
LONG_TRUNC_FLOOR=24
# Floor for rung 1.5 (one row with the widest labels clipped): keep the row only
# while every clipped label still shows this much branch/title. Below it the row
# says too little to be worth keeping, and the grid — which gives each label a
# whole column — shows more.
SINGLE_CLIP_FLOOR=16

# Per-window widths driving the grid: a floor (id + badges + repo tag + zoom
# marker, none of which the renderer can shrink) and a want (floor + the whole branch/title).
# Wants go in uncapped, with MAX_REST_WIDTH passed alongside them —
# reflow_fit_columns owns the cap (#688). The single-line fit totals are
# uncapped and unpadded either way: that path renders full names via the global
# format, so it must reserve them.
MAX_REST_WIDTH=40
floor_list=""
want_long_list=""
want_short_list=""
rest_long_list=""
pr_list=""
total_long=0
total_short=0
for idx in "${indices[@]}"; do
	floor=$((win_id_dw[$idx] + win_host_dw[$idx] + win_crew_dw[$idx] + win_repo_dw[$idx] + win_zoom_dw[$idx]))
	rest_long=$((win_long_dw[$idx] - win_id_dw[$idx]))
	rest_long_list+="${rest_long_list:+ }$rest_long"
	rest_short=$((win_short_dw[$idx] - win_id_dw[$idx]))
	floor_list+="${floor_list:+ }$floor"
	pr_list+="${pr_list:+ }${win_pr_dw[$idx]}"
	want_long_list+="${want_long_list:+ }$((floor + rest_long))"
	want_short_list+="${want_short_list:+ }$((floor + rest_short))"
	((total_long += win_long_dw[$idx] + slot_overhead + win_pr_dw[$idx] + win_host_dw[$idx] + win_crew_dw[$idx] + win_repo_dw[$idx]))
	((total_short += win_short_dw[$idx] + slot_overhead + win_pr_dw[$idx] + win_host_dw[$idx] + win_crew_dw[$idx] + win_repo_dw[$idx]))
done
total_long=$((total_long + (total - 1) * SEP_WIDTH))
total_short=$((total_short + (total - 1) * SEP_WIDTH))

# Detail ladder (which label detail + per-column widths + row count to use) is
# pure integer arithmetic over the per-window widths above -- extracted to
# lib-reflow.sh so it's unit-testable without tmux (tests/reflow.bats).
reflow_pick_layout "$floor_list" "$want_long_list" "$want_short_list" \
	"$total_long" "$total_short" "$total" "$available" "$zoom_extra" \
	"$overhead" "$SEP_WIDTH" "$MAX_WIN_LINES" "$LONG_TRUNC_FLOOR" \
	"$rest_long_list" "$SINGLE_CLIP_FLOOR" "$pr_list" "$MAX_REST_WIDTH"
labels_mode=$REPLY_LABELS_MODE
needs_multiline=$REPLY_NEEDS_MULTILINE
per=$REPLY_PER
read -ra colws <<<"$REPLY_COLWS"
read -ra pr_colws <<<"$REPLY_PR_COLWS"
read -ra clipped_rests <<<"$REPLY_RESTS"

# Resolved display segments per window. The name column is rendered as
# bold(@window_label_id_disp) + @window_label_disp, so identity + rest fills the
# window's column exactly. The PR segment is padded to its own shared column.
# Single-line mode renders full names via the global format off @window_label_id
# / @window_label_rest_*, so it leaves everything here unpadded.
declare -A win_disp win_pr_glyph win_pr_num win_pr_pad win_id_disp win_clip
for pos in "${!indices[@]}"; do
	idx=${indices[$pos]}
	if [[ $labels_mode == long ]]; then
		cur_rest="${win_rest_long[$idx]}"
	else
		cur_rest="${win_rest_short[$idx]}"
	fi

	split_pr_badge "${win_pr[$idx]}"
	win_pr_glyph[$idx]="$REPLY_GLYPH"
	win_pr_num[$idx]="$REPLY_NUM"
	win_pr_pad[$idx]=""

	if ((! needs_multiline)); then
		win_id_disp[$idx]="${win_id[$idx]}"
		win_crew_disp[$idx]="${win_crew[$idx]}"
		win_host_disp[$idx]="${win_host[$idx]}"
		win_repo_disp[$idx]=""
		# Empty unless rung 1.5 shaved this row to fit. The clip lands on the
		# display copy alone — @window_label_rest_long stays the full identity
		# the pickers and tmux-statusline read.
		if [[ -n ${clipped_rests[pos]} ]]; then
			truncate_to_width "$cur_rest" "${clipped_rests[pos]}"
			cur_rest="$REPLY"
		fi
		win_disp[$idx]="$cur_rest"
		win_clip[$idx]=""
		[[ $cur_rest == "${win_rest_long[$idx]}" ]] || win_clip[$idx]=1
		continue
	fi

	colw=${colws[pos % per]}
	# The label must never render wider than its column, or every slot to its
	# right on the row shifts (#271). The badge and zoom marker render inline off
	# this window's label and the id is a fixed prefix, so all three are charged
	# here. When even they overrun the column the badge goes first — it is
	# decoration, the ticket id is identity — and only then is the id clipped.
	# REFLOW_MIN_COLW keeps identity_avail positive, so truncate_to_width always
	# has room for its ellipsis.
	identity_avail=$((colw - win_zoom_dw[$idx]))
	cur_crew="${win_crew[$idx]}"
	cur_crew_dw=${win_crew_dw[$idx]}
	cur_host="${win_host[$idx]}"
	cur_host_dw=${win_host_dw[$idx]}
	cur_repo=""
	((win_repo_dw[$idx] > 0)) && cur_repo="${win_repo[$idx]} "
	cur_repo_dw=${win_repo_dw[$idx]}
	cur_id="${win_id[$idx]}"
	cur_id_dw=${win_id_dw[$idx]}
	if ((cur_host_dw + cur_crew_dw + cur_repo_dw + cur_id_dw > identity_avail)); then
		cur_repo=""
		cur_repo_dw=0
		cur_crew=""
		cur_crew_dw=0
		cur_host=""
		cur_host_dw=0
	fi
	if ((cur_id_dw > identity_avail)); then
		truncate_to_width "$cur_id" "$identity_avail"
		cur_id="$REPLY"
		measure_display_width "$cur_id"
		cur_id_dw=$REPLY_DW
	fi
	win_id_disp[$idx]="$cur_id"
	# Agent badge: the codename + separator space, emitted after the index (see
	# ENTRY). Blank for untagged windows, which then render a pristine full-width
	# label with no leading gap.
	win_crew_disp[$idx]="$cur_crew"
	win_host_disp[$idx]="$cur_host"
	win_repo_disp[$idx]="$cur_repo"

	rest_avail=$((identity_avail - cur_host_dw - cur_crew_dw - cur_repo_dw - cur_id_dw))
	((rest_avail < 0)) && rest_avail=0
	if ((rest_avail == 0)); then
		cur_rest=""
	else
		truncate_to_width "$cur_rest" "$rest_avail"
		cur_rest="$REPLY"
	fi
	win_clip[$idx]=""
	[[ ${cur_id}${cur_rest} == "${win_id[$idx]}${win_rest_long[$idx]}" ]] || win_clip[$idx]=1
	measure_display_width "$cur_rest"
	pad_to_width "$cur_rest" "$REPLY_DW" "$rest_avail"
	win_disp[$idx]="$REPLY"

	printf -v pad '%*s' "$((pr_colws[pos % per] - win_pr_dw[$idx]))" ''
	win_pr_pad[$idx]="$pad"
done

# Split points: break after every REPLY_PER windows. per is already set by
# reflow_pick_layout above (columns per row). An unreached split stays at 999 so
# its row's "index <= split" test passes for every window and the row below it
# renders empty.
current_line=0
split1=999
split2=999
split3=999
if ((needs_multiline)); then
	if ((total > per)); then
		split1=${indices[$((per - 1))]}
		current_line=1
	fi
	if ((total > 2 * per)); then
		split2=${indices[$((2 * per - 1))]}
		current_line=2
	fi
	if ((total > 3 * per)); then
		split3=${indices[$((3 * per - 1))]}
		current_line=3
	fi
fi

# Columns per row in the reflowed grid (single-line mode keeps all on one row).
# Consumed by tmux-window-nav for vertical (row-to-row) window movement.
if ((needs_multiline)); then
	window_per=$per
else
	window_per=$total
fi

# --- Batch simple commands via tmux source, direct calls for complex formats ---
declare -a tmux_cmds=()

# Insertion sort of marker_hosts in the C collation, without a sort fork.
sort_marker_hosts() {
	local LC_ALL=C i j v
	for ((i = 1; i < ${#marker_hosts[@]}; i++)); do
		v=${marker_hosts[i]}
		for ((j = i - 1; j >= 0; j--)); do
			[[ ${marker_hosts[j]} > $v ]] || break
			marker_hosts[j + 1]=${marker_hosts[j]}
		done
		marker_hosts[j + 1]=$v
	done
}

# Per-host colour: one fork, only when a placed window exists. The Go
# package behind it owns the slot assignment shared with the session picker, so
# the algorithm is never copied into bash. A failed call (or an unresolved
# placeholder in a suite without the binary) stamps no colour: tabs fall back to
# today's peach and the marker renders uncoloured.
# Hosts reach the marker's format-expanded text, so only a safe charset goes in.
declare -A host_color
declare -a marker_hosts=()
if ((host_any)); then
	declare -A seen_host=()
	for idx in "${indices[@]}"; do
		bh=${win_bhost[$idx]}
		[[ $bh =~ ^[A-Za-z0-9][A-Za-z0-9._@-]*$ ]] || continue
		[[ -n ${seen_host[$bh]:-} ]] && continue
		seen_host[$bh]=1
		marker_hosts+=("$bh")
	done
	if ((${#marker_hosts[@]})); then
		picker_generate="@picker_generate@"
		if [[ $picker_generate != @* ]]; then
			while read -r h c; do
				[[ $c =~ ^(peach|teal|pink|yellow|sky)$ ]] && host_color[$h]="#{@og_c_host_$c}"
			done < <("$picker_generate" host-colors "$BRIDGE_HOSTS" "${marker_hosts[@]}" 2>/dev/null)
		fi
		sort_marker_hosts
	fi
fi

# Repo-tag colour (#1216): byte-sum of the repo name mod the five host-palette
# names, in pure bash (no fork), cached per repo. Stamped through the same
# #{@og_c_host_<name>} indirection as @window_host_color.
declare -A repo_color
repo_palette=(peach teal pink yellow sky)
# Sets REPLY to the colour indirection for repo $1.
repo_color_of() {
	local LC_ALL=C repo=$1 ch i sum=0 c
	if [[ -n ${repo_color[$repo]:-} ]]; then
		REPLY=${repo_color[$repo]}
		return
	fi
	for ((i = 0; i < ${#repo}; i++)); do
		ch=${repo:i:1}
		printf -v c %d "'$ch"
		((sum += c))
	done
	REPLY="#{@og_c_host_${repo_palette[sum % 5]}}"
	repo_color[$repo]=$REPLY
}

# Per-window vars use tmux's argv command-sequence form: the sets are joined by
# literal ';' arguments, and several windows share one exec (a full pass cost one
# exec per window before, #1118). Not `tmux source -`: source re-parses a text
# stream, so free-form issue titles with quotes/';'/'#' would break it. In argv
# form each value is its own execve argument and is never reparsed, so titles
# pass verbatim.
# Windows are addressed by id (@N), not by an index that renumber-windows can
# slide. tmux stops a sequence at its first failing command, so a window that
# vanished mid-pass would drop every later window's writes in its chunk: a
# failed chunk is replayed one window per exec (the sets are idempotent), which
# restores the old isolation.
# @window_label_id stays the full identity for the pickers and the single-line
# global format; @window_label_id_disp is the grid's copy, clipped to the column.
# Chunk budget. tmux answers "command too long" past two limits, both far
# tighter than ARG_MAX (1 MB macOS, 2 MB Linux): the argv is shipped to the
# server in one imsg of at most 16 KiB (MAX_IMSGSIZE), and measured on 3.9 about
# 1000 arguments is the other ceiling, which ~90 arguments per window reach
# first. A chunk stays at 12 KiB and 800 arguments, leaving room for the framing.
REFLOW_CHUNK_BYTES=12288
REFLOW_CHUNK_ARGS=800

# Sets REPLY to the byte length of win_argv, counting each NUL terminator.
win_argv_bytes() {
	local LC_ALL=C a
	REPLY=0
	for a in "${win_argv[@]}"; do ((REPLY += ${#a} + 1)); done
}

# Fills win_argv with one window's set sequence.
build_window_argv() {
	local idx=$1 target=${win_wid[$1]} hcolor="" rcolor=""
	if [[ -n ${win_repo[$idx]} ]]; then
		repo_color_of "${win_repo[$idx]}"
		rcolor=$REPLY
	fi
	[[ ${win_bhost[$idx]} =~ ^[A-Za-z0-9][A-Za-z0-9._@-]*$ ]] && hcolor=${host_color[${win_bhost[$idx]}]:-}
	win_argv=(
		set -w -t "$target" @window_label_short "${win_short[$idx]}" ';'
		set -w -t "$target" @window_label_id "${win_id[$idx]}" ';'
		set -w -t "$target" @window_label_id_disp "${win_id_disp[$idx]}" ';'
		set -w -t "$target" @window_label_rest_short "${win_rest_short[$idx]}" ';'
		set -w -t "$target" @window_label_rest_long "${win_rest_long[$idx]}" ';'
		set -w -t "$target" @window_label_disp "${win_disp[$idx]}" ';'
		set -w -t "$target" @window_pr_plain "${win_pr[$idx]}" ';'
		set -w -t "$target" @window_pr_glyph "${win_pr_glyph[$idx]}" ';'
		set -w -t "$target" @window_pr_num "${win_pr_num[$idx]}" ';'
		set -w -t "$target" @window_pr_pad "${win_pr_pad[$idx]}" ';'
		set -w -t "$target" @window_crew_disp "${win_crew_disp[$idx]}" ';'
		set -w -t "$target" @window_host_disp "${win_host_disp[$idx]}" ';'
		set -w -t "$target" @window_host_color "$hcolor" ';'
		set -w -t "$target" @window_repo_disp "${win_repo_disp[$idx]}" ';'
		set -w -t "$target" @window_repo_color "$rcolor"
	)
	if [[ ${win_clip[$idx]} != "${win_clip_prev[$idx]}" ]]; then
		if [[ -n ${win_clip[$idx]} ]]; then
			win_argv+=(';' set -w -t "$target" @window_label_clipped 1)
		else
			win_argv+=(';' set -wu -t "$target" @window_label_clipped)
		fi
	fi
}

declare -a win_argv chunk_argv=() chunk_idx=()
chunk_bytes=0
chunk_args=0

flush_window_chunk() {
	local i
	((${#chunk_idx[@]})) || return 0
	if ! tmux "${chunk_argv[@]}" 2>/dev/null; then
		for i in "${chunk_idx[@]}"; do
			build_window_argv "$i"
			tmux "${win_argv[@]}" 2>/dev/null ||
				{ log_enabled && log_event reflow event window_write_failed win "${win_wid[$i]}" sess "$SESSION"; }
		done
	fi
	chunk_argv=()
	chunk_idx=()
	chunk_bytes=0
	chunk_args=0
}

for idx in "${indices[@]}"; do
	build_window_argv "$idx"
	win_argv_bytes
	n=$REPLY
	((chunk_bytes + n > REFLOW_CHUNK_BYTES || chunk_args + ${#win_argv[@]} + 1 > REFLOW_CHUNK_ARGS)) && flush_window_chunk
	((${#chunk_argv[@]})) && chunk_argv+=(';')
	chunk_argv+=("${win_argv[@]}")
	chunk_idx+=("$idx")
	((chunk_bytes += n, chunk_args += ${#win_argv[@]} + 1))
done
flush_window_chunk

# Session marker: "⇄ h1 · h2" in each host's colour, drawn on line 0 after the
# status indicators and at the end of the folded line. The lead-in is a literal
# dim "⇄" ("contains mirrors from"), not @icon_remote: that icon is the per-tab
# "this window runs there" badge, and beside the session it read as "the session
# runs there". Direct argv, not the `source -`
# batch below: the value carries '#[' and '#{' that a re-parse would eat. Unset
# when no placed window remains so a departed host's marker never lingers.
if ((${#marker_hosts[@]})); then
	marker="#[fg=#{@og_c_dim}]⇄"
	marker_fallback='#{@thm_subtext_0}'
	sep=" "
	for h in "${marker_hosts[@]}"; do
		hc=${host_color[$h]:-$marker_fallback}
		marker+="${sep}#[fg=${hc}]${h}"
		sep="#[fg=#{@og_c_dim}] · "
	done
	tmux set -t "$SESSION" @session_host_marker "$marker"
else
	tmux_cmds+=("set -u -t '$SESSION' @session_host_marker")
fi

# Split points and status line count
tmux_cmds+=("set -t '$SESSION' @window_split '$split1'")
tmux_cmds+=("set -t '$SESSION' @window_split2 '$split2'")
tmux_cmds+=("set -t '$SESSION' @window_split3 '$split3'")
tmux_cmds+=("set -t '$SESSION' @window_per '$window_per'")
tmux_cmds+=("set -t '$SESSION' @reflow_key '$applied_key'")
tmux_cmds+=("set -t '$SESSION' @labels_mode '${labels_mode}'")

# prefix+Z: a folded session shows one line. @reflow_lines is the line count
# the grid wants.
status_lines=$((current_line + 2))
((SIDEBAR)) && status_lines=1
tmux_cmds+=("set -t '$SESSION' @reflow_lines '$status_lines'")
[[ $FOLDED == 1 ]] && status_lines=1
# tmux spells a one-line bar `on`; a bare 1 is rejected.
((status_lines == 1)) && status_word=on || status_word=$status_lines
tmux_cmds+=("set -t '$SESSION' status $status_word")

# side-status is only ever named when the effective side or the marker says the
# tmux has it. A fold hides the sidebar (the folded status-format[0] strip
# carries the windows); a non-empty marker in grid mode drops the session
# override so a stale sidebar cannot coexist with the grid (#1361), and marker
# `off` lets the global `off` apply.
if ((SIDEBAR)) && [[ $FOLDED == 1 ]]; then
	tmux_cmds+=("set -t '$SESSION' side-status off")
elif ((SIDEBAR)); then
	tmux_cmds+=("set -t '$SESSION' side-status '$EFFECTIVE_SIDE'")
elif [[ -n $SIDE ]]; then
	tmux_cmds+=("set -u -t '$SESSION' side-status")
fi

# Single-line branch collapses into the same batch as an atomic unset of the
# whole session-level status-format array. Doing this as one command matters:
# tmux treats session-level status-format as all-or-nothing (any set index
# suppresses global for ALL indices), so unsetting [0], [1], [2], [3] in
# separate tmux calls creates a visible intermediate where [0] is unset but
# [1..4] are still set — line 0 renders blank and the session name flashes
# away. The per-index unsets that used to live here are redundant with the
# bare `status-format` unset below.
if ((SIDEBAR || (! needs_multiline && current_line == 0))) && [[ $FOLDED != 1 ]]; then
	tmux_cmds+=("set -u -t '$SESSION' status-format")
fi

# Execute batched simple commands + early redraw so layout appears immediately
if log_enabled; then
	log_event reflow event recompute forced "$FORCE" wins "$total" \
		width "$WIDTH" height "$HEIGHT" split1 "$split1" split2 "$split2" \
		split3 "$split3" lines "$status_lines" colws "${colws[*]}" \
		labels_mode "$labels_mode" sess "$SESSION"
fi
{
	printf '%s\n' "${tmux_cmds[@]}"
	echo "refresh-client -S"
} | tmux source -

# Common format fragments
# Colour/state options read live at render time. A mirror window's own copies
# belong to the launcher's repo; the daemon ships the remote's under @bridge_*,
# so every such read is gated on @bridge_win. Built per option name, not per
# site — each of these appears more than once below. The commas inside the
# conditional are deliberately NOT '#,'-escaped: format_expand resolves it before
# format_draw parses '#[…]', and its argument splitter tracks '#{'/'}' nesting.
declare -A bopt
for o in crew_color pr_number pr_state pr_check_state pr_mergeable pr_review pr_auto_merge; do
	bopt[$o]="#{?#{@bridge_win},#{@bridge_${o}},#{@${o}}}"
done
SEP=" #[fg=#{@thm_subtext_0}#,nobold]│ "
ICON='#{@window_icon_padded}'
# Name column: bold identity prefix + column-padded remainder (id + disp fill
# the window's column exactly). The id is always bold; the remainder stays bold
# on the active window (BASE turns bold on for the whole marker) and drops to
# regular weight elsewhere. Label content changes outside structural events
# (issue stamp, PR arrival) re-enter via the providers' forced reflow calls.
NAME="#[bold]#{@window_label_id_disp}#{?window_active,,#[nobold]}#{@window_label_disp}"
LABEL_Z="${NAME}#{?window_zoomed_flag, 󰁌,}"
# Displayed index: "S" for a dispatcher window, base-index-shifted numbers while
# the session holds one (@og_disp_session), the raw index otherwise. Click
# targets (range=window|...) keep the real index.
IDX_LABEL='#{?@window_dispatcher_role,S,#{?@og_disp_session,#{e|-:#{window_index},#{base-index}},#{window_index}}}'
IDX="#{p${idx_width}:${IDX_LABEL}}"
# Base tab color: the active window's "index: label" text takes bold mauve
# (Catppuccin's accent); the rest dim on the default bg. Text-only — no fill, no
# underline — so colored process glyphs and the PR badge keep their own colors.
# The accent is scoped to "index: label"; ICONFG ends it before the icon column.
BASE="#{?window_active,#[fg=#{@thm_mauve}#,bg=#{@thm_bg}#,bold],#[fg=#{@thm_subtext_0}#,bg=#{@thm_bg}]}"
# End the active accent before the icons: bright fg on the default bg with bold
# off, so glyphs render as on inactive tabs (only brighter) and the colored
# Claude icon shows its state color. No-op on inactive tabs.
ICONFG="#{?window_active,#[fg=#{@thm_fg}#,bg=#{@thm_bg}#,nobold],}"
# PR segment colored by state on every tab. Merged/closed are terminal and
# checked first (merged=mauve, closed=overlay0), so a leftover pending/failed
# rollup can't tint them peach/red; then conflicting/failing=red, pending=peach,
# success/open=green. closed = a dead/superseded PR, dimmed so it can't read as
# a live one. No PR → no color directive. Rendered on the glyph half
# (@window_pr_glyph) only — PRNUM below tints the #<n> half separately, and
# @window_pr_pad is just column padding with no color of its own.
PRCOLOR="#{?#{&&:${bopt[pr_number]},#{!=:${bopt[pr_number]},none}},#{?#{==:${bopt[pr_state]},merged},#[fg=#{@thm_mauve}],#{?#{==:${bopt[pr_state]},closed},#[fg=#{@og_c_pr_closed}],#{?#{||:#{==:${bopt[pr_check_state]},failure},#{==:${bopt[pr_mergeable]},conflicting}},#[fg=#{@thm_red}],#{?#{==:${bopt[pr_check_state]},pending},#[fg=#{@og_c_pr_pending}],#[fg=#{@og_c_pr_success}]}}}},}"
# The #<n> half: tinted by review decision and underlined for a queued
# auto-merge, open PRs only. With no decision it keeps PRCOLOR's tint.
PRNUM="#{?#{==:${bopt[pr_state]},open},#{?#{==:${bopt[pr_review]},approved},#[fg=#{@og_c_pr_success}],#{?#{==:${bopt[pr_review]},changes_requested},#[fg=#{@thm_red}],#{?#{==:${bopt[pr_review]},review_required},#[fg=#{@og_c_pr_closed}],}}}#{?${bopt[pr_auto_merge]},#[underscore],},}"
# "Last active" column for halted Claude windows (@window_claude_ago, kept fresh
# by tmux-update-icons). Right-aligned and padded to AGO_W's fixed width so the
# value (and an empty value, for active/non-claude windows) always occupies the
# same cells — this is what keeps grid columns aligned as the value ticks and appears.
AGO=" #[fg=#{@og_c_dim}]#{p-3:@window_claude_ago}"
# Agent-badge segment, emitted after "index: " (the @window_crew_disp carries a
# trailing separator space). Tinted by its stamped @crew_color; re-assert BASE
# after it so the label reverts to the tab color instead of inheriting the tint.
# Emitted only when at least one window is tagged (crew_colw > 0); untagged
# windows carry an empty @window_crew_disp and render a gapless full-width label.
CREW=""
((crew_colw > 0)) && CREW="#{?${bopt[crew_color]},#[fg=${bopt[crew_color]}#,bg=#{@thm_bg}],}#{@window_crew_disp}${BASE}"
# Host badge of a placed mirror window, in its host colour (peach fallback),
# before the crew badge. Emitted only when some window carries one (host_any),
# like the crew badge.
HOST=""
((host_any)) && HOST="#[fg=#{?#{@window_host_color},#{E:@window_host_color},#{@og_c_host_peach}}#,bg=#{@thm_bg}]#{@window_host_disp}${BASE}"
# Repo tag of a window whose crew repo differs from the session's, in its stamped
# palette colour (peach fallback), between the host and crew badges. Emitted only
# when some window carries one (repo_any).
REPO=""
((repo_any)) && REPO="#[fg=#{?#{@window_repo_color},#{E:@window_repo_color},#{@og_c_host_peach}}#,bg=#{@thm_bg}]#{@window_repo_disp}${BASE}"
# A placed tab's index takes the same colour as its badge; non-placed tabs keep
# BASE. BASE is re-asserted after it so the label reverts to the tab colour.
IDXC="${IDX}"
((host_any)) && IDXC="#{?#{@window_host_color},#[fg=#{E:@window_host_color}#,bg=#{@thm_bg}],}${IDX}#{?#{@window_host_color},${BASE},}"
ENTRY="#[range=window|#{window_index}]#[nobold]${BASE}${IDXC}: ${HOST}${REPO}${CREW}${LABEL_Z}${ICONFG} ${ICON}${PRCOLOR}#{@window_pr_glyph}${PRNUM}#{@window_pr_num}#[nounderscore]#{@window_pr_pad}${AGO}#[norange]"

# Multi-line branches stay on direct `tmux set` calls: FMT0 contains embedded
# single quotes (e.g. '#{session_name}') that break outer-single-quoted
# batched commands. See commit 60421e7.
# prefix+Z fold: one compact line in place of the whole grid. A session-level
# status-format[0] is all-or-nothing, so the rest stay empty, and at `status 1`
# tmux never asks for them anyway. The 1s update-icons job (@og_icons_job) rides
# along because it is what keeps @window_icon_display and the session tint live,
# and the folded line is the only status line left to host it. Every window sits
# in its real index order inside a tmux window list (#[list=on]): the current one
# is `idx: label` and carries #[list=focus], the others `idx icon` with the icon
# in its state colour. When the list overflows tmux scrolls it around the focus
# and draws the markers. The markers must follow the first #[list=on]. A mirror
# window's index takes its host colour (peach fallback) and the remote glyph.
# tmux trims the list, not the right segment, to make room, so the right segment
# is gated in-format on everything fitting: #{w:} ignores #[..] styles.
FOLD_MIRROR='#{||:#{@bridge_win},#{@bridge_placed}}'
FOLD_HC='#{?#{@window_host_color},#{E:@window_host_color},#{@og_c_host_peach}}'
FOLD_IDX="#{?${FOLD_MIRROR},#[fg=${FOLD_HC}],#[fg=#{@thm_subtext_0}]}${IDX_LABEL}"
FOLD_CUR="#[list=focus] #[bold]#{?${FOLD_MIRROR},#[fg=${FOLD_HC}],#[fg=#{@thm_mauve}]}${IDX_LABEL}#[fg=#{@thm_mauve}]: #{?${FOLD_MIRROR},#[fg=${FOLD_HC}]#{@icon_remote} #{@bridge_host} #[fg=#{@thm_mauve}],}#{=/40/…:#{@window_label_id}#{@window_label_rest_long}}#[nobold]#[list=on]"
FOLD_OTH="#[nobold] ${FOLD_IDX}#{?${FOLD_MIRROR},#[fg=${FOLD_HC}]#{@icon_remote},} #{@window_icon_display}"
FOLD_ITEMS="#{W:#{?window_active,${FOLD_CUR},${FOLD_OTH}}}"
FOLD_RTXT="#{?${FOLD_MIRROR},#{@bridge_host},#{host_short}}"
FOLD_RIGHT="#[align=right]#{?${FOLD_MIRROR},#[fg=${FOLD_HC}]#{@bridge_host},#[fg=#{@og_c_dim}]#{host_short}} "
FOLD_FIT="#{e|<=|:#{e|+|:#{e|+|:#{w:${FOLD_ITEMS}},#{w:#{session_name}}},#{e|+|:#{w:#{E:@og_hostbar}},#{e|+|:#{w:#{E:@session_host_marker}},#{e|+|:#{w:${FOLD_RTXT}},13}}}},#{client_width}}"
FOLD_FMT="#[align=left,bg=#{@thm_bg}]#{E:@og_hostbar}#{E:@og_icons_job}#[fg=#{?#{@claude_session_fg},#{@claude_session_fg},#{@thm_mauve}},bold] #{session_name} #[fg=#{@thm_subtext_0},nobold]│ #[list=on]#[list=left-marker]‹#[list=right-marker]›#[list=on]${FOLD_ITEMS}#[nolist]#{?#{@session_host_marker},  #{E:@session_host_marker},}#{?${FOLD_FIT},${FOLD_RIGHT},}"
if [[ $FOLDED == 1 ]]; then
	tmux set -t "$SESSION" status-format[0] "$FOLD_FMT"
elif ((SIDEBAR || (! needs_multiline && current_line == 0))); then
	: # handled via batched unset above
elif ((current_line == 0)); then
	FMT0=$(tmux show -gv status-format[0] 2>/dev/null)
	[[ -n $FMT0 ]] && tmux set -t "$SESSION" status-format[0] "$FMT0"
	tmux set -t "$SESSION" status-format[1] \
		"#[align=left,bg=#{@thm_bg}]#[fg=#{@og_c_dim}] ╰─ #{W:${ENTRY}#{?next_window_index,${SEP},}}"
	tmux set -t "$SESSION" status-format[2] ""
	tmux set -t "$SESSION" status-format[3] ""
	tmux set -t "$SESSION" status-format[4] ""
else
	FMT0=$(tmux show -gv status-format[0] 2>/dev/null)
	[[ -n $FMT0 ]] && tmux set -t "$SESSION" status-format[0] "$FMT0"
	PREFIX1="#{?#{e|>|:#{session_windows},#{@window_split}},├,╰}─"
	tmux set -t "$SESSION" status-format[1] \
		"#[align=left,bg=#{@thm_bg}]#[fg=#{@og_c_dim}] ${PREFIX1} #{W:#{?#{e|<=|:#{window_index},#{@window_split}},${ENTRY}#{?next_window_index,#{?#{e|<=|:#{next_window_index},#{@window_split}},${SEP},},},}}"

	PREFIX2="#{?#{e|>|:#{session_windows},#{@window_split2}},├,╰}─"
	tmux set -t "$SESSION" status-format[2] \
		"#[align=left,bg=#{@thm_bg}]#[fg=#{@og_c_dim}] ${PREFIX2} #{W:#{?#{e|>|:#{window_index},#{@window_split}},#{?#{e|<=|:#{window_index},#{@window_split2}},${ENTRY}#{?next_window_index,#{?#{e|<=|:#{next_window_index},#{@window_split2}},${SEP},},},},}}"

	PREFIX3="#{?#{e|>|:#{session_windows},#{@window_split3}},├,╰}─"
	tmux set -t "$SESSION" status-format[3] \
		"#[align=left,bg=#{@thm_bg}]#[fg=#{@og_c_dim}] ${PREFIX3} #{W:#{?#{e|>|:#{window_index},#{@window_split2}},#{?#{e|<=|:#{window_index},#{@window_split3}},${ENTRY}#{?next_window_index,#{?#{e|<=|:#{next_window_index},#{@window_split3}},${SEP},},},},}}"

	# Row 4 only ever holds windows when MAX_WIN_LINES rose to 4 on a tall
	# client; at 3 rows @window_split3 stays 999 so this renders empty and tmux
	# is left at `status 4`, which never asks for index 4 anyway.
	tmux set -t "$SESSION" status-format[4] \
		"#[align=left,bg=#{@thm_bg}]#[fg=#{@og_c_dim}] ╰─ #{W:#{?#{e|>|:#{window_index},#{@window_split3}},${ENTRY}#{?next_window_index,${SEP},},}}"
fi

# Force immediate status bar redraw
tmux refresh-client -S 2>/dev/null || true
