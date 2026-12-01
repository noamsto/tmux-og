package render

import (
	"fmt"
	"strings"

	"github.com/noamsto/tmux-og/generator/config"
)

// sideStatusHeader is tmux's own default opening of side-status-format: it
// declares the scroll markers after the first list=on, as the folded bar does.
const sideStatusHeader = "#[list=on]#[list=left-marker]#[acs]-#[noacs]#[nl]#[list=right-marker]#[acs].#[noacs]#[nl]"

// The tab colours of status-format[1]; '#,' because they sit inside the #{W:}
// template, where a bare comma in a style list would split its two arguments.
const (
	sideStyleCurrent = "#[fg=#{@thm_mauve}#,bg=#{@thm_bg}#,bold]"
	sideStyleOther   = "#[fg=#{@thm_subtext_0}#,bg=#{@thm_bg}]"

	sideHostColor = "#{?#{@window_host_color},#{E:@window_host_color},#{@og_c_host_peach}}"
	sideZoom      = "#{?window_zoomed_flag, 󰁌,}"
)

// sideRowPieces are the row parts both the drawn row and its width probe need.
// A probe is the same text without any #[…] so the title budget never depends on
// how #{w:} treats styles.
type sideRowPieces struct {
	base string // style the row restores after a tinted segment

	// Drawn, then plain, versions of the segments around the title.
	codename, codenamePlain string
	repo, repoPlain         string
	host, hostPlain         string
	chip, chipPlain         string
}

func newSideRowPieces(base string) sideRowPieces {
	b := bridgeOpts()
	name := b["crew_name"]
	color := b["crew_color"]
	// The bar's gate: a local @crew_name only while an agent runs, a mirror's
	// @bridge_crew_name always.
	nameGate := "#{&&:#{?#{@bridge_win},1,#{@window_has_agent}}," + name + "}"

	// The PR chip draws reflow's stamps; the tint chains are the bar's, so both
	// bars colour a PR the same way.
	prNumber := b["pr_number"]
	state := b["pr_state"]
	check := b["pr_check_state"]
	prColor := "#{?#{&&:" + prNumber + ",#{!=:" + prNumber + ",none}}," +
		"#{?#{==:" + state + ",merged},#[fg=#{@thm_mauve}]," +
		"#{?#{==:" + state + ",closed},#[fg=#{@og_c_pr_closed}]," +
		"#{?#{||:#{==:" + check + ",failure},#{==:" + b["pr_mergeable"] + ",conflicting}},#[fg=#{@thm_red}]," +
		"#{?#{==:" + check + ",pending},#[fg=#{@og_c_pr_pending}],#[fg=#{@og_c_pr_success}]}}}},}"
	review := b["pr_review"]
	prNumTint := "#{?#{==:" + state + ",open}," +
		"#{?#{==:" + review + ",approved},#[fg=#{@og_c_pr_success}]," +
		"#{?#{==:" + review + ",changes_requested},#[fg=#{@thm_red}]," +
		"#{?#{==:" + review + ",review_required},#[fg=#{@og_c_pr_closed}],}}}" +
		"#{?" + b["pr_auto_merge"] + ",#[underscore],},}"

	return sideRowPieces{
		base: base,
		codename: "#{?" + nameGate + ",#{?" + color + ",#[fg=" + color + "#,bg=#{@thm_bg}],}" +
			name + " " + base + ",}",
		codenamePlain: "#{?" + nameGate + "," + name + " ,}",
		repo:          crewRepoTag,
		repoPlain:     "#{?" + crewRepoShown + "," + crewRepoName + " ,}",
		host: "#{?#{@bridge_placed},#[fg=" + sideHostColor + "#,bg=#{@thm_bg}]#{@icon_remote} #{@bridge_host} " +
			base + ",}",
		hostPlain: "#{?#{@bridge_placed},#{@icon_remote} #{@bridge_host} ,}",
		chip:      prColor + "#{@window_pr_glyph}" + prNumTint + "#{@window_pr_num}#[nounderscore]",
		chipPlain: "#{@window_pr_glyph}#{@window_pr_num}",
	}
}

// sideRow is one window's row. The title is the elastic part: its budget is the
// sidebar width, less one cell of margin and one for the ellipsis (#{=/N/…:}
// appends the marker after N cells, measured), less the measured width of every
// other segment. A budget under 2 hides the title: a 0 limit means "no clip", a
// negative one keeps the tail, and 1 cell is only the ellipsis. When the other
// segments alone overflow the margin, the repo tag goes too, so the right end
// (age, PR chip) is never what tmux cuts. Only the always-kept segments (index,
// codename, host, issue id, icon, age, chip) can still overflow, on a sidebar
// narrower than they are.
func sideRow(current bool) string {
	open := "#[range=window|#{window_index}]#[nobold]"
	base, end, idStyle := sideStyleOther, "#[norange]", "#[bold]"
	tail := "#[nobold]"
	if current {
		open = "#[range=window|#{window_index} list=focus]"
		base, end, idStyle, tail = sideStyleCurrent, "#[norange list=on]", "#[bold]", ""
	}
	p := newSideRowPieces(base)

	id := "#{@window_label_id}"
	age := "#{?#{@window_claude_ago}, #[fg=#{@og_c_dim}]#{@window_claude_ago}" + base + ",}"
	suffix := " #{@window_icon_display}" + sideZoom + age + p.chip
	suffixPlain := " #{@window_icon_display}" + sideZoom +
		"#{?#{@window_claude_ago}, #{@window_claude_ago},}" + p.chipPlain

	used := "#{e|+:#{w:#{window_index}: " + p.codenamePlain + p.repoPlain + p.hostPlain + id + "}," +
		"#{w:" + suffixPlain + "}}"
	avail := "#{e|-:#{e|-:#{side-status-width},2}," + used + "}"
	title := "#{?#{e|<:" + avail + ",2},,#{=/" + avail + "/…:#{@window_label_rest_long}}}"
	// Without a title the row needs no ellipsis cell, so it overflows only past
	// width-1: avail (width-2-used) below -1.
	repo := "#{?#{e|<:" + avail + ",-1},," + p.repo + "}"

	return open + base + "#{window_index}: " + p.codename + repo + p.host +
		idStyle + id + tail + title + suffix + end + "#[nl]"
}

// sideStatusRow is the side-status-format[0] value: tmux's list header, then one
// row per window, the current one carrying list=focus.
func sideStatusRow(*config.Config) string {
	return sideStatusHeader + "#{W:" + sideRow(false) + "," + sideRow(true) + "}"
}

// SideStatusBlock is the %if-gated side-status block, no trailing newline. The
// gate is a live-server feature test: #{side-status} expands to off/left/right
// where the option exists and to nothing where it does not, so an older resident
// server (#407) never sees an option it would reject. The marker is the only
// thing tmux-reflow-windows reads; it is off when the window list stays on top.
func SideStatusBlock(cfg *config.Config) string {
	wl := cfg.WindowList
	lines := []string{`%if "#{side-status}"`}
	if wl.Placement == "top" {
		lines = append(lines, "set -g @og_side_status off")
	} else {
		lines = append(lines,
			"set -g @og_side_status "+wl.Side,
			fmt.Sprintf("set -g side-status-width %d", wl.Width),
			`set -g side-status-style "bg=#{@thm_bg}"`,
			`set -g side-status-format "`+quoteConfigString(sideStatusRow(cfg))+`"`)
	}
	return strings.Join(append(lines, "%endif"), "\n")
}

// quoteConfigString makes s safe inside a tmux double-quoted config string,
// where '"', '\' and '$' are interpreted. The row carries none today.
var quoteConfigString = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace
