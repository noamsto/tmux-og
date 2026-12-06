package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/noamsto/tmux-og/picker/enrichstate"
)

// cfg holds the launch-time flags: target, the PR-poller and issue-stamp
// binaries to spawn for refresh, the theme palette, and the enrich glyphs
// (raw — NOT ##-escaped).
type cfg struct {
	target, prEnrichBin, issueStampBin string
	// bridgeCtlBin/bridgeSock/bridgePane give a mirror window's [r] a ctl
	// handle to the remote's own poller (D5). All three are empty on a
	// non-mirror window, and can also be empty on a mirror whose bind
	// couldn't resolve @bridge_sock/@bridge_pane — hasBridgeHandle is the
	// single place that distinguishes "no handle" from "has one".
	bridgeCtlBin, bridgeSock, bridgePane                                                string
	fg, mauve, red, green, peach, blue, overlay0, subtext0                              string
	icLinear, icGitHub, icPending, icSuccess, icFailure, icMerged, icClosed, icConflict string
	icDraft                                                                             string
}

type model struct {
	cfg        cfg
	win        winState
	mirror     bool // true when the window is a bridge mirror; win came from @bridge_* only
	baseBranch string
	// bridgeHost is the mirror's remote host, read once at launch (it is
	// session-scoped, so the per-tick window read cannot see it).
	bridgeHost    string
	width, height int
	refreshing    bool
	// sending is the bridged-refresh re-entrancy guard, distinct from
	// refreshing: prBlock renders refreshing as "⧗ #N refreshing…", which
	// would misdescribe a local socket write as a PR fetch. Set on dispatch,
	// cleared by bridgeRefreshDoneMsg.
	sending      bool
	flash        string    // transient footer note ("opened ↗", a ctl error, …)
	flashIsError bool      // true renders flash in c.red instead of c.green
	flashUntil   time.Time // when flash clears; zero means nothing to clear
}

// cardHorizFrameSize is the horizontal frame taken by RoundedBorder() (2 cells)
// plus Padding(0,1) (2 cells) in card(). titleWidth() derives from this const so
// both stay in sync if the border or padding ever changes.
const cardHorizFrameSize = 4

const (
	widthFloor  = 34 // below this: drop the worktree path line, truncate harder
	heightFloor = 12 // below this: drop the worktree and agent lines up front
)

func (m model) sty(hex string) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(hex))
}

func (m model) colorFor(r enrichstate.ColorRole) string {
	switch r {
	case enrichstate.ColorMerged:
		return m.cfg.mauve
	case enrichstate.ColorClosed:
		return m.cfg.overlay0
	case enrichstate.ColorFailure:
		return m.cfg.red
	case enrichstate.ColorPending:
		return m.cfg.peach
	case enrichstate.ColorReviewRequired:
		return m.cfg.overlay0
	default:
		return m.cfg.green
	}
}

func (m model) glyphFor(r enrichstate.GlyphRole) string {
	switch r {
	case enrichstate.GlyphMerged:
		return m.cfg.icMerged
	case enrichstate.GlyphClosed:
		return m.cfg.icClosed
	case enrichstate.GlyphConflict:
		return m.cfg.icConflict
	case enrichstate.GlyphFailure:
		return m.cfg.icFailure
	case enrichstate.GlyphPending:
		return m.cfg.icPending
	default:
		return m.cfg.icSuccess
	}
}

func (m model) titleWidth() int {
	w := m.width - cardHorizFrameSize // border + padding
	if w < 10 {
		return 10
	}
	if w > 80 {
		return 80
	}
	return w
}

func truncate(s string, max int) string {
	return ansi.Truncate(s, max, "…")
}

func (w winState) noURLReason() string {
	if w.issueStampError != "" {
		return w.issueStampError
	}
	return "stamp failed"
}

func (m model) issueBlock() string {
	c, w := m.cfg, m.win
	if w.issueID == "" {
		return ""
	}
	glyph := c.icGitHub
	if w.issueProvider == "linear" {
		glyph = c.icLinear
	}
	head := m.sty(c.blue).Bold(true).Render(truncate(glyph+"  "+w.issueID, m.titleWidth()))
	title := m.sty(c.fg).Render(truncate(w.issueTitle, m.titleWidth()))
	if w.issueURL == "" {
		noURL := m.sty(c.overlay0).Render(truncate("no url — "+w.noURLReason(), m.titleWidth()))
		return lipgloss.JoinVertical(lipgloss.Left, head, title, noURL)
	}
	return lipgloss.JoinVertical(lipgloss.Left, head, title)
}

func (m model) prBlock() string {
	c, w := m.cfg, m.win
	if w.prNumber == "" || w.prNumber == "none" {
		return ""
	}
	if m.refreshing {
		return m.sty(c.peach).Render("⧗ #" + w.prNumber + " refreshing…")
	}
	cr, gr := enrichstate.Classify(w.prState, w.prCheck, w.prMergeable)
	glyph := m.glyphFor(gr)
	progress := ""
	if gr == enrichstate.GlyphPending {
		if pie := enrichstate.Pie(w.prProgress); pie != "" {
			glyph, progress = pie, w.prProgress
		}
	}
	if enrichstate.Draft(w.prState, w.prDraft) {
		glyph = c.icDraft + " " + glyph
	}
	numStyle := m.sty(m.colorFor(cr))
	if rc, ok := enrichstate.ReviewColor(w.prState, w.prReview); ok {
		numStyle = m.sty(m.colorFor(rc))
	}
	if enrichstate.AutoMerge(w.prState, w.prAutoMerge) {
		numStyle = numStyle.Underline(true)
	}
	badge := m.sty(m.colorFor(cr)).Render(glyph+" ") + numStyle.Render("#"+w.prNumber)
	if progress != "" {
		badge += m.sty(c.overlay0).Render("  " + progress + " checks")
	}
	badge = truncate(badge, m.titleWidth())
	title := m.sty(c.fg).Render(truncate(w.prTitle, m.titleWidth()))
	lines := []string{badge, title}
	for _, meta := range prMeta(w) {
		lines = append(lines, m.sty(c.subtext0).Render(truncate(meta, m.titleWidth())))
	}
	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

// prMeta is at most two lines of words the badge glyph and colours only
// imply: state, draft and review on the first; checks, conflicts and
// auto-merge on the second. Empty fields are omitted, and a pending check
// stays with the badge (it already carries the pie and progress).
func prMeta(w winState) []string {
	var state, checks []string
	if w.prState != "" {
		state = append(state, w.prState)
	}
	if enrichstate.Draft(w.prState, w.prDraft) {
		state = append(state, "draft")
	}
	if _, ok := enrichstate.ReviewColor(w.prState, w.prReview); ok {
		state = append(state, strings.ReplaceAll(w.prReview, "_", " "))
	}
	switch w.prCheck {
	case "success":
		checks = append(checks, "checks passing")
	case "failure":
		checks = append(checks, "checks failing")
	}
	if w.prMergeable == "conflicting" {
		checks = append(checks, "conflicting")
	}
	if enrichstate.AutoMerge(w.prState, w.prAutoMerge) {
		checks = append(checks, "auto-merge")
	}
	var out []string
	for _, parts := range [][]string{state, checks} {
		if len(parts) > 0 {
			out = append(out, strings.Join(parts, "  ·  "))
		}
	}
	return out
}

// identityBlock is the window's repo (mirror only: a local window has no
// producer for it), branch and, when withWorktree and there is room, the
// worktree path. Empty fields are omitted.
func (m model) identityBlock(withWorktree bool) string {
	c, w := m.cfg, m.win
	dir := w.worktree
	if dir == "" {
		dir = w.gitRoot
	}
	var lines []string
	if m.mirror {
		repoHost := strings.TrimSpace(w.repo + "  " + m.bridgeHost)
		if repoHost != "" {
			lines = append(lines, m.sty(c.blue).Render(truncate(repoHost, m.titleWidth())))
		}
	}
	if w.branch != "" {
		head := w.branch
		if m.baseBranch != "" && m.baseBranch != w.branch {
			head += "  →  " + m.baseBranch
		}
		lines = append(lines, m.sty(c.subtext0).Render(truncate(head, m.titleWidth())))
	}
	if withWorktree && dir != "" && m.width >= widthFloor {
		if !m.mirror {
			dir = tildeHome(dir)
		}
		lines = append(lines, m.sty(c.overlay0).Render(truncate(dir, m.titleWidth())))
	}
	if len(lines) == 0 {
		return ""
	}
	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

func tildeHome(dir string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return dir
	}
	if dir == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(dir, home+"/"); ok {
		return "~/" + rest
	}
	return dir
}

// crewColor maps a tmux colour value to a lipgloss.Color argument: `colourN`
// or `colorN` (0-255) becomes the bare palette index, `#rrggbb` passes through, anything
// else is unstyled.
func crewColor(c string) (string, bool) {
	n, ok := strings.CutPrefix(c, "colour")
	if !ok {
		n, ok = strings.CutPrefix(c, "color")
	}
	if ok {
		v, err := strconv.Atoi(n)
		if err != nil || v < 0 || v > 255 {
			return "", false
		}
		return strconv.Itoa(v), true
	}
	if hex, ok := strings.CutPrefix(c, "#"); ok && len(hex) == 6 {
		if _, err := strconv.ParseUint(hex, 16, 32); err == nil {
			return c, true
		}
	}
	return "", false
}

// agentBlock is the crew name in its crew colour followed by the agent's
// status icon, task and age. The icon/task/age are always the local ones.
func (m model) agentBlock() string {
	c, w := m.cfg, m.win
	var parts []string
	for _, p := range []string{w.agentIcon, w.task, w.claudeAgo} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	rest := ""
	if len(parts) > 0 {
		rest = m.sty(c.subtext0).Render(strings.Join(parts, "  ·  "))
	}
	crew := ""
	if w.crewName != "" {
		st := lipgloss.NewStyle().Bold(true)
		if col, ok := crewColor(w.crewColor); ok {
			st = st.Foreground(lipgloss.Color(col))
		}
		crew = st.Render(w.crewName)
	}
	switch {
	case crew == "" && rest == "":
		return ""
	case crew == "" || rest == "":
		return truncate(crew+rest, m.titleWidth())
	}
	return truncate(crew+"  "+rest, m.titleWidth())
}

// hasBridgeHandle reports whether the launch-time flags gave this card a ctl
// handle to reach the bridge daemon through. Flags, not an option read — see
// the cfg field comment.
func (m model) hasBridgeHandle() bool {
	return m.cfg.bridgeSock != "" && m.cfg.bridgePane != ""
}

// canRefresh reports whether [r] does something for this window: a branch to
// refresh, and for a mirror a ctl handle to reach the remote's poller (D5).
func (m model) canRefresh() bool {
	return m.win.branch != "" && (!m.mirror || m.hasBridgeHandle())
}

// footerItems lists only the keys that act on this window: [o]/[p] need a URL
// to open, [r] a refreshable window.
func (m model) footerItems(short bool) []string {
	plain := m.sty(m.cfg.subtext0)
	label := func(key, text string) string {
		if short {
			return plain.Render(key)
		}
		return plain.Render(key + " " + text)
	}
	var items []string
	if m.win.issueURL != "" {
		items = append(items, label("[o]", "issue"))
	}
	if m.win.prURL != "" {
		items = append(items, label("[p]", "PR"))
	}
	if m.canRefresh() {
		items = append(items, label("[r]", "refresh"))
	}
	return append(items, label("[q]", "close"))
}

// footer renders the keys that apply. At narrow widths it degrades
// gracefully — tightens separator, abbreviates labels, drops items from least
// essential first, and skips the flash — before the outer MaxWidth backstop
// clips mid-item.
func (m model) footer() string {
	c := m.cfg
	items := m.footerItems(false)

	avail := m.titleWidth()
	sep := "   "

	// Degradation order ensures items are dropped whole rather than cut
	// mid-word before the outer MaxWidth backstop clips the line.
	if lipgloss.Width(strings.Join(items, sep)) > avail {
		sep = " "
	}
	if lipgloss.Width(strings.Join(items, sep)) > avail {
		items = m.footerItems(true)
	}
	for len(items) > 1 && lipgloss.Width(strings.Join(items, sep)) > avail {
		items = items[:len(items)-1]
	}

	if m.flash != "" {
		flashColor := c.green
		if m.flashIsError {
			flashColor = c.red
		}
		budget := max(avail-lipgloss.Width(strings.Join(items, sep))-lipgloss.Width(sep), 0)
		if budget > 0 {
			items = append(items, m.sty(flashColor).Render(truncate(m.flash, budget)))
		}
		// budget <= 0: truncate("", 0) returns "", so there's nothing to show.
	}

	return strings.Join(items, sep)
}

// sections joins the non-empty blocks with a blank row between them.
func sections(blocks ...string) string {
	var rows []string
	for _, b := range blocks {
		if b == "" {
			continue
		}
		if len(rows) > 0 {
			rows = append(rows, "")
		}
		rows = append(rows, b)
	}
	return lipgloss.JoinVertical(lipgloss.Left, rows...)
}

// trimBlankTail drops trailing lines with no visible content (lipgloss pads
// rows with spaces), so a body clip
// that lands on a section separator (or an empty body) leaves no extra blank
// rows above the footer.
func trimBlankTail(s string) string {
	lines := strings.Split(s, "\n")
	for len(lines) > 0 && strings.TrimSpace(ansi.Strip(lines[len(lines)-1])) == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

// card renders the full bordered popup. Pure over model state (no tmux calls).
func (m model) card() string {
	outer := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(m.cfg.overlay0)).
		Padding(0, 1)

	innerW := m.width - cardHorizFrameSize
	innerH := m.height - outer.GetVerticalFrameSize()
	if innerW <= 0 || innerH <= 0 {
		// No room for content once the border+padding frame is subtracted.
		// lipgloss treats MaxWidth(0)/MaxHeight(0) below as "unset" rather
		// than "clamp to zero", so a plain max(0, ...) floor here would
		// silently disable the backstop instead of triggering it.
		return ""
	}

	// Rows are budgeted before clipping: drop the worktree line, then the agent
	// block, until it fits. If it still overflows, only the body (identity,
	// agent, issue, PR) is clipped; the footer is joined after, never cut.
	start := 0
	if m.height < heightFloor {
		start = 2
	}
	footer := m.footer()
	var body string
	for drop := start; drop <= 2; drop++ {
		agent := ""
		if drop < 2 {
			agent = m.agentBlock()
		}
		body = sections(m.identityBlock(drop < 1), agent, m.issueBlock(), m.prBlock())
		if lipgloss.Height(body)+2 <= innerH {
			break
		}
	}

	// Backstop: nothing but truncate() keeps a line from silently widening
	// the whole popup past m.width. Clamp BEFORE the border is applied —
	// lipgloss's MaxWidth truncates the already-rendered (post-border) line,
	// so applying it to the bordered style itself would clip the border
	// character instead of the overwide content.
	clamp := lipgloss.NewStyle().MaxWidth(innerW)
	var inner string
	if innerH < 3 {
		inner = clamp.MaxHeight(innerH).Render(footer)
	} else {
		body = trimBlankTail(clamp.MaxHeight(innerH - 2).Render(body))
		inner = clamp.Render(sections(body, footer))
	}

	return outer.Render(inner)
}

type tickMsg struct{}
type refreshDoneMsg struct{}
type bridgeRefreshDoneMsg struct{ errText string } // errText == "" is success
type openDoneMsg struct{ errText string }          // errText == "" is success

const (
	// ctlErrorPrefix matches og-remote-bridge-ctl's own errorPrefix
	// (remotebridge/cmd/ctl/main.go) and is stripped from a captured failure
	// so the flash shows the ctl's message alone, not the binary name
	// repeated next to a footer already labeled [r].
	ctlErrorPrefix = "og-remote-bridge-ctl: "

	// Flash lifetimes follow house precedent rather than an invented number:
	// 5s matches the ctl's own `display-message -d 5000` on its failure path
	// (cmd/ctl/main.go); 2s is the confirmation duration for "opened ↗" and
	// "refresh sent ↗".
	flashErrorDuration   = 5 * time.Second
	flashConfirmDuration = 2 * time.Second
)

func tickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

func openCmd(url string) tea.Cmd {
	return func() tea.Msg {
		if err := exec.Command("xdg-open", url).Start(); err != nil { //nolint:gosec // fixed argv, no shell; Linux-only (parity w/ old keybind)
			return openDoneMsg{errText: err.Error()}
		}
		return openDoneMsg{}
	}
}

// issueStampArgs builds tmux-issue-stamp's positional argv: target, dir,
// branch, plus the explicit id as a 4th element when non-empty. explicitID is
// only ever non-empty for a window stamped via `claude-status-update enrich
// <ID>` (#137) — its real branch doesn't encode the issue, so a 3-arg
// re-invocation would fall through to branch derivation and wipe a correct id
// instead of re-resolving it (#599).
func issueStampArgs(target, dir, branch, explicitID string) []string {
	args := []string{target, dir, branch}
	if explicitID != "" {
		args = append(args, explicitID)
	}
	return args
}

// shouldStampIssue reports whether refreshCmd should also re-run the
// issue-stamp binary. dir == "" means a reclaimed worktree: branch derivation
// would find nothing and github's origin check would fail open, wiping a
// valid stamp the same way an unresolved backfill-sweep candidate would
// (#599) — so refresh must skip that leg rather than risk the wipe.
func shouldStampIssue(c cfg, w winState, dir string) bool {
	return c.issueStampBin != "" && w.branch != "" && dir != ""
}

// refreshCmd runs the PR poller's and (when known) the issue-identity
// stamp's single-target --force-equivalent passes concurrently and BLOCKS
// until both exit, then signals done. This converges the spinner
// deterministically rather than guessing from a value-diff.
func refreshCmd(c cfg, w winState) tea.Cmd {
	dir := w.worktree
	if dir == "" {
		dir = w.gitRoot
	}
	return func() tea.Msg {
		var wg sync.WaitGroup
		wg.Go(func() {
			_ = exec.Command(c.prEnrichBin, "--target", c.target, "--branch", w.branch, "--dir", dir, "--force").Run() //nolint:gosec // argv is fixed or config-derived and exec'd directly, no shell
		})
		if shouldStampIssue(c, w, dir) {
			wg.Go(func() {
				_ = exec.Command(c.issueStampBin, issueStampArgs(c.target, dir, w.branch, w.issueExplicitID)...).Run() //nolint:gosec // argv is fixed or config-derived and exec'd directly, no shell
			})
		}
		wg.Wait()
		return refreshDoneMsg{}
	}
}

// bridgeRefreshArgv is the ctl invocation for the enrich-refresh verb, split
// out of bridgeRefreshCmd so a test can assert it without executing a binary.
func bridgeRefreshArgv(sock, pane string) []string {
	return []string{"--sock", sock, "enrich-refresh", pane}
}

// bridgeRefreshCmd runs the ctl synchronously — a tea.Cmd is already a
// goroutine, so the UI never blocks — and relies on the ctl's own 2s
// overallTimeout rather than a context of its own.
//
// Output is captured, never inherited: the card is a bubbletea altscreen
// program and the ctl reports failure via fmt.Fprintln(os.Stderr, …)
// (remotebridge/cmd/ctl/main.go), which would paint over the card.
func bridgeRefreshCmd(bin, sock, pane string) tea.Cmd {
	return func() tea.Msg {
		out, err := exec.Command(bin, bridgeRefreshArgv(sock, pane)...).CombinedOutput() //nolint:gosec // argv is fixed or config-derived and exec'd directly, no shell
		if err == nil {
			return bridgeRefreshDoneMsg{}
		}
		text := strings.TrimPrefix(strings.TrimSpace(string(out)), ctlErrorPrefix)
		if text == "" {
			text = err.Error()
		}
		return bridgeRefreshDoneMsg{errText: text}
	}
}

// Init only schedules the first tick; the initial window read is done in main
// (the value-receiver model passed to NewProgram is what bubbletea seeds with,
// so assigning m.win here would not persist).
func (m model) Init() tea.Cmd { return tickCmd() }

// rebuild swaps in a fresh window read. Launch-time fields (bridgeHost,
// baseBranch) are deliberately not part of winOpts and survive it.
func (m model) rebuild(opts winOpts) model {
	m.win, m.mirror = resolve(opts), opts.mirror
	return m
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case tickMsg:
		if !m.refreshing {
			m = m.rebuild(readWindowState(m.cfg.target))
		}
		// A deadline, never a "clear after one tick" counter: tickCmd is a 1s
		// tea.Tick whose phase relative to the keypress is arbitrary, so a
		// counter reproduces the same 0-1000ms window a flash used to have.
		if !m.flashUntil.IsZero() && !time.Now().Before(m.flashUntil) {
			m.flash = ""
			m.flashUntil = time.Time{}
		}
		return m, tickCmd()
	case refreshDoneMsg:
		m.refreshing = false
		return m.rebuild(readWindowState(m.cfg.target)), nil
	case bridgeRefreshDoneMsg:
		m.sending = false
		if msg.errText != "" {
			m.flash = msg.errText
			m.flashIsError = true
			m.flashUntil = time.Now().Add(flashErrorDuration)
		} else {
			m.flash = "refresh sent ↗"
			m.flashIsError = false
			m.flashUntil = time.Now().Add(flashConfirmDuration)
		}
		return m, nil
	case openDoneMsg:
		if msg.errText != "" {
			m.flash = "open failed: " + msg.errText
			m.flashIsError = true
			m.flashUntil = time.Now().Add(flashErrorDuration)
		}
		return m, nil
	case tea.KeyPressMsg:
		return m.handleKey(msg.String())
	}
	return m, nil
}

func (m model) handleKey(k string) (tea.Model, tea.Cmd) {
	switch k {
	case "q", "esc", "ctrl+c":
		return m, tea.Quit
	case "o":
		if m.win.issueURL != "" {
			m.flash = "opened ↗"
			m.flashIsError = false
			m.flashUntil = time.Now().Add(flashConfirmDuration)
			return m, openCmd(m.win.issueURL)
		} else if m.win.issueID != "" {
			m.flash = "no url — " + m.win.noURLReason()
			m.flashIsError = true
			m.flashUntil = time.Now().Add(flashErrorDuration)
			return m, nil
		}
	case "p":
		if m.win.prURL != "" {
			m.flash = "opened ↗"
			m.flashIsError = false
			m.flashUntil = time.Now().Add(flashConfirmDuration)
			return m, openCmd(m.win.prURL)
		}
	case "r":
		if m.win.branch == "" {
			return m, nil // no branch: [r] is hidden from the footer, see canRefresh
		}
		if m.mirror {
			if !m.hasBridgeHandle() || m.sending {
				return m, nil // no bridge handle (key hidden), or a held press already in flight
			}
			m.sending = true
			return m, bridgeRefreshCmd(m.cfg.bridgeCtlBin, m.cfg.bridgeSock, m.cfg.bridgePane)
		}
		if !m.refreshing {
			m.refreshing = true
			return m, refreshCmd(m.cfg, m.win)
		}
	}
	return m, nil
}

func (m model) View() tea.View {
	w, h := m.width, m.height
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	v := tea.NewView(lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, m.card()))
	v.AltScreen = true
	return v
}
