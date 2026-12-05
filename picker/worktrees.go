package main

// Worktree picker popup (#1397): a standalone bubbletea model listing one
// project's worktrees across every host, read from the project cache. Like
// links it shares no state with tuiModel and reuses only its package helpers.
//
// First paint reads the caches and nothing else; the local tmux read and a
// cache refresh land afterwards as messages, so no exec sits in construction
// or View.

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/noamsto/tmux-og/picker/palette"
	"github.com/noamsto/tmux-og/picker/probekit"
	"github.com/noamsto/tmux-og/picker/project"
)

const (
	wtRefreshTimeout = 20 * time.Second
	// Column caps keep one long branch from pushing the path off the popup.
	wtBranchCap = 32
	wtStateCap  = 28
	wtBadgeCap  = 16
	wtDupCap    = 28
)

// wtLocalRead is the one local tmux read behind a worktree row's open state.
var wtLocalRead = func() string {
	out, err := exec.Command("tmux", worktreeLocalArgv()...).Output() //nolint:gosec // G204: fixed binary, argv passed without a shell
	if err != nil {
		return ""
	}
	return string(out)
}

// wtRefresh re-probes the known hosts so rows catch up with the cache.
var wtRefresh = func(cfg project.Config) {
	ctx, cancel := context.WithTimeout(context.Background(), wtRefreshTimeout)
	defer cancel()
	project.Refresh(ctx, io.Discard, io.Discard, cfg, project.ExecRunner{}, project.RefreshOptions{Tick: true})
}

// wtShowProject reads the invoking session's @og_project.
var wtShowProject = func(sid string) string {
	out, err := exec.Command("tmux", "show-options", "-qv", "-t", sid, "@og_project").Output() //nolint:gosec // G204: fixed binary, argv passed without a shell
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

type wtLocalMsg struct{ out string }

type wtRefreshedMsg struct{}

type wtModel struct {
	opts  map[string]string
	theme string

	width, height int
	ready         bool

	cfg  project.Config
	key  string   // "" until a project is chosen
	keys []string // the choice list while key == ""

	caches   []project.HostCache
	local    localRead
	hosts    []string
	sections []wtSection

	scope  hostScope
	query  string
	cursor int // index into the visible selectable rows (or keys)

	status     string
	statusHint string // the action status leads to, kept whole when the line truncates
	client     string
	remoteOpen string
	now        func() time.Time

	sup      *wtSupervisor
	run      *wtRun
	runID    int
	runLabel string
	runPhase string
	runWarn  string
	runNote  string // cancelling / can't-cancel text beside the spinner
	runFrame int
	runStart time.Time

	nw *wtNew // the ^n flow, nil outside it
}

// wtRef addresses one selectable row in m.sections.
type wtRef struct{ sec, row int }

// RunWorktrees launches the worktree picker for OG_PICKER_CURRENT_SESSION.
func RunWorktrees() error {
	m := wtModelFromEnv()
	m.now = time.Now
	sup := &wtSupervisor{}
	m.sup = sup
	p := tea.NewProgram(m, programOptions()...)
	// A popup pane dying under the picker delivers SIGHUP, whose default
	// disposition would kill it before sup.stop cancels the run.
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	go func() {
		if _, ok := <-sighup; ok {
			p.Kill()
		}
	}()
	_, err := p.Run()
	signal.Stop(sighup)
	sup.stop(3 * time.Second)
	return err
}

// wtModelFromEnv builds the cache-only model from the popup's environment.
func wtModelFromEnv() wtModel {
	opts := readTmuxOpts()
	status := ""
	cfg, err := project.LoadConfig()
	if err != nil {
		cfg = project.Config{}
		status = "project config: " + probekit.SanitizeStatusText(err.Error())
	}
	key := ""
	if sid := os.Getenv("OG_PICKER_CURRENT_SESSION"); sessionIDRe.MatchString(sid) {
		if v := wtShowProject(sid); v != "" {
			if k, ok := project.NormalizeKey(v); ok && k == v {
				key = k
			}
		}
	}
	m := newWtModel(opts, themeFromOpts(opts), key, cfg, time.Now())
	m.status = status
	m.client = os.Getenv("OG_PICKER_CLIENT")
	m.remoteOpen = os.Getenv("OG_PICKER_REMOTE_OPEN")
	if m.remoteOpen == "" {
		m.remoteOpen = remoteOpenBin(opts)
	}
	return m
}

func newWtModel(opts map[string]string, theme, key string, cfg project.Config, now time.Time) wtModel {
	m := wtModel{
		opts: opts, theme: theme, cfg: cfg, key: key,
		caches: readProjectCaches(),
		hosts:  configuredHosts(opts),
		scope:  hostScope{kind: scopeAll},
		local:  localRead{sessions: map[string]string{}},
		now:    func() time.Time { return now },
	}
	if key == "" {
		m.keys = projectKeysInCaches(m.caches)
		if len(m.keys) == 1 {
			m.key, m.keys = m.keys[0], nil
		}
	}
	m.rebuild()
	return m
}

func (m *wtModel) rebuild() {
	m.sections = nil
	if m.key != "" {
		m.sections = buildWorktreeSections(m.caches, m.key, m.hosts, m.local, m.now())
	}
}

// rebuildKeepCursor rebuilds the sections and puts the cursor back on the row
// it was on, by (rawHost, path).
func (m *wtModel) rebuildKeepCursor() {
	host, path, had := m.cursorRow()
	m.rebuild()
	m.keepCursor(host, path, had)
}

func (m *wtModel) keepCursor(host, path string, had bool) {
	if had {
		for i, r := range m.refs() {
			row := m.sections[r.sec].rows[r.row]
			if row.rawHost == host && row.path == path {
				m.cursor = i
				return
			}
		}
	}
	m.cursor = 0
}

func (m wtModel) cursorRow() (host, path string, ok bool) {
	refs := m.refs()
	if m.key == "" || m.cursor >= len(refs) {
		return "", "", false
	}
	row := m.sections[refs[m.cursor].sec].rows[refs[m.cursor].row]
	return row.rawHost, row.path, true
}

func (m wtModel) inScope(sec wtSection) bool {
	switch m.scope.kind {
	case scopeLocal:
		return sec.rawHost == project.LocalHost
	case scopeHost:
		return sec.rawHost == m.scope.host
	case scopeAll:
	}
	return true
}

func (m wtModel) matches(sec wtSection, row wtRow) bool {
	if m.query == "" {
		return true
	}
	hay := strings.ToLower(row.branch + "\x00" + sec.host + "\x00" + row.path)
	if row.detached {
		hay += "\x00(detached)"
	}
	return strings.Contains(hay, strings.ToLower(m.query))
}

// refs lists the selectable rows after scope and query, in display order.
func (m wtModel) refs() []wtRef {
	var out []wtRef
	for si, sec := range m.sections {
		if !m.inScope(sec) {
			continue
		}
		for ri, row := range sec.rows {
			if m.matches(sec, row) {
				out = append(out, wtRef{si, ri})
			}
		}
	}
	return out
}

func (m wtModel) filteredKeys() []string {
	var out []string
	for _, k := range m.keys {
		if strings.Contains(strings.ToLower(k), strings.ToLower(m.query)) {
			out = append(out, k)
		}
	}
	return out
}

func (m wtModel) count() int {
	if m.key == "" {
		return len(m.filteredKeys())
	}
	return len(m.refs())
}

// tabHosts are the non-local section hosts in section order.
func (m wtModel) tabHosts() []string {
	var out []string
	for _, sec := range m.sections {
		if sec.rawHost != project.LocalHost {
			out = append(out, sec.rawHost)
		}
	}
	return out
}

func (m wtModel) refreshCmd() tea.Cmd {
	cfg := m.cfg
	return func() tea.Msg {
		wtRefresh(cfg)
		return wtRefreshedMsg{}
	}
}

func (m wtModel) Init() tea.Cmd {
	cmds := []tea.Cmd{func() tea.Msg { return wtLocalMsg{out: wtLocalRead()} }}
	if m.key != "" {
		cmds = append(cmds, m.refreshCmd())
	}
	return tea.Batch(cmds...)
}

func (m wtModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height, m.ready = msg.Width, msg.Height, true
		m.clampApproveScroll()
		m.markSeen()
	case wtLocalMsg:
		m.local = parseLocalRead(msg.out)
		m.rebuildKeepCursor()
	case wtRefreshedMsg:
		m.caches = readProjectCaches()
		m.rebuildKeepCursor()
	case wtPhaseMsg, wtTickMsg, wtDoneMsg:
		return m.updateRun(msg)
	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m wtModel) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.run != nil {
		return m.handleRunKey(key)
	}
	m.status, m.statusHint = "", ""
	if m.nw != nil {
		return m.handleNewKey(key)
	}
	switch key {
	case "ctrl+c":
		return m, tea.Quit
	case "ctrl+n":
		if m.key != "" {
			m = m.openNew()
		}
	case "esc":
		if m.query == "" {
			return m, tea.Quit
		}
		m.query, m.cursor = "", 0
	case "ctrl+j", "down":
		m.cursor = min(m.cursor+1, max(m.count()-1, 0))
	case "ctrl+k", "up":
		m.cursor = max(m.cursor-1, 0)
	case "tab":
		m.cycleScope()
	case "backspace":
		if r := []rune(m.query); len(r) > 0 {
			m.query, m.cursor = string(r[:len(r)-1]), 0
		}
	case "enter":
		if m.key == "" {
			return m.chooseKey()
		}
		return m.activate()
	default:
		if text, ok := printableKeyText(key); ok {
			m.query, m.cursor = m.query+text, 0
		}
	}
	return m, nil
}

func (m *wtModel) cycleScope() {
	hosts := m.tabHosts()
	if len(hosts) == 0 {
		return
	}
	host, path, had := m.cursorRow()
	m.scope = nextScope(m.scope, hosts)
	m.keepCursor(host, path, had)
}

func (m wtModel) chooseKey() (tea.Model, tea.Cmd) {
	keys := m.filteredKeys()
	if m.cursor >= len(keys) {
		return m, nil
	}
	m.key, m.keys, m.query, m.cursor = keys[m.cursor], nil, "", 0
	m.rebuild()
	return m, m.refreshCmd()
}

// --- Rendering ---

func (m wtModel) colorHex(r palette.Role) string {
	return palette.ResolveTheme(m.opts, m.theme == "light", r)
}

func (m wtModel) style(r palette.Role) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(m.colorHex(r)))
}

func (m wtModel) View() tea.View {
	content := "Loading..."
	if m.ready {
		rows := []string{m.renderTitle()}
		if m.nw != nil {
			rows = append(rows, m.renderNew()...)
			rows = append(rows, m.renderNewHints())
		} else {
			rows = append(rows, m.renderBody()...)
			rows = append(rows, m.renderSearch(), m.renderHints())
		}
		content = strings.Join(rows, "\n")
	}
	v := tea.NewView(content)
	v.AltScreen = true
	return v
}

func (m wtModel) bodyHeight() int {
	return max(m.height-3, 1)
}

func (m wtModel) renderTitle() string {
	title := m.style(palette.Accent).Bold(true).Render("Worktrees")
	if m.key != "" {
		title += " " + probekit.SanitizeStatusText(m.key)
	}
	line := " " + title + m.style(palette.Dim).Render(" "+strconv.Itoa(m.count()))
	return fitVisibleWidth(line, m.width)
}

