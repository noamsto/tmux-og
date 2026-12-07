package main

import (
	"errors"
	"fmt"
	imgcolor "image/color"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/noamsto/tmux-og/picker/palette"
	"github.com/noamsto/tmux-og/picker/probekit"
)

// listItem is one row in the picker list.
type listItem struct {
	target         string // tmux target; "" = unselectable (unless remoteHost set)
	display        string // ANSI-rendered display line
	plain          string // display stripped of ANSI (cached for width)
	searchText     string // filterable text (name, branch — no paths/icons)
	isHeader       bool   // session header row
	isColumnHeader bool   // the session list's glyph column-label row
	isZoxideHeader bool   // the "── New session ──" divider
	isRemoteHeader bool   // a Remote-section divider: "Remote", or a host scope's "Not attached"
	isSuper        bool   // the pinned super-agent row (superrow.go)
	// headerLabel/headerIcon let renderList rebuild a section divider at the
	// real popup width, which the collectors do not know.
	headerLabel string
	headerIcon  string
	session     string // owning session name (for kill)
	groupKey    string // window-mode header key this row re-attaches to
	// when filtering: session name, or agent state
	bridgeHost               string            // @bridge_host — set when this session mirrors a remote host
	current                  bool              // session mode: the session the client is attached to; window mode: the client's current window
	bridgePane               string            // window row: @bridge_pane — the remote pane whose window this mirrors
	bridgeSock               string            // window row: @bridge_sock — ctl socket of the daemon mirroring it
	hasActiveAgent           bool              // used for --agent filter
	isScratch                bool              // scratch-* session
	createPath               string            // zoxide suggestion: dir to create a session at ("" = normal row)
	createName               string            // zoxide suggestion: derived session name
	remoteDirHost            string            // remote zoxide dir row (single-host scope): the ssh host the session is created on
	remoteDirPath            string            // remote zoxide dir row: raw dir path, exactly what the remote receives
	remoteDirName            string            // remote zoxide dir row: derived, sanitized session name
	isRemoteRow              bool              // belongs to the Remote section (set even when unselectable)
	remoteHost               string            // remote bridge row: ssh host for og-remote-open
	remoteSess               string            // remote bridge row: optional remote session name
	remoteContextOnly        bool              // host row: pulled in only as tree context for a matching child, not its own match — unselectable
	displayEnd               string            // remote session row: display with the closing tree glyph
	plainEnd                 string            // remote session row: plain with the closing tree glyph
	remoteRestore            bool              // remote bridge row: sourced from a tmux-remux snapshot, not a live probe — bridging must restore it first
	remoteNeedsAuth          bool              // remote host row: the probe hit an interactive ssh prompt; Enter runs og-remote-auth
	remoteInert              bool              // remote host row: host key changed — Enter must refuse to act, never offer to connect
	remoteTailscaleCheck     bool              // remote host row: a Tailscale ACL "check" blocked the probe — Enter must refuse to act, like remoteInert; og-remote-auth cannot clear this
	remoteTailscaleURL       string            // remote host row: the login URL captured from the probe's stdout, if any — supplementary only, may be stale
	remoteUnreachable        bool              // remote session row: cached rows of a host the probe just confirmed down — Enter still tries (unchanged), but markable refuses to mark it; also set on that host's row, where it withholds the zoxide section
	remoteMirrorTarget       string            // remote session row: local mirror session name already open for this host+session (all-hosts scope only, synthesized by scopedItems from m.mirrors) — Enter switches here instead of opening a duplicate
	remoteWindowID           string            // remote window row: tmux @N of the window on the remote
	remoteWindowIndex        int               // remote window row: window index on the remote
	remoteSessionID          string            // remote window row: tmux $N of the owning session; session row: the live probe's (or, for a mirror row, its host row's) $N — the kill targets it instead of the raw name, and a cached row has none
	remoteSessionCreated     string            // session row: the live probe's #{session_created} for remoteSessionID; the kill refuses when the remote's live value differs, and a cached row has none
	remoteHostSessionIDs     map[string]string // remote host row: the live probe's session name → $N for every session, bridged included; mirror rows take their kill id from it
	remoteHostSessionCreated map[string]string // remote host row: the same probe's session name → #{session_created}, which mirror rows take alongside the id (same probe, so the pair can't disagree); nil off a live probe
	remoteWindowPane         string            // remote window row: the window's active pane id (%N) from the live probe; a cached row has none
	remoteWindowName         string            // remote window row: render-safe window name (probekit.DisplayName)
	remoteLive               bool              // remote window row: returned by this popup's probe, not read from the cache — only a live row may be killed
	remoteNote               string            // remote host/session row: the dim trailing note, kept so a host scope can re-render the row flat
	remoteDim                bool              // remote session row: the name is dimmed too (a cached row no probe just confirmed)
	remoteHostOK             bool              // remote host row: the probe answered live — the row only repeats the scope, so a host scope drops it
	remoteCachedCount        int               // remote host row: number of cached child rows that would show if the host resolved unreachable
	remoteCollapsed          bool              // remote host row: stands in for its collapsed unreachable cached children
	nameW                    int               // column header: width of the session-name column, which a host scope aligns its remote rows to
	hostW                    int               // column header: width of the Host column (0 when no mirror exists)
}

// scopeKind selects which sessions Tab's host scope shows.
type scopeKind int8

const (
	scopeLocal scopeKind = iota
	scopeHost
	scopeAll
)

// hostScope is the current Tab-cycled scope: today's local-only list, one
// host's sessions, or every configured host's sessions.
type hostScope struct {
	kind scopeKind
	host string // set only when kind == scopeHost
}

// pickerMode selects which renderer draws the body. One model, three
// renderers: modeList draws renderList, modeWall renderWall.
type pickerMode int8

const (
	modeList pickerMode = iota
	modeWall
)

// tuiModel is the bubbletea model for the picker.
type tuiModel struct {
	// Data
	allItems     []listItem     // unfiltered: sessionItems + remoteItems + zoxideItems
	sessionItems []listItem     // session/window rows (base for recombination)
	remoteItems  []listItem     // remote host/session rows, loaded async after first paint
	zoxideItems  []listItem     // zoxide suggestions, loaded async after first paint
	mirrors      []bridgeMirror // local sessions mirroring a remote host+session, refreshed on the data-refresh tick
	// remoteZoxide caches each host's zoxide dirs for the popup's lifetime.
	remoteZoxide map[string]remoteZoxideEntry
	// remoteExpanded records hosts kept expanded, by the user or because the cursor sat on one of their cached rows when a probe result arrived: nil means every host is collapsed, keyed by host, survives a probe result.
	remoteExpanded map[string]bool
	visible        []listItem // after query + mode filter
	cursor         int

	// scope is Tab's host-scope cycle (local -> hosts... -> all -> local).
	// Zero value is scopeLocal, today's exact behavior when Tab is never
	// pressed.
	scope hostScope

	// Modes
	mode pickerMode
	// wallLaunched records that --wall opened this popup, which is what makes ^/
	// a toggle rather than a one-way trip out of the wall.
	wallLaunched bool
	windowMode   bool
	stateGrouped bool // window mode: group by agent state instead of session (#229)
	agentOnly    bool
	scratchOnly  bool

	// Wall
	wallPage    int
	wallContent map[string]string // target -> last capture
	wallBad     map[string]bool   // targets capture-pane refused, skipped next batch
	// focused is set by tab and cleared by esc: while true, in-scope keystrokes
	// relay to the tile under the cursor instead of navigating the grid (#316).
	focused bool

	// Search
	query string
	// querying is the wall's modal filter prompt: letters navigate the grid, so
	// they only reach the query while it is open.
	querying bool

	// Transient error shown in the hint line (e.g. session-create failure)
	statusMsg string
	// killConfirm holds the remote session rows (or one mirror window row)
	// staged for a y/N confirmation;
	// non-empty means the next key answers the prompt (see handleKillConfirm).
	killConfirm []listItem
	// super is the pinned super-agent row's target (nil = none configured);
	// superState is its liveness, refreshed outside recombine so no cache file
	// is read per tick; superOffer, when set, is the staged create y/N prompt.
	super      *superTarget
	superState superLive
	superOffer *superTarget
	// forgotten records every (host,sess) killed in this popup. The initial
	// remote probe runs concurrently with a kill and its late remoteMsg (and
	// cache write) can name a session already killed, so remoteMsg filters
	// against this set and re-forgets the cache it may have rewritten.
	forgotten map[string]bool

	// Preview
	preview        viewport.Model
	showPreview    bool
	previewFor     string // target currently loaded in preview
	previewRows    int    // line count of a session card in the preview; 0 = not a card
	previewRaw     string // unshifted content for horizontal scroll
	previewXOffset int    // horizontal scroll offset (in cells)

	// Layout
	width, height int
	ready         bool

	// Config
	theme    string
	tmuxOpts map[string]string

	// Remote-pick mode (#356): the picker runs on a remote host over ssh, with
	// no attached tmux client to switch — Enter writes emitPath instead.
	// "" means the ordinary interactive picker.
	emitPath string
	// emitHost is the ssh host the local side reached us by, carried across so
	// the header can name it — the remote cannot derive it. Display only.
	emitHost string
	// zoxideReady is set once zoxideMsg arrives: a nil zoxideItems means both
	// "no suggestions" and "the probe hasn't answered", which recombine's
	// both-empty guard has to tell apart.
	zoxideReady bool
	// currentSession is the raw name of the session the invoking tmux client
	// is attached to (OG_PICKER_CURRENT_SESSION), used to sink it below a
	// same-display-name peer on another host.
	currentSession string

	// marked holds ^t-toggled Remote-section session rows, keyed by
	// item.target ("remote:<host>:<sess>") — the same key restoreCursor
	// matches a cached row against its live replacement by (#631), so a mark
	// set before the probe answers survives the swap. nil until the first
	// mark.
	marked map[string]bool

	// attach is the in-flight og-remote-open (nil = idle). While set, every
	// key but esc/ctrl+c and every mouse event is ignored so a second
	// concurrent attach can never start.
	attach *attachState
	// canPlace is whether Enter on a remote window row places it into the
	// current session; set once at construction so render makes no tmux call.
	canPlace bool
	// attachSeq mints attach ids so a stray message from a superseded attempt
	// is recognizable and dropped.
	attachSeq int
	attachSup *attachSupervisor

	// killRun is the in-flight remote kill batch (nil = idle). While set,
	// every key but esc/ctrl+c and every mouse event is ignored, mirroring
	// attach.
	killRun *killRunState
	// killSeq mints kill run ids so a stray message from a superseded run
	// is recognizable and dropped.
	killSeq int
}

// --- Catppuccin palette (dark/light) ---

// thmColor reads a Catppuccin color from tmux options, falling back to defaults.
func (m tuiModel) thmColor(r palette.Role) imgcolor.Color {
	return lipgloss.Color(m.thmColorHex(r))
}

func (m tuiModel) thmColorHex(r palette.Role) string {
	return palette.ResolveTheme(m.tmuxOpts, m.theme == "light", r)
}

// --- Messages ---

type tickMsg struct{}

// previewTickMsg drives the preview's own reload clock, separate from the 1s
// data tick.
type previewTickMsg struct{}

// wallTickMsg drives the wall's capture clock, separate from the preview's.
type wallTickMsg struct{}

type refreshMsg struct {
	items   []listItem
	mirrors []bridgeMirror
}

// zoxideMsg carries the suggestion rows collected off the first-paint path.
type zoxideMsg struct {
	items []listItem
}

type remoteMsg struct {
	items []listItem
}

// remoteAuthDoneMsg lands when the interactive ssh handshake has exited and the
// popup's pty is back under bubbletea's control. err is ExecProcess's own
// error, not the script's exit status; remoteAuthStartFailure decides which
// kind is worth showing.
type remoteAuthDoneMsg struct {
	err error
}

type previewMsg struct {
	content   string
	target    string
	scrollTop bool
	rows      int // card line count, 0 when content is not a session card
}

// wallMsg carries one batch's captures. content is merged, never swapped in:
// tmux aborts a batch at the first bad target, so a partial reply must not blank
// the tiles it didn't reach. bad names that target, if there was one.
type wallMsg struct {
	content map[string]string
	bad     string
}

type attachPhaseMsg struct {
	id    int
	phase attachPhase
}

type attachDoneMsg struct {
	id     int
	result attachResult
}

// attachTickMsg drives the attach status line's spinner.
type attachTickMsg struct{ id int }

// attachState is the model's view of one in-flight attach. rest is the
// multi-open remainder, launched only once this attach succeeds.
type attachState struct {
	id         int
	run        *attachRun
	host, sess string
	label      string // sanitized "host/sess", host alone when sess is empty
	phase      attachPhase
	phaseAt    time.Time // when phase last changed, for the elapsed-in-phase clock
	frame      int       // spinner frame, advanced by attachTickMsg
	cancelling bool
	rest       []listItem

	// A placed open (--into) selects the placed window once the launcher
	// returns: the local session id and the remote pane its @bridge_pane
	// carries identify it.
	placed       bool
	localSession string
	remotePane   string
	placing      bool // launcher returned; polling for the placed window

	// super marks the pinned super row's open, so a "gone" result offers to
	// create the session instead of only evicting it.
	super bool
}

// placedPollMsg ends a placed attach's wait for its window; window is empty
// when the deadline passed first.
type placedPollMsg struct {
	id     int
	window string
}

// Seams so tests can shorten the wait. The daemon answers the launcher's ping
// before it creates the mirror windows, so the placed window shows up after
// the launcher has returned.
var (
	placedPollInterval = 150 * time.Millisecond
	placedPollDeadline = 15 * time.Second
)

func pollPlacedWindowCmd(id int, att attachState) tea.Cmd {
	return func() tea.Msg {
		deadline := time.Now().Add(placedPollDeadline)
		for {
			if w, ok := placedWindowFn(att.localSession, att.host, att.sess, att.remotePane); ok {
				return placedPollMsg{id: id, window: w}
			}
			if !time.Now().Before(deadline) {
				return placedPollMsg{id: id}
			}
			time.Sleep(placedPollInterval)
		}
	}
}

// waitAttachCmd blocks on r's progress/done for one event; Update re-issues it
// after every non-final event so the run's fork and its supervision never
// touch the Update goroutine.
func waitAttachCmd(id int, r *attachRun) tea.Cmd {
	return func() tea.Msg {
		select {
		case p := <-r.progress:
			return attachPhaseMsg{id: id, phase: p}
		case <-r.done:
			return attachDoneMsg{id: id, result: r.result()}
		}
	}
}

const attachTickInterval = 100 * time.Millisecond

func attachTickCmd(id int) tea.Cmd {
	return tea.Tick(attachTickInterval, func(time.Time) tea.Msg { return attachTickMsg{id: id} })
}

type killProgressMsg struct {
	id       int
	progress killProgress
}

type killDoneMsg struct {
	id     int
	result killResult
}

// killTickMsg drives the kill status line's spinner.
type killTickMsg struct{ id int }

// killRunState is the model's view of one in-flight kill batch.
type killRunState struct {
	id         int
	run        *killRun
	targets    []listItem
	index      int
	total      int
	label      string // sanitized "host/sess", host alone when sess is empty
	cancelling bool
	frame      int // spinner frame, advanced by killTickMsg
}

// waitKillCmd blocks on r's progress/done for one event; Update re-issues it
// after every non-final event so the run's fork and its supervision never
// touch the Update goroutine. Any already-ready progress is drained first so
// a fast run's last progress message never loses a race against done.
func waitKillCmd(id int, r *killRun) tea.Cmd {
	return func() tea.Msg {
		select {
		case p := <-r.progress:
			return killProgressMsg{id: id, progress: p}
		default:
		}
		select {
		case p := <-r.progress:
			return killProgressMsg{id: id, progress: p}
		case <-r.done:
			return killDoneMsg{id: id, result: r.result()}
		}
	}
}

func killTickCmd(id int) tea.Cmd {
	return tea.Tick(attachTickInterval, func(time.Time) tea.Msg { return killTickMsg{id: id} })
}

// launchDetached is a test seam over launchRemoteBridgeDetached.
var launchDetached = launchRemoteBridgeDetached

// --- Entry point ---

// layoutShowsPreview reports whether the picker opens with the preview shown,
// from @picker_layout. Anything but "list" (including unset) means preview —
// the historical default. ^/ still toggles at runtime.
func layoutShowsPreview(opts map[string]string) bool {
	return envOrMap("PICKER_LAYOUT", opts, "@picker_layout", "preview") != "list"
}

// wallMode maps the --wall flag to the mode the picker opens in.
func wallMode(wall bool) pickerMode {
	if wall {
		return modeWall
	}
	return modeList
}

// newPickerModel assembles the picker's initial model from already-gathered
// inputs — no tmux/ssh/proc calls of its own — so the first-paint wiring
// (including the Remote section, #312) is exercised by a real unit test
// instead of only by a manual tmux check.
func newPickerModel(windowMode, agentOnly, wall bool, opts map[string]string, theme string, items []listItem, emitPath string) tuiModel {
	m := tuiModel{
		mode:         wallMode(wall),
		wallLaunched: wall,
		windowMode:   windowMode,
		agentOnly:    agentOnly,
		showPreview:  layoutShowsPreview(opts),
		theme:        theme,
		tmuxOpts:     opts,
		sessionItems: items,
		wallContent:  map[string]string{},
		wallBad:      map[string]bool{},
		emitPath:     emitPath,
	}
	if emitPath == "" {
		// Host rows are static config and their sessions (or, in window mode,
		// windows) come from the on-disk cache — render them now so the Remote
		// section exists, and is searchable, from the first paint. remoteCmd's
		// probe (kicked from Init) replaces them in place via remoteMsg (#312,
		// #631). Emit mode builds none: it runs on a host we are not attached
		// to, so a Remote section there would bridge from the wrong side.
		if windowMode {
			m.remoteItems = pendingRemoteWindowItems(opts, firstPaintBridges(items))
		} else {
			m.remoteItems = pendingRemoteItems(opts, firstPaintBridges(items))
		}
	}
	if superOptsComplete(opts) {
		if t, ok := resolveSuper(opts, superConfig{}); ok {
			m.super = &t
			m.superState = superLiveness(t, items, nil, time.Now())
		}
	}
	m = m.recombine().withFilter()
	m.cursor = m.firstSelectable(0)
	if windowMode {
		m.cursor = m.cursorOnCurrent()
	}
	if m.mode == modeWall {
		m = m.snapWall()
	}
	return m
}

// initialModel gathers the data a first paint needs and builds the model, shared
// by runTUI and the headless --dump-first-frame mode.
func initialModel(windowMode, agentOnly, wall bool, emitPath string) tuiModel {
	trace.mark("start")
	// One tmux invocation for every read the first paint needs; the separate
	// calls remain as the fallback when the chained list fails.
	data, ok := collectTmux(windowMode, true)
	if !ok {
		data = tmuxData{opts: readTmuxOpts(), snap: collectPanesSnapshot()}
	}
	trace.mark("tmux")
	opts, snap := data.opts, data.snap
	theme := themeFromOpts(opts)
	panes := collectAgentPanes(snap)
	trace.mark("agent_panes")
	currentSession := os.Getenv("OG_PICKER_CURRENT_SESSION")

	var items []listItem
	switch {
	case windowMode && data.windowRows != nil:
		items = firstPaintWindowItems(data.windowRows, data.activity, opts, panes, theme)
	case windowMode:
		items = buildWindowItems(opts, panes, theme, 0, false)
	default:
		items = buildSessionItems(opts, snap, panes, theme, false, currentSession)
	}
	trace.mark("items")

	m := newPickerModel(windowMode, agentOnly, wall, opts, theme, items, emitPath)
	m.currentSession = currentSession
	_, m.canPlace = placeTarget()
	if emitPath != "" {
		m.emitHost = os.Getenv("OG_PICKER_HOST")
	}
	trace.mark("model")
	return m
}

// firstPaintWindowItems renders window rows without the ps walk: CPU/Mem
// stay placeholders until the first refresh fills them.
func firstPaintWindowItems(rows []string, activity map[string]int64, opts map[string]string, panes []agentPaneInfo, theme string) []listItem {
	return renderWindowItemsWith(windowsFromRows(rows), activity, opts, panes, theme, 0, false)
}

func runTUI(windowMode, agentOnly, wall, remotePick bool) error {
	var emitPath string
	if remotePick {
		// A bare flag doesn't otherwise stop --remote-pick --windows from
		// emitting a *window* target as a session name.
		if windowMode || wall {
			return errors.New("--remote-pick is incompatible with --windows/--wall")
		}
		emitPath = os.Getenv("OG_PICKER_EMIT")
		if emitPath == "" {
			return errors.New("--remote-pick requires OG_PICKER_EMIT")
		}
	}

	m := initialModel(windowMode, agentOnly, wall, emitPath)
	sup := &attachSupervisor{}
	m.attachSup = sup

	trace.mark("run")
	p := tea.NewProgram(m, programOptions()...)
	// The popup pane dying under the picker (window closed, client detached)
	// delivers SIGHUP; its default disposition would kill the picker before
	// sup.stop below cancels the Setsid'd launcher, so turn it into a Kill
	// to let Run return.
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	go func() {
		if _, ok := <-sighup; ok {
			p.Kill()
		}
	}()
	final, err := p.Run()
	signal.Stop(sighup)
	// Runs before the error return because a panic bubbletea recovered comes
	// back as an error with a nil model. The Setsid'd launcher does not die
	// with the popup pty's session, so nothing else would cancel it.
	sup.stop(attachKillGrace + time.Second)
	if err != nil {
		return err
	}
	// A failed emit write can't os.Exit from inside Update — that would leave
	// the remote ssh pty in altscreen/raw mode. It sets statusMsg and quits
	// instead, so the error surfaces here only after bubbletea has restored
	// the terminal.
	if fm, ok := final.(tuiModel); ok && fm.emitPath != "" && fm.statusMsg != "" {
		return errors.New(fm.statusMsg)
	}
	return nil
}

// --- Bubbletea interface ---

func (m tuiModel) Init() tea.Cmd {
	trace.mark("init")
	// No wall capture here: the grid is derived from a size this model doesn't
	// have yet, and nothing paints before the WindowSizeMsg that brings it.
	cmds := []tea.Cmd{tickCmd(), previewTickCmd(), wallTickCmd(), m.loadPreviewCmd()}
	if !m.windowMode {
		// First paint skips the ps -A fork; kick a full refresh right away so
		// CPU/Mem replace the placeholder without waiting for the 1s tick.
		cmds = append(cmds, m.zoxideCmd(), m.refreshDataCmd())
		if m.emitPath == "" {
			// Emit mode never quits to bridge a further-remote host, so its
			// probe would just be wasted round trips (spec D8).
			cmds = append(cmds, m.remoteCmd())
			if !m.wallLaunched && !superOptsComplete(m.tmuxOpts) {
				cmds = append(cmds, superCmd())
			}
		}
	} else {
		cmds = append(cmds, m.remoteCmd())
	}
	return tea.Batch(cmds...)
}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	case tea.WindowSizeMsg:
		trace.mark("window_size")
		widthChanged := msg.Width != m.width
		m.width = msg.Width
		m.height = msg.Height
		if !m.ready {
			m.preview = viewport.New(
				viewport.WithWidth(m.previewWidth()),
				viewport.WithHeight(m.previewHeight()),
			)
			m.preview.MouseWheelEnabled = true
			m.ready = true
		} else {
			m.preview.SetWidth(m.previewWidth())
			m.preview.SetHeight(m.previewHeight())
		}
		// Window labels are truncated to the terminal width; when it changes,
		// rebuild so the adaptive identity cap tracks the real size. Guarded on
		// change so a fixed-size popup forks the rebuild ~once.
		if m.mode == modeWall {
			// The grid is derived from the size, so a resize changes how many
			// tiles a page holds — and which page the cursor sits on.
			m = m.snapWall()
		}
		if m.windowMode && widthChanged {
			return m, tea.Batch(m.loadPreviewCmd(), m.captureWallCmd(), m.refreshDataCmd())
		}
		return m, tea.Batch(m.loadPreviewCmd(), m.captureWallCmd())

	case tickMsg:
		return m, tea.Batch(tickCmd(), m.refreshDataCmd())

	// This is the only periodic preview load: the data handlers below deliberately
	// don't, because a list rebuild moving what sits under the cursor is picked up
	// here within one interval.
	case previewTickMsg:
		return m, tea.Batch(previewTickCmd(), m.loadPreviewCmd())

	case wallTickMsg:
		return m, tea.Batch(wallTickCmd(), m.captureWallCmd())

	case wallMsg:
		return m.mergeWall(msg), nil

	case refreshMsg:
		// Read the selection before the rebuild invalidates its index.
		keep := m.currentTarget()
		// A 1s refresh's collectBridgeMirrors runs off-thread, so a kill's
		// teardown landing during that capture can revive the (mirrored) row
		// here; filter the stale snapshot too (#754).
		m.sessionItems = m.filterForgottenRemoteRows(msg.items)
		m.mirrors = m.filterForgottenMirrors(msg.mirrors)
		m = m.refreshSuperState(true)
		m = m.recombine().withFilter()
		if m.windowMode && m.mode != modeWall {
			// A vanished target lands on its neighbour, not the top.
			old := m.cursor
			m = m.restoreCursor(keep)
			if keep != "" && m.currentTarget() != keep && len(m.visible) > 0 {
				m.cursor = min(old, len(m.visible)-1)
			}
		}
		if m.cursor < 0 || m.cursor >= len(m.visible) || !m.isSelectable(m.visible[m.cursor]) {
			m.cursor = m.firstSelectable(0)
		}
		if m.mode == modeWall {
			// A rebuild can move a header under the cursor, and reorder the rows
			// under the selection; the wall has no non-tileable selection to fall
			// back on, and follows the window rather than the row number.
			m = m.snapWallTo(keep)
		}
		return m, nil

	// Both of these rebuild visible, so the wall re-snaps for the same reason
	// refreshMsg does: an index does not survive a rebuild, and the wall has no
	// non-tileable selection to land on.
	case zoxideMsg:
		keep := m.currentTarget()
		m.zoxideItems = msg.items
		m.zoxideReady = true
		m = m.recombine().withFilter()
		if m.cursor < 0 || m.cursor >= len(m.visible) || !m.isSelectable(m.visible[m.cursor]) {
			m.cursor = m.firstSelectable(0)
		}
		if m.mode == modeWall {
			m = m.snapWallTo(keep)
		}
		return m, nil

	case remoteMsg:
		keep := m.currentTarget()
		// Collapsing the cursor's host would pull the cursor off its session.
		for _, it := range m.remoteItems {
			if it.target == keep && it.remoteSess != "" {
				if m.remoteExpanded == nil {
					m.remoteExpanded = map[string]bool{}
				}
				m.remoteExpanded[it.remoteHost] = true
				break
			}
		}
		// The probe listed (and wrote the cache) before the kill landed; drop
		// the dead rows and undo the cache write so they cannot revive (#736).
		m.remoteItems = m.filterForgottenRemoteRows(msg.items)
		m = m.refreshSuperState(false)
		m = m.recombine().withFilter()
		m = m.restoreCursor(keep)
		if m.mode == modeWall {
			m = m.snapWallTo(keep)
		}
		return m, nil

	case superMsg:
		keep := m.currentTarget()
		m.super = nil
		if t, ok := resolveSuper(m.tmuxOpts, msg.cfg); ok {
			m.super = &t
		}
		m = m.refreshSuperState(false)
		m = m.recombine().withFilter()
		m = m.restoreCursor(keep)
		if m.mode == modeWall {
			m = m.snapWallTo(keep)
		}
		return m, nil

	case remoteZoxideMsg:
		keep := m.currentTarget()
		if m.remoteZoxide == nil {
			m.remoteZoxide = map[string]remoteZoxideEntry{}
		}
		if msg.err != nil {
			// The UI stays silent (a host without zoxide shows no section either),
			// but the log is the only way to tell "no zoxide" from "fetch failed".
			logEvent("picker", "event", "remote_zoxide_failed", "host", msg.host, "err", msg.err.Error())
			m.remoteZoxide[msg.host] = remoteZoxideEntry{}
		} else {
			m.remoteZoxide[msg.host] = remoteZoxideEntry{dirs: filterRemoteDirs(msg.entries), done: true}
		}
		m = m.recombine().withFilter()
		m = m.restoreCursor(keep)
		if m.cursor < 0 || m.cursor >= len(m.visible) || !m.isSelectable(m.visible[m.cursor]) {
			m.cursor = m.firstSelectable(0)
		}
		if m.mode == modeWall {
			m = m.snapWallTo(keep)
		}
		return m, nil

	case remoteAuthDoneMsg:
		if execErrorMessage, ok := remoteAuthStartFailure(msg.err); ok {
			m.statusMsg = execErrorMessage
		}
		return m, m.remoteCmd()

	case attachPhaseMsg:
		if m.attach == nil || msg.id != m.attach.id {
			return m, nil
		}
		next := *m.attach
		next.phase = msg.phase
		next.phaseAt = time.Now()
		m.attach = &next
		return m, waitAttachCmd(msg.id, m.attach.run)

	case attachDoneMsg:
		if m.attach == nil || msg.id != m.attach.id {
			return m, nil
		}
		return m.finishAttach(msg.result)

	case placedPollMsg:
		if m.attach == nil || msg.id != m.attach.id || !m.attach.placing {
			return m, nil
		}
		att := *m.attach
		m.attach = nil
		if msg.window == "" {
			logEvent("picker", "event", "place_select_timeout", "host", att.host, "sess", att.sess, "pane", att.remotePane)
		} else {
			_ = selectWindowFn(msg.window)
		}
		return m, tea.Quit

	case attachTickMsg:
		if m.attach == nil || msg.id != m.attach.id {
			return m, nil
		}
		next := *m.attach
		next.frame++
		m.attach = &next
		return m, attachTickCmd(msg.id)

	case killProgressMsg:
		if m.killRun == nil || msg.id != m.killRun.id {
			return m, nil
		}
		next := *m.killRun
		next.index = msg.progress.index
		next.total = msg.progress.total
		next.label = remoteRowLabel(msg.progress.item)
		m.killRun = &next
		return m, waitKillCmd(msg.id, m.killRun.run)

	case killDoneMsg:
		if m.killRun == nil || msg.id != m.killRun.id {
			return m, nil
		}
		return m.finishKill(msg.result)

	case killTickMsg:
		if m.killRun == nil || msg.id != m.killRun.id {
			return m, nil
		}
		next := *m.killRun
		next.frame++
		m.killRun = &next
		return m, killTickCmd(msg.id)

	case previewMsg:
		if msg.target == m.currentTarget() {
			sameTarget := msg.target == m.previewFor
			m.previewRaw = msg.content
			m.previewFor = msg.target
			m.previewRows = msg.rows
			if m.ready {
				m.preview.SetHeight(m.previewHeight())
			}
			if sameTarget && m.previewXOffset > 0 {
				m.applyPreviewXOffset()
			} else {
				m.previewXOffset = 0
				m.preview.SetContent(msg.content)
			}
			if !sameTarget {
				if msg.scrollTop {
					m.preview.SetYOffset(0)
				} else {
					m.preview.SetYOffset(m.preview.TotalLineCount())
				}
			}
		}
		return m, nil

	// Both mouse handlers hit-test by y against the list's rows, which the wall
	// doesn't have — a stray click there would resolve to an arbitrary row and,
	// when it matched the cursor, switch to it and quit.
	case tea.MouseWheelMsg:
		if m.mode != modeList || m.attach != nil || m.killRun != nil {
			return m, nil
		}
		mouse := msg.Mouse()
		if m.inPreview(mouse.X, mouse.Y) {
			var cmd tea.Cmd
			m.preview, cmd = m.preview.Update(msg)
			return m, cmd
		}
		switch mouse.Button {
		case tea.MouseWheelUp:
			m = m.moveCursor(-1)
		case tea.MouseWheelDown:
			m = m.moveCursor(1)
		default: // only the wheel scrolls the list
		}
		return m, m.loadPreviewCmd()

	case tea.MouseClickMsg:
		if m.mode != modeList || m.attach != nil || m.killRun != nil {
			return m, nil
		}
		mouse := msg.Mouse()
		if mouse.Button != tea.MouseLeft {
			return m, nil
		}
		idx, ok := m.listIndexAt(mouse.X, mouse.Y)
		if !ok {
			return m, nil
		}
		if idx == m.cursor {
			return m.activateCurrent() // click the highlighted row to switch
		}
		m.statusMsg = ""
		m.cursor = idx
		return m, m.loadPreviewCmd()

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	var cmd tea.Cmd
	m.preview, cmd = m.preview.Update(msg)
	return m, cmd
}

// nextScope advances Tab's cycle: local → each configured host in
// @remote_bridge_hosts order → all hosts → local. hosts must be non-empty.
func nextScope(cur hostScope, hosts []string) hostScope {
	switch cur.kind {
	case scopeLocal:
		return hostScope{kind: scopeHost, host: hosts[0]}
	case scopeAll:
		return hostScope{}
	case scopeHost:
	}
	for i, h := range hosts {
		if h != cur.host {
			continue
		}
		if i+1 < len(hosts) {
			return hostScope{kind: scopeHost, host: hosts[i+1]}
		}
		return hostScope{kind: scopeAll}
	}
	// The configured list changed under a live host scope; restart the cycle
	// rather than strand it on a host that is gone.
	return hostScope{kind: scopeHost, host: hosts[0]}
}

func (m tuiModel) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	m.statusMsg = "" // any keypress clears a stale create-error
	key := msg.String()
	if m.attach != nil {
		return m.handleAttachKey(key)
	}
	if m.killRun != nil {
		return m.handleKillRunKey(key)
	}
	if len(m.killConfirm) > 0 {
		return m.handleKillConfirm(key)
	}
	if m.superOffer != nil {
		return m.handleSuperOffer(key)
	}
	// The wall's keymap runs first: letters navigate the grid there, so a shared
	// branch must never see a key the wall (or its filter prompt) owns.
	if m.mode == modeWall {
		// esc's meaning depends on focused/querying/query together, so it is
		// resolved once here rather than duplicated in the branches below.
		if key == "esc" {
			return m.applyWallEsc()
		}
		if m.querying {
			return m.handleWallQueryKey(key)
		}
		if m.focused {
			if wm, cmd, handled := m.handleFocusedKey(key); handled {
				return wm, cmd
			}
		}
		if wm, cmd, handled := m.handleWallKey(key); handled {
			return wm, cmd
		}
	}
	switch key {
	case "ctrl+c":
		return m, tea.Quit

	case "esc":
		if len(m.marked) > 0 {
			m.marked = nil
			return m, nil
		}
		fallthrough

	case "q":
		if m.query != "" {
			m.query = ""
			m = m.withFilter()
			m.cursor = m.firstSelectable(0)
			return m, m.loadPreviewCmd()
		}
		return m, tea.Quit

	case "ctrl+j", "down":
		m = m.moveCursor(1)
		return m, m.loadPreviewCmd()

	case "ctrl+k", "up":
		m = m.moveCursor(-1)
		return m, m.loadPreviewCmd()

	case "right":
		return m.expandRemoteScopeRow()

	case "left":
		return m.collapseRemoteScopeRow()

	case "enter":
		return m.activateCurrent()

	case "ctrl+e":
		return m.activateDedicated()

	case "ctrl+x":
		if m.emitPath != "" {
			// Inherited unchanged this would kill-session and zoxideForget
			// against the *remote* server and db (spec D8); renderHints drops
			// the ^x advertisement to match.
			return m, nil
		}
		item, ok := m.currentItem()
		if !ok || item.isSuper {
			return m, nil
		}
		if item.remoteDirPath != "" {
			// A remote dir has no local zoxide entry to forget, and its
			// "remotedir:<host>:<path>" target would reach the local
			// kill-window below (it contains ':').
			return m, nil
		}
		if item.createPath != "" {
			logEvent("picker", "event", "zoxide_forget", "path", item.createPath)
			if err := zoxideForgetFn(item.createPath); err != nil {
				m.statusMsg = err.Error()
				return m, nil
			}
			return m, m.zoxideCmd()
		}
		if item.remoteWindowID != "" {
			if !item.remoteLive {
				m.statusMsg = remoteRowLabel(item) + ": listed from cache — wait for the probe, then ^x"
				return m, nil
			}
			m.killConfirm = []listItem{item}
			return m, nil
		}
		mirrorTarget, isMirror := m.mirrorKillTarget(item)
		if isMirror || isKillableRemoteSession(item) {
			targets := m.markedKillTargets()
			if len(targets) == 0 {
				if isMirror {
					item = mirrorTarget
				}
				targets = []listItem{item}
			}
			for _, t := range targets {
				// A live row needs both the probe's $N and the created its kill compares.
				if t.remoteSessionID == "" || !isDigits(t.remoteSessionCreated) {
					m.statusMsg = remoteRowLabel(t) + ": no live session id — wait for the probe, then ^x"
					return m, nil
				}
			}
			m.killConfirm = targets
			return m, nil
		}
		if item.target != "" && item.remoteHost == "" {
			if strings.Contains(item.target, ":") {
				// A local kill-window is wrong for a mirror: the daemon
				// reconciles only toward the remote, so it would go on
				// servicing a registry entry whose localWin is gone (#393).
				// It kills the remote window, so it asks first like a
				// remote session kill.
				if item.bridgePane != "" && item.bridgeSock != "" {
					m.killConfirm = []listItem{item}
					return m, nil
				}
				logEvent("picker", "event", "kill_window", "target", item.target)
				_ = exec.Command("tmux", "kill-window", "-t", item.target).Run() //nolint:gosec // fixed binary, argv passed without a shell
			} else {
				logEvent("picker", "event", "kill_session", "target", item.target)
				// Must run before kill-session: it reads @bridge_sock off the
				// still-live session to find the daemon to signal — once the
				// session is gone, so is the option.
				if item.bridgeHost != "" {
					stopBridgeDaemon(item.target)
				}
				_ = exec.Command("tmux", "kill-session", "-t", item.target).Run() //nolint:gosec // fixed binary, argv passed without a shell
			}
			return m, m.refreshDataCmd()
		}

	case "ctrl+t":
		// Not Tab: Tab is reserved for an upcoming host-scope filter, and a
		// printable key belongs to the query, not a mark.
		item, ok := m.currentItem()
		if !ok || !m.markable(item) {
			return m, nil
		}
		if m.marked == nil {
			m.marked = map[string]bool{}
		}
		if m.marked[item.target] {
			delete(m.marked, item.target)
		} else {
			m.marked[item.target] = true
		}
		return m, nil

	case "ctrl+o":
		item, ok := m.currentItem()
		host, live := remotePickHost(item, m.windowMode)
		if !ok || !live {
			return m, nil
		}
		bin := envOrMap("REMOTE_PICK_BIN", m.tmuxOpts, "@remote_pick_bin", "")
		if bin == "" {
			m.statusMsg = "remote picker not configured — reload tmux"
			return m, nil
		}
		window, err := exec.Command("tmux", "display-message", "-p", "-t", os.Getenv("TMUX_PANE"), "#{window_id}").Output() //nolint:gosec // G204: fixed binary, argv passed without a shell
		if err != nil {
			m.statusMsg = "remote picker: cannot resolve own window: " + err.Error()
			return m, nil
		}
		out, err := exec.Command("tmux", remotePickScheduleArgs(bin, host, strings.TrimSpace(string(window)))...).CombinedOutput() //nolint:gosec // G204: fixed binary, argv passed without a shell
		if err != nil {
			m.statusMsg = "remote picker: " + strings.TrimSpace(string(out))
			return m, nil
		}
		return m, tea.Quit

	case "ctrl+a":
		m = m.toggleAgentOnly()
		return m, m.loadPreviewCmd()

	case "ctrl+s":
		m = m.toggleScratchOnly()
		return m, m.loadPreviewCmd()

	case "tab":
		// Emit mode skips the remote probe, so it has nothing to scope. Window
		// mode cycles hosts like session mode. In wall mode this case is
		// unreachable — handleWallKey owns tab there.
		if m.emitPath != "" {
			return m, nil
		}
		hosts := configuredHosts(m.tmuxOpts)
		if len(hosts) == 0 {
			return m, nil
		}
		m.scope = nextScope(m.scope, hosts)
		// A mirror row's mark is a kill-only mark that exists in host scope alone:
		// left behind it would still draw but no longer toggle or kill.
		if len(m.marked) > 0 {
			keep := make(map[string]bool, len(m.marked))
			for _, item := range m.remoteItems {
				if m.marked[item.target] {
					keep[item.target] = true
				}
			}
			m.marked = keep
		}
		m = m.recombine().withFilter()
		m.cursor = m.firstSelectable(0)
		if m.wantsRemoteZoxide() {
			host := m.scope.host
			if m.remoteZoxide == nil {
				m.remoteZoxide = map[string]remoteZoxideEntry{}
			}
			m.remoteZoxide[host] = remoteZoxideEntry{fetching: true}
			return m, tea.Batch(m.loadPreviewCmd(), remoteZoxideCmd(host))
		}
		return m, m.loadPreviewCmd()

	case "ctrl+/", "ctrl+_":
		// In a wall-launched popup this is the return leg of the wall toggle, and
		// the new page needs its captures now rather than at the next tick.
		if m.wallLaunched {
			m.mode = modeWall
			m = m.snapWall()
			return m, m.captureWallCmd()
		}
		m.showPreview = !m.showPreview
		if m.ready {
			m.preview.SetWidth(m.previewWidth())
			m.preview.SetHeight(m.previewHeight())
		}
		return m, nil

	case "alt+j":
		m.preview.SetYOffset(m.preview.YOffset() + 3)

	case "alt+k":
		m.preview.SetYOffset(m.preview.YOffset() - 3)

	case "alt+l":
		m.previewXOffset += 8
		m.applyPreviewXOffset()

	case "alt+h":
		m.previewXOffset -= 8
		if m.previewXOffset < 0 {
			m.previewXOffset = 0
		}
		m.applyPreviewXOffset()

	case "ctrl+g":
		if !m.windowMode || m.mode == modeWall {
			return m, nil
		}
		m.stateGrouped = !m.stateGrouped
		return m, m.refreshDataCmd()

	case "backspace":
		if len(m.query) > 0 {
			runes := []rune(m.query)
			m.query = string(runes[:len(runes)-1])
			m = m.withFilter()
			m.cursor = m.firstSelectable(0)
			return m, m.loadPreviewCmd()
		}

	default:
		if text, ok := printableKeyText(key); ok {
			m.query += text
			m = m.withFilter()
			m.cursor = m.firstSelectable(0)
			return m, m.loadPreviewCmd()
		}
	}
	return m, nil
}

// expandRemoteScopeRow reveals a collapsed unreachable host's cached children.
// The cursor rides the host row (its target is unchanged by the rebuild).
func (m tuiModel) expandRemoteScopeRow() (tuiModel, tea.Cmd) {
	item, ok := m.currentItem()
	if !ok || item.remoteSess != "" || !item.remoteCollapsed {
		return m, nil
	}
	if m.remoteExpanded == nil { // nil map write panics: initialise before the first write
		m.remoteExpanded = map[string]bool{}
	}
	m.remoteExpanded[item.remoteHost] = true
	keep := item.target
	m = m.withFilter()
	m = m.restoreCursor(keep)
	return m, m.loadPreviewCmd()
}

// collapseRemoteScopeRow hides an unreachable host's cached children again,
// whether the cursor is on the host row or one of its children (the cursor
// lands on the host row either way). A query view is never collapsed.
func (m tuiModel) collapseRemoteScopeRow() (tuiModel, tea.Cmd) {
	if m.query != "" {
		return m, nil
	}
	item, ok := m.currentItem()
	if !ok || item.remoteHost == "" || !item.remoteUnreachable {
		return m, nil
	}
	if item.remoteSess == "" && item.remoteCachedCount == 0 {
		return m, nil
	}
	if !m.remoteExpanded[item.remoteHost] {
		return m, nil
	}
	m.remoteExpanded[item.remoteHost] = false
	host := item.remoteHost
	m = m.withFilter()
	m = m.restoreCursor("remote:" + host)
	return m, m.loadPreviewCmd()
}

// printableKeyText returns the literal character a key press types, and whether
// it types one at all.
//
// bubbletea v2 reports the space key by NAME: KeyPressMsg.String() falls
// through to Keystroke() for the one invisible printable character, so it
// arrives as "space", never " " (#689). Callers need the character, not the
// name — relayKeyArgs would otherwise send the word to a pane.
func printableKeyText(key string) (string, bool) {
	if key == "space" {
		return " ", true
	}
	if len(key) == 1 && key[0] >= 0x20 && key[0] < 0x7f {
		return key, true
	}
	return "", false
}

func (m tuiModel) toggleAgentOnly() tuiModel {
	m.agentOnly = !m.agentOnly
	if m.agentOnly {
		m.scratchOnly = false
	}
	m = m.withFilter()
	m.cursor = m.firstSelectable(0)
	return m
}

func (m tuiModel) toggleScratchOnly() tuiModel {
	m.scratchOnly = !m.scratchOnly
	if m.scratchOnly {
		m.agentOnly = false
	}
	m = m.withFilter()
	m.cursor = m.firstSelectable(0)
	return m
}

// --- Wall keys ---

// handleWallKey runs the wall's own bindings, returning handled=false for the
// keys the shared switch already gets right (enter, ^x, ^c, …). esc is not
// among them — applyWallEsc claims it before this is ever called.
func (m tuiModel) handleWallKey(key string) (tuiModel, tea.Cmd, bool) {
	cols, _ := wallGeometry(m.width, m.bodyHeight(), len(m.tileItems()))
	switch key {
	case "h", "left":
		wm, cmd := m.moveTile(-1)
		return wm, cmd, true
	case "l", "right":
		wm, cmd := m.moveTile(1)
		return wm, cmd, true
	case "k", "up", "ctrl+k":
		wm, cmd := m.moveTile(-max(cols, 1))
		return wm, cmd, true
	case "j", "down", "ctrl+j":
		wm, cmd := m.moveTile(max(cols, 1))
		return wm, cmd, true
	case "[", "pgup":
		wm, cmd := m.turnWallPage(-1)
		return wm, cmd, true
	case "]", "pgdown":
		wm, cmd := m.turnWallPage(1)
		return wm, cmd, true
	case "/":
		m.querying = true
		return m, nil, true
	case "tab":
		// Only a tile the relay can reach is worth focusing, and only when the
		// wall actually drew a grid to focus into (the too-small fallback draws
		// the list instead, per renderWallHints).
		gridCols, gridRows := wallGeometry(m.width, m.bodyHeight(), len(m.tileItems()))
		if item, ok := m.currentItem(); ok && relayable(item) && gridCols > 0 && gridRows > 0 {
			m.focused = true
		}
		return m, nil, true
	case "ctrl+/", "ctrl+_":
		// Back to list+preview inside the popup the wall already has; a tmux
		// popup can't be resized, so nothing is resized here. Focus is a wall
		// concept — leaving it drops the flag so a later ^/ back in starts
		// unfocused rather than silently relaying the next keystroke.
		m.mode = modeList
		m.focused = false
		return m, m.loadPreviewCmd(), true
	case "ctrl+a":
		m = m.toggleAgentOnly().snapWall()
		return m, m.captureWallCmd(), true
	case "ctrl+s":
		m = m.toggleScratchOnly().snapWall()
		return m, m.captureWallCmd(), true
	case "ctrl+x":
		if m.focused {
			// ctrl+x is the wall's kill binding, but also an ordinary chord to
			// type (readline cut, nano save) — must not reach the shared
			// switch's unconfirmed kill while a pane is being typed into.
			return m, nil, true
		}
		return m, nil, false
	case "q":
		if m.query == "" {
			return m, tea.Quit, true
		}
		m.query = ""
		m = m.withFilter().snapWall()
		return m, m.captureWallCmd(), true
	}
	// A half-modal wall where 4 letters move and the other 22 filter cannot
	// express a query like "tmux-og", so no printable falls through to the
	// shared query branch — / opens the prompt instead.
	_, typed := printableKeyText(key)
	return m, nil, typed || key == "backspace"
}

// handleWallQueryKey runs the wall's filter prompt. Every key belongs to the
// prompt until esc/enter closes it; only ^c still quits. esc itself is
// resolved by applyWallEsc before this is called — never reaches here.
func (m tuiModel) handleWallQueryKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "ctrl+c":
		return m, tea.Quit
	case "enter":
		m.querying = false
		return m, nil
	case "backspace":
		if m.query == "" {
			return m, nil
		}
		runes := []rune(m.query)
		m.query = string(runes[:len(runes)-1])
	default:
		text, ok := printableKeyText(key)
		if !ok {
			return m, nil
		}
		m.query += text
	}
	m = m.withFilter().snapWall()
	return m, m.captureWallCmd()
}

// handleFocusedKey relays an in-scope keystroke (see relayKeyArgs) to the
// focused tile's target, returning handled=false for anything outside the
// relay's scope so it falls through to handleWallKey's own bindings — that is
// how arrows keep moving the wall selection, and ctrl+a/ctrl+s keep toggling
// filters, even while a tile is focused.
func (m tuiModel) handleFocusedKey(key string) (tuiModel, tea.Cmd, bool) {
	item, ok := m.currentItem()
	if !ok || !relayable(item) {
		return m, nil, false
	}
	args, ok := relayKeyArgs(key)
	if !ok {
		return m, nil, false
	}
	target := item.target
	return m, func() tea.Msg {
		_ = sendKeys(target, args, nil)
		return nil
	}, true
}

// escAction is what esc does in the wall, chosen by which of its modal states
// is active.
type escAction int8

const (
	escQuit escAction = iota
	escClearQuery
	escCloseQuery
	escUnfocus
)

// wallEscAction is esc's precedence in the wall (#316): unfocus a focused tile
// before closing the filter prompt before clearing typed filter text before
// quitting. focused and querying can never both be true — a focused "/" is a
// relayed printable key, so it can never open the prompt, and the prompt's own
// switch has no case for tab, so it can never set focused — so exactly one
// rung is ever live; the two flags are still both taken so each rung has its
// own test rather than one inferred from the others.
func wallEscAction(focused, querying bool, query string) escAction {
	switch {
	case focused:
		return escUnfocus
	case querying:
		return escCloseQuery
	case query != "":
		return escClearQuery
	default:
		return escQuit
	}
}

// applyWallEsc runs wallEscAction's verdict. Escape is also one of the relay's
// in-scope keys (relayKeyArgs), but a focused esc always unfocuses rather than
// reaching the pane — a literal Escape can never reach the target through the
// wall (see relayKeyArgs for why that's accepted).
func (m tuiModel) applyWallEsc() (tea.Model, tea.Cmd) {
	switch wallEscAction(m.focused, m.querying, m.query) {
	case escUnfocus:
		m.focused = false
		return m, nil
	case escCloseQuery:
		m.querying = false
		return m, nil
	case escClearQuery:
		m.query = ""
		m = m.withFilter().snapWall()
		return m, m.captureWallCmd()
	default:
		return m, tea.Quit
	}
}

// --- Wall model ---

// relayable reports whether item is a real local pane — not a header, a
// zoxide suggestion, or a remote bridge row — the only shape capture-pane can
// read and send-keys can write. tileItems and the keystroke relay both stop at
// exactly this boundary, so both are defined off the one predicate rather than
// two copies of the same list of exclusions drifting apart.
func relayable(item listItem) bool {
	return item.target != "" && !item.isHeader && !item.isSuper && item.createPath == "" && item.remoteDirPath == "" && !item.isRemoteRow && item.remoteHost == ""
}

// tileItems returns the indices into visible that are relayable.
func (m tuiModel) tileItems() []int {
	out := []int{}
	for i, item := range m.visible {
		if !relayable(item) {
			continue
		}
		out = append(out, i)
	}
	return out
}

// wallPerPage is the tile count one page holds; 1 when the terminal is too small
// to tile, so paging arithmetic stays well-defined behind the list fallback.
func (m tuiModel) wallPerPage() int {
	cols, rows := wallGeometry(m.width, m.bodyHeight(), len(m.tileItems()))
	return max(cols*rows, 1)
}

func (m tuiModel) wallPageCount() int {
	n := len(m.tileItems())
	pp := m.wallPerPage()
	return max((n+pp-1)/pp, 1)
}

// tilePos is the position in tiles of the first row at or after cursor — where
// the selection snaps to when the filter moves the list underneath it.
func tilePos(tiles []int, cursor int) int {
	for i, idx := range tiles {
		if idx >= cursor {
			return i
		}
	}
	return len(tiles) - 1
}

// snapWall pins the cursor to a tileable row and the page to the one showing it.
func (m tuiModel) snapWall() tuiModel {
	return m.snapWallTo("")
}

// snapWallTo is snapWall for a rebuilt list: it re-finds keep, the target that
// was selected before the rebuild, because an index does not survive one. The
// window list is grouped by session activity, so a session gaining focus shifts
// every index after it and snapping by number lands on a different window.
// Falls back to the index when keep is gone (its pane closed) or empty.
func (m tuiModel) snapWallTo(keep string) tuiModel {
	tiles := m.tileItems()
	if len(tiles) == 0 {
		m.wallPage = 0
		return m
	}
	pos := tilePos(tiles, m.cursor)
	if keep != "" {
		for i, idx := range tiles {
			if m.visible[idx].target == keep {
				pos = i
				break
			}
		}
	}
	m.cursor = tiles[pos]
	m.wallPage = pos / m.wallPerPage()
	return m
}

// moveTile steps the selection by delta tiles in grid order. Crossing a page
// edge turns the page — that is what pagination is in the wall, there is no
// scrolling — and the new page needs its captures now, not in 500ms.
func (m tuiModel) moveTile(delta int) (tuiModel, tea.Cmd) {
	tiles := m.tileItems()
	if len(tiles) == 0 {
		return m, nil
	}
	pos := tilePos(tiles, m.cursor) + delta
	if pos < 0 || pos >= len(tiles) {
		return m, nil
	}
	m.cursor = tiles[pos]
	page := pos / m.wallPerPage()
	if page == m.wallPage {
		return m, nil
	}
	m.wallPage = page
	return m, m.captureWallCmd()
}

// turnWallPage turns a whole page, landing the cursor on its first tile.
func (m tuiModel) turnWallPage(delta int) (tuiModel, tea.Cmd) {
	tiles := m.tileItems()
	page := m.wallPage + delta
	first := page * m.wallPerPage()
	if page < 0 || first >= len(tiles) {
		return m, nil
	}
	m.wallPage = page
	m.cursor = tiles[first]
	return m, m.captureWallCmd()
}

func (m tuiModel) mergeWall(msg wallMsg) tuiModel {
	if m.wallContent == nil {
		m.wallContent = make(map[string]string, len(msg.content))
	}
	maps.Copy(m.wallContent, msg.content)
	if msg.bad != "" {
		if m.wallBad == nil {
			m.wallBad = map[string]bool{}
		}
		m.wallBad[msg.bad] = true
	}
	// Panes come and go while the wall is open; without a prune both caches grow
	// for the life of the picker and a reused target could show dead content.
	live := make(map[string]bool, len(m.visible))
	for _, i := range m.tileItems() {
		live[m.visible[i].target] = true
	}
	for target := range m.wallContent {
		if !live[target] {
			delete(m.wallContent, target)
		}
	}
	for target := range m.wallBad {
		if !live[target] {
			delete(m.wallBad, target)
		}
	}
	return m
}

// --- View ---

func (m tuiModel) View() tea.View {
	var content string
	switch {
	case !m.ready:
		content = "Loading..."

	// No bordered wrapper: its Width() would re-measure rows renderTile already
	// sized (see there), so the wall draws its own bottom rule instead.
	case m.mode == modeWall:
		content = strings.Join([]string{
			m.renderSearch(), m.renderWall(), m.renderSeparator(), m.renderWallHints(),
		}, "\n")

	default:
		content = m.renderFrame()
	}

	if m.ready {
		trace.firstFrame()
	}
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

// --- Layout ---

// bodyHeight is the total height available for list + preview (excludes search/hints/borders).
//
// The search bar is measured, not assumed: it borders only its bottom, so it is
// 2 rows, and 3 when a long query wraps. The other two rows are the body's
// bottom rule and the one-line hint bar.
func (m tuiModel) bodyHeight() int {
	h := m.height - lipgloss.Height(m.renderSearch()) - 2
	if h < 5 {
		return 5
	}
	return h
}

// The bounds keep both panes usable whatever the option says: a 2-row list or a
// 2-row preview is worse than no split at all.
const (
	listRatioDefault = 50
	listRatioMin     = 20
	listRatioMax     = 80
)

// listRatio is the percentage of the body the list gets, from
// @picker_list_ratio. Preview takes the rest, so a lower number is a taller
// preview.
func (m tuiModel) listRatio() int {
	raw := envOrMap("PICKER_LIST_RATIO", m.tmuxOpts, "@picker_list_ratio", "")
	r, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return listRatioDefault
	}
	return min(max(r, listRatioMin), listRatioMax)
}

func (m tuiModel) listHeight() int {
	bh := m.bodyHeight()
	if !m.showPreview {
		return bh
	}
	// A card shorter than the preview's share hands the rest to the list.
	if m.previewRows > 0 {
		return bh - min(m.previewShareHeight(), m.previewRows) - 1
	}
	// Preview gets the rest of the body, minus 1 for the separator.
	return bh * m.listRatio() / 100
}

// previewShareHeight is the preview's ratio share of the body, before a short
// card shrinks it. Cards render at this height so they never size themselves.
func (m tuiModel) previewShareHeight() int {
	bh := m.bodyHeight()
	return bh - bh*m.listRatio()/100 - 1
}

func (m tuiModel) innerWidth() int {
	return m.width // tmux popup provides the border
}

func (m tuiModel) listWidth() int {
	return m.innerWidth()
}

func (m tuiModel) previewWidth() int {
	return m.innerWidth()
}

func (m tuiModel) previewHeight() int {
	if !m.showPreview {
		return m.bodyHeight()
	}
	if m.previewRows > 0 {
		return min(m.previewShareHeight(), m.previewRows)
	}
	return m.bodyHeight() - m.listHeight() - 1 // -1 for separator
}

func (m tuiModel) scrollStart(h int) int {
	start := max(m.cursor-h/2, 0)
	if start+h > len(m.visible) {
		start = max(len(m.visible)-h, 0)
	}
	return start
}

// --- Navigation ---

func (m tuiModel) moveCursor(delta int) tuiModel {
	n := len(m.visible)
	if n == 0 {
		return m
	}
	c := m.cursor
	for {
		c += delta
		if c < 0 || c >= n {
			// Ran past the edge — keep the current cursor rather than
			// landing on a non-selectable title/header row.
			return m
		}
		if m.isSelectable(m.visible[c]) {
			break
		}
	}
	m.cursor = c
	return m
}

func (m tuiModel) isSelectable(item listItem) bool {
	if item.target == "" && item.remoteHost == "" {
		return false
	}
	// A host row pulled in only as tree context for a matching child is not
	// itself a match, so it can't hold the cursor.
	if item.remoteHost != "" && item.remoteSess == "" && item.remoteContextOnly {
		return false
	}
	// In window mode, session headers are not selectable
	return !item.isHeader || !m.windowMode
}

// markable reports whether item can hold a ^t mark: a resolvable Remote-
// section session row on a host the probe hasn't ruled out, or, in single-host
// session scope, a local mirror row of that host (a kill-only mark; Tab drops
// it). Host rows, other local sessions and zoxide rows are never markable, and
// neither are window rows: opening N windows means N mirrors.
func (m tuiModel) markable(item listItem) bool {
	if _, ok := m.mirrorKillTarget(item); ok {
		return true
	}
	return markableRemote(item)
}

// markableRemote is markable's Remote-section half. Enter's batch open resolves
// marks through it alone: a mirror row's mark is kill-only, since the session is
// already open.
func markableRemote(item listItem) bool {
	return item.isRemoteRow && item.remoteSess != "" && item.remoteWindowID == "" &&
		!item.remoteInert && !item.remoteNeedsAuth && !item.remoteTailscaleCheck && !item.remoteUnreachable &&
		item.remoteMirrorTarget == ""
}

func (m tuiModel) isMarked(item listItem) bool {
	return item.target != "" && m.marked[item.target]
}

// markedRemoteItems resolves every marked target against
// m.sessionItems+m.remoteItems, not m.allItems — host/all scope shrinks
// m.allItems to one (or all-but-local) host's rows, and a mark is a global
// selection independent of both the query filter and the current scope, so
// a session filtered out of view or scoped out of the current host still
// opens — in list order, dropping any target whose row is no longer
// markable (its host went inert after it was marked).
func (m tuiModel) markedRemoteItems() []listItem {
	if len(m.marked) == 0 {
		return nil
	}
	var out []listItem
	for _, item := range m.sessionItems {
		if m.marked[item.target] && markableRemote(item) {
			out = append(out, item)
		}
	}
	for _, item := range m.remoteItems {
		if m.marked[item.target] && markableRemote(item) {
			out = append(out, item)
		}
	}
	return out
}

func (m tuiModel) firstSelectable(from int) int {
	superAt := -1
	for i := from; i < len(m.visible); i++ {
		if !m.isSelectable(m.visible[i]) {
			continue
		}
		// A fresh open lands on the first session, so a stray Enter never
		// starts an ssh; the pinned row is one up-arrow away.
		if m.visible[i].isSuper && m.query == "" {
			superAt = i
			continue
		}
		return i
	}
	if superAt >= 0 {
		return superAt
	}
	// Nothing selectable: a negative cursor means "no selection", so callers
	// never highlight or act on an unselectable column/group header (#911).
	return -1
}

// cursorOnCurrent is the visible row marked current, or firstSelectable(0)
// when none is (no id passed, unknown id, or filtered out by the view).
func (m tuiModel) cursorOnCurrent() int {
	for i, item := range m.visible {
		if item.current && m.isSelectable(item) {
			return i
		}
	}
	return m.firstSelectable(0)
}

func (m tuiModel) currentTarget() string {
	if m.cursor < 0 || m.cursor >= len(m.visible) {
		return ""
	}
	return m.visible[m.cursor].target
}

func (m tuiModel) currentItem() (listItem, bool) {
	if m.cursor < 0 || m.cursor >= len(m.visible) {
		return listItem{}, false
	}
	return m.visible[m.cursor], true
}

// restoreCursor re-finds keep (the target selected before a rebuild) in the
// new visible list so a row growing or shrinking never moves the selection
// off it — index-based restore has regressed this list three times before
// (#173, #198, #234), most recently by aliasing onto whatever row now sits
// at a stale index.
func (m tuiModel) restoreCursor(keep string) tuiModel {
	if keep != "" {
		for i, item := range m.visible {
			if item.target == keep {
				m.cursor = i
				return m
			}
		}
		// #1399: a cached child collapsed behind its unreachable host row has
		// no row of its own left to re-find. Its row is still in m.remoteItems
		// (collapse filters m.visible, not the source), so its remoteHost is
		// authoritative; only a selectable host row is eligible, since the
		// filter re-inserts a matching child's host as unselectable context.
		keepHost := ""
		for _, item := range m.remoteItems {
			if item.target == keep {
				keepHost = item.remoteHost
				break
			}
		}
		if keepHost != "" {
			for i, item := range m.visible {
				if item.remoteHost == keepHost && item.remoteSess == "" && m.isSelectable(item) {
					m.cursor = i
					return m
				}
			}
		}
		// Last resort, only when the row is truly gone from m.remoteItems or
		// its host has no visible selectable row: match the longest visible
		// host-row target prefix. keep is not split on its first ':' because a
		// host alias may itself contain ':' (e.g. "foo:bar").
		best, bestIdx := "", -1
		for i, item := range m.visible {
			if item.remoteHost == "" || item.remoteSess != "" || !m.isSelectable(item) {
				continue
			}
			if len(keep) > len(item.target)+1 && strings.HasPrefix(keep, item.target) &&
				keep[len(item.target)] == ':' && len(item.target) > len(best) {
				best, bestIdx = item.target, i
			}
		}
		if bestIdx >= 0 {
			m.cursor = bestIdx
			return m
		}
		m.cursor = m.firstSelectable(0)
		return m
	}
	// No row to re-find, but the rebuild can still have left the cursor on
	// empty space or moved a header under it: the Remote section arrives from
	// an ssh probe seconds after the query is typed, so a query matching only a
	// remote session selects nothing until its rows land (#588).
	// refreshMsg and zoxideMsg clamp on selectability for the same reason.
	if m.cursor < 0 || m.cursor >= len(m.visible) || !m.isSelectable(m.visible[m.cursor]) {
		m.cursor = m.firstSelectable(0)
	}
	return m
}

// createSession and zoxideForgetFn are seamed for tests.
var (
	createSession  = createAndSwitch
	zoxideForgetFn = zoxideForget
)

// switchClient switches the attached client to target, seamed for tests.
var switchClient = func(target string) error {
	return exec.Command("tmux", "switch-client", "-t", target).Run() //nolint:gosec // G204: fixed binary, argv passed without a shell
}

// activateCurrent switches to (or creates) the highlighted target and quits.
// With ≥1 mark, Enter opens every marked session instead — regardless of
// which row the cursor is on — and the current row's own state is never
// consulted.
func (m tuiModel) activateCurrent() (tea.Model, tea.Cmd) {
	if m.emitPath == "" {
		if marked := m.markedRemoteItems(); len(marked) > 0 {
			return m.openMarkedRemote(marked)
		}
	}
	item, ok := m.currentItem()
	if !ok || (item.target == "" && item.remoteHost == "") {
		return m, nil
	}
	if item.isSuper {
		return m.activateSuper()
	}
	if m.emitPath != "" {
		// Emit mode never switches or creates — the picker runs in an ssh
		// pty with no attached tmux client, so the only side effect it may
		// have is this one file write (spec D8).
		payload, ok := resolveEmitPick(item)
		if !ok {
			return m, nil
		}
		if err := writeEmitPayload(m.emitPath, payload); err != nil {
			m.statusMsg = err.Error()
			return m, tea.Quit
		}
		return m, tea.Quit
	}
	if item.remoteMirrorTarget != "" {
		logEvent("picker", "event", "switch_to_mirror", "target", item.remoteMirrorTarget)
		if err := switchClient(item.remoteMirrorTarget); err != nil {
			m.statusMsg = err.Error()
		}
		return m, tea.Quit
	}
	if item.remoteWindowID != "" && m.mode != modeWall {
		return m.activateRemoteWindow(item)
	}
	if item.remoteDirPath != "" {
		// Not createPath's local create: the session is made on the host.
		cmd := m.beginAttach(listItem{remoteHost: item.remoteDirHost, remoteSess: item.remoteDirName, remoteDirPath: item.remoteDirPath}, nil)
		return m, cmd
	}
	if item.remoteHost != "" {
		if next, cmd, handled := m.guardRemoteHost(item); handled {
			return next, cmd
		}
		cmd := m.beginAttach(item, nil)
		return m, cmd
	}
	if item.createPath != "" {
		if err := createSession(item.createName, item.createPath); err != nil {
			m.statusMsg = err.Error()
			return m, nil
		}
	} else {
		logEvent("picker", "event", "switch", "target", item.target)
		_ = switchClient(item.target)
	}
	return m, tea.Quit
}

// guardRemoteHost stops Enter from opening on a host the probe flagged, naming
// what the user must do instead; handled is false when the open may proceed.
func (m tuiModel) guardRemoteHost(item listItem) (next tea.Model, cmd tea.Cmd, handled bool) {
	// A changed host key is a MITM signature as much as a reinstall, and
	// only a human comparing fingerprints out of band can clear it. Acting
	// here — even just offering to connect — would train that check away.
	if item.remoteInert {
		m.statusMsg = "host key changed for " + item.remoteHost + " — verify the fingerprint, then update known_hosts by hand"
		return m, nil, true
	}
	// A Tailscale ACL "check" re-arms on its own checkPeriod regardless of
	// keys or multiplexing — og-remote-auth's ssh-copy-id/ControlMaster
	// flow can't clear it, so Enter must not pretend it can (#486).
	if item.remoteTailscaleCheck {
		m.statusMsg = "tailscale check required for " + item.remoteHost + " — run: ssh " + item.remoteHost
		return m, nil, true
	}
	// ssh needs a terminal to ask its question and the picker is holding the
	// only one. ExecProcess releases the popup's pty for the duration, so
	// ssh prompts for itself and the secret never passes through this
	// process.
	if item.remoteNeedsAuth {
		authBin := envOrMap("REMOTE_AUTH_BIN", m.tmuxOpts, "@remote_auth_bin", "og-remote-auth")
		auth := exec.Command(authBin, item.remoteHost) //nolint:gosec // G204: fixed binary, argv passed without a shell
		return m, tea.ExecProcess(auth, func(err error) tea.Msg { return remoteAuthDoneMsg{err: err} }), true
	}
	return m, nil, false
}

// placeKind is what Enter on a remote window row does.
type placeKind int8

const (
	placeDedicated placeKind = iota // open (or jump to) a dedicated mirror session
	placeOpen                       // place the window into the current session
	placeFocus                      // already placed there: select it
)

type placeDecisionResult struct {
	kind        placeKind
	sessID      string // current session $N
	sessName    string // current session name, the launcher's --into
	localWindow string // placeFocus: the placed window's local @N
}

// currentSession is the session of the window the picker was opened from.
// dedicated is set when that session is a daemon-owned mirror, which cannot
// take a placed window.
type currentSession struct {
	id, name  string
	dedicated bool
}

// Test seams over tmux.
var (
	currentSessionFn = lookupCurrentSession
	placedWindowFn   = lookupPlacedWindow
	selectWindowFn   = func(windowID string) error {
		return exec.Command("tmux", "select-window", "-t", windowID).Run() //nolint:gosec // G204: fixed binary, argv passed without a shell
	}
)

// currentSessionFormat blanks @bridge_host/@bridge_sock for a placed mirror
// window, as bridgeSessionFormat does, so sitting on one never reads as a
// dedicated session. The name is last so it may hold `|`.
const currentSessionFormat = "#{session_id}|#{?#{@bridge_placed},,#{@bridge_host}}|#{?#{@bridge_placed},,#{@bridge_sock}}|#{session_name}"

func lookupCurrentSession(windowID string) (currentSession, bool) {
	out, err := exec.Command("tmux", "display-message", "-p", "-t", windowID, currentSessionFormat).Output() //nolint:gosec // G204: fixed binary, argv passed without a shell
	if err != nil {
		return currentSession{}, false
	}
	return parseCurrentSession(string(out))
}

func parseCurrentSession(out string) (currentSession, bool) {
	f := strings.SplitN(strings.TrimRight(out, "\n"), "|", 4)
	if len(f) != 4 || !isTmuxID(f[0], '$') || f[3] == "" {
		return currentSession{}, false
	}
	return currentSession{id: f[0], name: f[3], dedicated: f[1] != "" || f[2] != ""}, true
}

// placedWindowFormat puts the free-text session name last.
const placedWindowFormat = "#{window_id}|#{@bridge_placed}|#{@bridge_host}|#{@bridge_pane}|#{@bridge_session}"

// lookupPlacedWindow finds the placed mirror window in local session sessID
// that mirrors remote pane on host/sess.
func lookupPlacedWindow(sessID, host, sess, pane string) (string, bool) {
	out, err := exec.Command("tmux", "list-panes", "-s", "-t", sessID, "-F", placedWindowFormat).Output() //nolint:gosec // G204: fixed binary, argv passed without a shell
	if err != nil {
		return "", false
	}
	return findPlacedWindow(string(out), host, sess, pane)
}

func findPlacedWindow(listPanes, host, sess, pane string) (string, bool) {
	for line := range strings.SplitSeq(listPanes, "\n") {
		f := strings.SplitN(line, "|", 5)
		if len(f) == 5 && f[1] == "1" && f[2] == host && f[3] == pane && f[4] == sess {
			return f[0], true
		}
	}
	return "", false
}

// placeTarget is the session a remote window would be placed into: the current
// window's session unless there is none, the lookup failed, or it is a dedicated
// mirror.
func placeTarget() (currentSession, bool) {
	cur := os.Getenv("OG_PICKER_CURRENT_WINDOW")
	if cur == "" {
		return currentSession{}, false
	}
	sess, ok := currentSessionFn(cur)
	return sess, ok && !sess.dedicated
}

// placeDecision decides Enter on a remote window row from the picker's current
// window. No current window or a failed lookup keeps the dedicated open, and so
// does a dedicated mirror as the current session: the launcher refuses --into
// there (the daemon kills its session on teardown, placed windows included).
func placeDecision(item listItem) placeDecisionResult {
	sess, ok := placeTarget()
	if !ok {
		return placeDecisionResult{kind: placeDedicated}
	}
	res := placeDecisionResult{kind: placeOpen, sessID: sess.id, sessName: sess.name}
	if item.remoteWindowPane != "" {
		if w, ok := placedWindowFn(sess.id, item.remoteHost, item.remoteSess, item.remoteWindowPane); ok {
			res.kind, res.localWindow = placeFocus, w
		}
	}
	return res
}

// activateRemoteWindow is Enter on a remote window row: place it into the
// current session, focus it when already there, or open the dedicated mirror.
func (m tuiModel) activateRemoteWindow(item listItem) (tea.Model, tea.Cmd) {
	d := placeDecision(item)
	switch d.kind {
	case placeFocus:
		logEvent("picker", "event", "place_focus", "host", item.remoteHost, "sess", item.remoteSess, "window", item.remoteWindowID)
		_ = selectWindowFn(d.localWindow)
		return m, tea.Quit
	case placeOpen:
		logEvent("picker", "event", "place_window", "host", item.remoteHost, "sess", item.remoteSess, "window", item.remoteWindowID, "into", d.sessName)
		return m, m.beginAttachPlaced(item, d)
	case placeDedicated:
	}
	return m, m.beginAttach(item, nil)
}

// activateDedicated is ctrl+e: the dedicated mirror session focused on the
// highlighted remote window. On any other row it does nothing.
func (m tuiModel) activateDedicated() (tea.Model, tea.Cmd) {
	item, ok := m.currentItem()
	if !ok || item.remoteWindowID == "" || m.emitPath != "" || m.mode == modeWall {
		return m, nil
	}
	return m, m.beginAttach(item, nil)
}

// openMarkedRemote opens every marked session: the first in list order as the
// supervised attach the client switches to — not the cursor row, which need
// not itself be marked when Enter fires — and the rest detached once that
// attach succeeds.
func (m tuiModel) openMarkedRemote(marked []listItem) (tea.Model, tea.Cmd) {
	logEvent("picker", "event", "open_marked", "count", strconv.Itoa(len(marked)))
	cmd := m.beginAttach(marked[0], marked[1:])
	return m, cmd
}

// beginAttach returns the Cmds that drive a new attach. The fork happens in
// the first Cmd's goroutine, never here, so Update never blocks on
// og-remote-open.
func (m *tuiModel) beginAttach(first listItem, rest []listItem) tea.Cmd {
	spec := attachSpec{
		bin:     remoteOpenBin(m.tmuxOpts),
		host:    first.remoteHost,
		sess:    first.remoteSess,
		restore: first.remoteRestore,
		newDir:  first.remoteDirPath,
	}
	spec.window = first.remoteWindowID
	return m.startAttach(spec, first, rest)
}

// beginAttachPlaced is beginAttach for a placed open: the window goes into the
// session d names, and finishAttach selects it afterwards.
func (m *tuiModel) beginAttachPlaced(first listItem, d placeDecisionResult) tea.Cmd {
	cmd := m.startAttach(attachSpec{
		bin:      remoteOpenBin(m.tmuxOpts),
		host:     first.remoteHost,
		sess:     first.remoteSess,
		into:     d.sessName,
		selector: first.remoteWindowID,
	}, first, nil)
	m.attach.placed = true
	m.attach.localSession = d.sessID
	m.attach.remotePane = first.remoteWindowPane
	return cmd
}

func (m *tuiModel) startAttach(spec attachSpec, first listItem, rest []listItem) tea.Cmd {
	m.attachSeq++
	id := m.attachSeq
	label := remoteRowLabel(first)
	run := newAttachRun(spec)
	m.attachSup.track(run)
	m.attach = &attachState{
		id:      id,
		run:     run,
		host:    first.remoteHost,
		sess:    first.remoteSess,
		label:   label,
		phase:   phaseLaunch,
		phaseAt: time.Now(),
		rest:    rest,
	}
	return tea.Batch(
		func() tea.Msg { run.run(); return nil },
		waitAttachCmd(id, run),
		attachTickCmd(id),
	)
}

// finishAttach lands an attach's final result. Any outcome but success leaves
// the cursor and marks alone so Enter retries.
func (m tuiModel) finishAttach(res attachResult) (tea.Model, tea.Cmd) {
	if m.attach == nil {
		return m, nil
	}
	att := *m.attach
	rest, label := att.rest, att.label
	m.attach = nil
	switch res.outcome {
	case attachOK:
		for _, it := range rest {
			launchDetached(m.tmuxOpts, it.remoteHost, it.remoteSess, it.remoteRestore)
		}
		m.marked = nil
		if att.placed && att.remotePane != "" && !att.cancelling {
			att.placing = true
			m.attach = &att
			return m, pollPlacedWindowCmd(att.id, att)
		}
		return m, tea.Quit
	case attachCancelled:
		m.statusMsg = "cancelled opening " + label
	case attachTimedOut:
		budgetSecs := strconv.Itoa(int(res.budget / time.Second))
		m.statusMsg = label + ": timed out " + attachPhaseLabel(res.phase) + " after " + budgetSecs + "s — enter to retry"
	default: // attachFailed
		if res.gone && att.sess != "" {
			gone := []listItem{{remoteHost: att.host, remoteSess: att.sess, target: "remote:" + att.host + ":" + att.sess}}
			for _, it := range m.remoteItems {
				if it.remoteHost == att.host && it.remoteSess == att.sess {
					gone = append(gone, it)
				}
			}
			m = m.forgetRemoteRows(gone)
			if att.super && m.super != nil {
				t := *m.super
				m = m.withSuperState(superAbsent)
				m.superOffer = &t
				break
			}
			m.statusMsg = label + ": session is gone on the host — removed from the list"
			break
		}
		m.statusMsg = label + ": " + res.msg + " — enter to retry"
	}
	return m, nil
}

// handleAttachKey is the whole keymap while an attach is in flight. A second
// ctrl+c while already cancelling ends the TUI, but runTUI still waits for the
// launcher's rollback before returning.
func (m tuiModel) handleAttachKey(key string) (tea.Model, tea.Cmd) {
	if m.attach == nil || (key != "esc" && key != "ctrl+c") {
		return m, nil
	}
	if m.attach.placing {
		return m, tea.Quit
	}
	if m.attach.cancelling {
		if key == "ctrl+c" {
			return m, tea.Quit
		}
		return m, nil
	}
	next := *m.attach
	next.cancelling = true
	m.attach = &next
	m.attach.run.cancel()
	return m, nil
}

// isKillableRemoteSession reports whether item is a live session on a remote
// host that ^x may kill. A restorable snapshot row (remoteRestore) has no
// remote session yet, a host row (remoteSess == "") is not a session, and a
// window row names a window, not the session that holds it.
func isKillableRemoteSession(item listItem) bool {
	return item.remoteHost != "" && item.remoteSess != "" && !item.remoteRestore && item.remoteWindowID == ""
}

// killableMarkedRemoteItems is markedRemoteItems narrowed to rows ^x can kill,
// so a marked restore row is never staged for a kill that has nothing to kill.
func (m tuiModel) killableMarkedRemoteItems() []listItem {
	marked := m.markedRemoteItems()
	out := make([]listItem, 0, len(marked))
	for _, it := range marked {
		if !it.remoteRestore {
			out = append(out, it)
		}
	}
	return out
}

// mirrorKillTarget reports whether item is a local mirror row of the scoped host
// in single-host session scope, and returns the remote session row ^x kills for
// it: the raw @bridge_session name (not the sanitized local mirror name) with the
// host probe's id and created, as scopedItems fills them for an all-hosts
// "(mirrored)" row. The row's target stays the local mirror's name so the kill
// clears its mark. With no live probe id the ids stay empty and ^x refuses at
// stage time; it never falls back to the local kill.
func (m tuiModel) mirrorKillTarget(item listItem) (listItem, bool) {
	if m.scope.kind != scopeHost || m.windowMode || m.emitPath != "" ||
		item.isRemoteRow || item.target == "" || item.bridgeHost == "" || item.bridgeHost != m.scope.host {
		return listItem{}, false
	}
	row := listItem{isRemoteRow: true, target: item.target, remoteHost: item.bridgeHost, remoteSess: item.target}
	for _, bm := range m.mirrors {
		if bm.host != item.bridgeHost || bm.target != item.target {
			continue
		}
		row.remoteSess = bm.sess
		if block, _ := m.remoteHostBlock(bm.host); len(block) > 0 {
			row.remoteSessionID = block[0].remoteHostSessionIDs[bm.sess]
			row.remoteSessionCreated = block[0].remoteHostSessionCreated[bm.sess]
		}
		break
	}
	return row, true
}

// markedKillTargets is the batch ^x kills: every killable marked remote row plus,
// in host scope, every marked local mirror row of the scoped host as its remote
// session. Nil when nothing is marked.
func (m tuiModel) markedKillTargets() []listItem {
	out := m.killableMarkedRemoteItems()
	for _, item := range m.sessionItems {
		if !m.marked[item.target] {
			continue
		}
		if t, ok := m.mirrorKillTarget(item); ok {
			out = append(out, t)
		}
	}
	return out
}

// bridgeKillWindow is bridgeCtlKillWindow, seamed for tests.
var bridgeKillWindow = bridgeCtlKillWindow

// isMirrorWindowKill reports whether a staged kill-confirm row is a mirrored
// (bridge) window rather than a remote session row.
func isMirrorWindowKill(item listItem) bool {
	return !item.isRemoteRow && item.bridgePane != "" && item.bridgeSock != ""
}

// handleKillConfirm answers a staged remote session / mirror window kill prompt. Only y/Y acts; every
// other key — n, esc, space, an unmapped chord — cancels, so the destructive
// default is NO.
func (m tuiModel) handleKillConfirm(key string) (tea.Model, tea.Cmd) {
	if key == "ctrl+c" {
		m.killConfirm = nil
		return m, tea.Quit
	}
	text, ok := printableKeyText(key)
	if !ok || (text != "y" && text != "Y") {
		m.killConfirm = nil
		return m, nil
	}
	targets := m.killConfirm
	m.killConfirm = nil
	if len(targets) == 0 {
		return m, nil
	}
	if item := targets[0]; isMirrorWindowKill(item) {
		logEvent("picker", "event", "kill_bridge_window", "target", item.target, "pane", item.bridgePane)
		if err := bridgeKillWindow(m.tmuxOpts, item.bridgeSock, item.bridgePane); err != nil {
			m.statusMsg = err.Error()
			return m, nil
		}
		return m, m.refreshDataCmd()
	}
	cmd := m.beginKill(targets)
	return m, cmd
}

// remoteRowLabel is the sanitized "host", "host/sess" or "host/sess:idx" text
// used to name a remote row in status/hint lines.
func remoteRowLabel(it listItem) string {
	return probekit.SanitizeStatusText(rawRemoteRowLabel(it))
}

// rawRemoteRowLabel is remoteRowLabel before sanitizing, for a caller that
// sanitizes the whole message it embeds the label in.
func rawRemoteRowLabel(it listItem) string {
	label := it.remoteHost
	if it.remoteSess != "" {
		label += "/" + it.remoteSess
	}
	if it.remoteWindowID != "" {
		label += ":" + strconv.Itoa(it.remoteWindowIndex)
	}
	return label
}

// beginKill returns the Cmds that drive a new kill batch. The fork happens in
// the first Cmd's goroutine, never here, so Update never blocks on ssh.
func (m *tuiModel) beginKill(targets []listItem) tea.Cmd {
	m.killSeq++
	id := m.killSeq
	label := remoteRowLabel(targets[0])

	run := newKillRun(targets)
	m.killRun = &killRunState{
		id:      id,
		run:     run,
		targets: targets,
		total:   len(targets),
		label:   label,
	}
	return tea.Batch(
		func() tea.Msg { run.run(); return nil },
		waitKillCmd(id, run),
		killTickCmd(id),
	)
}

// finishKill lands a kill batch's final result. A target caught mid-flight by
// a cancel is kept and reported as cancelled, since whether the remote kill
// landed is unknown.
func (m tuiModel) finishKill(res killResult) (tea.Model, tea.Cmd) {
	if m.killRun == nil {
		return m, nil
	}
	label := m.killRun.label
	m.killRun = nil
	var forget []listItem
	var msgs []string
	for _, it := range res.results {
		what := rawRemoteRowLabel(it.item)
		kind := "kill_remote_session"
		if it.item.remoteWindowID != "" {
			kind = "kill_remote_window"
		}
		switch {
		case it.cancelled:
			msgs = append(msgs, probekit.SanitizeStatusText("cancelled killing "+what))
		case it.err == nil:
			logEvent("picker", "event", kind, "host", it.item.remoteHost, "sess", it.item.remoteSess, "window", it.item.remoteWindowID)
			forget = append(forget, it.item)
		case errors.Is(it.err, errRemoteSessionGone):
			logEvent("picker", "event", kind+"_gone", "host", it.item.remoteHost, "sess", it.item.remoteSess, "window", it.item.remoteWindowID)
			msgs = append(msgs, probekit.SanitizeStatusText(what+" was already gone"))
			forget = append(forget, it.item)
		default:
			logEvent("picker", "event", kind+"_failed", "host", it.item.remoteHost, "sess", it.item.remoteSess, "window", it.item.remoteWindowID, "error", it.err.Error())
			msgs = append(msgs, probekit.SanitizeStatusText(remoteKillFailure(what, it.err)))
		}
	}
	m = m.forgetRemoteRows(forget)
	switch {
	case len(msgs) > 0:
		m.statusMsg = strings.Join(msgs, "; ")
	case res.outcome == killRunCancelled:
		// No target was attempted before the cancel landed, so res.results is
		// empty and the per-item branches above never ran.
		m.statusMsg = probekit.SanitizeStatusText("cancelled remote kill of " + label)
	}
	return m, nil
}

// handleKillRunKey is the whole keymap while a kill batch is in flight. A
// second ctrl+c while already cancelling ends the TUI.
func (m tuiModel) handleKillRunKey(key string) (tea.Model, tea.Cmd) {
	if m.killRun == nil || (key != "esc" && key != "ctrl+c") {
		return m, nil
	}
	if m.killRun.cancelling {
		if key == "ctrl+c" {
			return m, tea.Quit
		}
		return m, nil
	}
	next := *m.killRun
	next.cancelling = true
	m.killRun = &next
	m.killRun.run.cancel()
	return m, nil
}

// remoteKillFailure is the hint-line wording for a kill ssh that did not
// complete; the specific ssh state is worth naming over a bare "failed".
func remoteKillFailure(what string, err error) string {
	prefix := what + ": "
	switch {
	case errors.Is(err, probekit.ErrRemoteNeedsAuth):
		return prefix + "ssh needs auth"
	case errors.Is(err, probekit.ErrRemoteHostKeyChanged):
		return prefix + "host key changed"
	case errors.Is(err, probekit.ErrRemoteTailscaleCheck):
		return prefix + "tailscale check required"
	case errors.Is(err, errRemoteKillUnrunnable):
		return prefix + "could not run tmux"
	case errors.Is(err, errRemoteKillNoID):
		return prefix + "no live session id"
	default:
		return prefix + "unreachable"
	}
}

// forgottenRemoteKey keys a (host, sess) pair for the forgotten set.
func forgottenRemoteKey(host, sess string) string {
	return host + "\x00" + sess
}

// forgottenKey keys a killed Remote row for the forgotten set: the session key,
// plus the window id for a window row so killing one window never forgets its
// siblings.
func forgottenKey(it listItem) string {
	key := forgottenRemoteKey(it.remoteHost, it.remoteSess)
	if it.remoteWindowID != "" {
		key += "\x00" + it.remoteWindowID
	}
	return key
}

// filterForgottenRemoteRows drops Remote-section rows for sessions and windows
// killed in this popup and undoes the cache write a late probe may have left
// behind (#736). A dropped window row never touches the session cache: its
// session may have other windows.
func (m tuiModel) filterForgottenRemoteRows(items []listItem) []listItem {
	if len(m.forgotten) == 0 {
		return items
	}
	kept := make([]listItem, 0, len(items))
	for _, it := range items {
		if it.remoteSess != "" && m.forgotten[forgottenKey(it)] {
			if it.remoteWindowID != "" {
				forgetRemoteWindowCache(it.remoteHost, it.remoteWindowID)
			} else {
				forgetRemoteSessionCache(it.remoteHost, it.remoteSess)
				forgetRemoteSessionWindowsCache(it.remoteHost, it.remoteSess)
			}
			continue
		}
		kept = append(kept, it)
	}
	return kept
}

// filterForgottenMirrors drops local mirror rows whose remote session was
// killed before the surrounding snapshot was captured (#754).
func (m tuiModel) filterForgottenMirrors(mirrors []bridgeMirror) []bridgeMirror {
	if len(m.forgotten) == 0 {
		return mirrors
	}
	kept := make([]bridgeMirror, 0, len(mirrors))
	for _, bm := range mirrors {
		if m.forgotten[forgottenRemoteKey(bm.host, bm.sess)] {
			continue
		}
		kept = append(kept, bm)
	}
	return kept
}

// forgetRemoteRows drops killed (or already-gone) remote sessions and windows
// from the picker at once: the host's caches, the in-memory Remote rows, any
// local mirror of a killed session (torn down through stopBridgeDaemon, the
// same owner the manual mirror close uses), and the multi-select marks.
// Without the cache rewrite the row would revive from a stale listing on the
// next launch. A killed window whose session has no other window row left also
// drops the session from the session cache.
func (m tuiModel) forgetRemoteRows(targets []listItem) tuiModel {
	if len(targets) == 0 {
		return m
	}
	killed := make(map[string]bool, len(targets))
	if m.forgotten == nil {
		m.forgotten = make(map[string]bool, len(targets))
	}
	for _, it := range targets {
		killed[forgottenKey(it)] = true
		m.forgotten[forgottenKey(it)] = true
		delete(m.marked, it.target)
		if it.remoteWindowID != "" {
			forgetRemoteWindowCache(it.remoteHost, it.remoteWindowID)
			continue
		}
		forgetRemoteSessionCache(it.remoteHost, it.remoteSess)
		forgetRemoteSessionWindowsCache(it.remoteHost, it.remoteSess)
		for _, bm := range m.mirrors {
			if bm.host == it.remoteHost && bm.sess == it.remoteSess {
				stopBridgeDaemonFn(bm.target)
			}
		}
	}
	keptRows := make([]listItem, 0, len(m.remoteItems))
	windowsLeft := make(map[string]bool)
	for _, it := range m.remoteItems {
		if it.remoteSess != "" && killed[forgottenKey(it)] {
			continue
		}
		if it.remoteWindowID != "" {
			windowsLeft[forgottenRemoteKey(it.remoteHost, it.remoteSess)] = true
		}
		keptRows = append(keptRows, it)
	}
	m.remoteItems = keptRows
	for _, it := range targets {
		if it.remoteWindowID != "" && !windowsLeft[forgottenRemoteKey(it.remoteHost, it.remoteSess)] {
			forgetRemoteSessionCache(it.remoteHost, it.remoteSess)
		}
	}
	keptMirrors := make([]bridgeMirror, 0, len(m.mirrors))
	for _, bm := range m.mirrors {
		if killed[forgottenRemoteKey(bm.host, bm.sess)] {
			continue
		}
		keptMirrors = append(keptMirrors, bm)
	}
	m.mirrors = keptMirrors

	keep := m.currentTarget()
	m = m.recombine().withFilter()
	m = m.restoreCursor(keep)
	return m
}

// listRowTop is the first screen row of the list body — just below the search
// box, whose lipgloss bottom border sets its height. The list body has no top
// border, so its first row sits directly beneath.
func (m tuiModel) listRowTop() int {
	return lipgloss.Height(m.renderSearch())
}

// listIndexAt maps screen coords to the selectable visible index under them.
func (m tuiModel) listIndexAt(x, y int) (int, bool) {
	if !m.ready {
		return 0, false
	}
	h := m.listHeight()
	vy := y - m.listRowTop()
	if vy < 0 || vy >= h {
		return 0, false
	}
	// The pinned lines (column row, governing header) sit above the body and
	// are not click targets.
	_, start, pin, colPin := m.listLayout(h)
	pinned := 0
	if colPin {
		pinned++
	}
	if pin >= 0 {
		pinned++
	}
	if vy < pinned {
		return 0, false
	}
	idx := start + vy - pinned
	if idx < 0 || idx >= len(m.visible) || !m.isSelectable(m.visible[idx]) {
		return 0, false
	}
	return idx, true
}

// inPreview reports whether screen coords fall in the preview pane, which always
// sits below the list (past the separator row).
func (m tuiModel) inPreview(x, y int) bool {
	if !m.showPreview || !m.ready {
		return false
	}
	return y >= m.listRowTop()+m.listHeight()+1 // past the separator row
}

// --- Filter ---

// itemVisible reports whether an item passes the current mode filters
// (scratch/agent). Headers are always visible (pruned separately).
// Zoxide suggestion rows are intentionally hidden by both modes: a dir
// has no agent activity and is never a scratch session. Remote bridge rows
// are exempt instead — they are the only way to reach a host from here, so
// neither mode may drop the section. So is the window list's pinned column row.
func (m tuiModel) itemVisible(item listItem) bool {
	if item.isRemoteRow || item.isSuper || (item.isColumnHeader && m.windowMode) {
		return true
	}
	if m.scratchOnly && !item.isScratch {
		return false
	}
	if !m.scratchOnly && item.isScratch {
		return false
	}
	if m.agentOnly && !item.hasActiveAgent {
		return false
	}
	return true
}

// scored pairs a listItem with its fuzzy-match score against the current
// query. File-scope (not local to withFilter) so sinkCurrentMatchBelowPeer
// can operate on it too.
type scored struct {
	item  listItem
	score int
}

// Match ranks: sessions always above remote + zoxide suggestions.
const (
	rankSession = iota
	rankRemote
	rankZoxide
)

// isSuggestionRow is a row of the "── New session ──" block, local or remote.
func isSuggestionRow(it listItem) bool {
	return it.createPath != "" || it.remoteDirPath != ""
}

// matchRank classifies a listItem into one of the three match ranks above.
// Hoisted out of withFilter's sort comparator so the post-pass that follows
// it can reuse the same classification.
func matchRank(it listItem) int {
	switch {
	case isSuggestionRow(it):
		return rankZoxide
	case it.isRemoteRow:
		return rankRemote
	default:
		return rankSession
	}
}

// sinkCurrentMatchBelowPeer moves the currently attached session (at most one
// ever exists — a client attaches to exactly one session) to immediately after
// the LAST matched row it display-collides with on another host. A peer that
// never matched the query isn't in this slice, so there's nothing to sink
// below and this is a no-op.
//
// It must be a post-pass rather than a rule folded into the scored sort's
// comparator: a pairwise "current loses" rule is not transitive (three rows
// whose scores interleave across the collision produce a comparator cycle),
// and sort.SliceStable is unspecified on a non-transitive comparator.
func sinkCurrentMatchBelowPeer(matches []scored) {
	i := -1
	for idx, s := range matches {
		if s.item.current {
			i = idx
			break
		}
	}
	if i < 0 {
		return
	}
	cur := matches[i]
	lastPeer := -1
	for j, p := range matches {
		if j != i && sameDisplayDifferentHost(cur.item.session, cur.item.bridgeHost, p.item.session, p.item.bridgeHost) {
			lastPeer = j
		}
	}
	if lastPeer <= i {
		return
	}
	copy(matches[i:lastPeer], matches[i+1:lastPeer+1])
	matches[lastPeer] = cur
}

func (m tuiModel) withFilter() tuiModel {
	q := strings.ToLower(m.query)

	// No search query — filter by mode only
	if q == "" {
		var out []listItem
		for _, item := range m.allItems {
			if item.isHeader {
				out = append(out, item)
				continue
			}
			if !m.itemVisible(item) {
				continue
			}
			out = append(out, item)
		}
		m.visible = markRemoteTreeEnds(pruneOrphanHeaders(m.collapseRemoteHosts(out)))
		return m
	}

	// Score and filter matchable items
	matches := []scored{}
	for _, item := range m.allItems {
		if item.isHeader {
			continue
		}
		if !m.itemVisible(item) {
			continue
		}
		s := fuzzyScore(strings.ToLower(item.searchText), q)
		if s >= 0 {
			matches = append(matches, scored{item: item, score: s})
		}
	}

	// Sort by score descending; sessions always rank above remote + zoxide
	// suggestions. Stable preserves original order for ties.
	sort.SliceStable(matches, func(i, j int) bool {
		ri, rj := matchRank(matches[i].item), matchRank(matches[j].item)
		if ri != rj {
			return ri < rj
		}
		// Remote rows keep collection order so a host's sessions stay grouped
		// under it; ranking them by score breaks the tree.
		if ri == rankRemote {
			return false
		}
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		// On a score tie the pinned row yields to a real session.
		return !matches[i].item.isSuper && matches[j].item.isSuper
	})

	if !m.windowMode {
		sessionEnd := 0
		for sessionEnd < len(matches) && matchRank(matches[sessionEnd].item) == rankSession {
			sessionEnd++
		}
		sinkCurrentMatchBelowPeer(matches[:sessionEnd])
	}

	remote := newRemoteMatches(m.allItems)
	if m.windowMode {
		// Re-group local windows under headers, ordered by best child score.
		// groupKey is the session name (session-grouped) or agent state
		// (state-grouped, #229) — whichever the current render built headers
		// on. The Remote header is left out of headerMap: its groupKey "" is
		// the state-grouped "no agent" key, and remote rows never join a local
		// group anyway.
		headerMap := make(map[string]listItem)
		for _, item := range m.allItems {
			if item.isHeader && !item.isRemoteHeader {
				headerMap[item.groupKey] = item
			}
		}
		seen := make(map[string]bool)
		out := []listItem{}
		for _, match := range matches {
			if match.item.isRemoteRow {
				out = remote.prefix(out, match.item)
				out = append(out, match.item)
				continue
			}
			if !seen[match.item.groupKey] {
				seen[match.item.groupKey] = true
				if h, ok := headerMap[match.item.groupKey]; ok {
					out = append(out, h)
				}
			}
			out = append(out, match.item)
		}
		m.visible = markRemoteTreeEnds(out)
	} else {
		// Re-insert section headers before the first row of each suggestion
		// block (sessions sort first, remotes next, zoxide last).
		var sugHeader *listItem
		for i := range m.allItems {
			if m.allItems[i].isZoxideHeader {
				sugHeader = &m.allItems[i]
			}
		}
		out := []listItem{}
		for _, match := range matches {
			out = remote.prefix(out, match.item)
			if sugHeader != nil && isSuggestionRow(match.item) {
				out = append(out, *sugHeader)
				sugHeader = nil
			}
			out = append(out, match.item)
		}
		m.visible = markRemoteTreeEnds(out)
	}
	return m
}

// collapseRemoteHosts hides the cached children of an unreachable host behind
// its host row unless the user expanded it. It returns items unchanged in host
// scope (which always shows children) and outside list mode (the wall's grid
// keys own left/right, so its too-small fallback list must not show a collapse
// the wall cannot expand). Only the no-query view is collapsed: a query must
// still surface a matching cached row under its host. Only consecutive
// remoteUnreachable children are counted, so all-hosts scope's synthesized
// (mirrored) rows — remoteUnreachable false — stay visible after a collapsed
// host instead of being hidden with it. items is never mutated.
func (m tuiModel) collapseRemoteHosts(items []listItem) []listItem {
	if m.scope.kind == scopeHost || m.mode != modeList {
		return items
	}
	out := make([]listItem, 0, len(items))
	for i := 0; i < len(items); i++ {
		it := items[i]
		if it.remoteHost == "" || it.remoteSess != "" || !it.remoteUnreachable || it.remoteCachedCount <= 0 || m.remoteExpanded[it.remoteHost] {
			out = append(out, it)
			continue
		}
		n := 0
		for j := i + 1; j < len(items); j++ {
			child := items[j]
			if child.remoteHost != it.remoteHost || child.remoteSess == "" || !child.remoteUnreachable {
				break
			}
			n++
		}
		if n == 0 {
			out = append(out, it)
			continue
		}
		out = append(out, collapsedRemoteHostRow(m.tmuxOpts, it.remoteHost, n, it.remoteHostSessionIDs, it.remoteHostSessionCreated))
		i += n
	}
	return out
}

// remoteMatches inserts the Remote section's scaffolding around filtered
// remote rows: the Remote header before the first one, and a matching child's
// host row ahead of it.
type remoteMatches struct {
	header   *listItem
	hostRows map[string]listItem
	seenHost map[string]bool
}

func newRemoteMatches(items []listItem) *remoteMatches {
	r := &remoteMatches{hostRows: make(map[string]listItem), seenHost: make(map[string]bool)}
	for i := range items {
		if items[i].isRemoteHeader {
			r.header = &items[i]
		}
		if it := items[i]; it.remoteHost != "" && it.remoteSess == "" {
			r.hostRows[it.remoteHost] = it
		}
	}
	return r
}

// prefix appends what must precede match: nothing for a local row.
func (r *remoteMatches) prefix(out []listItem, match listItem) []listItem {
	if r.header != nil && match.isRemoteRow {
		out = append(out, *r.header)
		r.header = nil
	}
	// A matching child row pulls its host row in with it, so the tree prefix
	// never dangles under a host the query dropped.
	if h := match.remoteHost; h != "" && !r.seenHost[h] {
		r.seenHost[h] = true
		if row, ok := r.hostRows[h]; ok && match.remoteSess != "" {
			row.remoteContextOnly = true
			out = append(out, row)
		}
	}
	return out
}

// markRemoteTreeEnds gives the last visible session row under each host the
// closing tree glyph. Which row is last depends on the filter, not on the order
// the rows were collected in.
func markRemoteTreeEnds(items []listItem) []listItem {
	for i := range items {
		if items[i].displayEnd == "" {
			continue
		}
		next := i + 1
		sibling := next < len(items) &&
			items[next].remoteSess != "" &&
			items[next].remoteHost == items[i].remoteHost
		if !sibling {
			items[i].display = items[i].displayEnd
			items[i].plain = items[i].plainEnd
		}
	}
	return items
}

func pruneOrphanHeaders(items []listItem) []listItem {
	out := make([]listItem, 0, len(items))
	for i, item := range items {
		if !item.isHeader {
			out = append(out, item)
			continue
		}
		hasChild := i+1 < len(items) && !items[i+1].isHeader
		if hasChild {
			out = append(out, item)
		}
	}
	return out
}

// --- Commands ---

func tickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

// previewInterval is the preview's reload clock. Fast enough that a build or a
// Claude turn reads as moving; the fork it costs is skipped entirely when the
// preview is hidden, because loadPreviewCmd returns nil then.
const previewInterval = 400 * time.Millisecond

// The clock runs for the whole session rather than being started and stopped
// with the preview: restarting it on every ^/ would leave one live loop per
// toggle, all firing.
func previewTickCmd() tea.Cmd {
	return tea.Tick(previewInterval, func(time.Time) tea.Msg { return previewTickMsg{} })
}

// wallInterval is the wall's capture clock. Slower than the preview's 400ms
// because one batch redraws a page of panes rather than a single one; still fast
// enough that a build or a Claude turn reads as moving.
const wallInterval = 500 * time.Millisecond

// Same reasoning as previewTickCmd: one clock for the whole session, or every
// ^/ leaves another live loop behind.
func wallTickCmd() tea.Cmd {
	return tea.Tick(wallInterval, func(time.Time) tea.Msg { return wallTickMsg{} })
}

// captureWallCmd batches the current page's captures into one tmux call.
func (m tuiModel) captureWallCmd() tea.Cmd {
	if m.mode != modeWall {
		return nil
	}
	targets := m.wallPageTargets()
	if len(targets) == 0 {
		return nil
	}
	return func() tea.Msg {
		// captureViaSelf: never capture the picker's own popup pane over the
		// window/session it covers.
		content, err := captureViaSelf(targets, selfCaptureTarget, nil)
		msg := wallMsg{content: content}
		if cErr, ok := errors.AsType[*captureErr](err); ok {
			msg.bad = cErr.Target
		}
		return msg
	}
}

// wallPageTargets is the page's capture set. Targets a previous batch died on
// are left out: one gone pane would otherwise abort every batch after it.
func (m tuiModel) wallPageTargets() []string {
	tiles := m.tileItems()
	pp := m.wallPerPage()
	var out []string
	for i := m.wallPage * pp; i < len(tiles) && i < m.wallPage*pp+pp; i++ {
		target := m.visible[tiles[i]].target
		if m.wallBad[target] {
			continue
		}
		out = append(out, target)
	}
	return out
}

func (m tuiModel) refreshDataCmd() tea.Cmd {
	wm := m.windowMode
	sg := m.stateGrouped
	opts := m.tmuxOpts
	theme := m.theme
	cur := m.currentSession
	lw := m.listWidth() // capture the value; the closure runs off-thread
	return func() tea.Msg {
		var items []listItem
		var mirrors []bridgeMirror
		if wm {
			// One tmux call for the three reads a window refresh makes, every
			// second; the separate calls only if the chained list failed.
			// CPU/Mem and shell-hosted agents come from a cached ps walk, so
			// they arrive here and never on the first paint.
			if data, ok := collectTmux(true, false); ok {
				windows := windowsFromRows(data.windowRows)
				mergeWindowResources(windows)
				items = renderWindowItemsWith(windows, data.activity, opts, collectAgentPanes(data.snap), theme, lw, sg)
			} else {
				windows := collectWindows()
				mergeWindowResources(windows)
				items = renderWindowItems(windows, opts, collectAgentPanes(collectPanesSnapshot()), theme, lw, sg)
			}
		} else {
			snap := collectPanesSnapshot()
			panes := collectAgentPanes(snap)
			items = buildSessionItems(opts, snap, panes, theme, true, cur)
			// Only the session picker cycles host scope, so window mode would
			// pay for this fork every tick and never read the result — and with
			// no hosts configured there's no scope to populate either.
			if len(configuredHosts(opts)) > 0 {
				mirrors = collectBridgeMirrors()
			}
		}
		// Always send — spinners need to animate even without structural changes.
		return refreshMsg{items: items, mirrors: mirrors}
	}
}

// zoxideCmd collects directory suggestions off the first-paint path (session
// mode only). The result merges in via zoxideMsg once stat-ing every zoxide
// dir completes, so the popup paints with sessions immediately.
func (m tuiModel) zoxideCmd() tea.Cmd {
	opts := m.tmuxOpts
	return func() tea.Msg {
		return zoxideMsg{items: collectZoxideItems(opts)}
	}
}

// collectRemoteWindowItemsFn is seamed for tests.
var collectRemoteWindowItemsFn = collectRemoteWindowItems

// remoteCmd collects remote host rows and their sessions (windows, in window
// mode) off the first-paint path. ssh probes are bounded; the result merges
// via remoteMsg.
func (m tuiModel) remoteCmd() tea.Cmd {
	opts := m.tmuxOpts
	windowMode := m.windowMode
	return func() tea.Msg {
		if windowMode {
			return remoteMsg{items: collectRemoteWindowItemsFn(opts, collectBridgeSessions(), nil)}
		}
		return remoteMsg{items: collectRemoteItems(opts, collectBridgeSessions(), nil, nil)}
	}
}

// recombine rebuilds allItems from the session base plus the async suggestion
// rows, so a 1s refresh (sessions only) doesn't drop loaded remote/zoxide entries.
func (m tuiModel) recombine() tuiModel {
	m = m.recombineBase()
	if m.super == nil || m.windowMode || m.emitPath != "" {
		return m
	}
	m.allItems = insertSuperRow(m.allItems, superRowItem(m.tmuxOpts, *m.super, m.superState))
	return m
}

func (m tuiModel) recombineBase() tuiModel {
	switch m.scope.kind {
	case scopeHost:
		m.allItems = m.scopedItems(func(h string) bool { return h == m.scope.host })
		return m
	case scopeAll:
		// Membership in configuredHosts, not merely a non-empty host: "all
		// hosts" means exactly the hosts Tab can land on individually, so an
		// ad-hoc bridge to an unconfigured host is out of scope everywhere.
		configured := hostSet(configuredHosts(m.tmuxOpts))
		m.allItems = m.scopedItems(func(h string) bool { return configured[h] })
		return m
	case scopeLocal:
	}
	all := make([]listItem, 0, len(m.sessionItems)+len(m.remoteItems)+len(m.zoxideItems)+1)
	all = append(all, m.sessionItems...)
	all = append(all, m.remoteItems...)
	all = append(all, m.zoxideItems...)
	// A serverless remote still shows its zoxide dirs (spec D3), so the view is
	// only blank when both are empty — and that is indistinguishable from a
	// zoxide probe still in flight, hence zoxideReady. Deciding this at
	// item-build time instead would flash the row on every host's first paint.
	if m.emitPath != "" && m.zoxideReady && noSessionRows(m.sessionItems) && len(m.zoxideItems) == 0 {
		all = append(all, emitEmptyRow(m.tmuxOpts))
	}
	m.allItems = all
	return m
}

func hostSet(hosts []string) map[string]bool {
	set := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		set[h] = true
	}
	return set
}

// scopedItems builds the list for a host scope: the local sessions that mirror
// a matching host, then that host's remote rows. All-hosts scope assembles the
// Remote section one host block at a time and appends a "(mirrored)" row per
// mirrored session — the action surface for a confirmed remote kill, which the
// local mirror row cannot do. A single-host scope lays the host out flat
// (flatHostRows) and skips the "(mirrored)" synthesis, the mirrors being the
// local rows above. The local zoxide rows never appear here — they create
// sessions on this machine. A single-host scope in session mode ends with that
// host's own remote zoxide dirs (remoteZoxideRows); all-hosts scope has none,
// a merged list of every host's dirs being long and ambiguous. Window mode
// keeps every local header (withFilter prunes the ones left childless), the
// verbatim host block, and no "(mirrored)" rows: the mirror windows are
// already local rows.
func (m tuiModel) scopedItems(hostMatches func(string) bool) []listItem {
	out := []listItem{}
	for _, item := range m.sessionItems {
		if hostMatches(item.bridgeHost) || m.windowMode && (item.isHeader || item.isColumnHeader) {
			out = append(out, item)
		}
	}
	hostColor := hostColorFunc(m.tmuxOpts)
	cDim := ansiFg(roleHex(m.tmuxOpts, palette.Primary))
	header := false
	// Walk the distinct host rows in m.remoteItems, not configuredHosts, so
	// all-hosts scope inherits the collector's probe-group order. hostMatches
	// stays load-bearing: a cached self-alias host can be present in
	// remoteItems while configuredHosts drops it.
	seenHosts := map[string]bool{}
	for _, hostRow := range m.remoteItems {
		if hostRow.remoteHost == "" || hostRow.remoteSess != "" {
			continue
		}
		host := hostRow.remoteHost
		if seenHosts[host] {
			continue
		}
		seenHosts[host] = true
		if !hostMatches(host) {
			continue
		}
		block, seen := m.remoteHostBlock(host)
		// configuredHosts and m.remoteItems can disagree — collectRemoteItems
		// drops a host its live self-check caught that dropCachedSelfAliases
		// didn't — and a mirror row without its host row above it would be an
		// orphan, so the whole block is skipped.
		if len(block) == 0 {
			continue
		}
		if m.scope.kind == scopeHost && !m.windowMode {
			out = append(out, m.flatHostRows(block)...)
			continue
		}
		if !header {
			out = append(out, remoteHeaderItem(m.tmuxOpts))
			header = true
		}
		out = append(out, block...)
		if m.windowMode {
			continue
		}
		for _, bm := range m.mirrors {
			if bm.host != host || seen[bm.sess] {
				continue
			}
			// Appended whatever the host's probe state, inert hosts included:
			// Enter on a mirror row is a local switch-client, so it never acts
			// on the host the probe called unreachable or needing auth.
			row := remoteSessionRowItem(host, bm.sess, "(mirrored)", hostColor(host), cDim, false)
			row.remoteMirrorTarget = bm.target
			row.remoteSessionID = block[0].remoteHostSessionIDs[bm.sess]
			row.remoteSessionCreated = block[0].remoteHostSessionCreated[bm.sess]
			out = append(out, row)
		}
	}
	if m.scope.kind == scopeHost && !m.windowMode && m.emitPath == "" {
		out = append(out, m.remoteZoxideRows(m.scope.host)...)
	}
	return out
}

// flatHostRows is a single host's remote rows in session mode, laid out under
// the scope chip: one "Not attached" divider, then the host row only when its
// probe did not answer live (it carries the state and the action Enter needs),
// then the unmirrored sessions. The mirrored ones are the local rows above, so
// they are not repeated, and the scope already names the host, so a healthy
// host row is not either. The rows keep their targets and ids, so Enter, ^t
// and ^x resolve exactly as in the tree layout.
func (m tuiModel) flatHostRows(block []listItem) []listItem {
	rows := block[1:]
	if !block[0].remoteHostOK {
		rows = block
	}
	if len(rows) == 0 {
		return []listItem{}
	}
	nameW, hostW := 0, 0
	for _, it := range m.sessionItems {
		if it.isColumnHeader {
			nameW, hostW = it.nameW, it.hostW
			break
		}
	}
	hostW = max(hostW, visibleWidth(block[0].remoteHost))
	for _, it := range rows {
		if it.remoteSess != "" {
			nameW = max(nameW, visibleWidth(it.remoteSess))
		}
	}
	hostColor := hostColorFunc(m.tmuxOpts)(block[0].remoteHost)
	cDim := ansiFg(roleHex(m.tmuxOpts, palette.Primary))
	reset := "\033[0m"

	out := make([]listItem, 0, len(rows)+1)
	out = append(out, remoteDividerItem(m.tmuxOpts, "Not attached"))
	for _, it := range rows {
		name, color := it.remoteHost, hostColor
		cell, cellPlain := "", ""
		if it.remoteSess != "" {
			name = it.remoteSess
			color = ""
			if it.remoteDim {
				color = cDim
			}
			pad := strings.Repeat(" ", max(0, hostW-visibleWidth(it.remoteHost)))
			cell = "  " + hostColor + it.remoteHost + reset + pad
			cellPlain = "  " + it.remoteHost + pad
		}
		note, notePlain := "", ""
		if it.remoteNote != "" {
			note = "  " + cDim + it.remoteNote + reset
			notePlain = "  " + it.remoteNote
		}
		if it.remoteSess == "" {
			it.display = hostColor + name + reset + note
			it.plain = name + notePlain
		} else {
			pad := strings.Repeat(" ", max(0, nameW-visibleWidth(name)))
			it.display = color + name + reset + pad + cell + note
			it.plain = name + pad + cellPlain + notePlain
		}
		it.displayEnd, it.plainEnd = it.display, it.plain
		out = append(out, it)
	}
	return out
}

// remoteHostBlock returns host's row plus the children that follow it in
// m.remoteItems, verbatim and in order, along with the session names among
// them — every probe-state invariant (down to a needs-auth host having no
// children at all) carries over because nothing here is rebuilt.
func (m tuiModel) remoteHostBlock(host string) ([]listItem, map[string]bool) {
	for i, item := range m.remoteItems {
		if item.remoteHost != host || item.remoteSess != "" {
			continue
		}
		block := []listItem{item}
		seen := map[string]bool{}
		for _, child := range m.remoteItems[i+1:] {
			if child.remoteHost != host || child.remoteSess == "" {
				break
			}
			block = append(block, child)
			seen[child.remoteSess] = true
		}
		return block, seen
	}
	return nil, nil
}

func (m tuiModel) loadPreviewCmd() tea.Cmd {
	// The wall draws no preview, so its clock must not pay for one on top of the
	// page it already captures.
	if !m.showPreview || m.mode == modeWall {
		return nil
	}
	item, ok := m.currentItem()
	if !ok || item.target == "" {
		// A header row or a query that matched nothing. Emitting an empty
		// preview clears the last target's content instead of leaving it on
		// screen next to a selection it doesn't belong to; the handler's
		// target gate accepts it because currentTarget() is "" here too.
		return func() tea.Msg { return previewMsg{target: "", scrollTop: true} }
	}
	t := item.target
	previewW, previewH := m.previewWidth(), 0
	if m.height > 0 {
		previewH = m.previewShareHeight()
	}
	opts, theme := m.tmuxOpts, m.theme
	if item.isSuper {
		return m.superPreviewCmd(t, previewW, previewH)
	}
	if item.remoteDirPath != "" {
		// The path lives on the host; the local filesystem has nothing to show.
		info := remotePreviewInfo{
			host:          item.remoteDirHost,
			remoteDirName: item.remoteDirName,
			remoteDirPath: item.remoteDirPath,
		}
		return func() tea.Msg {
			return previewMsg{content: renderRemotePreview(info, opts, theme, previewW, previewH), target: t, scrollTop: true}
		}
	}
	if cp := item.createPath; cp != "" {
		createName := item.createName
		seq := previewGate.request()
		return func() tea.Msg {
			if !previewGate.admit(seq) {
				return nil // a newer request took over while this one waited its turn
			}
			return previewMsg{content: loadNewSessionPreview(createName, cp, opts, theme, previewW, previewH), target: t, scrollTop: true}
		}
	}
	if item.remoteHost != "" {
		info := remotePreviewInfo{
			host:           item.remoteHost,
			sess:           item.remoteSess,
			winIdx:         item.remoteWindowIndex,
			winName:        item.remoteWindowName,
			winID:          item.remoteWindowID,
			winPane:        item.remoteWindowPane,
			mirrorTarget:   item.remoteMirrorTarget,
			note:           item.remoteNote,
			restore:        item.remoteRestore,
			unreachable:    item.remoteUnreachable,
			needsAuth:      item.remoteNeedsAuth,
			inert:          item.remoteInert,
			tailscaleCheck: item.remoteTailscaleCheck,
			tailscaleURL:   item.remoteTailscaleURL,
		}
		if item.remoteSess == "" {
			seen := map[string]bool{}
			for _, it := range m.allItems {
				if it.remoteHost == item.remoteHost && it.remoteSess != "" && !seen[it.remoteSess] {
					seen[it.remoteSess] = true
					info.sessions = append(info.sessions, remoteCachedSession{
						name:        it.remoteSess,
						note:        it.remoteNote,
						unreachable: it.remoteUnreachable,
					})
				}
			}
		}
		return func() tea.Msg {
			return previewMsg{content: renderRemotePreview(info, opts, theme, previewW, previewH), target: t, scrollTop: true}
		}
	}
	// A local session row previews as a window roster card; the plain capture
	// below stays its fallback and every other row's preview. A zero width
	// (before the first WindowSizeMsg) has nothing to lay out.
	cardSess := ""
	if !m.windowMode && !item.isHeader && item.session != "" && item.session == t && previewW > 0 {
		cardSess = t
	}
	seq := previewGate.request()
	return func() tea.Msg {
		if !previewGate.admit(seq) {
			return nil // a newer request took over while this one waited its turn
		}
		if cardSess != "" {
			if card, ok := loadSessionCard(cardSess, opts, theme, previewW, previewH); ok {
				return previewMsg{content: card, target: t, scrollTop: true, rows: strings.Count(card, "\n") + 1}
			}
		}
		// selfCaptureTarget: never capture the picker's own popup pane over
		// the window/session it covers.
		out, err := previewCapture(selfCaptureTarget(t))
		if err != nil {
			return previewMsg{content: "(no preview available)", target: t}
		}
		// Same untrusted content as the wall's captures, through a different path.
		content := stripStringEscapes(strings.TrimRight(string(out), "\n "))
		// Reset background at end of each line to prevent ANSI color bleeding
		// into empty viewport padding cells (e.g. opencode's black input area).
		content = strings.ReplaceAll(content, "\n", "\033[49m\n") + "\033[49m"
		return previewMsg{content: content, target: t}
	}
}

// sameDisplayDifferentHost reports whether two sessions display under the
// same name but live on different hosts (bridgeHost=="" counts as local) —
// the collision that makes "current" ambiguous with a session the user is
// actually trying to reach.
func sameDisplayDifferentHost(nameA, hostA, nameB, hostB string) bool {
	return hostA != hostB && sessionDisplayName(nameA, hostA) == sessionDisplayName(nameB, hostB)
}

// sortSessionsForDisplay orders sessions by activity desc, then name asc, and
// nothing more. Sinking the current session below a same-display-name mirror
// (#551) is sinkCurrentMatchBelowPeer's job and the filtered list's alone: an
// unfiltered list shows every row with its Host column, and reordering it
// would move rows a user navigates by position.
func sortSessionsForDisplay(sessions []sessionData) {
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].activity != sessions[j].activity {
			return sessions[i].activity > sessions[j].activity
		}
		return sessions[i].name < sessions[j].name
	})
}

// --- Item builders ---

// resourcePlaceholder fills the CPU/Mem columns on the first paint, before the
// async resource pass (ps -A) returns. Single-byte so the len()-based column
// padding stays aligned (multibyte glyphs measure wide in bytes, narrow in cells).
const resourcePlaceholder = "-"

// tinyMemMB is the footprint below which a session's memory is background
// noise and renders dimmed rather than in the load colours.
const tinyMemMB = 256

