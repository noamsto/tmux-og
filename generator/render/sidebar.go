package render

import (
	"fmt"
	"regexp"
	"slices"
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

// sideRowPart is a piece of the row kept in its own global option and pulled in
// with #{E:@name}, so the ancestors that hold only the reference stop re-scanning
// its text (see rowParts).
type sideRowPart struct{ name, text string }

// rowParts collects the pieces ref moves out of the row. tmux expands every
// #{...} node by scanning its whole text again, so a piece buried k nodes deep
// is scanned k times; behind a reference it is scanned once, where it is
// expanded. The expansion is the same text expanded at the same level, so the
// rendered row is unchanged.
type rowParts struct{ parts []sideRowPart }

// ref registers text under name, once per name, and returns its reference. Two
// uses of a name must carry the same text.
func (r *rowParts) ref(name, text string) string {
	if i := slices.IndexFunc(r.parts, func(p sideRowPart) bool { return p.name == name }); i < 0 {
		r.parts = append(r.parts, sideRowPart{name, text})
	} else if r.parts[i].text != text {
		panic("side-status row piece " + name + " registered with two texts")
	}
	return "#{E:@" + sideRowOptPrefix + name + "}"
}

// sideRowOptPrefix names the global options that hold the row's pieces.
const sideRowOptPrefix = "og_side_row_"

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
	mtPlain                 string // the dim model·tier segment's probe, "" when neither is stamped
}

func newSideRowPieces(base string) sideRowPieces {
	b := bridgeOpts()
	name := b["crew_name"]
	color := b["crew_color"]
	// The bar's gate: a local @crew_name only while an agent runs, a mirror's
	// @bridge_crew_name always.
	nameGate := "#{?#{@bridge_win},#{@bridge_crew_name},#{&&:#{@window_has_agent},#{@crew_name}}}"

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

	// A worker card always names its project, even in the session's own folder;
	// any other window keeps the hide-when-equal rule. A mirror's repo is
	// @bridge_repo whether or not it is placed into a local session.
	worker := nameGate
	workerRepo := "#{?#{@bridge_win},#{?#{@bridge_repo},#{b:@bridge_repo},},#{@crew_repo}}"
	repoName := "#{?" + worker + "," + workerRepo + "," + crewRepoName + "}"
	repoShown := "#{?" + worker + "," + workerRepo + "," + crewRepoShown + "}"

	return sideRowPieces{
		base: base,
		codename: "#{?" + nameGate + ",#{?" + color + ",#[fg=" + color + "#,bg=#{@thm_bg}],}" +
			name + " " + base + ",}",
		codenamePlain: "#{?" + nameGate + "," + name + " ,}",
		repo:          "#{?" + repoShown + "," + crewRepoColor + repoName + " " + crewRepoTail + ",}",
		repoPlain:     "#{?" + repoShown + "," + repoName + " ,}",
		host: "#{?#{@bridge_placed},#[fg=" + sideHostColor + "#,bg=#{@thm_bg}]#{@icon_remote} #{@bridge_host} " +
			base + ",}",
		hostPlain: "#{?#{@bridge_placed},#{@icon_remote} #{@bridge_host} ,}",
		chip:      prColor + "#{@window_pr_glyph}" + prNumTint + prNum + "#[nounderscore]",
		chipPlain: "#{@window_pr_glyph}" + prNum,
		mtPlain:   "#{?" + crewModelTierAny + "," + crewModelTier + " ,}",
	}
}

