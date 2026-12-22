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

// windowIndexLabel is the displayed window index: "S" on a dispatcher window and
// base-index-shifted numbers while its session holds one (@og_disp_session), so
// the dispatcher stands outside the 1..n numbering. Click targets keep the real
// index. Byte-identical to status-format[1] and tmux-reflow-windows' IDX_LABEL.
const windowIndexLabel = "#{?@window_dispatcher_role,S,#{?@og_disp_session,#{e|-:#{window_index},#{base-index}},#{window_index}}}"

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
	nameLeft                string // the codename without the style directive after it
	repo, repoPlain         string
	repoText, hostText      string // the bottom rule's unstyled repo (when its tag shows) and a remote card's "@host"
	host, hostPlain         string
	chip, chipPlain         string
	mtPlain                 string // the dim model·tier segment's probe, "" when neither is stamped
}

func newSideRowPieces(base string) sideRowPieces {
	b := bridgeOpts()
	// A dispatcher window (@window_dispatcher_role, stamped by the sweep) names
	// itself with its role label in its own colour instead of a codename.
	name := "#{?#{@bridge_win},#{@bridge_crew_name},#{?@window_dispatcher_role,#{@window_dispatcher_label},#{@crew_name}}}"
	color := "#{?#{@bridge_win},#{@bridge_crew_color},#{?@window_dispatcher_role,#{@og_c_dispatcher},#{@crew_color}}}"
	// The bar's gate: a local @crew_name only while an agent runs, a mirror's
	// @bridge_crew_name always, and a dispatcher role with or without an agent.
	nameGate := "#{?#{@bridge_win},#{@bridge_crew_name},#{||:#{&&:#{@window_has_agent},#{@crew_name}},#{@window_dispatcher_role}}}"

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

	// @bridge_card_host is the daemon's answer to which host a card names: set on
	// mirrors of a mirror, placed mirrors and crew workers' mirrors.
	cardHost := "#{@bridge_card_host}"

	return sideRowPieces{
		base: base,
		codename: "#{?" + nameGate + ",#{?" + color + ",#[fg=" + color + "#,bg=#{@thm_bg}],}" +
			name + " " + base + ",}",
		codenamePlain: "#{?" + nameGate + "," + name + " ,}",
		nameLeft: "#{?" + nameGate + ",#{?" + color + ",#[fg=" + color + "#,bg=#{@thm_bg}],}" +
			name + ",}",
		repo:      "#{?" + repoShown + "," + crewRepoColor + repoName + " " + crewRepoTail + ",}",
		repoPlain: "#{?" + repoShown + "," + repoName + " ,}",
		repoText:  "#{?" + repoShown + "," + repoName + ",}",
		hostText:  "#{?" + cardHost + ",@" + cardHost + ",}",
		host: "#{?" + cardHost + ",#[fg=" + sideHostColor + "#,bg=#{@thm_bg}]#{@icon_remote} " + cardHost + " " +
			base + ",}",
		hostPlain: "#{?" + cardHost + ",#{@icon_remote} " + cardHost + " ,}",
		chip:      prColor + "#{@window_pr_glyph}" + prNumTint + prNum + "#[nounderscore]",
		chipPlain: "#{@window_pr_glyph}" + prNum,
		mtPlain:   "#{?" + crewModelTierAny + "," + crewModelTier + " ,}",
	}
}

// sideRow is one window's card: a framed box around its rows. A blank row follows
// each card only when the pane holds every card at its tallest plus the gap (see
// the gap piece); otherwise the next card follows immediately. The frame takes the window's
// crew colour when it has one (a mirror's @bridge_crew_color, else @og_c_dispatcher
// on a dispatcher window, else @crew_color while an agent runs), otherwise @og_c_dim. The current window draws the heavy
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
// A three-row card with any crew stamp (model, tier, phase, step, AC, alert,
// summary) takes the crew anatomy instead: the codename (crew colour) and dim
// model·tier ride the top rule's left, the issue id and whole PR chip its right
// beside the index; the repo (repo colour) and a mirror's dim @host ride
// the bottom rule's left, the age (the only timing stamp) its right. Line 1 is the
// live state alone, line 2 the title, so the card is four rows and the title wraps
// onto a fifth on a tall pane. Nothing in the borders is an icon except the PR
// chip's glyphs. When width runs out model·tier drops whole before the name clips,
// the badge is clipped (never dropped), the index never clips; on the bottom the age
// drops first, then the repo is clipped down to a cell and an ellipsis, and the
// host is clipped only when it alone exceeds the room. The rest of this comment
// describes the plain card.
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
	// @bridge_crew_color, else a dispatcher's @og_c_dispatcher (beating the
	// launcher's stale @crew_color), else @crew_color while an agent runs.
	frame := "#{?@bridge_crew_color,#{@bridge_crew_color},#{?@window_dispatcher_role,#{@og_c_dispatcher},#{?@window_has_agent,#{@crew_color},}}}"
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
	// The status of a crew card is all of its line 1: icons, zoom marker, then the
	// phase gauge (or alert, or the dispatcher's summary), phase word and AC count,
	// within the row's clip limit.
	crew := newCrewStatus(parts, base, budgetFull)
	statusProbe := "#{@window_icon_display}" + ageProbe + sideZoom + crew.probe
	// A card with any crew stamp takes the crew anatomy (identity on the borders);
	// without one it keeps the plain three rows.
	crewAny := parts.ref("crewany", "#{!=:"+crewModelTierAny+crew.probe+crewStepOpt+crewACOpt+"#{@window_dispatcher_role},}")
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
	idxSeg := " " + parts.ref("idx", windowIndexLabel) + " "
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
	// On a two-row card the model·tier segment follows the codename and is the
	// first thing line 1 drops: only while the whole line, repo tag included, is
	// narrower than L (line 1 ends in a style directive, so an exact-L line would
	// gain the clip's ellipsis), charged through used.
	mtDrawn := "#[fg=#{@og_c_dim}]" + crewModelTier + " " + base
	mtOf := func(lineW string) string {
		fits := "#{e|<:" + fmtSum(lineW, "#{w:"+p.mtPlain+"}") + "," + budgetFull + "}"
		return "#{?" + crewModelTierAny + ",#{?" + fits + "," + mtDrawn + ",},}"
	}
	// A space between the issue id and the chip only when both are drawn, so an
	// id-only line 1 does not end in a stray separator.
	chipGap := "#{?#{&&:" + id + "," + p.chipPlain + "}, ,}"
	// Over the inner width the tag drops while another segment remains.
	tag := parts.ref("repo", p.repo)
	seg2 := "#{?" + overInner + ",#{?#{!=:" + otherMeta + ",},," + tag + "}," + mtOf(used) + tag + "}"
	seg3 := "#{?" + overInner + ",#{?#{!=:" + otherMeta3 + ",},," + tag + "}," + tag + "}"
	line1 := base + p.codename + seg2 + p.host + idStyle + id + tail + suffix
	line1x := base + p.codename + seg3 + p.host + idStyle + id + tail + chipGap + p.chip
	line2x := base + "#{@window_icon_display}" + age + sideZoom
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
	refTop, refBottom := parts.ref("top"+variant, topRule), parts.ref("bottom"+variant, bottomRule)

	// The crew card's borders. The top rule is margin, corner, the left region
	// (codename, model·tier, then fill), the badge (id, chip), a dash, the index, a
	// dash and the corner; free is what the region and badge share and k what the
	// badge leaves the region, negative when the badge alone overflows. The badge is
	// whole when it fits, otherwise clipped to free cells (id first) and the region
	// is empty. The region's text is clipped to k - 1 cells (an ellipsis may add
	// one), dashes are appended and the sum is cut to k cells, so the fill needs no
	// width of its own; model·tier is drawn only when the whole left text, with its
	// trailing space, fits k - 1 cells uncut, so it drops before the name clips. The badge is the costly leaf: its width is
	// measured once, in k.
	lpw := parts.ref("lpw", "#{w:"+p.codenamePlain+p.mtPlain+"}")
	badgeDrawn := parts.ref("badge"+variant, "#{?#{!=:"+id+p.chipPlain+",}, "+idStyle+id+tail+chipGap+p.chip+" ,}")
	free := parts.ref("free", "#{e|-:#{e|-:#{side-status-width},6},"+idxW+"}")
	k := parts.ref("rk", "#{e|-:"+free+",#{w:"+parts.ref("bp", "#{?#{!=:"+id+p.chipPlain+",}, "+id+chipGap+p.chipPlain+" ,}")+"}}")
	// The left text has no trailing space. Without a badge the fill supplies a
	// separator cell, so the text gets k - 1 cells; a badge starts with a space and
	// the text gets all k. model·tier is admitted when the whole text fits that
	// room, and a cut text ends in an ellipsis within k cells.
	ks := parts.ref("rks", "#{e|-:"+k+",#{?#{!=:"+id+p.chipPlain+",},0,1}}")
	lnw := parts.ref("lnw", "#{w:"+p.codenamePlain+"}")
	leftDrawn := " " + p.nameLeft + "#{?" + crewModelTierAny + ",#{?#{e|<=:" + lpw + "," + ks + "}," +
		" #[fg=#{@og_c_dim}]" + crewModelTier + ",},}"
	ltx := parts.ref("ltx", "#{?"+crewModelTierAny+",#{?#{e|<=:"+lpw+","+ks+"},"+lpw+","+lnw+"},"+lnw+"}")
	// A single spare cell beside a badge would sit between two spaces, so it is rule.
	gapCell := "#{?#{&&:#{!=:" + id + p.chipPlain + ",},#{==:#{e|-:" + k + "," + ltx + "},1}}," + dash + ", }"
	leftBudget := "#{?#{e|<=:" + lnw + "," + ks + "}," + ks + ",#{e|-:" + k + ",1}}"
	region := "#{?#{e|>:" + k + ",1},#{=/" + k + ":#{=/" + leftBudget + "/…:" + leftDrawn + "}" + border +
		gapCell + "#{R:" + dash + ",#{side-status-width}}},#{?#{e|>:" + k + ",0}," + dash + ",}}"
	top3 := topOpen + border + margin + l + region +
		"#{?#{e|<:" + k + ",0},#{?#{e|>:" + free + ",1},#{=/#{e|-:" + free + ",1}/…:" + badgeDrawn + "}" + border + ",#{R:" + dash + "," + free + "}}," + badgeDrawn + border + "}" +
		dash + idxDrawn + dash + r + "#[norange]#[nl]"

	// The bottom rule is margin, corner, the left region (repo in its repo colour,
	// then a mirror's dim @host, then fill), the age and a dash and the
	// corner; bx is what the region and age share. The age drops first. Then the repo
	// is clipped to at least one cell and an ellipsis, and the host stays whole while
	// it fits; when it alone exceeds the room it is clipped too. Both pieces end in
	// the border style, so the fill keeps the frame colour.
	bx := "#{e|-:#{side-status-width},5}"
	rtxt, htxt := parts.ref("rtxt", p.repoText), parts.ref("htxt", p.hostText)
	aw := parts.ref("aw", "#{?@window_claude_ago,#{e|+:#{w:#{@window_claude_ago}},2},0}")
	lw := parts.ref("lw", "#{w: "+rtxt+htxt+" }")
	room := parts.ref("broom", "#{e|-:"+bx+",#{?#{e|<=:#{e|+:"+lw+","+aw+"},"+bx+"},"+aw+",0}}")
	// The host is cut to room - 4 cells so the repo keeps its minimum.
	fit := "#{e|<=:" + lw + "," + room + "}"
	hostClip := "#{?" + fit + "," + htxt + ",#{=/#{e|-:" + room + ",5}/…:" + htxt + "}}"
	hcw := parts.ref("hcw", "#{w:"+hostClip+"}")
	repoDrawn := parts.ref("brepo"+variant, "#{?"+rtxt+","+crewRepoColor+"#{?"+fit+","+rtxt+",#{=/#{e|-:#{e|-:"+room+",3},"+hcw+"}/…:"+rtxt+"}}"+border+",}")
	hostDrawn := parts.ref("bhost"+variant, "#{?"+htxt+",#[fg=#{@og_c_dim}]"+hostClip+border+",}")
	bottom3 := rangeOpen + border + margin + l2 +
		"#{=/" + room + ":#{?#{||:" + rtxt + "," + htxt + "}, " + repoDrawn + hostDrawn + "#{?#{&&:#{e|<:" + room + "," + bx + "},#{==:" + lw + "," + room + "}}," + dash + ", },}#{R:" + dash + ",#{side-status-width}}}" +
		"#{?#{e|<:" + room + "," + bx + "},#[fg=#{@og_c_dim}] #{@window_claude_ago} " + border + ",}" +
		dash + r2 + bottomEnd + "#[nl]"

	// Line 2 wraps onto a second row when the pane is tall enough for every card
	// to take five rows (a function of the pane and the title, never of the
	// selection). The first row is cut at L cells; the second starts where the
	// first ended, so a wide glyph on the boundary moves down whole. The cut falls on
// a word boundary where the word fits a row.
	ttl := parts.ref("ttl", "#{s/^ //:#{@window_label_rest_long}}")
	wrap := parts.ref("wrap", "#{&&:#{e|<=:#{e|+:#{e|*:#{session_windows},6},2},#{window_height}},"+
		"#{&&:#{e|>:"+budgetFull+",1},#{e|>:#{w:"+ttl+"},"+budgetFull+"}}}")
	// The cut backs up to the last space so a word is not split across the rows.
	// tcut is the first L + 1 cells of the title with their trailing partial word
	// (and the space before it) removed: a suffix, so it never exceeds the raw cut
	// in cells whatever the glyph widths, and it ends on a word boundary whether
	// the raw cut fell mid-word or just before a space. It is used when it fits a
	// row and the word it backed over (its fragment in the probe plus the rest of
	// it in the tail) fits a row too; a title with no space in its first L + 1
	// cells, or a straddling word longer than a row, is cut hard at L as before.
	// The cut is anchored with a § sentinel (a "$" would be interpreted by the
	// config string); in a byte-wise locale a last word holding a byte of § (ç)
	// fails the match and falls back to the hard cut.
	tprobe := parts.ref("tprobe", "#{=/#{e|+:"+budgetFull+",1}:"+ttl+"}")
	tcut := parts.ref("tcut", "#{s/§//:#{s/ [^ §]*§//:"+tprobe+"§}}")
	ttail := parts.ref("ttail", "#{=/-#{e|-:#{w:"+ttl+"},#{w:"+tprobe+"}}:"+ttl+"}")
	backUp := "#{&&:#{e|<=:#{w:" + tcut + "}," + budgetFull + "},#{e|<=:#{e|+:#{e|-:#{w:" + tprobe + "},#{w:" + tcut + "}},#{w:#{s/ .*//:" + ttail + "}}},#{e|+:" + budgetFull + ",1}}}"
	ta := parts.ref("ta", "#{?"+backUp+","+tcut+",#{=/"+budgetFull+":"+tprobe+"}}")
	tk := parts.ref("tk", "#{e|-:#{w:"+ttl+"},#{w:"+ta+"}}")
	titleRow := parts.ref("trow"+variant, "#{?"+wrap+","+base+ta+","+base+title2+"}")
	titleRowB := parts.ref("trowb"+variant, base+"#{s/^ +//:#{=/-"+tk+":"+ttl+"}}")
	line1n := parts.ref("line1n"+variant, base+crew.drawn)
	crewCard := parts.ref("top3"+variant, top3) + content(line1n) + content(titleRow) + "#{?" + wrap + "," + content(titleRowB) + ",}" + parts.ref("bottom3"+variant, bottom3)

	// A row gap follows each card when every card, at its tallest shape (five
	// rows: a plain three-row card or a wrapped crew card) plus the gap, fits the
	// pane: session_windows * 6 + 2 <= window_height, the +2 being the pad row and
	// one spare row (the list-marker header takes no row unless the list scrolls).
	// It is the wrap gate's bound, so wrapping never overflows a gapped list. The gate reads window_height, but tmux sizes the
	// sidebar from the drawing client: it follows the latest client's height, so a
	// shorter second client may scroll.
	gap := parts.ref("gap", "#{?#{e|<=:#{e|+:#{e|*:#{session_windows},6},2},#{window_height}},#[nl],}")

	ref1x, ref2x, refTitle, ref1, refOne := parts.ref("line1x"+variant, line1x), parts.ref("line2x"+variant, line2x),
		parts.ref("title"+variant, line2), parts.ref("line1"+variant, line1), parts.ref("one"+variant, one)
	three := "#{?#{?" + parts.ref("status", statusProbe) + ",#{?" + parts.ref("identity", identity) + ",1,0},0}," +
		"#{?" + crewAny + "," + crewCard + "," +
		refTop + content(ref1x) + content(ref2x) + content(refTitle) + refBottom + "}," +
		refTop + "#{?#{==:" + parts.ref("meta", meta) + ",}," + content(refOne) + "," +
		content(ref1) + content(refTitle) + "}" + refBottom + "}"
	return three + gap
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