func (m wtModel) renderSearch() string {
	blue, dim := m.style(palette.Blue), m.style(palette.Dim)
	icon := blue.Render("› ")
	queryStr := dim.Render("type to filter...") + " "
	if m.query != "" {
		queryStr = m.query + "█"
	}
	row := icon + queryStr
	if chip := renderScopeChip(m.scope, hostColorFunc(m.opts), lipgloss.Color(m.colorHex(palette.Highlight))); chip != "" {
		// Dropped, never truncated: the query being typed outranks it.
		if led := icon + chip + dim.Render(" │ ") + queryStr; 1+visibleWidth(led) <= m.width {
			row = led
		}
	}
	return fitVisibleWidth(" "+row, m.width)
}

func (m wtModel) renderHints() string {
	if m.run != nil {
		return m.renderRunStatus()
	}
	if m.status != "" {
		msg, sfx := m.renderStatus()
		return fitWithSuffix(msg, sfx, m.width)
	}
	dim, key := m.style(palette.Dim), m.style(palette.Accent)
	hint := func(k, desc string) string { return key.Render(k) + dim.Render(" "+desc) }
	parts := []string{hint("⏎", "open"), hint("^n", "new"), hint("⇥", "scope"), hint("esc", "quit")}
	if m.key == "" {
		parts = []string{hint("⏎", "select"), hint("esc", "quit")}
	}
	return fitVisibleWidth(" "+strings.Join(parts, dim.Render(" · ")), m.width)
}

// renderStatus is the status message and its hint suffix, both styled.
func (m wtModel) renderStatus() (msg, sfx string) {
	warn := m.style(palette.Warn)
	if m.statusHint != "" {
		sfx = warn.Render(" — " + m.statusHint)
	}
	return warn.Render(m.status), sfx
}

// renderBody windows the body around the cursor. Rows carry no host cell, so
// when the cursor's section header has scrolled above the window it is pinned
// as the first line, and the window shrinks by one.
func (m wtModel) renderBody() []string {
	h := m.bodyHeight()
	lines, curLine, hdr := m.bodyLines()
	window := func(h int) int {
		start := max(curLine-h/2, 0)
		if start+h > len(lines) {
			start = max(len(lines)-h, 0)
		}
		return start
	}
	start := window(h)
	pin := hdr >= 0 && hdr < start && h > 1
	if pin {
		start = max(window(h-1), hdr+1)
	}
	rows := make([]string, 0, h)
	for i, l := range lines {
		// hdr < start, so the pinned header is always the first row.
		if (pin && i == hdr) || (i >= start && len(rows) < h) {
			rows = append(rows, fitVisibleWidth(l, m.width))
		}
	}
	for len(rows) < h {
		rows = append(rows, fitVisibleWidth("", m.width))
	}
	return rows
}

func (m wtModel) note(s string) []string {
	return []string{" " + m.style(palette.Dim).Render(s)}
}

// bodyLines is every body line, with the index of the cursor's line and of
// its section header (-1 when there is none).
func (m wtModel) bodyLines() (lines []string, curLine, curHdr int) {
	if m.key == "" {
		lines, curLine = m.keyLines()
		return lines, curLine, -1
	}
	if len(m.sections) == 0 {
		return m.note("No worktrees of " + probekit.SanitizeStatusText(m.key) + " in the cache — run og project refresh"), 0, -1
	}
	refs := m.refs()
	if len(refs) == 0 {
		return m.note("no matches"), 0, -1
	}
	cells, widths := m.cells(refs)
	lastSec, hdr, curHdr := -1, -1, -1
	for i, r := range refs {
		if r.sec != lastSec {
			hdr = len(lines)
			lines = append(lines, m.renderHeader(m.sections[r.sec]))
			lastSec = r.sec
		}
		if i == m.cursor {
			curLine, curHdr = len(lines), hdr
		}
		lines = append(lines, m.renderRow(m.sections[r.sec].rows[r.row], cells[i], widths, i == m.cursor))
	}
	return lines, curLine, curHdr
}

