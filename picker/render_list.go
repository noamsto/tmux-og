package main

// This file holds the list shape's renderer and its chrome (search bar,
// separator, hint line), split out of tui.go (#286).

import (
	imgcolor "image/color"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/noamsto/tmux-og/picker/palette"
	"github.com/noamsto/tmux-og/picker/probekit"
)

func (m tuiModel) renderList() string {
	h := m.listHeight()
	w := m.listWidth()

	selBgHex := m.thmColorHex(palette.SelBg)
	selBg := lipgloss.Color(selBgHex)
	selStyle := lipgloss.NewStyle().
		Background(selBg)
	// ANSI reset (\033[0m) inside display strings kills the background.
	// Replace resets with "reset faint+fg, re-apply bg" so background persists
	// without a dim span carrying over to the rest of the row.
	selResetKeepBg := "\033[22;39m" + ansiBg(selBgHex)

	markGlyph := lipgloss.NewStyle().
		Foreground(m.thmColor(palette.Highlight)).
		Render("✓")

	bodyH, start, pin, colPin := m.listLayout(h)

	lines := make([]string, 0, h)
	if colPin {
		lines = append(lines, fitVisibleWidth("  "+m.visible[0].display, w))
	}
	if pin >= 0 {
		lines = append(lines, fitVisibleWidth("  "+m.renderHeaderItem(m.visible[pin], w), w))
	}
	for i := start; i < start+bodyH && i < len(m.visible); i++ {
		item := m.visible[i]
		marked := m.isMarked(item)
		switch {
		case item.headerLabel != "":
			lines = append(lines, fitVisibleWidth("  "+m.renderHeaderItem(item, w), w))
		case i == m.cursor:
			prefix := "▶ "
			if marked {
				prefix = "▶" + strings.ReplaceAll(markGlyph, "\033[0m", selResetKeepBg)
			}
			patched := strings.ReplaceAll(item.display, "\033[0m", selResetKeepBg)
			line := fitVisibleWidth(prefix+patched, w)
			lines = append(lines, selStyle.Render(line))
		case marked:
			lines = append(lines, fitVisibleWidth(" "+markGlyph+item.display, w))
		default:
			lines = append(lines, fitVisibleWidth("  "+item.display, w))
		}
	}
	empty := strings.Repeat(" ", w)
	for len(lines) < h {
		lines = append(lines, empty)
	}

	return strings.Join(lines, "\n")
}

// listLayout splits the h list lines into pinned lines and body: bodyH rows
// from visible[start], with the governing header at visible[pin] (-1 for none)
// on the line above them. One pinned line carries whichever header governs the
// rows beneath it: the column glyphs through the session list, the divider once
// inside Remote or New session, the group row in window mode. Window mode adds
// a second, permanent line above that one for its column labels (colPin).
func (m tuiModel) listLayout(h int) (bodyH, start, pin int, colPin bool) {
	bodyH, start, pin = h, m.scrollStart(h), -1
	if m.windowMode && h > 2 && len(m.visible) > 0 && m.visible[0].isColumnHeader {
		colPin = true
		bodyH = h - 1
		start = m.scrollStart(bodyH)
		if governingGroupIdx(m.visible, start) >= 0 {
			bodyH = h - 2
			start = m.scrollStart(bodyH)
			pin = governingGroupIdx(m.visible, start)
		}
		// The pinned rows are drawn above the body: never draw one twice.
		if start == pin || start == 0 {
			start++
		}
		return bodyH, start, pin, colPin
	}
	if h > 1 {
		if governingHeaderIdx(m.visible, start) >= 0 {
			bodyH = h - 1
			start = m.scrollStart(bodyH)
			pin = governingHeaderIdx(m.visible, start)
			// At the top of the list the pinned row IS visible[start]; advance
			// past it rather than drawing it twice and wasting the line.
			if pin == start {
				start++
			}
		}
	}
	return bodyH, start, pin, colPin
}

// governingGroupIdx is governingHeaderIdx for window mode, where the column row
// at index 0 is pinned on its own line and so never counts as the group header.
func governingGroupIdx(items []listItem, start int) int {
	if start >= len(items) {
		start = len(items) - 1
	}
	for i := start; i > 0; i-- {
		if items[i].isHeader {
			return i
		}
	}
	return -1
}

// governingHeaderIdx returns the index of the header that labels the rows at
// start — start itself when that is the header. -1 under a query, where the
// column row is filtered out with everything else that does not match.
func governingHeaderIdx(items []listItem, start int) int {
	if start >= len(items) {
		start = len(items) - 1
	}
	for i := start; i >= 0; i-- {
		if items[i].isHeader || items[i].isColumnHeader {
			return i
		}
	}
	return -1
}

// renderHeaderItem draws a header at the real popup width. A section divider
// carries a label and a glyph rather than a finished rule because the collectors
// that build these items do not know the width — they emit 220 dashes and leave
// the clipping to the renderer.
func (m tuiModel) renderHeaderItem(item listItem, w int) string {
	if item.headerLabel == "" {
		return item.display
	}
	accent := lipgloss.NewStyle().
		Foreground(m.thmColor(palette.Accent))
	rule := lipgloss.NewStyle().
		Foreground(m.thmColor(palette.Rule))

	head := rule.Render("──") + " "
	if item.headerIcon != "" {
		head += accent.Render(item.headerIcon) + " "
	}
	head += accent.Render(item.headerLabel) + " "

	// -2 for the two leading spaces every list line carries.
	fill := w - 2 - visibleWidth(head)
	if fill < 1 {
		return head
	}
	return head + rule.Render(strings.Repeat("─", fill))
}

func (m tuiModel) renderSeparator() string {
	sepColor := lipgloss.NewStyle().
		Foreground(m.thmColor(palette.Rule))
	return sepColor.Render(strings.Repeat("─", m.innerWidth()))
}

func (m tuiModel) renderSearch() string {
	blue := lipgloss.NewStyle().Foreground(m.thmColor(palette.Blue))
	dim := lipgloss.NewStyle().Foreground(m.thmColor(palette.Dim))

	icon := blue.Render("  ")
	var queryStr string
	switch {
	case m.query != "":
		queryStr = m.query + "█"
	case m.mode == modeWall && !m.querying:
		// In wall mode letters navigate the grid, not type — filtering only
		// starts by pressing /, so "type to filter..." would contradict the
		// wall's own hint line (renderWallHints).
		queryStr = dim.Render("/ to filter...") + " "
	default:
		queryStr = dim.Render("type to filter...") + " "
	}

	// Dropped, never truncated, when the row is too narrow for it: the query
	// being typed outranks it.
	row := icon + queryStr
	if chip := m.scopeChip(); chip != "" {
		if led := icon + chip + dim.Render(" │ ") + queryStr; visibleWidth(led) <= m.width {
			row = led
		}
	}

	return lipgloss.NewStyle().
		Width(m.width).
		BorderStyle(lipgloss.NormalBorder()).
		BorderBottom(true).
		BorderForeground(m.thmColor(palette.Rule)).
		Render(m.withHostBadge(row))
}

// withHostBadge right-aligns the remote host on the search row, so a picker
// that looks identical to the local one still says whose sessions it lists.
// Dropped, never truncated, when the row is too narrow for both: the query
// being typed outranks it.
func (m tuiModel) withHostBadge(row string) string {
	if m.emitHost == "" {
		return row
	}
	badge := lipgloss.NewStyle().
		Foreground(m.thmColor(palette.Mauve)).
		Render(" " + m.emitHost + " ")
	gap := m.width - visibleWidth(row) - visibleWidth(badge)
	if gap < 1 {
		return row
	}
	return row + strings.Repeat(" ", gap) + badge
}

// scopeChip is the active Tab host scope, led at the left of the search row so
// a host/all-hosts view says whose sessions it lists before the query does.
// scopeLocal has none.
func (m tuiModel) scopeChip() string {
	return renderScopeChip(m.scope, hostColorFunc(m.tmuxOpts), m.thmColor(palette.Highlight))
}

// renderScopeChip takes its colours as values so it renders without a tuiModel.
func renderScopeChip(scope hostScope, hostColor func(string) string, highlight imgcolor.Color) string {
	switch scope.kind {
	case scopeHost:
		return hostColor(scope.host) + scope.host + "\033[0m"
	case scopeAll:
		return lipgloss.NewStyle().Foreground(highlight).Render("all hosts")
	case scopeLocal:
	}
	return ""
}

func (m tuiModel) renderHints() string {
	dim := lipgloss.NewStyle().Foreground(m.thmColor(palette.Dim))
	key := lipgloss.NewStyle().Foreground(m.thmColor(palette.Accent))

	if m.attach != nil {
		return m.renderAttachStatus(dim, key)
	}

	if m.killRun != nil {
		return m.renderKillStatus(dim, key)
	}

	if len(m.killConfirm) > 0 {
		return m.renderKillConfirm()
	}

	if m.superOffer != nil {
		return m.renderSuperOffer()
	}

	if m.statusMsg != "" {
		red := lipgloss.NewStyle().Foreground(m.thmColor(palette.Warn))
		return fitVisibleWidth(red.Render("  "+m.statusMsg), m.width)
	}

	hint := func(k, desc string) string {
		return key.Render(k) + dim.Render(":"+desc)
	}

	highlight := lipgloss.NewStyle().Foreground(m.thmColor(palette.Highlight))

	agentLabel := "agents"
	if m.agentOnly {
		agentLabel = highlight.Render(agentLabel)
	}
	scratchLabel := "scratch"
	if m.scratchOnly {
		scratchLabel = highlight.Render(scratchLabel)
	}

	item, hasItem := m.currentItem()

	killLabel := "kill"
	if hasItem && item.createPath != "" {
		killLabel = "forget"
	}
	// A row whose kill lands on another machine has to say so before it is
	// pressed. Remote session, remote window and mirror window kills are all
	// y/N confirmed.
	_, mirrorKill := m.mirrorKillTarget(item)
	if hasItem && (item.bridgePane != "" || isKillableRemoteSession(item) || item.remoteWindowID != "" || mirrorKill) {
		killLabel = "kill remote"
	}

	// ^/ goes back to the wall in a wall-launched popup, and toggles the preview
	// in every other one — the label has to say which.
	toggleLabel := "preview"
	if m.wallLaunched {
		toggleLabel = "wall"
	}

	// Emit mode never switches or creates — enter only writes the pick back to
	// the wrapper (spec D8) — and inherits no session/window to kill or forget.
	onRemoteWindow := hasItem && item.remoteWindowID != "" && m.mode != modeWall
	enterLabel := "open"
	switch {
	case m.emitPath != "":
		enterLabel = "pick"
	case len(m.markedRemoteItems()) > 0:
		enterLabel = "open " + strconv.Itoa(len(m.markedRemoteItems()))
	case onRemoteWindow && m.canPlace:
		enterLabel = "place"
	}

	parts := []string{
		hint("^jk/↑↓", "nav"),
		hint("enter", enterLabel),
	}
	if onRemoteWindow && m.canPlace && m.emitPath == "" {
		parts = append(parts, hint("^e", "jump"))
	}
	if m.emitPath == "" && (!hasItem || item.remoteDirPath == "") {
		parts = append(parts, hint("^x", killLabel))
	}
	parts = append(parts,
		hint("^a", agentLabel),
		hint("^s", scratchLabel),
	)
	if m.windowMode {
		groupLabel := "group"
		if m.stateGrouped {
			groupLabel = highlight.Render(groupLabel)
		}
		parts = append(parts, hint("^g", groupLabel))
	}
	if m.emitPath == "" && len(configuredHosts(m.tmuxOpts)) > 0 {
		scopeLabel := "scope"
		if m.scope.kind != scopeLocal {
			scopeLabel = highlight.Render(scopeLabel)
		}
		parts = append(parts, hint("⇥", scopeLabel))
	}
	if hasItem {
		if _, ok := remotePickHost(item, m.windowMode); ok {
			parts = append(parts, hint("^o", "browse"))
		}
	}
	if (hasItem && m.markable(item)) || len(m.marked) > 0 {
		markLabel := "mark"
		if len(m.marked) > 0 {
			markLabel = highlight.Render(markLabel)
		}
		parts = append(parts, hint("^t", markLabel))
	}
	parts = append(parts,
		hint("^/", toggleLabel),
		hint("M-hjkl", "scroll"),
		hint("q", "quit"),
	)

	// Clipped, not width-styled: a lipgloss Width() wraps this keymap onto a
	// second line at a narrow width, and bodyHeight has reserved exactly one
	// (renderWallHints clips for the same reason).
	return fitVisibleWidth("  "+strings.Join(parts, "  "), m.width)
}

