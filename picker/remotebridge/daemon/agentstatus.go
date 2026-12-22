package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/tmux-og/controlmode"
	"github.com/noamsto/tmux-og/picker/claudestatus"
	"github.com/noamsto/tmux-og/picker/proctree"
)

// agentStatusPollInterval is the floor between two polls while this shipper is
// unsubscribed: rt reads the stream, so only the main loop may poll. An agent
// that changes state redraws its pane first, which is what wakes that loop on a
// busy bridge; mainLoopTickInterval backs it, so a state that changed without a
// redraw is picked up within that ceiling rather than never.
const agentStatusPollInterval = time.Second

// agentStatusBackstopInterval is that floor once %subscription-changed carries
// the state, where a stamp is reported as it is made. See pollFloor.
const agentStatusBackstopInterval = 30 * time.Second

// agentStatusFormat reads each remote pane's foreground command, whatever
// claude-status-update stamped on it, whatever agent-detect's
// statefile.Writer stamped for a screen-scraped agent (pi, codex, cursor —
// #635), and the dispatcher's per-pane role badge. @claude_status is
// "<state> <epoch> <unseen>"; @agent_screen is "<state> <epoch> [name=count
// ...]", a separate option so the two sources stay distinguishable once they
// cross the bridge. Both are drawn from fixed, non-free-form vocabularies, as
// is the crew trio — agent-writable, per GRID_PROTOCOL, and pipe-stripped on
// the REMOTE the way windowLabelFormat's free-form fields are — so they all
// sit ahead of the free-form task, which goes last so a '|' inside it lands
// in the final field instead of shifting the row. @claude_img_src (aeye's
// carousel key) is reduced to a presence bit here so its value never crosses.
// @og_pane_agent is the remote resource poller's per-pane process-tree agent
// (#956) — the same walk @og_session_res uses. It is pipe-stripped on the
// REMOTE like the crew trio, because it is an option a socket holder can set
// even though the poller only ever writes a manifest command name.
// @og_sidebar is the remote tmux-sidebar's view stamp; only the exact words
// dash and images survive parsing, and it is pipe-stripped on the remote like
// the crew trio so it cannot shift the row.
// @og_tool_float is reduced to a presence bit at the source: only the exact
// value 1 marks a tool float, and nothing else about it crosses.
//
// A pane that is itself a mirror (@bridge_pane) runs a renderer and no agent,
// so its command and state come from the @bridge_* copies that host's shipper
// stamped.
//
// Unquoted: it is both a -F argument and a subscription format, and only the
// call site knows which quoting each needs.
const agentStatusFormat = "#{pane_id}|#{?#{@bridge_proc},#{s/[|]/ /:@bridge_proc},#{pane_current_command}}|" +
	"#{?#{@bridge_pane},#{@bridge_claude_status},#{@claude_status}}|#{?#{@bridge_pane},#{@bridge_agent_screen},#{@agent_screen}}|#{@claude_issues}|" +
	"#{s/[|]/ /:@crew_role}|#{s/[|]/ /:@crew_state}|#{s/[|]/ /:@crew_role_color}|#{?@claude_img_src,1,}|#{s/[|]/ /:@og_pane_agent}|#{s/[|]/ /:@og_sidebar}|#{?#{==:#{@og_tool_float},1},1,}|#{@claude_task}"

// agentStatusFields is agentStatusFormat's field count, shared with the test
// fixture so the parser and the fixture cannot drift apart.
const agentStatusFields = 13

const (
	crewRoleMaxRunes  = 24
	crewStateMaxRunes = 16
	// crewColorRe's own bare-word alternative is unbounded; every tmux colour
	// name fits here, as do "colour255" and a hex triplet.
	crewColorMaxRunes = 16
	// agentNameMaxRunes bounds the remote tree agent before it can become a
	// @bridge_proc value; every manifest command is far shorter.
	agentNameMaxRunes = 32
)

// crewWordRe shapes both the role and its state. Stricter than it looks: these
// are the first carried values interpolated into a format the LOCAL tmux
// RENDERS, and cleanLabelValue's contract stops at '#[...]' markup — '#{...}'
// and '#(...)' survive it, so a role of "#(cmd)" on a border would run cmd
// here. The character class settles that outright, rather than an escape pass a
// later consumer could forget to apply.
var crewWordRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// agentNameRe shapes the remote tree-agent name before it is stamped as
// @bridge_proc: the poller writes a manifest command (procName output), but the
// value crosses ssh and an option a socket holder can set, so it is validated
// before it reaches a local format. procName's makeWrapper unwrap keeps
// `.foo-wrapped` a valid spelling, and the class excludes '#', '|' and spaces
// by construction.
var agentNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// screenFlagsRe is the shape of agent-detect's "name=count" token list.
var screenFlagsRe = regexp.MustCompile(`^[A-Za-z0-9_-]+=[0-9]+( [A-Za-z0-9_-]+=[0-9]+)*$`)

// serverPIDRe is the shape the shell reader of a panes/ or screen/ file's
// server= field requires; anything else would be written into the file as-is.
var serverPIDRe = regexp.MustCompile(`^[0-9]+$`)

// paneStatus is one remote pane's foreground command and, when an agent runs
// there, the state either the hook writer or the screen scraper stamped.
type paneStatus struct {
	pane string // remote pane id, with %
	proc string // remote foreground command; the local pane only ever runs a renderer
	// treeAgent is the agent the remote resource poller found anywhere in this
	// pane's process tree, "" when it found none (#956). A wrapper script that
	// keeps bash foreground runs the agent as a child, which proc alone cannot
	// see; @bridge_proc resolves to this when proc is not itself an agent.
	treeAgent string
	state     string // "" when no hook-driven agent reported
	ts        int64  // epoch on the REMOTE's clock
	unseen    bool
	issues    string
	task      string
	// The dispatcher's pane decorations, "" on any pane it never decorated.
	crewRole  string
	crewState string
	crewColor string
	imgSrc    bool // an aeye carousel viewer runs on the remote pane
	// sidebarView is the view the remote tmux-sidebar shows in this pane, "dash"
	// or "images", "" for anything else.
	sidebarView string
	// toolFloat is the remote's @og_tool_float marker: this pane is a tool float,
	// so the local renderer pane must keep focus on Ctrl-hjkl.
	toolFloat bool

	// screenState/screenTS/screenFlags mirror agent-detect's screen/<pane_id>
	// file for a non-Claude agent (#635). screenFlags holds the raw
	// "name=count" tokens verbatim (not a map) so paneStatus stays comparable
	// with == for stamp's unchanged-row check.
	screenState string
	screenTS    int64
	screenFlags string

	// shippedStatus and shippedScreen are the two states above in @claude_status
	// and @agent_screen form on this host's clock, for a host that mirrors this
	// one. Filled by stamp.
	shippedStatus string
	shippedScreen string
}

// parseAgentStatus turns an agentStatusFormat reply body into one row per
// remote pane. Rows without an agent are kept — their command still drives the
// mirror window's icons.
func parseAgentStatus(body string) []paneStatus {
	var out []paneStatus
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimRight(line, "\r")
		// Trailing empty fields may or may not survive the trip, so read them
		// positionally rather than demanding the full width.
		fields := strings.SplitN(line, "|", agentStatusFields)
		at := func(i int) string {
			if i < len(fields) {
				return fields[i]
			}
			return ""
		}
		if len(fields) < 2 || fields[0] == "" {
			continue
		}
		row := paneStatus{
			pane:   fields[0],
			proc:   fields[1],
			issues: at(4),
			// Identity fields, dropped whole rather than truncated: a cut role
			// names a different role and a cut colour is not a colour.
			crewRole:  matching(cleanLabelValueExact(at(5), crewRoleMaxRunes), crewWordRe),
			crewState: matching(cleanLabelValueExact(at(6), crewStateMaxRunes), crewWordRe),
			crewColor: matching(cleanLabelValueExact(at(7), crewColorMaxRunes), crewColorRe),
			imgSrc:    at(8) == "1",
			treeAgent: matching(cleanLabelValueExact(at(9), agentNameMaxRunes), agentNameRe),
			task:      at(12),
		}
		if v := at(10); v == "dash" || v == "images" {
			row.sidebarView = v
		}
		row.toolFloat = at(11) == "1"
		row.readStatus(at(2))
		row.readScreen(at(3))
		out = append(out, row)
	}
	return out
}

// readStatus parses the "<state> <epoch> <unseen>" triple, leaving state empty
// when the pane carries no usable stamp.
func (r *paneStatus) readStatus(v string) {
	st := strings.Fields(v)
	if len(st) < 2 {
		return
	}
	ts, err := strconv.ParseInt(st[1], 10, 64)
	if err != nil {
		return
	}
	r.state, r.ts = st[0], ts
	r.unseen = len(st) > 2 && st[2] == "1"
}

// readScreen parses the "<state> <epoch> [name=count ...]" form
// statefile.stampValue writes to @agent_screen, leaving screenState empty
// when the pane carries no usable stamp. The flag tokens are kept verbatim
// (already sorted by the writer) rather than parsed into a map, so paneStatus
// stays a comparable struct.
func (r *paneStatus) readScreen(v string) {
	st := strings.Fields(v)
	if len(st) < 2 {
		return
	}
	ts, err := strconv.ParseInt(st[1], 10, 64)
	if err != nil {
		return
	}
	r.screenState, r.screenTS = st[0], ts
	r.screenFlags = strings.Join(st[2:], " ")
}

// agentShipper writes the remote's agent state into the local claude-status
// tree under the LOCAL pane ids, which is what every local consumer — window
// icons, the session tint, the status aggregate, the pickers — reads.
type agentShipper struct {
	dir       string                // claude-status root
	sess      string                // local mirror session, recorded in each pane file
	skew      int64                 // localNow - remoteNow, so a remote stamp lands on our clock
	written   map[string]paneStatus // local pane id (no %) -> the row last written for it
	lastPoll  time.Time
	lastApply time.Time // last time queued rows were applied; bounds the burst wait
	lastGen   uint64    // registry generation the last backstop read was made against

	localPID string // the LOCAL tmux server's own #{pid}, once resolved

	// subscribed is set per connection by Run once the remote has accepted the
	// subscription; false leaves this shipper polling.
	subscribed bool
	// pending holds the rows notifications carried, keyed by remote pane id so a
	// burst collapses to one row per pane, and applied by flush rather than by
	// the dispatch that queued them.
	pending map[string]paneStatus

	// unsynced marks pane ids whose row was recorded in written while the dir
	// was untrusted, so their files were never written; they bypass the
	// unchanged-row skip until a trusted pass writes them. Lazily initialised.
	unsynced map[string]bool

	// wasWritten marks pane ids this shipper has written a carried value on,
	// and survives forget(): park's clear() drops every row while the mirror
	// pane stays alive, and a pane re-seen carrying nothing must still unset an
	// option the remote cleared (#895). Lazily initialised.
	wasWritten map[string]bool

	// unmapped holds rows whose remote pane had no local mapping when stamped,
	// keyed by remote pane id. A float's renderer pane can land after the
	// notification that carried its marker, and the value never changes again, so
	// flush retries these for unmappedRetryWindow. firstUnmapped is when each was
	// first seen unmapped, which bounds that retry. expired holds remote pane ids
	// whose window ran out, so a later poll or notification for the same still
	// unmapped pane does not start a fresh window; a mapping, or a row that is no
	// longer a tool float, clears the entry. Only tool-float rows are retried.
	// Lazily initialised.
	unmapped      map[string]paneStatus
	firstUnmapped map[string]time.Time
	expired       map[string]bool
}

const (
	// unmappedRetryWindow bounds how long a row with no local pane is retried
	// before it is left to the next backstop read.
	unmappedRetryWindow = 2 * time.Second
	// unmappedRetryInterval floors the gap between two retries, so an idle loop
	// does not fork LocalPanes on every wakeup.
	unmappedRetryInterval = 250 * time.Millisecond
)

// queue records the row a %subscription-changed line carried. Pure: it is
// called from dispatch, which may itself be running inside a reply reader's
// drain, so it must not read the remote or fork tmux.
func (a *agentShipper) queue(value string) {
	for _, r := range parseAgentStatus(value) {
		a.pending[r.pane] = r
	}
}

// flush stamps whatever the notifications queued, then re-reads the remote if a
// backstop read is due. Main loop only: rt is not safe to share.
//
// Only the backstop half holds the whole remote pane set, so only it may reap —
// see apply.
func (a *agentShipper) flush(cfg Config, rt roundTrip, gen uint64, drained bool) {
	a.requeueUnmapped()
	if queuedApplyDue(len(a.pending), drained, a.lastApply) {
		rows := make([]paneStatus, 0, len(a.pending))
		for _, r := range a.pending {
			rows = append(rows, r)
		}
		clear(a.pending)
		a.lastApply = time.Now()
		a.stamp(cfg, rows)
	}
	if !due(a.lastPoll, pollFloor(a.subscribed, agentStatusPollInterval, agentStatusBackstopInterval), gen, a.lastGen) {
		return
	}
	a.lastPoll, a.lastGen = time.Now(), gen
	l, ok := one(rt, fmt.Sprintf("list-panes -s -t %s -F %s", tmuxQuote(cfg.RemoteSession), tmuxQuote(ctlSafe(agentStatusFormat))))
	if !ok || l.Kind == controlmode.Error {
		return
	}
	a.apply(cfg, parseAgentStatus(string(l.Data)))
}

// requeueUnmapped moves rows still waiting for a local pane back into pending,
// never over a newer queued row, and drops those past unmappedRetryWindow.
func (a *agentShipper) requeueUnmapped() {
	if len(a.unmapped) == 0 || time.Since(a.lastApply) < unmappedRetryInterval {
		return
	}
	now := time.Now()
	for pane, r := range a.unmapped {
		if now.Sub(a.firstUnmapped[pane]) > unmappedRetryWindow {
			delete(a.unmapped, pane)
			delete(a.firstUnmapped, pane)
			if a.expired == nil {
				a.expired = map[string]bool{}
			}
			a.expired[pane] = true
			continue
		}
		if _, queued := a.pending[pane]; !queued {
			a.pending[pane] = r
		}
	}
}

func newAgentShipper(localSess string, skew int64) *agentShipper {
	dir := claudestatus.Dir()
	return &agentShipper{
		dir:     dir,
		sess:    localSess,
		skew:    skew,
		written: map[string]paneStatus{},
		pending: map[string]paneStatus{},
	}
}

// reskew re-points the shipper at a freshly measured clock offset, keeping the
// files it already owns. Measured once per connection rather than once per
// session: NTP drift over a session is far below the fade's resolution, but a
// reconnect follows an outage of unknown length (#482).
func (a *agentShipper) reskew(skew int64) { a.skew = skew }

// localServerPID returns the LOCAL tmux server's own PID, the `server=`
// ownership stamp that keeps a second server's boot-time prune off a panes/
// file. Cached once resolved (it cannot change while the daemon runs); an
// unusable answer is not cached, so the next stamp pass retries.
func (a *agentShipper) localServerPID(cfg Config) string {
	if a.localPID != "" {
		return a.localPID
	}
	if cfg.LocalTmuxOut == nil {
		return ""
	}
	out, err := cfg.LocalTmuxOut("display-message", "-p", "#{pid}")
	if err != nil {
		return ""
	}
	pid := strings.TrimSpace(out)
	if !serverPIDRe.MatchString(pid) {
		return ""
	}
	a.localPID = pid
	return pid
}

// apply stamps rows and then drops the panes that stopped reporting (the agent
// exited, or its pane is gone). Full-set only: a pane absent from rows is taken
// as gone, so this may be called only with the whole remote pane set — which is
// the backstop read alone. A subscription delivers one pane, and reaping against
// it would drop every other pane's state on each notification.
func (a *agentShipper) apply(cfg Config, rows []paneStatus) {
	live, ok := a.stamp(cfg, rows)
	if !ok {
		return
	}
	a.pruneRetryState(rows)
	// Reaping removes files; gate it the same way stamp gates writing them.
	if !claudestatus.Ensure(a.dir) {
		return
	}
	for id := range a.written {
		if live[id] {
			continue
		}
		a.forget(cfg, id)
	}
}

// pruneRetryState drops the retry bookkeeping of remote panes absent from rows,
// so a pane that vanished mid-window leaves nothing behind. rows must be the
// whole remote pane set, as in apply.
func (a *agentShipper) pruneRetryState(rows []paneStatus) {
	present := make(map[string]bool, len(rows))
	for _, r := range rows {
		present[r.pane] = true
	}
	for pane := range a.unmapped {
		if !present[pane] {
			delete(a.unmapped, pane)
		}
	}
	for pane := range a.firstUnmapped {
		if !present[pane] {
			delete(a.firstUnmapped, pane)
		}
	}
	for pane := range a.expired {
		if !present[pane] {
			delete(a.expired, pane)
		}
	}
}

// ship fills the two option values from the parsed states. Values that are not
// shaped like the writers' own are left out: they would reach a tmux argv.
func (r *paneStatus) ship(skew int64) {
	r.shippedStatus, r.shippedScreen = "", ""
	if crewWordRe.MatchString(r.state) {
		unseen := "0"
		if r.unseen {
			unseen = "1"
		}
		r.shippedStatus = fmt.Sprintf("%s %d %s", r.state, r.ts+skew, unseen)
	}
	if crewWordRe.MatchString(r.screenState) {
		r.shippedScreen = fmt.Sprintf("%s %d", r.screenState, r.screenTS+skew)
		if screenFlagsRe.MatchString(r.screenFlags) {
			r.shippedScreen += " " + r.screenFlags
		}
	}
}

// shipState stamps the state copies that moved onto one mirror pane. It is
// apart from stampPaneOptions so these, unset by forget, leave no tombstone.
func shipState(cfg Config, localPane string, r, prev paneStatus) {
	var argv []string
	for _, o := range []struct{ opt, v, was string }{
		{"@bridge_claude_status", r.shippedStatus, prev.shippedStatus},
		{"@bridge_agent_screen", r.shippedScreen, prev.shippedScreen},
	} {
		if o.v == o.was {
			continue
		}
		if len(argv) > 0 {
			argv = append(argv, ";")
		}
		if o.v == "" {
			argv = append(argv, "set-option", "-p", "-t", localPane, "-u", o.opt)
			continue
		}
		argv = append(argv, "set-option", "-p", "-t", localPane, o.opt, o.v)
	}
	if len(argv) > 0 {
		_ = cfg.LocalTmux(argv...)
	}
}

// unshipState unsets the two state copies on a pane whose files are being
// dropped, so a host mirroring this one does not keep showing them.
func unshipState(cfg Config, id string, r paneStatus) {
	var argv []string
	for _, o := range []struct{ opt, v string }{
		{"@bridge_claude_status", r.shippedStatus},
		{"@bridge_agent_screen", r.shippedScreen},
	} {
		if o.v == "" {
			continue
		}
		if len(argv) > 0 {
			argv = append(argv, ";")
		}
		argv = append(argv, "set-option", "-p", "-t", "%"+id, "-u", o.opt)
	}
	if len(argv) > 0 {
		_ = cfg.LocalTmux(argv...)
	}
}

// parsed is the row without the values derived from the local clock skew.
func (r paneStatus) parsed() paneStatus {
	r.shippedStatus, r.shippedScreen = "", ""
	return r
}

// stamp writes each row that moved and returns the local pane ids it saw, so
// apply can reap against them. Safe with any subset of the remote's panes.
func (a *agentShipper) stamp(cfg Config, rows []paneStatus) (map[string]bool, bool) {
	if cfg.LocalPanes == nil {
		return nil, false
	}
	local := cfg.LocalPanes()
	live := make(map[string]bool, len(rows))
	// Resolved once per pass, outside the per-row loop: while the pid is
	// unresolved LocalTmuxOut forks tmux, and calling it per changed row made
	// that one fork per row instead of one per pass (#712). Cached once it
	// succeeds, so the steady state is unchanged.
	localPID := a.localServerPID(cfg)
	// Gates only the file writes and removes: a loose or planted dir must not
	// receive remote-sourced content, while the tmux-option stamps carry none.
	trusted := claudestatus.Ensure(a.dir)

	for _, r := range rows {
		localPane, ok := local[r.pane]
		if !ok {
			// Only a tool float's marker rides a value that never changes again;
			// every other row is re-read by the next poll.
			if !r.toolFloat {
				delete(a.expired, r.pane)
			} else if !a.expired[r.pane] {
				a.noteUnmapped(r)
			}
			continue
		}
		delete(a.unmapped, r.pane)
		delete(a.firstUnmapped, r.pane)
		delete(a.expired, r.pane)
		id := strings.TrimPrefix(localPane, "%")
		live[id] = true
		// Act only on a real change: rewriting an unchanged row would undo the
		// local mark-seen hook, which clears `unseen` the moment you look at the
		// mirror window while the remote's stamp still says 1. It also keeps the
		// stamp below from forking tmux once per pane per second.
		r.ship(a.skew)
		prev, seen := a.written[id]
		if seen && prev == r && !a.unsynced[id] {
			continue
		}
		a.written[id] = r
		shipState(cfg, localPane, r, prev)

		// @bridge_proc is the mirror pane's real command: the local one runs a
		// renderer, which would give every mirrored window the fallback icon.
		// Its own call, not folded into the crew sequence below: it is the one
		// carried pane value nothing validates, and tmux fails a whole ';'
		// sequence on one argv it reads as a flag.
		//
		// Resolve an agent running under a wrapper (#956): when the foreground
		// command is not itself an agent, a manifest agent anywhere in the
		// pane's process tree wins, so the paste gate and the icon see the agent
		// a wrapper script runs as a child instead of the wrapper's shell. The
		// tree agent is regex-validated at parse and manifest-checked here, so a
		// remote cannot turn an arbitrary option into a @bridge_proc value.
		proc := r.proc
		if !proctree.IsAgentCommand(proc) && proctree.IsAgentCommand(r.treeAgent) {
			proc = r.treeAgent
		}
		prevProc := prev.proc
		if !proctree.IsAgentCommand(prevProc) && proctree.IsAgentCommand(prev.treeAgent) {
			prevProc = prev.treeAgent
		}
		if !seen || prevProc != proc {
			_ = cfg.LocalTmux("set-option", "-p", "-t", localPane, "@bridge_proc", proc)
		}
		// Before the agent-less return below: a role pane the dispatcher
		// decorated still draws a border when no agent ever reported on it.
		if stampPaneOptions(cfg, localPane, r, prev, seen, a.wasWritten[id]) {
			if a.wasWritten == nil {
				a.wasWritten = map[string]bool{}
			}
			a.wasWritten[id] = true
		}
		// A new clock skew moves only the option copies. Rewriting the files for
		// it would restore an `unseen` the local mark-seen hook has cleared.
		if seen && prev.parsed() == r.parsed() && !a.unsynced[id] {
			continue
		}
		if !trusted {
			if a.unsynced == nil {
				a.unsynced = map[string]bool{}
			}
			a.unsynced[id] = true
			continue
		}
		if r.state == "" {
			// The pane is mirrored but has no hook-driven agent — nothing to
			// render but the icon, and a leftover file would keep one lit.
			a.removeFiles(id)
		} else {
			body := fmt.Sprintf("state=%s\ntimestamp=%d\nsession=%s\n", r.state, r.ts+a.skew, a.sess)
			if localPID != "" {
				body += "server=" + localPID + "\n"
			}
			if r.unseen {
				body += "unseen=1\n"
			}
			// No transcript= line: it names a path on the remote's disk, and the
			// interrupt detector that reads it would tail a local file that either
			// doesn't exist or belongs to someone else's session.
			writeStatusFile(filepath.Join(a.dir, "panes", id), body)
			writeStatusFile(filepath.Join(a.dir, "tasks", id), lineOrEmpty(r.task))
			writeStatusFile(filepath.Join(a.dir, "issues", id), lineOrEmpty(r.issues))
		}

		// screen/ is independent of panes/ — a non-Claude agent (pi, codex,
		// cursor) has a screen-scraped state but no hook, so the two must not
		// gate each other's file.
		if r.screenState == "" {
			a.removeScreenFile(id)
		} else {
			body := fmt.Sprintf("state=%s\ntimestamp=%d\n", r.screenState, r.screenTS+a.skew)
			if localPID != "" {
				body += "server=" + localPID + "\n"
			}
			if r.screenFlags != "" {
				// screenFlags is the writer's space-joined "name=count"
				// tokens; the on-disk form is the same tokens, one per line.
				body += strings.ReplaceAll(r.screenFlags, " ", "\n") + "\n"
			}
			writeStatusFile(filepath.Join(a.dir, "screen", id), body)
		}
		delete(a.unsynced, id)
	}
	// Prune tombstones whose local pane is gone. Against the LOCAL pane set,
	// not `live`: a remote pane transiently absent from a read must not erase
	// the tombstone for a pane that still exists (#895). A nil map is a failed
	// local list-panes, not an empty pane set, so it must not wipe them all.
	if local != nil {
		localIDs := make(map[string]bool, len(local))
		for _, p := range local {
			localIDs[strings.TrimPrefix(p, "%")] = true
		}
		for id := range a.wasWritten {
			if !localIDs[id] {
				delete(a.wasWritten, id)
			}
		}
	}
	return live, true
}

// noteUnmapped records a row for flush to retry, keeping the time it was first
// seen unmapped.
func (a *agentShipper) noteUnmapped(r paneStatus) {
	if a.unmapped == nil {
		a.unmapped = map[string]paneStatus{}
		a.firstUnmapped = map[string]time.Time{}
	}
	a.unmapped[r.pane] = r
	if _, ok := a.firstUnmapped[r.pane]; !ok {
		a.firstUnmapped[r.pane] = time.Now()
	}
}

// bridgePaneOptions maps each carried crew value, the carousel marker, the
// sidebar view and the tool-float marker to the
// daemon-owned @bridge_* option it is stamped into. The daemon never writes
// @crew_* or @claude_img_src: those are the local names, and a mirror that
// carried them would have a local tmux-og reading a remote pane's role as its
// own — or, for @claude_img_src, treating the mirror pane as a local carousel
// (tmux-update-icons stamps @remux_relaunch from it).
var bridgePaneOptions = []struct {
	opt string
	get func(paneStatus) string
}{
	{"@bridge_crew_role", func(r paneStatus) string { return r.crewRole }},
	{"@bridge_crew_state", func(r paneStatus) string { return r.crewState }},
	{"@bridge_crew_role_color", func(r paneStatus) string { return r.crewColor }},
	{"@bridge_img_src", func(r paneStatus) string {
		if r.imgSrc {
			return "1"
		}
		return ""
	}},
	{"@bridge_sidebar_view", func(r paneStatus) string { return r.sidebarView }},
	{"@bridge_tool_float", func(r paneStatus) string {
		if r.toolFloat {
			return "1"
		}
		return ""
	}},
}

// stampPaneOptions writes the carried values that moved onto one mirror pane, as
// a single argv command sequence so a decorated pane costs one fork rather than
// one per option. It reports whether it wrote a non-empty value, which is what
// records the pane in wasWritten.
func stampPaneOptions(cfg Config, localPane string, r, prev paneStatus, seen, hadValue bool) bool {
	var argv []string
	wroteValue := false
	for _, o := range bridgePaneOptions {
		v := o.get(r)
		if seen && o.get(prev) == v {
			continue
		}
		// A pane first seen carrying nothing has no option to clear, and every
		// undecorated mirror pane is one of those. Unless a value was written on
		// this same pane id before and forget() dropped the row since — the
		// option is still set, and the remote may have cleared it while the
		// mirror pane survived (#895). bridgeLabelOptions diverges here: its
		// first-pass burst of `-u` is what forces the first reflow.
		if !seen && v == "" && !hadValue {
			continue
		}
		if len(argv) > 0 {
			argv = append(argv, ";")
		}
		if v == "" {
			argv = append(argv, "set-option", "-p", "-t", localPane, "-u", o.opt)
			continue
		}
		argv = append(argv, "set-option", "-p", "-t", localPane, o.opt, v)
		wroteValue = true
	}
	if len(argv) == 0 {
		return false
	}
	_ = cfg.LocalTmux(argv...)
	return wroteValue
}

// clear drops every file this bridge wrote. The shell-side prune collects by
// server-start mtime, so nothing else would ever reap them.
func (a *agentShipper) clear(cfg Config) {
	if !claudestatus.Ensure(a.dir) {
		// The options carry nothing through that dir, so they still go.
		for id, r := range a.written {
			unshipState(cfg, id, r)
			a.written[id] = r.parsed()
		}
		return
	}
	for id := range a.written {
		a.forget(cfg, id)
	}
}

func (a *agentShipper) forget(cfg Config, id string) {
	unshipState(cfg, id, a.written[id])
	a.removeFiles(id)
	a.removeScreenFile(id)
	delete(a.written, id)
	delete(a.unsynced, id)
}

func (a *agentShipper) removeFiles(id string) {
	for _, sub := range []string{"panes", "tasks", "issues"} {
		_ = os.Remove(filepath.Join(a.dir, sub, id))
	}
}

func (a *agentShipper) removeScreenFile(id string) {
	_ = os.Remove(filepath.Join(a.dir, "screen", id))
}

func lineOrEmpty(s string) string {
	if s == "" {
		return ""
	}
	return s + "\n"
}

// writeStatusFile writes body, or removes the file when body is empty — an
// empty tasks/issues file would read back as a blank task rather than none.
func writeStatusFile(path, body string) {
	if body == "" {
		_ = os.Remove(path)
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // 0755 is the existing status-dir mode; tightening would change access for other readers
		return
	}
	_ = os.WriteFile(path, []byte(body), 0o644) //nolint:gosec // 0644 is the existing status-file mode; tightening would change access for other readers
}

// remoteClockSkew measures localNow - remoteNow so a stamp made on the remote
// lands on our clock. Ages drive the staleness fade and the "last active"
// readout, and two hosts' clocks are never exactly equal. Measured once: NTP
// drift over a session is far below the fade's resolution.
func remoteClockSkew(rt roundTrip) int64 {
	l, ok := one(rt, "display-message -p '%s'")
	if !ok || l.Kind == controlmode.Error {
		return 0
	}
	remote, err := strconv.ParseInt(strings.TrimSpace(string(l.Data)), 10, 64)
	if err != nil {
		return 0
	}
	return time.Now().Unix() - remote
}