func (m wtModel) keyLines() (lines []string, curLine int) {
	if len(m.keys) == 0 {
		return m.note("No projects in the cache — run og project refresh"), 0
	}
	keys := m.filteredKeys()
	if len(keys) == 0 {
		return m.note("no matches"), 0
	}
	for i, k := range keys {
		marker, k := "  ", probekit.SanitizeStatusText(k)
		if i == m.cursor {
			marker, k = m.style(palette.Accent).Render("▶ "), lipgloss.NewStyle().Bold(true).Render(k)
		}
		lines = append(lines, " "+marker+k)
	}
	return lines, m.cursor
}

// cells is each selectable row's plain text cells (branch, state, badge, dup)
// and the column widths across all of them.
func (m wtModel) cells(refs []wtRef) ([][4]string, [4]int) {
	caps := [4]int{wtBranchCap, wtStateCap, wtBadgeCap, wtDupCap}
	out := make([][4]string, len(refs))
	var widths [4]int
	for i, r := range refs {
		row := m.sections[r.sec].rows[r.row]
		branch := row.branch
		if row.detached {
			branch = "(detached)"
		}
		c := [4]string{branch, row.stateText(), row.badge, row.dupText()}
		for j := range c {
			c[j] = truncateVisibleWidth(c[j], caps[j])
			widths[j] = max(widths[j], visibleWidth(c[j]))
		}
		out[i] = c
	}
	return out, widths
}

func (m wtModel) renderHeader(sec wtSection) string {
	if sec.dim {
		line := sec.host
		if sec.drift != "" {
			line += " " + sec.drift
		}
		if sec.word != "" {
			line += "  " + sec.word
		}
		return " " + m.style(palette.Dim).Render(line)
	}
	dim := m.style(palette.Dim)
	host := hostColorFunc(m.opts)(sec.rawHost) + sec.host + "\033[0m"
	if sec.rawHost == project.LocalHost {
		host = m.style(palette.Mauve).Render(sec.host)
	}
	line := host
	if sec.drift != "" {
		line += " " + dim.Render(sec.drift)
	}
	if sec.word != "" {
		line += "  " + dim.Render(sec.word)
	}
	return " " + line
}

func (m wtModel) renderRow(row wtRow, c [4]string, widths [4]int, selected bool) string {
	pad := func(s string, w int) string { return s + strings.Repeat(" ", max(w-visibleWidth(s), 0)) }
	marker := "  "
	if selected {
		marker = m.style(palette.Accent).Render("▶ ")
	}
	if row.dim {
		plain := pad(c[0], widths[0]) + "  " + pad(c[1], widths[1]) + "  " + pad(c[2], widths[2]) + "  " + pad(c[3], widths[3]) + "  " + row.path
		return " " + marker + m.style(palette.Dim).Render(plain)
	}
	branch := pad(c[0], widths[0])
	if selected {
		branch = lipgloss.NewStyle().Bold(true).Render(branch)
	}
	return " " + marker + branch + "  " + pad(c[1], widths[1]) + "  " + m.style(palette.Muted).Render(pad(c[2], widths[2])) +
		"  " + m.style(palette.Warn).Render(pad(c[3], widths[3])) + "  " + m.style(palette.Dim).Render(row.path)
}

// dumpWorktreesFirstFrame is --worktrees --dump-first-frame: the cache-only
// first frame as plain text at OG_PICKER_DUMP_SIZE (WxH, default 120x40).
func dumpWorktreesFirstFrame(w io.Writer) error {
	width, height := 120, 40
	if v := os.Getenv("OG_PICKER_DUMP_SIZE"); v != "" {
		if _, err := fmt.Sscanf(v, "%dx%d", &width, &height); err != nil {
			return fmt.Errorf("OG_PICKER_DUMP_SIZE must be WxH: %w", err)
		}
	}
	next, _ := wtModelFromEnv().Update(tea.WindowSizeMsg{Width: width, Height: height})
	wm, _ := next.(wtModel)
	_, err := fmt.Fprintln(w, stripANSI(wm.View().Content))
	return err
}