// attachSpinnerFrames are single-cell braille dots — a multi-cell glyph here
// would shift the reserved suffix by a column mid-spin.
var attachSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// renderAttachStatus replaces the hint line while an attach is in flight, on
// the same row so bodyHeight is unchanged. The key-hint suffix gets its cells
// reserved first, like the kill prompt above, so the label is what truncates.
func (m tuiModel) renderAttachStatus(dim, key lipgloss.Style) string {
	if m.attach == nil {
		return ""
	}
	frame := attachSpinnerFrames[m.attach.frame%len(attachSpinnerFrames)]

	hintKey, hintDesc := "esc", "cancel"
	head := frame + " opening " + m.attach.label + " · " + attachPhaseLabel(m.attach.phase) +
		" · " + strconv.Itoa(int(time.Since(m.attach.phaseAt)/time.Second)) + "s"
	if m.attach.placing {
		head = frame + " placing " + m.attach.label + "…"
		hintKey, hintDesc = "esc", "quit"
	}
	if m.attach.cancelling {
		hintKey, hintDesc = "^c", "quit"
		head = frame + " cancelling " + m.attach.label + "…"
	}

	suffix := "  " + key.Render(hintKey) + dim.Render(":"+hintDesc)
	suffixWidth := visibleWidth(suffix)
	if suffixWidth >= m.width {
		return fitVisibleWidth("  "+head+suffix, m.width)
	}
	return fitVisibleWidth("  "+head, m.width-suffixWidth) + suffix
}

// renderKillStatus replaces the hint line while a kill batch is in flight,
// mirroring renderAttachStatus's reserved-suffix layout.
func (m tuiModel) renderKillStatus(dim, key lipgloss.Style) string {
	if m.killRun == nil {
		return ""
	}
	frame := attachSpinnerFrames[m.killRun.frame%len(attachSpinnerFrames)]

	hintKey, hintDesc := "esc", "cancel"
	head := frame + " killing " + m.killRun.label + " (" + strconv.Itoa(m.killRun.index+1) + "/" + strconv.Itoa(m.killRun.total) + ")"
	if m.killRun.cancelling {
		hintKey, hintDesc = "^c", "quit"
		head = frame + " cancelling " + m.killRun.label + "…"
	}

	suffix := "  " + key.Render(hintKey) + dim.Render(":"+hintDesc)
	suffixWidth := visibleWidth(suffix)
	if suffixWidth >= m.width {
		return fitVisibleWidth("  "+head+suffix, m.width)
	}
	return fitVisibleWidth("  "+head, m.width-suffixWidth) + suffix
}

// renderKillConfirm is the y/N prompt line for a staged kill, shared by the
// list and wall hint bars.
func (m tuiModel) renderKillConfirm() string {
	if len(m.killConfirm) == 0 {
		return ""
	}
	warn := lipgloss.NewStyle().Foreground(m.thmColor(palette.Warn))
	prompt := "kill " + m.killConfirm[0].remoteHost + "/" + m.killConfirm[0].remoteSess + " on the remote?"
	if it := m.killConfirm[0]; it.remoteWindowID != "" {
		prompt = "kill " + remoteRowLabel(it) + " " + it.remoteWindowName + " on the remote?"
	}
	if n := len(m.killConfirm); n > 1 {
		prompt = "kill " + strconv.Itoa(n) + " remote sessions?"
	}
	if isMirrorWindowKill(m.killConfirm[0]) {
		prompt = "kill " + probekit.SanitizeStatusText(m.killConfirm[0].target) + " on the remote?"
	}
	// The (y/N) answer is the one part that must never be truncated away,
	// so reserve its cells and clip only the name/question to the rest.
	suffix := warn.Render("  (y/N)")
	headWidth := max(m.width-visibleWidth("  (y/N)"), 0)
	return fitVisibleWidth(warn.Render("  "+prompt), headWidth) + suffix

}