func buildSessionItems(tmuxOpts map[string]string, snap panesSnapshot, agentPanes []agentPaneInfo, theme string, withResources bool, currentSession string) []listItem {
	sessions := snap.sessions()
	agentMap := aggregateAgentBySession(agentPanes)
	mergeAgent(sessions, agentMap)

	for i := range sessions {
		sessions[i].current = sessions[i].name == currentSession
	}

	// Resource collection forks `ps -A`, so it stays off the first-paint path:
	// the initial render passes withResources=false and an immediate async
	// refresh fills real CPU/Mem a beat later.
	var resCh chan map[string]sessionResources
	if withResources {
		resCh = make(chan map[string]sessionResources, 1)
		go func() { resCh <- collectSessionResources(sessions) }()
	}
	// Merged before the rows are built: the walk's agent commands join a
	// session's proc list, and the icon column is built from that list.
	if withResources {
		mergeResources(sessions, <-resCh)
		mergeRemoteResources(sessions)
	}

	thmMauve := roleHex(tmuxOpts, palette.Mauve)
	thmSubtext0 := roleHex(tmuxOpts, palette.Primary)
	thmOverlay1 := roleHex(tmuxOpts, palette.Quiet)
	iHost := envOrMap("PICKER_ICON_HOST", tmuxOpts, "@icon_host", iconHost)
	iProcs := envOrMap("PICKER_ICON_PROCS", tmuxOpts, "@icon_procs", iconProcs)
	iCPU := envOrMap("PICKER_ICON_CPU", tmuxOpts, "@icon_cpu", iconCPU)
	iMem := envOrMap("PICKER_ICON_MEM", tmuxOpts, "@icon_mem", iconMem)

	// Column labels are glyph + word. Each one sets a floor under its column's
	// width below: the columns are otherwise sized by their data alone, and a
	// label wider than its cell would push every later column right in the
	// header only, which is exactly the drift the alignment tests catch.
	lblSess := "Session"
	lblHost := iHost + " Host"
	lblProcs := iProcs + " Procs"
	lblCPU := iCPU + " CPU"
	lblMem := iMem + " Mem"
	lblPath := "Path"
	const lblHosts = "Hosts"

	cMauve := ansiFg(thmMauve)
	cDim := ansiFg(thmSubtext0)
	// cQuiet is dimmer than cDim: idle CPU, tiny memory and the path recede so
	// real load and the agent state stand out.
	cQuiet := ansiFg(thmOverlay1)
	hostColor := hostColorFunc(tmuxOpts)
	rc := newResourceColors(tmuxOpts)
	reset := "\033[0m"
	dim := "\033[2m"

	sortSessionsForDisplay(sessions)

	type row struct {
		sess   *sessionData
		name   string // display name; a mirror drops the host its Host cell already carries
		icons  string
		iconDW int
	}
	rows := make([]row, len(sessions))
	maxName, maxIconDW := 0, 0
	for i := range sessions {
		s := &sessions[i]
		name := sessionDisplayName(s.name, s.bridgeHost)
		if visibleWidth(name) > maxName {
			maxName = visibleWidth(name)
		}
		icons, dw := buildProcIcons(s.procs, maxIconsPicker)
		icons, dw = appendAgentIcon(icons, dw, s.agent, theme, dim, reset)
		icons, dw = appendIssueIDs(icons, dw, s.agent.issues, cDim, reset)
		rows[i] = row{sess: s, name: name, icons: icons, iconDW: dw}
		if dw > maxIconDW {
			maxIconDW = dw
		}
	}
	maxName = max(maxName, visibleWidth(lblSess))
	iconCol := max(maxIconDW+1, max(5, visibleWidth(lblProcs)))
	for i := range rows {
		rows[i].icons = padToWidth(rows[i].icons, rows[i].iconDW, iconCol)
	}
	emptyIcons := strings.Repeat(" ", iconCol)

	// Host column: only remote-bridge mirrors carry @bridge_host, so an
	// all-local list spends no width on it at all.
	hostCol := 0
	for i := range sessions {
		hostCol = max(hostCol, len(sessions[i].bridgeHost))
	}
	if hostCol > 0 {
		hostCol = max(hostCol, visibleWidth(lblHost))
	}
	// color wraps the text only, so the plain variant (color "") stays escape-free.
	hostCell := func(host, color string) string {
		if hostCol == 0 {
			return ""
		}
		tail := strings.Repeat(" ", max(0, hostCol-visibleWidth(host))) + "  "
		if host == "" || color == "" {
			return host + tail
		}
		return color + host + reset + tail
	}

	// Hosts column: only when some session is a project hub, so a list with
	// none reads no cache and renders exactly as before.
	var keys []string
	for i := range sessions {
		if k := sessions[i].project; k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	var views map[string]projectView
	hostsCol := 0
	stripDisplay := make(map[string]string, len(keys))
	stripPlain := make(map[string]string, len(keys))
	if len(keys) > 0 {
		views = loadProjectViews(keys)
		st := stripStyle{local: cMauve, drift: cDim, dim: dim, quiet: cQuiet, live: cMauve, reset: reset, host: hostColor}
		hostsCol = visibleWidth(lblHosts)
		for _, k := range keys {
			stripDisplay[k], stripPlain[k] = views[k].render(st)
			hostsCol = max(hostsCol, visibleWidth(stripPlain[k]))
		}
	}
	hostsCell := func(cell string, w int) string {
		if hostsCol == 0 {
			return ""
		}
		return cell + strings.Repeat(" ", max(0, hostsCol-w)) + "  "
	}

	// Pre-compute CPU and MEM strings separately so the gap and Path align
	cpuStrs := make([]string, len(rows))
	memStrs := make([]string, len(rows))
	maxCPU, maxMem := max(cpuColWidth(), visibleWidth(lblCPU)), visibleWidth(lblMem)
	for i, r := range rows {
		if withResources && !r.sess.resUnknown {
			cpuStrs[i] = formatCPU(r.sess.cpuPct)
			memStrs[i] = formatMem(r.sess.memMB)
		} else {
			cpuStrs[i] = resourcePlaceholder
			memStrs[i] = resourcePlaceholder
		}
		if len(cpuStrs[i]) > maxCPU {
			maxCPU = len(cpuStrs[i])
		}
		if len(memStrs[i]) > maxMem {
			maxMem = len(memStrs[i])
		}
	}

	// Build header row. Each label is sized by display width — a nerd glyph is
	// one cell but four bytes, and len() here would pad every column three
	// cells short.
	//
	// The CPU and Mem labels mirror each other around the gap between them: CPU
	// padded on the left, Mem on the right, so the pair reads as one CPU/Mem
	// unit rather than two labels adrift in their fields. Each field keeps the
	// width the rows give it, so Path stays in place.
	const resGap = "  "
	hdrCPUPad := strings.Repeat(" ", max(0, maxCPU-visibleWidth(lblCPU)))
	hdrMemPad := strings.Repeat(" ", max(0, maxMem-visibleWidth(lblMem)))
	hdrRes := hdrCPUPad + lblCPU + resGap + lblMem + hdrMemPad
	hdrName := lblSess + strings.Repeat(" ", max(0, maxName-visibleWidth(lblSess)))
	hdrDisplay := fmt.Sprintf("%s  %s%s%s  %s  %s",
		cDim+hdrName+reset,
		hostCell(lblHost, cDim),
		hostsCell(cDim+lblHosts+reset, visibleWidth(lblHosts)),
		cDim+padToWidth(lblProcs, visibleWidth(lblProcs), iconCol)+reset,
		cDim+hdrRes+reset,
		cDim+lblPath+reset,
	)
	hdrPlain := fmt.Sprintf("%s  %s%s%s  %s  %s",
		hdrName,
		hostCell(lblHost, ""), hostsCell(lblHosts, visibleWidth(lblHosts)), padToWidth(lblProcs, visibleWidth(lblProcs), iconCol), hdrRes, lblPath,
	)

	home := os.Getenv("HOME")
	items := make([]listItem, 0, len(rows)+1)
	items = append(items, listItem{
		display:        hdrDisplay,
		plain:          hdrPlain,
		isColumnHeader: true,
		nameW:          maxName,
		hostW:          hostCol,
	})
	for i, r := range rows {
		pad := strings.Repeat(" ", max(0, maxName-visibleWidth(r.name)))
		// The Host cell is the one host signal: a mirror's name stays the
		// ordinary session colour.
		icons := r.icons
		if icons == "" {
			icons = emptyIcons
		}
		shortPath := shortenPath(r.sess.path, home, r.sess.bridgeHost != "")
		cpuPad := strings.Repeat(" ", max(0, maxCPU-len(cpuStrs[i])))
		memPad := strings.Repeat(" ", max(0, maxMem-len(memStrs[i])))
		cCPU, cMem := sessionResourceColors(rc, cQuiet, *r.sess, withResources && !r.sess.resUnknown)
		hostsDisplay, hostsPlain, hostsW := "", "", 0
		if r.sess.project != "" {
			hostsDisplay, hostsPlain = stripDisplay[r.sess.project], stripPlain[r.sess.project]
			hostsW = visibleWidth(hostsPlain)
		}
		display := fmt.Sprintf("%s%s  %s%s%s  %s%s%s%s%s  %s",
			cMauve+r.name+reset,
			pad,
			hostCell(r.sess.bridgeHost, hostColor(r.sess.bridgeHost)),
			hostsCell(hostsDisplay, hostsW),
			icons,
			cpuPad,
			cCPU+cpuStrs[i]+reset,
			resGap,
			memPad,
			cMem+memStrs[i]+reset,
			cQuiet+shortPath+reset,
		)
		resPlain := cpuPad + cpuStrs[i] + resGap + memPad + memStrs[i]
		plain := fmt.Sprintf("%s%s  %s%s%s  %s  %s",
			r.name, pad, hostCell(r.sess.bridgeHost, ""), hostsCell(hostsPlain, hostsW),
			stripANSI(icons), resPlain, shortPath,
		)
		// A mirror is searchable by its host, like the Remote rows, even when
		// its name doesn't carry the <host>- prefix.
		search := r.sess.name
		if h := r.sess.bridgeHost; h != "" && !strings.HasPrefix(search, h+"-") {
			search += " " + h
		}
		if r.sess.project != "" {
			for _, c := range views[r.sess.project].chips {
				search += " " + c.host
			}
		}
		items = append(items, listItem{
			target:         r.sess.name,
			display:        display,
			plain:          plain,
			searchText:     search,
			session:        r.sess.name,
			bridgeHost:     r.sess.bridgeHost,
			current:        r.sess.current,
			hasActiveAgent: isActiveState(agentPriority(r.sess.agent)),
			isScratch:      strings.HasPrefix(r.sess.name, "scratch-"),
		})
	}
	return items
}

// sessionResourceColors picks the CPU and Mem cell colours: the load colours
// for real usage, quiet for unmeasured, idle or tiny values.
func sessionResourceColors(rc resourceColors, quiet string, s sessionData, known bool) (cpu, mem string) {
	cpu, mem = quiet, quiet
	if !known {
		return cpu, mem
	}
	if s.cpuPct >= 1 {
		cpu = rc.cpuColor(s.cpuPct, s.cores)
	}
	if s.memMB >= tinyMemMB {
		mem = rc.memColor(s.memMB)
	}
	return cpu, mem
}

// collectZoxideItems builds the "New session" suggestion rows (header + zoxide
// dirs). Runs off the first-paint path so its zoxide query + per-dir stat walk
// never blocks the popup; the result merges in via zoxideMsg.
func collectZoxideItems(tmuxOpts map[string]string) []listItem {
	zoxExclude := parseExcludePatterns(envOrMap("PICKER_ZOXIDE_EXCLUDE", tmuxOpts, "@picker_zoxide_exclude", ""))
	sugs := collectZoxide(collectSessions(), zoxExclude)
	if len(sugs) == 0 {
		return nil
	}

	cBlue := ansiFg(roleHex(tmuxOpts, palette.Blue))
	cDim := ansiFg(roleHex(tmuxOpts, palette.Primary))
	iDir := envOrMap("PICKER_ICON_DIR", tmuxOpts, "@icon_dir", iconDir)
	reset := "\033[0m"
	home := os.Getenv("HOME")

	rule := "── New session " + strings.Repeat("─", 220)
	items := make([]listItem, 0, len(sugs)+1)
	items = append(items, listItem{
		display:        cDim + rule + reset,
		plain:          rule,
		isHeader:       true,
		isZoxideHeader: true,
		headerLabel:    "New session",
		headerIcon:     envOrMap("PICKER_ICON_DIR", tmuxOpts, "@icon_dir", iconDir),
	})
	for _, sg := range sugs {
		shortPath := sg.path
		if home != "" && strings.HasPrefix(shortPath, home) {
			shortPath = "~" + shortPath[len(home):]
		}
		display := fmt.Sprintf("%s %s  %s", cBlue+iDir+reset, sg.name, cDim+shortPath+reset)
		plain := fmt.Sprintf("%s %s  %s", iDir, sg.name, shortPath)
		items = append(items, listItem{
			target:     sg.path,
			createPath: sg.path,
			createName: sg.name,
			display:    display,
			plain:      plain,
			searchText: sg.name + " " + shortPath,
		})
	}
	return items
}

func buildWindowItems(tmuxOpts map[string]string, agentPanes []agentPaneInfo, theme string, width int, stateGrouped bool) []listItem {
	return renderWindowItems(collectWindows(), tmuxOpts, agentPanes, theme, width, stateGrouped)
}

const (
	defaultIdentityCap = 32
	minIdentityCap     = 12
	maxIdentityCap     = 48
	// minOptionalIdentityCap is the identity width at which the optional
	// columns (Path, CPU/Mem, Host) stop being dropped.
	minOptionalIdentityCap = 24
	maxPathCostDW          = 24
	// layoutGaps: tree(2)+marker(1) glyph cells + 3 inter-field gaps + 1 gap
	// before the PR badge = 7.
	layoutGaps = 7
	// listPrefixDW is the "  " / "▶ " renderList puts before every row.
	listPrefixDW = 2
)

// identityCapFor sizes the inline-identity column from the terminal width, so
// wider terminals show longer ticket titles and narrow ones shorten them while
// the icon and PR columns stay pinned. width<=0 (size unknown) uses the default.
func identityCapFor(width, leadDW, iconDW, prDW int) int {
	if width <= 0 {
		return defaultIdentityCap
	}
	identCap := width - leadDW - iconDW - prDW - layoutGaps
	if identCap < minIdentityCap {
		return minIdentityCap
	}
	if identCap > maxIdentityCap {
		return maxIdentityCap
	}
	return identCap
}

// windowGroup is one header's worth of window rows, in render order. key is
// either an owning session name (session-grouped mode) or an agent priority
// state ("" = no agent, state-grouped mode).
type windowGroup struct {
	key     string
	windows []*windowData
}

// groupWindowsBySession buckets windows under their owning session, ordered
// by session activity (busiest first) then name — window mode's default
// grouping, unchanged from before #229.
func groupWindowsBySession(windows []windowData, sessActivity map[string]int64) []windowGroup {
	order := []string{}
	byName := map[string]*windowGroup{}
	for i := range windows {
		w := &windows[i]
		g, ok := byName[w.session]
		if !ok {
			g = &windowGroup{key: w.session}
			byName[w.session] = g
			order = append(order, w.session)
		}
		g.windows = append(g.windows, w)
	}
	groups := make([]windowGroup, 0, len(order))
	for _, name := range order {
		if g := byName[name]; g != nil {
			groups = append(groups, *g)
		}
	}
	sort.Slice(groups, func(i, j int) bool {
		ai, aj := sessActivity[groups[i].key], sessActivity[groups[j].key]
		if ai != aj {
			return ai > aj
		}
		return groups[i].key < groups[j].key
	})
	for i := range groups {
		sort.Slice(groups[i].windows, func(a, b int) bool {
			return groups[i].windows[a].index < groups[i].windows[b].index
		})
	}
	return groups
}

// groupWindowsByState buckets windows by agent priority (agentstate.Order, the
// ordering the shell side's generated claude_priority_state also uses for any
// agent, not only Claude), in agentStateOrder — the same priority the status
// bar and pane pollers use (#229). Windows with no agent state at all collapse
// into one trailing group (key ""), never one group per stateless window.
// Within a group, windows keep session-activity order so the busiest
// session's windows still lead — the same tiebreak groupWindowsBySession uses.
func groupWindowsByState(windows []windowData, sessActivity map[string]int64) []windowGroup {
	byKey := map[string]*windowGroup{}
	for i := range windows {
		w := &windows[i]
		key := agentPriority(w.agent)
		g, ok := byKey[key]
		if !ok {
			g = &windowGroup{key: key}
			byKey[key] = g
		}
		g.windows = append(g.windows, w)
	}
	order := append(append([]string{}, agentStateOrder...), "")
	groups := make([]windowGroup, 0, len(order))
	for _, key := range order {
		if g, ok := byKey[key]; ok {
			groups = append(groups, *g)
		}
	}
	for i := range groups {
		gw := groups[i].windows
		sort.Slice(gw, func(a, b int) bool {
			wa, wb := gw[a], gw[b]
			if sessActivity[wa.session] != sessActivity[wb.session] {
				return sessActivity[wa.session] > sessActivity[wb.session]
			}
			if wa.session != wb.session {
				return wa.session < wb.session
			}
			return wa.index < wb.index
		})
	}
	return groups
}

// renderWindowItems is the pure rendering half of buildWindowItems, split out so
// the enriched row layout can be unit-tested with synthetic windows. width is
// the list width in cells (0 = unknown → default identity cap).
func renderWindowItems(windows []windowData, tmuxOpts map[string]string, agentPanes []agentPaneInfo, theme string, width int, stateGrouped bool) []listItem {
	return renderWindowItemsWith(windows, collectSessionActivity(), tmuxOpts, agentPanes, theme, width, stateGrouped)
}

// renderWindowItemsWith is renderWindowItems with the session-activity map
// already in hand, for the first paint that fetched it in its chained read.
func renderWindowItemsWith(windows []windowData, sessActivity map[string]int64, tmuxOpts map[string]string, agentPanes []agentPaneInfo, theme string, width int, stateGrouped bool) []listItem {
	agentByWin := aggregateAgentByWindow(agentPanes)
	mergeAgentWindows(windows, agentByWin)

	thmMauve := roleHex(tmuxOpts, palette.Mauve)
	thmGreen := roleHex(tmuxOpts, palette.Success)
	thmRed := roleHex(tmuxOpts, palette.Warn)
	thmPeach := roleHex(tmuxOpts, palette.Highlight)
	thmSubtext0 := roleHex(tmuxOpts, palette.Primary)
	thmOverlay1 := roleHex(tmuxOpts, palette.Quiet)
	thmOverlay0 := roleHex(tmuxOpts, palette.Muted)
	iSess := envOrMap("PICKER_ICON_SESSION", tmuxOpts, "@icon_session", iconSession)
	iBranch := envOrMap("PICKER_ICON_BRANCH", tmuxOpts, "@icon_branch", iconBranch)
	iDir := envOrMap("PICKER_ICON_DIR", tmuxOpts, "@icon_dir", iconDir)
	iHost := envOrMap("PICKER_ICON_HOST", tmuxOpts, "@icon_host", iconHost)
	iProcs := envOrMap("PICKER_ICON_PROCS", tmuxOpts, "@icon_procs", iconProcs)
	iCPU := envOrMap("PICKER_ICON_CPU", tmuxOpts, "@icon_cpu", iconCPU)
	iMem := envOrMap("PICKER_ICON_MEM", tmuxOpts, "@icon_mem", iconMem)

	// Column labels are glyph + word; each sets a floor under its column's
	// width so a label wider than its data cannot push later columns right in
	// the header only.
	lblWin := "Window"
	lblHost := iHost + " Host"
	lblProcs := iProcs + " Procs"
	lblCPU := iCPU + " CPU"
	lblMem := iMem + " Mem"
	lblPath := "Path"

	cMauve := ansiFg(thmMauve)
	cGreen := ansiFg(thmGreen)
	cBlue := ansiFg(roleHex(tmuxOpts, palette.Blue))
	cDim := ansiFg(thmSubtext0)
	cFaint := ansiFg(thmOverlay1)
	hostColor := hostColorFunc(tmuxOpts)
	rc := newResourceColors(tmuxOpts)
	home := os.Getenv("HOME")
	cPeach := ansiFg(thmPeach)
	reset := "\033[0m"
	dim := "\033[2m"
	currentWindow := os.Getenv("OG_PICKER_CURRENT_WINDOW")
	prCols := prColors{success: cGreen, failure: ansiFg(thmRed), pending: ansiFg(thmPeach), merged: cMauve, closed: ansiFg(thmOverlay0), required: ansiFg(thmOverlay0), underline: "\033[4m", reset: reset}

	var groups []windowGroup
	if stateGrouped {
		groups = groupWindowsByState(windows, sessActivity)
	} else {
		groups = groupWindowsBySession(windows, sessActivity)
	}

	// Pass A builds every fixed-width piece and the raw identity parts, and
	// tracks the column maxima (lead prefix, icons, PR). The identity cap is
	// then derived from the terminal width, and pass B truncates + aligns.
	// Keyed by "session:index" (not by group) so pass B can look a window's
	// pieces up the same way regardless of which grouping mode built groups.
	type rawIdentity struct {
		kind      int
		id, rest  string
		text      string
		leadGlyph string
	}
	type renderedWin struct {
		win         *windowData
		name        string
		icons       string
		iconDW      int
		leadPlain   string
		leadColored string
		leadDW      int
		ident       rawIdentity
		identSearch string
		prBadge     string
		prPlain     string
		crewName    string
		cpu, mem    string
		path        string
	}
	winRows := make(map[string]renderedWin, len(windows))
	maxLeadDW, maxIconDW, maxPrDW, maxZoomDW := 0, 0, 0, 0
	hostCol, maxPathDW := 0, 0
	dataCPU, dataMem := cpuColWidth(), 0
	for i := range windows {
		w := &windows[i]
		icons, dw := buildProcIcons(w.procs, maxIconsPicker)
		icons, dw = appendAgentIcon(icons, dw, w.agent, theme, dim, reset)
		icons, dw = appendIssueIDs(icons, dw, w.agent.issues, cDim, reset)

		name := probekit.TruncateCells(w.name, 40)

		leadPlain := fmt.Sprintf("%d: ", w.index)
		leadColored := leadPlain
		if w.crewName != "" {
			leadPlain += w.crewName + " "
			crew := w.crewName
			if c := ansiFgTmux(w.crewColor); c != "" {
				crew = c + w.crewName + reset
			}
			leadColored += crew + " "
		}
		leadDW := probekit.IconCellWidth(leadPlain)

		var ri rawIdentity
		var idSearch string
		if w.labelID != "" {
			ri = rawIdentity{kind: 1, id: w.labelID, rest: w.labelRest}
			idSearch = w.labelID + w.labelRest
		} else if w.branch != "" && !branchEchoesName(w.branch, w.name) && w.branch != "main" && w.branch != "master" {
			ri = rawIdentity{kind: 2, text: w.branch, leadGlyph: ""}
			if iBranch != "" {
				ri.leadGlyph = iBranch + " "
			}
			idSearch = w.branch
		} else if w.bridgeName != "" {
			ri = rawIdentity{kind: 0, text: probekit.TruncateCells(w.bridgeName, 40)}
			idSearch = w.bridgeName
		} else {
			ri = rawIdentity{kind: 0, text: name}
			idSearch = name
		}

		prBadge := colorPRBadge(w.prPlain, w.prState, w.prCheck, w.prMergeable, w.prReview, w.prAutoMerge, prCols)
		prPlain := strings.TrimSpace(w.prPlain)
		prDW := probekit.IconCellWidth(prPlain)

		// A mirror's local pane PIDs measure the renderer, so it never shows them.
		cpu, mem := resourcePlaceholder, resourcePlaceholder
		if w.resKnown && !w.bridgeWin {
			cpu, mem = formatCPU(w.cpuPct), formatMem(w.memMB)
		}
		path := shortenPath(w.path, home, w.bridgeWin)
		hostCol = max(hostCol, visibleWidth(w.bridgeHost))
		maxPathDW = max(maxPathDW, probekit.IconCellWidth(path))
		dataCPU = max(dataCPU, visibleWidth(cpu))
		dataMem = max(dataMem, visibleWidth(mem))

		winRows[fmt.Sprintf("%s:%d", w.session, w.index)] = renderedWin{
			win: w, name: name, icons: icons, iconDW: dw,
			leadPlain: leadPlain, leadColored: leadColored, leadDW: leadDW,
			ident: ri, identSearch: idSearch,
			prBadge: prBadge, prPlain: prPlain, crewName: w.crewName,
			cpu: cpu, mem: mem, path: path,
		}
		maxLeadDW = max(maxLeadDW, leadDW)
		maxIconDW = max(maxIconDW, dw)
		maxPrDW = max(maxPrDW, prDW)
		if w.zoomed {
			maxZoomDW = max(maxZoomDW, probekit.IconCellWidth(" 󰁌"))
		}
	}
	if hostCol > 0 {
		hostCol = max(hostCol, visibleWidth(lblHost))
	}

	// Optional columns give way to the identity column, which holds the
	// window's meaning: Path first, then CPU/Mem, then Host, until the identity
	// keeps minOptionalIdentityCap cells or none are left. An unknown width keeps
	// all; a path wider than maxPathCostDW is clipped by the line, not budgeted.
	// The label floors on Procs/CPU/Mem fall back to glyph-only when they would
	// shrink the identity column.
	avail := width
	if width > 0 {
		avail = max(width-listPrefixDW, 1)
	}
	pathCostDW := min(maxPathDW, maxPathCostDW)
	type columnFit struct {
		iconCol, maxCPU, maxMem     int
		showHost, showRes, showPath bool
		identityCap                 int
	}
	fit := func(lp, lc, lm string) columnFit {
		f := columnFit{
			iconCol:  max(maxIconDW+1, 3, visibleWidth(lp)),
			maxCPU:   max(dataCPU, visibleWidth(lc)),
			maxMem:   max(dataMem, visibleWidth(lm)),
			showHost: hostCol > 0, showRes: true, showPath: maxPathDW > 0,
		}
		optionalDW := func() int {
			dw := 0
			if f.showHost {
				dw += 1 + hostCol
			}
			if f.showRes {
				dw += 1 + f.maxCPU + 3 + f.maxMem
			}
			if f.showPath {
				dw += 1 + probekit.IconCellWidth(iDir) + 1 + pathCostDW
			}
			return dw
		}
	drop:
		for width > 0 && identityCapFor(avail, maxLeadDW+maxZoomDW, f.iconCol, maxPrDW+optionalDW()) < minOptionalIdentityCap {
			switch {
			case f.showPath:
				f.showPath = false
			case f.showRes:
				f.showRes = false
			case f.showHost:
				f.showHost = false
			default:
				break drop
			}
		}
		f.identityCap = identityCapFor(avail, maxLeadDW+maxZoomDW, f.iconCol, maxPrDW+optionalDW())
		return f
	}
	optionalCols := func(f columnFit) int {
		n := 0
		if f.showHost {
			n++
		}
		if f.showRes {
			n++
		}
		if f.showPath {
			n++
		}
		return n
	}
	cf := fit(lblProcs, lblCPU, lblMem)
	if width > 0 {
		// The glyph-only layout is narrower, so it can keep an optional column
		// (usually Path) the word layout had to drop to reach the identity
		// floor. Columns kept decide first; identity width only breaks a tie.
		if g := fit(iProcs, iCPU, iMem); optionalCols(g) > optionalCols(cf) ||
			(optionalCols(g) == optionalCols(cf) && g.identityCap > cf.identityCap) {
			cf = g
			lblProcs, lblCPU, lblMem = iProcs, iCPU, iMem
		}
	}
	iconCol, maxCPU, maxMem := cf.iconCol, cf.maxCPU, cf.maxMem
	showHost, showRes, showPath, identityCap := cf.showHost, cf.showRes, cf.showPath, cf.identityCap
	labelCol := maxLeadDW + identityCap + maxZoomDW

	// truncID renders a rawIdentity to (colored, plain) within budget cells.
	truncID := func(ri rawIdentity, budget int) (string, string) {
		switch ri.kind {
		case 1: // issue: id accent + dim title
			id := ri.id
			idW := probekit.IconCellWidth(id)
			rest := ri.rest
			if idW >= budget {
				id = probekit.TruncateCells(id, budget)
				rest = ""
			} else if idW+probekit.IconCellWidth(rest) > budget {
				rest = probekit.TruncateCells(rest, budget-idW)
			}
			plain := id + rest
			colored := cMauve + id + reset
			if rest != "" {
				colored += cDim + rest + reset
			}
			return colored, plain
		case 2: // branch: faint, optional glyph
			br := probekit.TruncateCells(ri.text, max(budget-probekit.IconCellWidth(ri.leadGlyph), 1))
			plain := ri.leadGlyph + br
			return cFaint + plain + reset, plain
		default: // name: plain
			nm := probekit.TruncateCells(ri.text, budget)
			return nm, nm
		}
	}

	hostCell := func(host, color string) string {
		pad := strings.Repeat(" ", max(0, hostCol-visibleWidth(host)))
		if host == "" || color == "" {
			return host + pad
		}
		return color + host + reset + pad
	}

	// The CPU and Mem labels mirror each other around " / " (CPU padded left,
	// Mem right) so the pair reads as one unit and each field keeps the width
	// the rows give it.
	hdrRes := strings.Repeat(" ", max(0, maxCPU-visibleWidth(lblCPU))) + lblCPU + " / " + lblMem + strings.Repeat(" ", max(0, maxMem-visibleWidth(lblMem)))
	hdrDisplay := "     " + cDim + padToWidth(lblWin, visibleWidth(lblWin), labelCol) + reset + " " + cDim + padToWidth(lblProcs, visibleWidth(lblProcs), iconCol) + reset
	hdrPlain := "     " + padToWidth(lblWin, visibleWidth(lblWin), labelCol) + " " + padToWidth(lblProcs, visibleWidth(lblProcs), iconCol)
	if showHost {
		hdrDisplay += " " + hostCell(lblHost, cDim)
		hdrPlain += " " + hostCell(lblHost, "")
	}
	if showRes {
		hdrDisplay += " " + cDim + hdrRes + reset
		hdrPlain += " " + hdrRes
	}
	if showPath {
		prPad := ""
		if maxPrDW > 0 {
			prPad = " " + strings.Repeat(" ", maxPrDW)
		}
		hdrDisplay += prPad + " " + cDim + iDir + " " + lblPath + reset
		hdrPlain += prPad + " " + iDir + " " + lblPath
	}
	items := []listItem{{display: hdrDisplay, plain: hdrPlain, isColumnHeader: true}}

	agentBySession := aggregateAgentBySession(agentPanes)
	for _, g := range groups {
		headerSearch := g.key
		var headerDisplay, headerPlain, headerSession string
		var headerHasAgent bool
		if stateGrouped {
			headerDisplay, headerPlain = stateGroupHeader(g.key, theme, cFaint)
			headerHasAgent = isActiveState(g.key)
		} else {
			sessHasAgent := false
			for _, w := range g.windows {
				key := fmt.Sprintf("%s:%d", w.session, w.index)
				if cc, ok := agentByWin[key]; ok && isActiveState(agentPriority(*cc)) {
					sessHasAgent = true
					break
				}
			}
			// A mirror session is named "<host>-<name>"; its windows carry the host.
			host := g.windows[0].bridgeHost
			icons := ""
			if cc, ok := agentBySession[g.key]; ok {
				icons, _ = appendAgentIcon("", 0, *cc, theme, dim, reset)
			}
			name := sessionDisplayName(g.key, host)
			count := fmt.Sprintf("%d win", len(g.windows))
			headerDisplay = fmt.Sprintf("%s %s  %s%s", cMauve+iSess+reset, cMauve+name+reset, icons, cDim+count+reset)
			headerPlain = fmt.Sprintf("%s %s  %s%s", iSess, name, stripANSI(icons), count)
			headerSession = g.key
			headerHasAgent = sessHasAgent
			if host != "" && !strings.HasPrefix(g.key, host+"-") {
				headerSearch += " " + host
			}
		}
		items = append(items, listItem{
			target:         g.key,
			display:        headerDisplay,
			plain:          headerPlain,
			searchText:     headerSearch,
			isHeader:       true,
			session:        headerSession,
			groupKey:       g.key,
			hasActiveAgent: headerHasAgent,
		})

		multiWin := len(g.windows) > 1
		for wi, w := range g.windows {
			r := winRows[fmt.Sprintf("%s:%d", w.session, w.index)]

			isCurrent := currentWindow != "" && w.id == currentWindow
			activeMarker := " "
			if isCurrent {
				activeMarker = cPeach + "●" + reset
			} else if w.active && multiWin {
				activeMarker = cGreen + "▸" + reset
			}

			icons := r.icons
			if icons == "" {
				icons = strings.Repeat(" ", iconCol)
			} else {
				icons = padToWidth(icons, r.iconDW, iconCol)
			}

			tree := "├─"
			if wi == len(g.windows)-1 {
				tree = "╰─"
			}

			identCap := identityCap
			prefixColored, prefixPlain := "", ""
			if stateGrouped {
				prefixColored, prefixPlain, identCap = foldSessionPrefix(w.session, cDim, reset, identityCap)
			}
			idColored, idPlain := truncID(r.ident, identCap)
			idColored = prefixColored + idColored
			idPlain = prefixPlain + idPlain

			zoom := ""
			if w.zoomed {
				zoom = " 󰁌"
			}
			lead := padToWidth(r.leadColored, r.leadDW, maxLeadDW)
			leadPlainPadded := padToWidth(r.leadPlain, r.leadDW, maxLeadDW)
			labelColored := lead + idColored + zoom
			labelPlain := leadPlainPadded + idPlain + zoom
			labelColored = padToWidth(labelColored, probekit.IconCellWidth(labelPlain), labelCol)
			labelPlain = padToWidth(labelPlain, probekit.IconCellWidth(labelPlain), labelCol)

			display := fmt.Sprintf("%s %s %s %s",
				cDim+tree+reset, activeMarker, labelColored, icons)
			plain := fmt.Sprintf("%s %s %s %s",
				tree, strings.TrimSpace(stripANSI(activeMarker)), labelPlain, stripANSI(icons))
			if showHost {
				display += " " + hostCell(w.bridgeHost, hostColor(w.bridgeHost))
				plain += " " + hostCell(w.bridgeHost, "")
			}
			if showRes {
				cpuPad := strings.Repeat(" ", max(0, maxCPU-visibleWidth(r.cpu)))
				memPad := strings.Repeat(" ", max(0, maxMem-visibleWidth(r.mem)))
				display += " " + cpuPad + rc.cpuColor(w.cpuPct, 0) + r.cpu + reset + cDim + " / " + reset + memPad + rc.memColor(w.memMB) + r.mem + reset
				plain += " " + cpuPad + r.cpu + " / " + memPad + r.mem
			}
			if maxPrDW > 0 {
				display += " " + padToWidth(r.prBadge, probekit.IconCellWidth(r.prPlain), maxPrDW)
				plain += " " + padToWidth(r.prPlain, probekit.IconCellWidth(r.prPlain), maxPrDW)
			}
			if showPath && r.path != "" {
				display += " " + cBlue + iDir + reset + " " + cDim + r.path + reset
				plain += " " + iDir + " " + r.path
			}
			display = strings.TrimRight(display, " ")
			plain = strings.TrimRight(plain, " ")

			search := w.session + " " + r.name
			if r.identSearch != "" {
				search += " " + r.identSearch
			}
			if r.prPlain != "" {
				search += " " + r.prPlain
			}
			if r.crewName != "" {
				search += " " + r.crewName
			}
			if h := w.bridgeHost; h != "" && !strings.HasPrefix(w.session, h+"-") {
				search += " " + h
			}
			items = append(items, listItem{
				target:         fmt.Sprintf("%s:%d", w.session, w.index),
				display:        display,
				plain:          plain,
				searchText:     search,
				session:        w.session,
				current:        isCurrent,
				groupKey:       g.key,
				bridgeHost:     w.bridgeHost,
				bridgePane:     w.bridgePane,
				bridgeSock:     w.bridgeSock,
				hasActiveAgent: isActiveState(agentPriority(w.agent)),
				isScratch:      strings.HasPrefix(w.session, "scratch-"),
			})
		}
	}
	return items
}

// sessionFoldFrac caps how much of the identity budget a state-grouped row's
// session-name prefix may take: at most identityCap/sessionFoldFrac, so the
// row's own identity (branch/issue/name) keeps the majority of the column.
const sessionFoldFrac = 3

// foldSessionPrefix renders the owning session as a dim prefix for
// state-grouped rows (#229) — they have no session header to carry it. It
// reserves at most identityCap/sessionFoldFrac cells for the session name,
// carved OUT of identityCap (never added to it), and returns the cap left
// over for the row's own identity.
func foldSessionPrefix(session, cDim, reset string, identityCap int) (prefix, plain string, remainingCap int) {
	const sep = " / "
	sessCap := max(identityCap/sessionFoldFrac, 1)
	name := probekit.TruncateCells(session, sessCap)
	plain = name + sep
	prefix = cDim + name + reset + sep
	remainingCap = max(identityCap-probekit.IconCellWidth(plain), 1)
	return prefix, plain, remainingCap
}

// stateGroupHeader renders a state-grouped mode header for an agent priority
// state key ("" = the trailing no-agent group), using the same icon/color a
// window row in that state gets (claudeStateIcon, claudeColors — one state
// dot shared across agents, not a per-agent glyph) so the header reads as the
// same state at a glance. cNoAgent colors the trailing group, which has no
// entry in claudeColors.
func stateGroupHeader(key, theme, cNoAgent string) (display, plain string) {
	label := agentStateLabel[key]
	icon := claudeStateIcon(key)
	color := cNoAgent
	if hex, ok := claudeColors[theme][key]; ok {
		color = ansiFg(hex)
	}
	reset := "\033[0m"
	if icon == "" {
		return color + label + reset, label
	}
	return color + icon + " " + label + reset, icon + " " + label
}

// --- Utilities ---

// isActiveState reports whether an agent priority state is worth highlighting.
func isActiveState(state string) bool {
	return state != "" && state != "idle"
}

// stripANSI removes ANSI escape sequences from s.
func stripANSI(s string) string {
	var out strings.Builder
	i := 0
	for i < len(s) {
		if s[i] == '\033' && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) && s[i] != 'm' {
				i++
			}
			i++ // skip 'm'
		} else {
			out.WriteByte(s[i])
			i++
		}
	}
	return out.String()
}

// applyPreviewXOffset shifts preview content horizontally by previewXOffset visible cells,
// then truncates each line to the preview width to prevent wrapping changes.
func (m *tuiModel) applyPreviewXOffset() {
	if m.previewRaw == "" {
		return
	}
	if m.previewXOffset == 0 {
		m.preview.SetContent(m.previewRaw)
		return
	}
	pw := m.previewWidth()
	lines := strings.Split(m.previewRaw, "\n")
	shifted := make([]string, len(lines))
	for i, line := range lines {
		shifted[i] = truncateVisibleWidth(shiftLineLeft(line, m.previewXOffset), pw)
	}
	m.preview.SetContent(strings.Join(shifted, "\n"))
}

// shiftLineLeft drops the first n visible cells from a line, preserving ANSI escapes.
func shiftLineLeft(line string, n int) string {
	runes := []rune(line)
	var out strings.Builder
	skipped := 0
	i := 0
	// First pass: skip n visible cells, keeping ANSI escapes (preserves color state)
	for i < len(runes) && skipped < n {
		if runes[i] == '\033' && i+1 < len(runes) && runes[i+1] == '[' {
			// ANSI escape — emit it but don't count as visible
			j := i + 2
			for j < len(runes) && runes[j] != 'm' {
				j++
			}
			if j < len(runes) {
				j++ // skip 'm'
			}
			for _, r := range runes[i:j] {
				out.WriteRune(r)
			}
			i = j
		} else {
			skipped += probekit.RuneCellWidth(runes[i])
			i++
		}
	}
	// Remainder
	for _, r := range runes[i:] {
		out.WriteRune(r)
	}
	return out.String()
}

// truncateVisibleWidth truncates a line to maxCells visible cells, preserving ANSI escapes.
func truncateVisibleWidth(line string, maxCells int) string {
	runes := []rune(line)
	var out strings.Builder
	cells := 0
	for i := 0; i < len(runes); i++ {
		if runes[i] == '\033' && i+1 < len(runes) && runes[i+1] == '[' {
			// ANSI escape — always emit, zero visible width
			j := i + 2
			for j < len(runes) && runes[j] != 'm' {
				j++
			}
			if j < len(runes) {
				j++
			}
			for _, r := range runes[i:j] {
				out.WriteRune(r)
			}
			i = j - 1
			continue
		}
		w := probekit.RuneCellWidth(runes[i])
		if cells+w > maxCells {
			break
		}
		out.WriteRune(runes[i])
		cells += w
	}
	out.WriteString("\033[0m")
	return out.String()
}

// fitVisibleWidth truncates or pads a line to exactly targetCells visible cells,
// using probekit.RuneCellWidth which handles nerd font PUA correctly (go-runewidth reports 0).
func fitVisibleWidth(line string, targetCells int) string {
	truncated := truncateVisibleWidth(line, targetCells)
	cells := visibleWidth(truncated)
	if cells < targetCells {
		return truncated + strings.Repeat(" ", targetCells-cells)
	}
	return truncated
}

// visibleWidth returns the display width of a string, skipping ANSI escapes.
func visibleWidth(s string) int {
	runes := []rune(s)
	cells := 0
	for i := 0; i < len(runes); i++ {
		if runes[i] == '\033' && i+1 < len(runes) && runes[i+1] == '[' {
			j := i + 2
			for j < len(runes) && runes[j] != 'm' {
				j++
			}
			if j < len(runes) {
				j++
			}
			i = j - 1
			continue
		}
		cells += probekit.RuneCellWidth(runes[i])
	}
	return cells
}

// ---------------------------------------------------------------------------
// Fuzzy scoring (fzf-style)
//
// Two-pass alignment: forward scan finds the end of the first valid match,
// backward scan from that end finds a tighter start. Scoring uses fzf's
// constants: boundary/consecutive bonuses, gap penalties, first-char multiplier.
// ---------------------------------------------------------------------------

// Scoring constants (matching fzf).
const (
	fzfScoreMatch        = 16
	fzfScoreGapStart     = -3
	fzfScoreGapExtension = -1

	fzfBonusConsecutive         = 4  // -(scoreGapStart + scoreGapExtension)
	fzfBonusBoundary            = 8  // scoreMatch / 2
	fzfBonusBoundaryWhite       = 10 // boundary + 2
	fzfBonusBoundaryDelimiter   = 9  // boundary + 1
	fzfBonusNonWord             = 8
	fzfBonusCamelCase           = 7 // boundary + scoreGapExtension
	fzfBonusFirstCharMultiplier = 2
)

type charClass int8

const (
	charWhite charClass = iota
	charDelimiter
	charNonWord
	charLower
	charUpper
	charNumber
)

func classOf(c byte) charClass {
	switch {
	case c == ' ' || c == '\t' || c == '\n' || c == '\r':
		return charWhite
	case c == '/' || c == ',' || c == ';' || c == ':':
		return charDelimiter
	case c >= 'a' && c <= 'z':
		return charLower
	case c >= 'A' && c <= 'Z':
		return charUpper
	case c >= '0' && c <= '9':
		return charNumber
	default:
		return charNonWord // covers '-', '_', '.', etc.
	}
}

func charBonus(prev, curr charClass) int {
	if curr >= charLower { // letter or digit
		switch prev {
		case charWhite:
			return fzfBonusBoundaryWhite
		case charDelimiter:
			return fzfBonusBoundaryDelimiter
		case charNonWord:
			return fzfBonusBoundary
		case charLower, charUpper, charNumber:
		}
	}
	if prev == charLower && curr == charUpper {
		return fzfBonusCamelCase
	}
	if prev != charNumber && curr == charNumber {
		return fzfBonusCamelCase
	}
	if curr <= charNonWord {
		return fzfBonusNonWord
	}
	return 0
}

// fuzzyScore returns a relevance score (>=0) if all characters in pattern
// appear in text in order, or -1 if there is no match.
func fuzzyScore(text, pattern string) int {
	if len(pattern) == 0 {
		return 0
	}

	// Forward pass: verify match exists, find end position.
	pi := 0
	endIdx := 0
	for i := 0; i < len(text) && pi < len(pattern); i++ {
		if text[i] == pattern[pi] {
			endIdx = i
			pi++
		}
	}
	if pi < len(pattern) {
		return -1
	}

	// Backward pass: from endIdx, find a tighter alignment.
	pos := make([]int, len(pattern))
	pi = len(pattern) - 1
	for i := endIdx; i >= 0 && pi >= 0; i-- {
		if text[i] == pattern[pi] {
			pos[pi] = i
			pi--
		}
	}

	// Score the alignment.
	score := 0
	prevBonus := 0
	consecutive := 0

	for k, idx := range pos {
		var prev charClass
		if idx == 0 {
			prev = charWhite // start of string acts as whitespace boundary
		} else {
			prev = classOf(text[idx-1])
		}
		b := charBonus(prev, classOf(text[idx]))

		score += fzfScoreMatch

		// Consecutive bonus propagation: carry forward the better of the
		// ongoing-run bonus and the fixed consecutive bonus.
		if k > 0 && pos[k]-pos[k-1] == 1 {
			consecutive++
			cb := max(fzfBonusConsecutive, prevBonus)
			if b >= fzfBonusBoundary {
				cb = max(cb, b)
			}
			b = cb
		} else if k > 0 {
			gap := pos[k] - pos[k-1] - 1
			score += fzfScoreGapStart + fzfScoreGapExtension*(gap-1)
			consecutive = 0
		}

		if k == 0 {
			score += b * fzfBonusFirstCharMultiplier
		} else {
			score += b
		}
		prevBonus = b
	}

	return score
}

// dumpFirstFrame is the hidden headless mode behind --dump-first-frame: the
// same data collection and model build as --tui, then the first list frame as
// plain text at OG_PICKER_DUMP_SIZE (WxH, default 120x40). It runs no
// tea.Cmd, so the frame is what paints before any async data lands.
func dumpFirstFrame(w io.Writer, windowMode, agentOnly, wall bool) error {
	width, height := 120, 40
	if v := os.Getenv("OG_PICKER_DUMP_SIZE"); v != "" {
		if _, err := fmt.Sscanf(v, "%dx%d", &width, &height); err != nil {
			return fmt.Errorf("OG_PICKER_DUMP_SIZE must be WxH: %w", err)
		}
	}
	m := initialModel(windowMode, agentOnly, wall, "")
	next, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	_, err := fmt.Fprintln(w, stripANSI(next.(tuiModel).View().Content))
	return err
}

// programOptions are the bubbletea options the pickers run with.
func programOptions() []tea.ProgramOption {
	return append([]tea.ProgramOption{
		// The renderer flushes on a frame ticker, so the first list frame paints
		// at the next tick after it is drawn: 60fps averages ~8ms of waiting,
		// 120fps (the cap) half that.
		tea.WithFPS(120),
		// lipgloss.Writer detected the profile at package init, forking `tmux
		// info` for it. Handing it over stops Run from forking a second one
		// before it paints anything; both detect from os.Stdout and os.Environ.
		tea.WithColorProfile(lipgloss.Writer.Profile),
	}, trace.programOptions()...)
}

// previewCapture reads a pane's screen for the preview; a test seam.
var previewCapture = func(target string) ([]byte, error) {
	return exec.Command("tmux", "capture-pane", "-t", target, "-p", "-e").Output() //nolint:gosec // G204: fixed binary, argv passed without a shell
}

// previewMinGap is the least time between two preview captures starting.
// A held j/k moves the cursor faster than a capture (a fork queued behind the
// tmux server) completes, and every row it passes over would otherwise fork one.
const previewMinGap = 40 * time.Millisecond

// previewThrottle spaces preview captures: the first request after a quiet
// spell runs at once, so a single cursor move previews as fast as ever, and
// requests arriving inside the gap wait it out, with only the newest of them
// still running when it ends. The last row of a fast scroll is therefore
// always previewed, at most previewMinGap late.
type previewThrottle struct {
	mu      sync.Mutex
	latest  uint64
	lastRun time.Time
}

var previewGate = &previewThrottle{}

// request registers a capture and returns its ticket. It is called from Update,
// so tickets are ordered by the key presses that asked for them.
func (g *previewThrottle) request() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.latest++
	return g.latest
}

// admit blocks until the gap since the last capture has passed and reports
// whether the ticket is still the newest; only then may the capture run.
func (g *previewThrottle) admit(ticket uint64) bool {
	for {
		g.mu.Lock()
		if g.latest != ticket {
			g.mu.Unlock()
			return false
		}
		wait := previewMinGap - time.Since(g.lastRun)
		if wait <= 0 {
			g.lastRun = time.Now()
			g.mu.Unlock()
			return true
		}
		g.mu.Unlock()
		time.Sleep(wait)
	}
}

// shortenPath abbreviates a home directory to "~". A remote path cannot be
// checked against the local $HOME, and the daemon does not ship the remote
// one, so it relies on the portable /home/<u>, /Users/<u> and /root layout.
func shortenPath(path, home string, remote bool) string {
	if remote {
		for _, root := range []string{"/home/", "/Users/"} {
			rest, ok := strings.CutPrefix(path, root)
			if !ok || rest == "" || rest[0] == '/' {
				continue
			}
			if _, tail, found := strings.Cut(rest, "/"); found {
				return "~/" + tail
			}
			return "~"
		}
		if path == "/root" {
			return "~"
		}
		if tail, ok := strings.CutPrefix(path, "/root/"); ok {
			return "~/" + tail
		}
		return path
	}
	if home != "" && (path == home || strings.HasPrefix(path, home+"/")) {
		return "~" + path[len(home):]
	}
	return path
}