// sideRow is one window's card: a framed box around its rows, with no blank row
// below it, so the next card follows immediately. The frame takes the window's
// crew colour when it has one (a mirror's @bridge_crew_color, else @crew_color
// while an agent runs), otherwise @og_c_dim. The current window draws the heavy
// frame (┏━┓ ┃ ┗━┛) in @thm_mauve, and its leading margin cell is a ▌ instead of
// a space: the ▌ replaces that one cell, so the box is not shifted.
//
// A card draws three content rows when it has both an identity item and a status
// item: line 1 is the identity (codename, repo tag, host, issue id, PR chip),
// line 2 the status (icon, age, zoom marker) and line 3 the title. The age is
// legacy metadata, not a status item: a card whose only extra is age keeps the
// two-row shape. The icon and the zoom marker are not metadata either, so an
// icon-only or zoom-only card stays one row and a window whose foreground
// process gains or loses an icon keeps its shape. The row count is a function of
// the window's state (its stamps and the live zoom flag), never of the sidebar
// width or the prefix, so resizing or retitling never reshapes the list.
//
// Every row of the card (rules, content) carries its own range so a click on any
// of them selects the window; list=focus opens the card's top rule and list=on
// closes its bottom rule, so the current window's whole card stays in view.
//
// A row is a margin cell and the box, side-status-width - 1 cells; tmux keeps
// the last cell for the separator. The box is "│ ", the content padded to the
// inner width I = side-status-width - 6, and " │". Every content row is clipped
// to L = I - 1 cells with an ellipsis appended beyond L, so the content is at
// most I cells and the pad is never negative. The pad is not measured but cut to
// size (see content); tmux abandons a format that takes over 100 ms to expand,
// so the row's cost is bounded by TestSideStatusRowExpansionBudget.
//
// The window's index rides the top rule instead of a content row:
// "╭──────── 3 ─╮". The rule is shortened by the index's cell width so its
// corner stays in the content rows' column, and no content budget, pad or probe
// charges it.
//
// The title is the elastic part: its budget is the inner width less one cell for
// the ellipsis (#{=/N/…:} appends the marker after N cells). A budget under 2
// hides it: a 0 limit means "no clip", a negative one keeps the tail, and 1 cell
// is only the ellipsis. Line 1 drops the repo tag when its segments alone
// overflow the inner width and another line-1 segment remains, so the repo tag
// absorbs the overflow first: the clip trims the chip's last cell only once the
// line still reaches the inner width after the drop — including the exact-fit
// width, where the `> inner` drop test does not fire. Whatever is left
// (codename, host, issue id, chip, a repo tag that is line 1's only segment, and
// on a two-row card the icon, zoom marker and age) the clip trims to the inner
// width.
func sideRow(current bool, parts *rowParts) string {
	rangeOpen := "#[range=window|#{window_index}]"
	topOpen, bottomEnd := rangeOpen, "#[norange]"
	base, idStyle, tail := sideStyleOther, "#[bold]", "#[nobold]"
	variant := ""
	// The frame takes the window arm of the pane-border chain: a mirror's
	// @bridge_crew_color, else @crew_color while an agent runs.
	frame := "#{?@bridge_crew_color,#{@bridge_crew_color},#{?@window_has_agent,#{@crew_color},}}"
	fallback := "#{@og_c_dim}"
	side, l, r, l2, r2, dash, margin := "│", "╭", "╮", "╰", "╯", "─", " "
	if current {
		topOpen, bottomEnd = "#[range=window|#{window_index} list=focus]", "#[norange list=on]"
		base, idStyle, tail = sideStyleCurrent, "#[bold]", ""
		fallback = "#{@thm_mauve}"
		variant = "_cur"
		side, l, r, l2, r2, dash = "┃", "┏", "┓", "┗", "┛", "━"
	}
	border := "#{?" + frame + ",#[fg=" + frame + "#,bg=#{@thm_bg}#,nobold]," +
		"#[fg=" + fallback + "#,bg=#{@thm_bg}#,nobold]}"
	if current {
		margin = "#[fg=#{@thm_mauve}#,bg=#{@thm_bg}#,nobold]▌" + border
	}
	p := newSideRowPieces(base)

	id := "#{@window_label_id}"
	age := "#{?#{@window_claude_ago}, #[fg=#{@og_c_dim}]#{@window_claude_ago}" + base + ",}"
	ageProbe := "#{?#{@window_claude_ago}, #{@window_claude_ago},}"
	idGap := "#{?" + id + ", ,}"
	suffix := idGap + "#{@window_icon_display}" + sideZoom + age + p.chip
	suffixPlain := idGap + "#{@window_icon_display}" + sideZoom + ageProbe + p.chipPlain
	inner := "#{e|-:#{side-status-width},6}"
	budgetFull := "#{e|-:#{side-status-width},7}"
	// line 2 of a three-row card: icons, age, zoom marker, then the crew's phase
	// gauge (or alert, or the dispatcher's summary), phase word and AC count.
	crew := newCrewStatus(parts, base, age, ageProbe, budgetFull)
	statusDrawn := crew.drawn
	statusProbe := "#{@window_icon_display}" + ageProbe + sideZoom + crew.probe
	// Row-count predicates. identity and status items are disjoint: a card with
	// both takes three rows, otherwise today's two/one rule applies (age counts as
	// metadata, the icon and the zoom marker do not).
	identity := p.codenamePlain + p.mtPlain + p.repoPlain + p.hostPlain + id + p.chipPlain
	meta := p.codenamePlain + p.mtPlain + p.repoPlain + p.hostPlain + id + ageProbe + p.chipPlain
	otherMeta := p.codenamePlain + p.hostPlain + id + "#{@window_icon_display}" + ageProbe + p.chipPlain
	used := "#{e|+:#{w:" + p.codenamePlain + p.repoPlain + p.hostPlain + id + "},#{w:" + suffixPlain + "}}"
	// used is read once per line: overInner picks the arm, and an arm that shows the
	// model·tier segment needs used again only when the line fits the inner width.
	overInner := "#{e|>:" + used + "," + inner + "}"
	// The three-row line 1 carries neither icon nor age, so its repo-drop test
	// counts line 1's own segments: a repo-only card keeps its tag instead of
	// drawing a bare identity line.
	otherMeta3 := p.codenamePlain + p.hostPlain + id + p.chipPlain
	// The index rides the top rule, never a content row, so no budget, pad or
	// probe charges it.
	idxSeg := " #{window_index} "
	idxW := "#{w:" + idxSeg + "}"
	// The active card's index is a reverse-video chip in the border's colour
	// (the crew colour when the card has one, else mauve): the same three cells,
	// so idxW still charges the rule exactly.
	idxDrawn := idxSeg
	if current {
		idxDrawn = "#[reverse#,bold]" + idxSeg + "#[noreverse#,nobold]"
	}
	iconProbe := "#{@window_icon_display}#{?#{@window_icon_display}, ,}"
	iconDrawn := iconProbe + base
	// The one-row title keeps one cell in hand: the clip replaces the last cell
	// of a content that reaches budgetFull + 1, and on a zoomed one-row window
	// that cell is the marker.
	budgetFull1 := "#{e|-:" + budgetFull + ",1}"
	budget1 := "#{e|-:" + budgetFull1 + ",#{e|+:#{w:" + sideZoom + "},#{w:" + iconProbe + "}}}"
	titleOf := func(budget string) string {
		return "#{?#{e|<:" + budget + ",2},,#{=/" + budget + "/…:#{s/^ //:#{@window_label_rest_long}}}}"
	}
	title1, title2 := titleOf(budget1), titleOf(budgetFull)
	one := base + iconDrawn + title1 + sideZoom
	// The model·tier segment follows the codename and is the first thing line 1
	// drops: only while the whole line, repo tag included, is narrower than L
	// (line 1 ends in a style directive, so an exact-L line would gain the clip's
	// ellipsis). A two-row line 1 also carries the suffix, so it is charged through
	// used; a three-row one is charged its own segments, and while a repo tag is
	// shown also needs used to fit the inner width, so it never outlives the tag,
	// whose drop test is used. Without a tag there is nothing to outlive.
	mtDrawn := "#[fg=#{@og_c_dim}]" + crewModelTier + " " + base
	mtOf := func(lineW, also string) string {
		fits := "#{e|<:" + fmtSum(lineW, "#{w:"+p.mtPlain+"}") + "," + budgetFull + "}"
		if also != "" {
			fits = "#{&&:" + fits + "," + also + "}"
		}
		return "#{?" + crewModelTierAny + ",#{?" + fits + "," + mtDrawn + ",},}"
	}
	// A space between the issue id and the chip only when both are drawn, so an
	// id-only line 1 does not end in a stray separator.
	chipGap := "#{?#{&&:" + id + "," + p.chipPlain + "}, ,}"
	// Over the inner width the tag drops while another segment remains, and the
	// model·tier segment survives only on a three-row line without a tag.
	w3 := "#{w:" + p.codenamePlain + p.repoPlain + p.hostPlain + id + chipGap + p.chipPlain + "}"
	tag := parts.ref("repo", p.repo)
	seg2 := "#{?" + overInner + ",#{?#{!=:" + otherMeta + ",},," + tag + "}," + mtOf(used, "") + tag + "}"
	seg3 := "#{?" + overInner + "," + mtOf(w3, "#{==:"+p.repoPlain+",}") + "#{?#{!=:" + otherMeta3 + ",},," + tag + "}," +
		mtOf(w3, "") + tag + "}"
	line1 := base + p.codename + seg2 + p.host + idStyle + id + tail + suffix
	line1x := base + p.codename + seg3 + p.host + idStyle + id + tail + chipGap + p.chip
	line2x := base + statusDrawn
	line2 := base + title2
	// Every content row is clipped to the inner width, then padded to it. The pad
	// is not measured: inner spaces are appended to the clipped content and one
	// #{=/inner:} cuts the sum back to inner cells, so the content expands once; a
	// #{w:} of it would expand it twice, and a plain probe would undercount by one
	// cell. #{=/N:} counts cells like #{w:}, keeps every #[..] before its cut, and
	// adds no marker of its own, so the clip's ellipsis (which #{=/L/…:} appends
	// beyond L, and also when the visible width is exactly L and the value ends in
	// a style directive) is the only one.
	clip := "#{=/" + budgetFull + "/…:"
	content := func(c string) string {
		return rangeOpen + border + margin + side + " " +
			"#{=/" + inner + ":" + clip + c + "}#{R: ," + inner + "}}" +
			border + " " + side + "#[norange]#[nl]"
	}
	topRule := topOpen + border + margin + l +
		"#{R:" + dash + ",#{e|-:#{e|-:#{side-status-width},5}," + idxW + "}}" +
		idxDrawn + dash + r + "#[norange]#[nl]"
	bottomRule := rangeOpen + border + margin + l2 +
		"#{R:" + dash + ",#{e|-:#{side-status-width},4}}" + r2 + bottomEnd + "#[nl]"
	ref1x, ref2x, refTitle, ref1, refOne := parts.ref("line1x"+variant, line1x), parts.ref("line2x"+variant, line2x),
		parts.ref("title"+variant, line2), parts.ref("line1"+variant, line1), parts.ref("one"+variant, one)
	three := "#{?#{?" + parts.ref("status", statusProbe) + ",#{?" + parts.ref("identity", identity) + ",1,0},0}," +
		content(ref1x) + content(ref2x) + content(refTitle) + "," +
		"#{?#{==:" + parts.ref("meta", meta) + ",}," + content(refOne) + "," +
		content(ref1) + content(refTitle) + "}}"
	return topRule + three + bottomRule
}

// sideStatusFormat is the side-status-format[0] value and the options its
// references name. The row is a blank pad row, tmux's list header, then one entry
// per window, the current one carrying list=focus.
func sideStatusFormat(*config.Config) (string, []sideRowPart) {
	var parts rowParts
	row := sideStatusPad + sideStatusHeader + "#{W:" + sideRow(false, &parts) + "," + sideRow(true, &parts) + "}"
	pieces := make([]sideRowPart, len(parts.parts))
	for i, p := range parts.parts {
		pieces[i] = sideRowPart{p.name, directCondition(hoistMirror(p.text))}
	}
	return directCondition(row), pieces
}

// mirrorSelect opens the conditional that picks a mirror window's @bridge_*
// twin over the local option.
const mirrorSelect = "#{?#{@bridge_win},"

// hoistMirror asks "is this a mirror?" once per piece instead of at every
// option it reads: the piece becomes #{?#{@bridge_win},M,L}, M with each mirror
// select replaced by its mirror arm and L by its local arm. A text without a
// select is returned as is.
func hoistMirror(text string) string {
	if !strings.Contains(text, mirrorSelect) {
		return text
	}
	return mirrorSelect + escapeTopCommas(pickArm(text, 0)) + "," + escapeTopCommas(pickArm(text, 1)) + "}"
}

// pickArm replaces every mirror select in text by its arm (0 mirror, 1 local).
func pickArm(text string, arm int) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		if !strings.HasPrefix(text[i:], mirrorSelect) {
			out.WriteByte(text[i])
			i++
			continue
		}
		end := nodeEnd(text, i)
		args := topLevelSplit(text[i+len(mirrorSelect) : end])
		if len(args) != 2 || len(topLevelSplit(args[arm])) != 1 {
			panic("mirror select " + text[i:end+1] + " does not have two comma-free arms")
		}
		out.WriteString(pickArm(args[arm], arm))
		i = end + 1
	}
	return out.String()
}

// nodeEnd is the index of the '}' closing the '#{' at text[start].
func nodeEnd(text string, start int) int {
	depth := 0
	for i := start; i < len(text); i++ {
		switch {
		case text[i] == '#' && i+1 < len(text) && text[i+1] == '{':
			depth++
			i++
		case text[i] == '#' && i+1 < len(text) && strings.IndexByte("#,}", text[i+1]) >= 0:
			i++
		case text[i] == '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	panic("unbalanced format node in " + text[start:])
}

// topLevelSplit cuts text at the commas outside any #{...} and not escaped.
func topLevelSplit(text string) []string {
	var parts []string
	depth, from := 0, 0
	for i := 0; i < len(text); i++ {
		switch {
		case text[i] == '#' && i+1 < len(text) && text[i+1] == '{':
			depth++
			i++
		case text[i] == '#' && i+1 < len(text) && strings.IndexByte("#,}", text[i+1]) >= 0:
			i++
		case text[i] == '}':
			depth--
		case text[i] == ',' && depth == 0:
			parts = append(parts, text[from:i])
			from = i + 1
		}
	}
	return append(parts, text[from:])
}

// escapeTopCommas escapes the commas outside any #{...}, so text can be an
// argument of a conditional.
func escapeTopCommas(text string) string {
	parts := topLevelSplit(text)
	return strings.Join(parts, "#,")
}

// directConditionRe matches a #{?} whose condition is a plain user option.
var directConditionRe = regexp.MustCompile(`#\{\?#\{(@[A-Za-z0-9_]+)\},`)

// directCondition names a user option as the condition itself: #{?@x,a,b} is
// true exactly when #{?#{@x},a,b} is, and skips the nested expansion.
func directCondition(text string) string {
	return directConditionRe.ReplaceAllString(text, "#{?$1,")
}

// sideRowSets is the set line of each piece's option, in registration order.
func sideRowSets(parts []sideRowPart) []string {
	sets := make([]string, len(parts))
	for i, p := range parts {
		sets[i] = "set -g @" + sideRowOptPrefix + p.name + ` "` + quoteConfigString(p.text) + `"`
	}
	return sets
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
		row, parts := sideStatusFormat(cfg)
		lines = append(lines,
			"set -g @og_side_status "+wl.Side,
			fmt.Sprintf("set -g side-status-width %d", wl.Width),
			`set -g side-status-style "`+sideStatusStyle+`"`)
		lines = append(lines, sideRowSets(parts)...)
		lines = append(lines, `set -g side-status-format "`+quoteConfigString(row)+`"`)
	}
	return strings.Join(append(lines, "%endif"), "\n")
}

// quoteConfigString makes s safe inside a tmux double-quoted config string,
// where '"', '\' and '$' are interpreted. The row carries none today.
var quoteConfigString = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace
