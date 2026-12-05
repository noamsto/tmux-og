package render

import (
	"fmt"
	"strings"

	"github.com/noamsto/tmux-og/generator/config"
)

// sideStatusPad is one fixed blank row above the list, so the first window does
// not butt against the status line.
const sideStatusPad = "#[nl]"

// sideStatusStyle colours the separator tmux draws on the sidebar's inner edge
// (an ACS line in this style's foreground; tmux has no weight or per-pane
// colour for it, so it takes the pane border's mauve). Every row sets its own
// foreground, so this default reaches only that line.
const sideStatusStyle = "fg=#{@thm_mauve},bg=#{@thm_bg}"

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

	// @window_pr_num is the PR icon glued to the digits. A format substitution
	// splits them the same in a UTF-8 and a C locale (byte slicing does not). The
	// icon is a user option that may hold ASCII digits or be empty, and a regex
	// cannot tell its digit from the number's, so the digits come from the number
	// option itself and the space is drawn only when an icon remains.
	prIconPart := "#{s/[0-9]+//:#{@window_pr_num}}"
	prNum := "#{?#{@window_pr_num}," + prIconPart + "#{?" + prIconPart + ", ,}" + prNumber + ",}"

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
		chip:      prColor + "#{@window_pr_glyph}" + prNumTint + prNum + "#[nounderscore]",
		chipPlain: "#{@window_pr_glyph}" + prNum,
	}
}

// sideRow is one window's card: a rounded frame around its rows, with no blank
// row below it. A window with no line-1 metadata (codename,
// repo tag, host tag, issue id, age, PR chip) takes one content row,
// "<icon> title": the icon only when it is set and the "N: " index only while
// the prefix is held. Any metadata gives it two: line 1 is the
// identity and status (index, codename, repo, host, issue id, icon, zoom, age,
// PR chip) and line 2 the title, starting at the content edge with no indent.
// The choice is a function of the window's stamps alone, so resizing the sidebar
// or retitling a window never reshapes the list.
// Zoom is not metadata: reflow stamps no zoom option and the flag toggles live,
// so on a one-row window the marker follows the title and is charged to its
// budget instead. The icon is not metadata either: it never changes the row
// count, so a window whose foreground process gains or loses one keeps its shape.
//
// Every row of the card (borders, content) carries its own range so a click on
// any of them selects the window; list=focus opens the card's top border and
// list=on closes its bottom border, so the current window's whole card stays in
// view and the next card follows immediately.
//
// A row is a margin cell and the box, side-status-width - 1 cells; tmux keeps
// the last cell for the separator. The box is "│ ", the content padded to
// the inner width I = side-status-width - 6 (a repeated space, sized by the
// measured #{w:} of the content, which ignores #[…] styles), and " │".
//
// The title is the elastic part: its budget is the inner width less the cells of
// "N: ", charged only while the prefix is held (#{client_prefix}, measured), and
// one cell for the ellipsis (#{=/N/…:} appends the marker after N cells,
// measured). Line 2 has no index, so its budget is the inner width less one cell
// for the ellipsis (`side-status-width - 7`). A budget under
// 2 hides it: a 0 limit means "no clip", a negative one keeps the tail, and 1
// cell is only the ellipsis. Line 1 drops the repo tag when its segments alone
// overflow the inner width and another segment remains, so the right end (age, PR
// chip) is never what tmux cuts and the repo tag is never the lone casualty
// that would leave a bare index. The index is charged in that sum too, so the
// repo-drop boundary follows the prefix. Only the always-kept segments (index, codename,
// host, issue id, icon, age, chip, and a repo tag that is line 1's only segment)
// can still overflow, on a sidebar narrower than they are; the pad then draws
// nothing and the right border shifts out.
func sideRow(current bool) string {
	rangeOpen := "#[range=window|#{window_index}]"
	topOpen, bottomEnd := rangeOpen, "#[norange]"
	base, idStyle, tail := sideStyleOther, "#[bold]", "#[nobold]"
	border := "#[fg=#{@og_c_dim}#,bg=#{@thm_bg}#,nobold]"
	if current {
		topOpen, bottomEnd = "#[range=window|#{window_index} list=focus]", "#[norange list=on]"
		base, idStyle, tail = sideStyleCurrent, "#[bold]", ""
		border = "#[fg=#{@thm_mauve}#,bg=#{@thm_bg}#,nobold]"
	}
	p := newSideRowPieces(base)

	// The window index is drawn only while the prefix is held; every width charge
	// measures the same conditional, so the right border stays in column in both states.
	idx := "#{?#{client_prefix},#{window_index}: ,}"

	id := "#{@window_label_id}"
	age := "#{?#{@window_claude_ago}, #[fg=#{@og_c_dim}]#{@window_claude_ago}" + base + ",}"
	// The cell between the issue id and the icon exists only with an id.
	idGap := "#{?" + id + ", ,}"
	suffix := idGap + "#{@window_icon_display}" + sideZoom + age + p.chip
	// The zoom marker is left out of the metadata tests below: it never makes a
	// window two-row, nor lets the lone repo tag drop.
	suffixMeta := "#{?#{@window_claude_ago}, #{@window_claude_ago},}" + p.chipPlain
	suffixPlain := idGap + "#{@window_icon_display}" + sideZoom +
		"#{?#{@window_claude_ago}, #{@window_claude_ago},}" + p.chipPlain
	// The icon stays a line-1 segment here, so a repo tag beside only an icon drops
	// on overflow.
	otherMeta := p.codenamePlain + p.hostPlain + id + "#{@window_icon_display}" + suffixMeta
	meta := p.codenamePlain + p.repoPlain + p.hostPlain + id + suffixMeta

	inner := "#{e|-:#{side-status-width},6}"
	used := "#{e|+:#{w:" + idx + p.codenamePlain + p.repoPlain + p.hostPlain + id + "}," +
		"#{w:" + suffixPlain + "}}"
	repoOf := func(tag string) string {
		return "#{?#{&&:#{e|>:" + used + "," + inner + "},#{!=:" + otherMeta + ",}},," + tag + "}"
	}

	// The title's leading space (reflow's rest after an issue id) is trimmed so
	// the content edge alone positions it. Line 2 has no index, so its budget is
	// the inner width less one cell for the ellipsis; line 1 charges the index.
	budgetFull := "#{e|-:#{side-status-width},7}"
	budgetIdx := "#{e|-:" + budgetFull + ",#{w:" + idx + "}}"
	// The one-row icon sits right after the index (or at the content edge when it
	// is released), and its cell and following space are charged to the title.
	// The probe is the icon without its colour restore, which has no width.
	iconProbe := "#{@window_icon_display}#{?#{@window_icon_display}, ,}"
	iconDrawn := iconProbe + base
	budget1 := "#{e|-:" + budgetIdx + ",#{e|+:#{w:" + sideZoom + "},#{w:" + iconProbe + "}}}"
	titleOf := func(budget string) string {
		return "#{?#{e|<:" + budget + ",2},,#{=/" + budget + "/…:#{s/^ //:#{@window_label_rest_long}}}}"
	}
	// A rule row spans the box: the margin cell, two corners and the dashes between.
	rule := func(open, l, r, end string) string {
		return open + border + " " + l + "#{R:─,#{e|-:#{side-status-width},4}}" + r + end + "#[nl]"
	}
	// probe is the same content without styles, which have no width: it keeps the
	// pad's measure from repeating the colour chains.
	content := func(c, probe string) string {
		return rangeOpen + border + " │ " + c + "#{R: ,#{e|-:" + inner + ",#{w:" + probe + "}}}" +
			border + " │#[norange]#[nl]"
	}
	title1, title2 := titleOf(budget1), titleOf(budgetFull)
	one := base + idx + iconDrawn + title1 + sideZoom
	oneProbe := idx + iconProbe + title1 + sideZoom
	line1 := base + idx + p.codename + repoOf(p.repo) + p.host + idStyle + id + tail + suffix
	line1Probe := idx + p.codenamePlain + repoOf(p.repoPlain) + p.hostPlain + id + suffixPlain
	line2 := base + title2
	line2Probe := title2
	return rule(topOpen, "╭", "╮", "#[norange]") +
		"#{?#{==:" + meta + ",}," + content(one, oneProbe) + "," +
		content(line1, line1Probe) + content(line2, line2Probe) + "}" +
		rule(rangeOpen, "╰", "╯", bottomEnd)
}

// sideStatusRow is the side-status-format[0] value: a blank pad row, tmux's list
// header, then one entry per window, the current one carrying list=focus.
func sideStatusRow(*config.Config) string {
	return sideStatusPad + sideStatusHeader + "#{W:" + sideRow(false) + "," + sideRow(true) + "}"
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
			`set -g side-status-style "`+sideStatusStyle+`"`,
			`set -g side-status-format "`+quoteConfigString(sideStatusRow(cfg))+`"`)
	}
	return strings.Join(append(lines, "%endif"), "\n")
}

// quoteConfigString makes s safe inside a tmux double-quoted config string,
// where '"', '\' and '$' are interpreted. The row carries none today.
var quoteConfigString = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace
