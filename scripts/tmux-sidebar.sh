#!/usr/bin/env bash
# One sidebar slot per window that holds the crew dash or the image carousel (#1305).
#
#   tmux-sidebar.sh [--bridged] <dash|images|toggle> [pane-id]
#
# The window is the pane's window; pane-id falls back to $TMUX_PANE. A bind's
# run-shell sets no TMUX_PANE, so the binds pass #{q:pane_id} explicitly.
#
# The slot is the one tiled pane beside the owner (the pane the key was pressed
# in when it opened) and shows one view at a time. dash/images: the slot already
# shows that view -> hide it; shows the other -> switch in place, keeping its width
# and @pane_pref_width; no slot -> open. toggle hides an open slot, else opens the
# last view (@og_sidebar_view; unset -> dash in a crew window, else images). A
# view that cannot open (no crew on PATH, no images yet, no carousel installed) shows its
# message and leaves the slot alone; toggle then tries the other view. State: the
# slot pane carries @og_sidebar (dash|images) and @og_sidebar_owner, the window
# @og_sidebar_view. With no marked slot, an existing tiled crew-dash-side pane or
# side-axis aeye viewer is adopted, so no keypress adds a second side pane.
#
# Where a slot cannot sit (a @crew_grid or zoomed window, a floating owner, an owner
# too narrow for the dash width rule of tmux-crew-dash --side or for a carousel) the
# press falls back to today's behaviour: tmux-crew-dash <pane> for the dash, aeye's
# plain launcher for images. aeye's launcher is a session-wide toggle keyed on
# @claude_img_src, so images first kills any viewer for the owner, runs it with
# AEYE_SPLIT=side AEYE_FLOAT=never, then finds the viewer by key and stamps it.
# Stamps land before any resize, in the split's own command list for the dash, so
# tmux-pane-pref-width never sees an unstamped crew-dash-side or carousel pane and
# pulls it into that view's band.
#
# In a mirror window (@bridge_win with @bridge_pane and @bridge_sock) both views run
# on the REMOTE host: the bridge ctl `sidebar` verb opens them there and the mirror
# reconciles it. A daemon that predates the verb answers `unknown verb`; dash and
# images then fall back to tmux-crew-dash and the ctl `carousel` verb.
#
# --bridged is the remote half, run by the daemon's snippet on the remote host: the
# outcome is stamped as @og_carousel <verdict> on the pane (ok|noimages|nobin|nocrew|noslot|nopane)
# instead of a display-message no remote client would see, and the toggle gets
# AEYE_BRIDGED=1.
#
# The build substitutes the store paths below; a placeholder still starting with @ is
# not installed. OG_CREW_DASH_BIN, OG_BRIDGE_CTL_BIN and OG_CAROUSEL_TOGGLE_BIN are
# the test seams.
set -uo pipefail

SIDE_LABEL=crew-dash-side
SIDE_PCT=32
SIDE_MIN=50
SIDE_MAX=80
SIDE_KEEP=80
# The dash and carousel default @pane_pref_width, as tmux-pane-pref-width stamps them.
DASH_PREF="$SIDE_PCT,$SIDE_MIN,$SIDE_MAX,$SIDE_KEEP"
IMAGES_PREF=40,20,0,40
# A carousel splits its owner in half: the owner must be this wide.
IMAGES_FIT=81
CREW_DASH="${OG_CREW_DASH_BIN:-@crew_dash@}"
BRIDGE_CTL="${OG_BRIDGE_CTL_BIN:-@bridge_ctl@}"
TOGGLE="${OG_CAROUSEL_TOGGLE_BIN:-@carousel_toggle@}"

bridged=0
view=""
pane=""
for arg in "$@"; do
	case $arg in
	--bridged) bridged=1 ;;
	dash | images | toggle) view=$arg ;;
	%*) pane=$arg ;;
	esac
done
[[ -n $view ]] || exit 0
pane=${pane:-${TMUX_PANE:-}}
[[ $pane == %* ]] || exit 0

# report <verdict> <message>: --bridged stamps the verdict, else the message is shown ('#' is the caller's to double).
report() {
	if ((bridged)); then
		[[ -z $1 ]] || tmux set-option -p -t "$pane" @og_carousel "$1" 2>/dev/null
	elif [[ -n ${2:-} ]]; then
		tmux display-message "tmux-sidebar: $2"
	fi
}

((bridged)) && tmux set-option -p -u -t "$pane" @og_carousel 2>/dev/null

# fallback <view>: today's behaviour for a window with no room for a slot.
fallback() {
	if [[ $1 == dash ]]; then
		"$CREW_DASH" "$pane"
	else
		local env_args=(TMUX_PANE="$pane")
		((bridged)) && env_args+=(AEYE_BRIDGED=1)
		env "${env_args[@]}" "$TOGGLE"
	fi
	report ok
}

# The path comes last so a '|' inside it stays in the final field; the free-form options
# are pipe-stripped so one cannot shift a numeric field into bash arithmetic.
IFS='|' read -r win bridge_win zoom grid crew_name last_view pfl pw ww cwd <<<"$(tmux display-message -p -t "$pane" '#{window_id}|#{s/[|]/ /:@bridge_win}|#{window_zoomed_flag}|#{s/[|]/ /:@crew_grid}|#{s/[|]/ /:@crew_name}|#{s/[|]/ /:@og_sidebar_view}|#{pane_floating_flag}|#{pane_width}|#{window_width}|#{pane_current_path}' 2>/dev/null)"
[[ $win == @* && $pw =~ ^[0-9]+$ && $ww =~ ^[0-9]+$ ]] || exit 0

# Read apart from the line above: the sock and dir values can hold a '|'.
if ((! bridged)) && [[ -n $bridge_win ]]; then
	bridge_pane="$(tmux display-message -p -t "$pane" '#{@bridge_pane}' 2>/dev/null)"
	bridge_sock="$(tmux display-message -p -t "$pane" '#{@bridge_sock}' 2>/dev/null)"
	bridge_dir="$(tmux display-message -p -t "$pane" '#{@bridge_dir}' 2>/dev/null)"
	if [[ -n $bridge_pane && -n $bridge_sock ]]; then
		if [[ $BRIDGE_CTL == @* ]]; then
			report "" "bridge ctl is not installed"
			exit 0
		fi
		ctl_args=("$bridge_pane" "$view")
		[[ -z $bridge_dir ]] || ctl_args+=("$bridge_dir")
		err="$("$BRIDGE_CTL" --sock "$bridge_sock" sidebar "${ctl_args[@]}" 2>&1 >/dev/null)" && exit 0
		if [[ $err == *"unknown verb"* ]]; then
			case $view in
			dash) exec "$CREW_DASH" "$pane" ;;
			images) err="$("$BRIDGE_CTL" --sock "$bridge_sock" carousel "$bridge_pane" 2>&1 >/dev/null)" && exit 0 ;;
			toggle)
				report "" "this bridge predates the sidebar — reopen it"
				exit 0
				;;
			esac
		fi
		report "" "${err//#/##}"
		exit 0
	fi
	# A mirror window is daemon-owned: never build a local slot in it.
	case $view in
	toggle) report "" "sidebar is not available in this mirror window yet" ;;
	*) fallback "$view" ;;
	esac
	exit 0
fi

slot="" slot_view="" slot_owner="" slot_w="" slot_pref=""
tiled=()
declare -A geo=() # tiled pane id -> "left right top bottom", inclusive cell edges

# find_slot <preferred view>: a marked slot, else the adoptable side pane showing the
# preferred view, else the first adoptable one. Sets slot* and the tiled pane list.
find_slot() {
	local pid floating w left top h mark label src axis owner pref cview cowner rank best=0
	while IFS='|' read -r pid floating w left top h mark label src axis owner pref; do
		[[ $floating == 1 ]] && continue
		tiled+=("$pid")
		geo[$pid]="$left $((left + w - 1)) $top $((top + h - 1))"
		cowner=""
		if [[ -n $mark ]]; then
			cview=$mark cowner=$owner rank=3
		elif [[ $label == "$SIDE_LABEL" ]]; then
			cview=dash rank=1
		elif [[ -n $src && $axis != bottom ]]; then
			cview=images cowner="%${src##*-}" rank=1
		else
			continue
		fi
		[[ $rank == 1 && $cview == "$1" ]] && rank=2
		((rank > best)) || continue
		best=$rank
		slot=$pid slot_view=$cview slot_owner=$cowner slot_w=$w slot_pref=$pref
	done < <(tmux list-panes -t "$win" -F '#{pane_id}|#{pane_floating_flag}|#{pane_width}|#{pane_left}|#{pane_top}|#{pane_height}|#{s/[|]/ /:@og_sidebar}|#{s/[|]/ /:@pane_label}|#{s/[|]/ /:@claude_img_src}|#{s/[|]/ /:@claude_img_axis}|#{s/[|]/ /:@og_sidebar_owner}|#{@pane_pref_width}')
}

if [[ $view == toggle ]]; then
	find_slot ""
else
	find_slot "$view"
fi

# The owner: the slot's recorded one while it still exists, else the pressed pane,
# else (pressed inside the slot or a float) the slot's left neighbour, else the first
# other tiled pane. A float never owns an existing slot: it cannot hold the view a
# switch re-splits.
owner=""
if [[ -n $slot_owner && $slot_owner != "$slot" ]]; then
	for id in "${tiled[@]}"; do
		[[ $id == "$slot_owner" ]] && owner=$id
	done
fi
if [[ -z $owner && $pane != "$slot" && ! ($pfl == 1 && -n $slot) ]]; then
	owner=$pane
fi
# The slot was split beside its owner, so the pane directly left of it is the likeliest
# one; the first tiled pane is only a last resort (it may sit mid-window). tmux's pane_right
# is inclusive and a border column separates neighbours, hence the +2.
if [[ -z $owner && -n $slot ]]; then
	read -r sl _ st sbot <<<"${geo[$slot]}"
	for id in "${tiled[@]}"; do
		read -r _ ir it ib <<<"${geo[$id]}"
		if ((ir + 2 == sl && it <= sbot && st <= ib)); then
			owner=$id
			break
		fi
	done
fi
if [[ -z $owner ]]; then
	for id in "${tiled[@]}"; do
		[[ $id != "$slot" ]] && owner=${owner:-$id}
	done
fi
owner=${owner:-$pane}

if [[ $owner == "$pane" ]]; then
	owner_cwd=$cwd owner_pw=$pw owner_pfl=$pfl
else
	IFS='|' read -r owner_pfl owner_pw owner_cwd <<<"$(tmux display-message -p -t "$owner" '#{pane_floating_flag}|#{pane_width}|#{pane_current_path}' 2>/dev/null)"
	[[ $owner_pw =~ ^[0-9]+$ ]] || exit 0
fi

unavail_verdict="" unavail_msg=""
crew_abs="" img_mode="" img_key="" img_manifest=""

# check_view <view>: 0 when it can open for $owner, else the verdict and message it would report.
check_view() {
	case $1 in
	dash)
		crew_abs="$(command -v crew)" && return 0
		unavail_verdict=nocrew unavail_msg="crew is not on PATH"
		;;
	images)
		if [[ $TOGGLE == @* || ! -x $TOGGLE ]]; then
			unavail_verdict=nobin unavail_msg="image carousel is not installed"
			return 1
		fi
		local env_args=(TMUX_PANE="$owner")
		((bridged)) && env_args+=(AEYE_BRIDGED=1)
		IFS=$'\t' read -r img_mode img_key img_manifest < <(env "${env_args[@]}" "$TOGGLE" --resolve 2>/dev/null)
		# A kitty/other host opens a window, never a pane: only an explicit I may run it.
		if [[ $img_mode != tmux ]]; then
			[[ $view == images ]] && return 0
			unavail_verdict=nopane unavail_msg="image carousel does not open in a tmux pane here"
			return 1
		fi
		[[ -s $img_manifest ]] && return 0
		unavail_verdict=noimages unavail_msg="no images yet for this pane"
		;;
	esac
	return 1
}

# open_dash <width> <pref>: split beside the owner and stamp in the same invocation.
open_dash() {
	local narrow="" cmd relaunch args id
	[[ $("$crew_abs" dash --help </dev/null 2>&1) == *--narrow* ]] && narrow=" --narrow"
	printf -v cmd 'exec %q dash%s' "$crew_abs" "$narrow"
	# The relaunch runs in the user's default shell, fish included: keep it POSIX and fish-safe.
	relaunch="tmux set -p @pane_label $SIDE_LABEL; tmux set -p @pane_pref_width $2; tmux set -p @og_sidebar dash; tmux set-hook -R -t \"\$TMUX_PANE\" window-layout-changed; exec crew dash$narrow"
	args=(split-window -h -l "$1" -t "$owner" -P -F '#{pane_id}')
	[[ -z $owner_cwd ]] || args+=(-c "${owner_cwd//#/##}")
	id="$(tmux "${args[@]}" "$cmd" \; \
		set-option -p @pane_label "$SIDE_LABEL" \; \
		set-option -p @pane_pref_width "$2" \; \
		set-option -p @og_sidebar dash \; \
		set-option -p @og_sidebar_owner "$owner" \; \
		set-option -p @remux_relaunch "$relaunch" 2>/dev/null)"
	[[ $id == %* ]] && return 0
	report noslot "could not open a side pane"
	return 1
}

# open_images <width|""> <pref>: aeye's launcher, then stamp the viewer it made, then resize.
open_images() {
	local pid src viewer="" env_args=(AEYE_SPLIT=side AEYE_FLOAT=never TMUX_PANE="$owner")
	while IFS='|' read -r pid src; do
		[[ $src == "$img_key" && $pid != "$slot" ]] && tmux kill-pane -t "$pid"
	done < <(tmux list-panes -s -t "$win" -F '#{pane_id}|#{@claude_img_src}')
	((bridged)) && env_args+=(AEYE_BRIDGED=1)
	env "${env_args[@]}" "$TOGGLE"
	while IFS='|' read -r pid src; do
		[[ $src == "$img_key" ]] && viewer=$pid
	done < <(tmux list-panes -t "$win" -F '#{pane_id}|#{@claude_img_src}')
	if [[ -z $viewer ]]; then
		report noslot "could not open the image carousel"
		return 1
	fi
	tmux set-option -p -t "$viewer" @pane_pref_width "$2" \; \
		set-option -p -t "$viewer" @og_sidebar images \; \
		set-option -p -t "$viewer" @og_sidebar_owner "$owner"
	[[ -z $1 ]] || tmux resize-pane -t "$viewer" -x "$1"
	return 0
}

hide() {
	tmux set-option -w -t "$win" @og_sidebar_view "$slot_view"
	tmux kill-pane -t "$slot"
	report ok
}

# show <view>: open, or switch when a slot of the other view exists.
show() {
	local w="" pref=""
	if [[ -n $slot ]]; then
		w=$slot_w
		pref=$slot_pref
		if [[ -z $pref ]]; then
			[[ $slot_view == dash ]] && pref=$DASH_PREF || pref=$IMAGES_PREF
		fi
		tmux kill-pane -t "$slot"
	else
		if [[ $grid == 1 || $zoom == 1 || $owner_pfl == 1 ]]; then
			fallback "$1"
			return
		fi
		if [[ $1 == dash ]]; then
			w=$((ww * SIDE_PCT / 100))
			((w < SIDE_MIN)) && w=$SIDE_MIN
			((w > SIDE_MAX)) && w=$SIDE_MAX
			if ((owner_pw - w - 1 < SIDE_KEEP)); then
				fallback dash
				return
			fi
			pref=$DASH_PREF
		else
			if ((owner_pw < IMAGES_FIT)); then
				fallback images
				return
			fi
			pref=$IMAGES_PREF
		fi
	fi
	if [[ $1 == dash ]]; then
		open_dash "${w:-$((ww * SIDE_PCT / 100))}" "$pref" || return
	else
		open_images "$w" "$pref" || return
	fi
	tmux set-option -w -t "$win" @og_sidebar_view "$1"
	report ok
}

if [[ -n $slot && ($view == toggle || $slot_view == "$view") ]]; then
	hide
	exit 0
fi

# A switch kills the slot first: with no other pane to hold the new view that would close the window.
if [[ -n $slot && ($owner == "$slot" || $owner_pfl == 1) ]]; then
	report noslot "no pane beside the sidebar to hold the other view"
	exit 0
fi

if [[ $view == toggle ]]; then
	first=${last_view:-}
	if [[ $first != dash && $first != images ]]; then
		[[ -n $crew_name ]] && first=dash || first=images
	fi
	[[ $first == dash ]] && second=images || second=dash
	targets=("$first" "$second")
else
	targets=("$view")
fi

first_verdict="" first_msg=""
for t in "${targets[@]}"; do
	if check_view "$t"; then
		# An explicit I on a kitty host: the plain launcher, the slot untouched.
		if [[ $t == images && $img_mode != tmux ]]; then
			fallback images
			exit 0
		fi
		show "$t"
		exit 0
	fi
	[[ -n $first_msg ]] || { first_verdict=$unavail_verdict first_msg=$unavail_msg; }
done
report "$first_verdict" "$first_msg"
exit 0
