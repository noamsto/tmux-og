// Package daemon owns the M2.2 mirror: one control-mode connection to a
// remote tmux, converged to a local window's size, with one native local
// window per remote window (one local pane per remote pane) and one renderer
// process per pane feeding/draining a unix socket. Run wires all of it
// together; see the orchestration sequence in
// docs/superpowers/plans/2026-07-20-remote-bridge-m2.2.md (Task 3).
package daemon

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/noamsto/tmux-og/controlmode"
	"github.com/noamsto/tmux-og/picker/remotebridge/graphics"
	"github.com/noamsto/tmux-og/picker/remotebridge/keyneg"
	"github.com/noamsto/tmux-og/picker/remotebridge/wire"
)

// Config is the injectable seam for Run: everything that talks to a real
// ssh/tmux/socket in production is a field here, so the bats test can point it
// at a second local tmux instead.
type Config struct {
	Ctl            io.ReadWriteCloser         // one already-opened tmux -C control-mode stream (stdin+stdout duplex); superseded by Dial
	SockPath       string                     // unix socket renderers dial
	LocalSess      string                     // "<host>-<sess>"; placed: the host session's name
	Placed         bool                       // --into: windows live in a shared host session this daemon never kills
	LocalTarget    string                     // -t for the host session: "" in dedicated mode (LocalSess), "$N" placed; see target
	RemoteHost     string                     // ssh host being mirrored (picker's Host column)
	RemoteSession  string                     // remote session name (may contain spaces)
	RemoteWindow   string                     // initially-selected remote window INDEX (not a mirror filter)
	PauseAfterSecs int                        // refresh-client -f pause-after=N (0 disables); backpressure insurance answered by a %continue re-seed
	RendererBin    string                     // absolute store path to cmd/renderer
	LocalTmux      func(args ...string) error // runs local tmux (injected; prod = exec)
	// LocalTmuxOut runs local tmux and captures stdout (injected; prod = exec).
	LocalTmuxOut func(args ...string) (string, error)
	LocalArea    func() (int, int)        // content area the local mirror session's clients can show (injected)
	Reflow       func()                   // forces a status-bar reflow of the mirror session (injected; nil = off)
	LocalPanes   func() map[string]string // remote pane id -> local pane id, read back from @bridge_pane (injected)
	// NewGraphics builds the per-pane kitty-graphics proxy that localises image
	// payloads crossing the bridge. nil disables proxying entirely (tests, and
	// any transport where there is no remote filesystem to fetch from).
	NewGraphics func(paneID string) *graphics.Proxy
	// PasteUpload ships one clipboard image to the remote over the bridge's
	// ssh ControlMaster, storing it at path, which the daemon picked (#361).
	// It returns once the file exists or the store failed. nil disables
	// ctrl+v image-paste interception (tests, --test-local).
	PasteUpload func(ctx context.Context, path string, data []byte) error
	// RendererDied is death.wake, stamped onto cfg once per Run so pumpInput
	// can wake the main loop without threading a parameter through the whole
	// reconcile call chain. nil is legal — every test that builds a bare
	// Config{} directly, and any call path that predates this field.
	RendererDied func()
	// InputSeen is parkWaker.poke, stamped onto cfg once per Run like
	// RendererDied: pumpInput calls it on every FrameInput so a keypress can
	// wake a parked mirror. nil is legal, as for RendererDied.
	InputSeen func()
	// SendCtl is Run's sendCtl, the bool-reporting form of send, stamped onto
	// cfg once per Run so paster() can hand it to pasteHandler without
	// threading a parameter through the whole reconcile call chain. Unset in
	// every test Config that builds a pasteHandler directly rather than
	// through Run.
	SendCtl func(cmds ...string) bool
	// HandOff opens a remote session this bridge was switched to as a mirror of
	// its own (injected; prod = og-remote-open, nil = off). See sessionPin.
	HandOff func(remoteSession string) error
	// Dial opens a fresh control-mode connection. Called for the first attach
	// and again after every drop; nil is single-shot over Ctl — a drop is
	// terminal, exactly the behaviour before #482.
	Dial func() (io.ReadWriteCloser, error)
	// Shutdown is closed when the user asks the daemon to stop (SIGTERM/SIGINT).
	// A pending reconnect selects on it, because SIGTERM works by dropping the
	// transport and that is indistinguishable from a link failure — and during
	// a backoff sleep there is no transport for the signal to reach at all.
	// og-remote-detach falls back to kill-session after 2s, so a daemon
	// that waits out its backoff is a daemon stranded. nil never cancels.
	Shutdown <-chan struct{}
	// Retry bounds the reconnect schedule; nil takes DefaultBackoff. A pointer
	// so "unset" stays distinguishable from a deliberately tiny schedule — the
	// Go tests shrink it rather than paying the real backoff.
	Retry *Backoff
	// WakeRetry bounds the schedule a wake from parked runs on; nil takes
	// WakeBackoff. Same pointer-for-"unset" reasoning as Retry.
	WakeRetry *Backoff
	// IdentityTimeout bounds one attach's identity read; 0 takes
	// defaultIdentityTimeout. See armIdentityDeadline.
	IdentityTimeout time.Duration
	// ReplyTimeout bounds one ordinary reply wait on a bound control
	// connection; 0 takes defaultReplyTimeout. See armStall.
	ReplyTimeout time.Duration
	// SeedTimeout bounds one capture-pane reply, whose body may carry a whole
	// screen; 0 takes defaultSeedTimeout. See armStall.
	SeedTimeout time.Duration
	// HoldFreezeMax overrides the pump's hold deadline (holdFreezeMax). Test
	// only: 0 keeps the 1s production deadline.
	HoldFreezeMax time.Duration
	// SizeDebug arms the size-decision trace (sizedebug.go, #1266).
	SizeDebug bool
	// View is the daemon's live view-identity cell — see Viewing's doc in
	// viewident.go for the full State model (Desired/Advertised/Relay).
	// Desired is what every dial's argv reads; Relay is the single capability
	// published to the remote via relayenv.go and read by the graphics
	// proxy's drop policy (R4/R6). Seeded at startup by cmd/daemon/main.go,
	// re-published on change by watchLocalClient below, and re-asserted on
	// every reconnect by repair().
	View *Viewing
	// plain holds the unwrapped hooks under a routing Config (#808):
	// routing() stashes the original here so anything handing cfg to another
	// goroutine can restore them — routeWhile is main-goroutine only.
	plain *Config
	// RestoreRetry bounds the window a refused attach keeps dialling in case
	// the remote session is restored; nil takes RestoreBackoff. Same
	// pointer-for-"unset" reasoning as Retry.
	RestoreRetry *Backoff
	// ParkProbe is how often a parked mirror re-probes on its own; 0 takes
	// parkProbeInterval.
	ParkProbe time.Duration
	// reopened is set by Run on a run that rebuilds the mirror onto a
	// replaced remote server, so that run shows the fresh-server notice.
	reopened bool
	// local is LocalSess as Run pinned it at startup; every path that may
	// destroy or rebuild the session after it could have gone checks it.
	local localPin
	// OpenURL opens a URL a mirrored session's og-open forwarded, on this
	// machine (injected; prod = BrowserOpener). nil disables the og_open
	// subscription entirely.
	OpenURL func(url string) error
	// own is the size-ownership state (#979), set once by Run so the token and
	// activity mark survive re-opens. nil (tests that call runMirror directly)
	// turns ownership off.
	own *sizeOwner
	// placeholder is the window a placed startup claims for its first remote
	// window instead of the session's first window, which is the user's. Only
	// a rebuild leaves one; empty creates every window.
	placeholder string
	// opts is set by runMirror; nil (a bare test Config) keeps the session
	// write.
	opts *mirrorOpts
	// Select narrows an --into daemon to the remote windows it names; the zero
	// value mirrors every window.
	Select WindowSelector
	// filter is built from Select by runMirror; nil mirrors every window.
	filter *windowFilter
	// Predict selects predictive local echo in mirror panes; the zero
	// value is PredictAuto, which predicts only while echo latency is high.
	Predict PredictMode
}

// target is the -t target for every local tmux command that names the host
// session: the placed "$N" id when set, else the session name.
func (c Config) target() string {
	if c.LocalTarget != "" {
		return c.LocalTarget
	}
	return c.LocalSess
}

// defaultIdentityTimeout bounds the identity read that leads every re-attach.
//
// The case it exists for is a wedged remote tmux behind a healthy sshd: the
// ServerAlive probes are answered by sshd, not by tmux, so the keepalives never
// fire, the connection stays up, and one(rt, …) blocks forever on a reply that
// is never coming. Backoff's attempt and elapsed caps are consulted only
// BETWEEN attempts, so in that state the bounded-retry guarantee is not
// enforced at all and only a manual SIGTERM recovers.
//
// 30s because Dial returns as soon as the transport process is started, so this
// covers the ssh handshake, authentication and the remote tmux attach as well
// as the display-message round-trip — seconds, legitimately, on a slow link or
// a cold ControlMaster. Far above that, and far below the reconnect budget
// (DefaultBackoff's 10 minutes), so a wedged remote burns retry attempts and
// then parks like any other unreachable one.
const defaultIdentityTimeout = 30 * time.Second

// identityTimeout is the identity-read deadline this Config asks for.
func (c Config) identityTimeout() time.Duration {
	if c.IdentityTimeout > 0 {
		return c.IdentityTimeout
	}
	return defaultIdentityTimeout
}

// defaultReplyTimeout bounds one ordinary reply wait on a bound control
// connection. Measured loopback round trips are 15–75 µs and the largest
// legitimate ordinary reply is ~1 MiB (`list-panes -s` at 500 panes); 30s
// keeps >7x headroom over that body at a 2 Mbit/s link while still recovering
// a wedged main loop in half a minute. See the #900 design spec.
const defaultReplyTimeout = 30 * time.Second

// defaultSeedTimeout bounds one capture-pane reply, the only reply that can
// carry a whole screen (measured 3.45 MB for a dense 1000x300 pane, capped by
// controlmode.MaxBody at 16 MiB). 120s keeps >8x headroom over the measured
// body at a 2 Mbit/s link.
const defaultSeedTimeout = 120 * time.Second

// replyTimeout is the ordinary-reply deadline this Config asks for.
func (c Config) replyTimeout() time.Duration {
	if c.ReplyTimeout > 0 {
		return c.ReplyTimeout
	}
	return defaultReplyTimeout
}

// seedTimeout is the capture-pane reply deadline this Config asks for.
func (c Config) seedTimeout() time.Duration {
	if c.SeedTimeout > 0 {
		return c.SeedTimeout
	}
	return defaultSeedTimeout
}

// retrySchedule is the reconnect schedule this Config asks for.
func (c Config) retrySchedule() Backoff {
	if c.Retry != nil {
		return *c.Retry
	}
	return DefaultBackoff(time.Now)
}

// wakeSchedule is the schedule a wake from parked runs on this Config.
func (c Config) wakeSchedule() Backoff {
	if c.WakeRetry != nil {
		return *c.WakeRetry
	}
	return WakeBackoff(time.Now)
}

// restoreSchedule is the schedule a refused attach's restore window runs on
// this Config.
func (c Config) restoreSchedule() Backoff {
	if c.RestoreRetry != nil {
		return *c.RestoreRetry
	}
	return RestoreBackoff(time.Now)
}

// probeSchedule is the one-attempt schedule a parked mirror's periodic probe
// runs on.
func (c Config) probeSchedule() Backoff {
	return probeBackoff(time.Now)
}

// parkProbeEvery is how often a parked mirror re-probes on its own, for this
// Config.
func (c Config) parkProbeEvery() time.Duration {
	if c.ParkProbe > 0 {
		return c.ParkProbe
	}
	return parkProbeInterval
}

func (c Config) graphicsFor(paneID string) *graphics.Proxy {
	if c.NewGraphics == nil {
		return nil
	}
	return c.NewGraphics(paneID)
}

// reflow re-derives the mirror session's window labels. The after-new-window
// hook's own reflow races the @bridge_win / @window_bridge_name stamps that
// follow the create, so it can label a mirror window from the launcher's cwd
// (#196); and a later rename changes no window count, so reflow's
// count:width cache would skip it. Every path that stamps a name ends here.
func (c Config) reflow() {
	if c.Reflow != nil {
		c.Reflow()
	}
}

// createMirrorWindow appends a window to the mirror session and returns its
// tmux window ID.
//
// The ID, not the index, is what every later command targets. renumber-windows
// is on, so closing one mirror window renumbers the rest — an index captured at
// creation would silently start addressing its neighbour (#411). Appending at
// {end} rather than at an index of our own choosing is what leaves the
// re-indexing to tmux, so a mirror never grows the gaps a local session can't.
//
// A placed mirror's window identity is stamped in the same invocation, aimed at
// {end} — the window -a just appended. One command list runs to its end before the
// server's next redraw, so no client ever sees the window unmarked; stdout is
// still just the new-window's id (measured).
func createMirrorWindow(cfg Config) (string, error) {
	end := cfg.target() + ":{end}"
	args := []string{"new-window", "-d", "-P", "-F", "#{window_id}", "-a", "-t", end}
	for _, o := range mirrorIdentity(cfg) {
		args = append(args, ";", "set-option", "-w", "-t", end, o[0], o[1])
	}
	out, err := cfg.LocalTmuxOut(args...)
	if err != nil {
		return "", fmt.Errorf("daemon: new-window in %s: %w", cfg.target(), err)
	}
	return parseWindowID(out)
}

// firstMirrorWindow is the ID of the window the launcher created the mirror
// session with, which the first remote window reuses rather than adding a
// second one beside it.
func firstMirrorWindow(cfg Config) (string, error) {
	out, err := cfg.LocalTmuxOut("list-windows", "-t", cfg.target(), "-F", "#{window_id}")
	if err != nil {
		return "", fmt.Errorf("daemon: list-windows %s: %w", cfg.LocalSess, err)
	}
	first, _, _ := strings.Cut(out, "\n")
	return parseWindowID(first)
}

// parseWindowID validates a window id read back from tmux. A reply that isn't
// one is an error rather than something to interpolate into a target: tmux
// would read a bare "7" as window INDEX 7, which is exactly the addressing this
// change exists to remove.
func parseWindowID(s string) (string, error) {
	id := strings.TrimSpace(s)
	if !strings.HasPrefix(id, "@") || len(id) == 1 {
		return "", fmt.Errorf("daemon: %q is not a tmux window id", id)
	}
	return id, nil
}

// stampMirrorWindow marks localWin as this daemon's mirror of a remote window
// and gives it that window's name.
//
// automatic-rename goes off because the daemon owns the name: tmux only
// re-derives one when the active pane produces output, and an idle renderer
// never does — so a name derived once, during setup, would freeze on the
// launcher's cwd for the life of the window.
//
// Panes are addressed 0-based (spawnRenderer/reconcileLayout use index starting
// at 0); the pane-base-index override keeps that true regardless of the host's
// global (real hosts set 1).
//
// remain-on-exit goes on because a renderer's exit must not be structural.
// argv covers a user Respawn: spawnRenderer passes sock and remote pane id
// as renderer arguments, so a bare respawn-pane reconnects. A genuine crash
// still exits, and with the host's global remain-on-exit off the pane then
// closes, taking the window and, for a single-pane mirror, the whole mirror
// session with it (#547). A dead pane instead of a lost session is the
// difference; healDeadRenderers repairs it from there.
//
// A placed window's identity goes on before @bridge_win, so no gate fires on a
// window with no socket of its own.
func stampMirrorWindow(cfg Config, localWin, remoteName string) {
	for _, o := range mirrorIdentity(cfg) {
		_ = cfg.LocalTmux("set-option", "-w", "-t", localWin, o[0], o[1])
	}
	_ = cfg.LocalTmux("set-option", "-w", "-t", localWin, "@bridge_win", "1")
	_ = cfg.LocalTmux("set-option", "-w", "-t", localWin, "pane-base-index", "0")
	_ = cfg.LocalTmux("set-option", "-w", "-t", localWin, "automatic-rename", "off")
	_ = cfg.LocalTmux("set-option", "-w", "-t", localWin, "remain-on-exit", "on")
	applyMirrorName(cfg, localWin, remoteName)
	cfg.opts.applyTo(cfg, localWin)
}

// applyMirrorName writes the remote window's name to both places a mirror
// window carries it: @window_bridge_name (what reflow labels from) and the
// window name itself. Both, every time — with automatic-rename off nothing else
// re-derives the name, so a path that wrote only the option would leave the
// window name frozen at whatever the previous write left behind.
//
// An empty remote name clears instead of returning. Otherwise a mirror keeps
// whatever name it had — a taken-over startup placeholder keeps the vanished
// window's, and a steady-state rename-to-empty keeps the old one — for its whole
// life. Unsetting @window_bridge_name lets reflow fall back to the window name;
// the rename replaces the stale name with tmux's directory-derived default, the
// branch of automatic-rename-format a fresh mirror window shows.
// automatic-rename cannot be re-enabled in its place: automatic-rename-format
// reads reflow's @window_label_short first, and on a mirror that is the remote
// name it just went stale on.
func applyMirrorName(cfg Config, localWin, remoteName string) {
	name := sanitizeWindowName(remoteName)
	if name == "" {
		_ = cfg.LocalTmux("set-option", "-w", "-t", localWin, "-u", "@window_bridge_name")
		_ = cfg.LocalTmux("rename-window", "-t", localWin, "#{b:pane_current_path}")
		return
	}
	_ = cfg.LocalTmux("set-option", "-w", "-t", localWin, "@window_bridge_name", name)
	_ = cfg.LocalTmux("rename-window", "-t", localWin, name)
}

// outputSinkBuf is the per-renderer output buffer depth. Overflow drops the
// frame rather than blocking the control-stream loop; the pane self-heals on
// its next %output, or on the fresh FrameSeed any %continue sends.
const outputSinkBuf = 4096

// helloTimeout bounds how long waitHellos blocks for renderers to dial
// back. A spawned renderer that never connects (bad RendererBin, exec
// failure, crash before it dials) doesn't surface as a LocalTmux error —
// respawn-pane itself succeeds — so without a deadline the wait blocks its
// caller forever: startup never proceeds, and reconcile never returns the main
// loop to dispatching.
const helloTimeout = 10 * time.Second

// helloConn pairs an accepted renderer connection with the remote pane id it
// announced via FrameHello.
type helloConn struct {
	paneID string
	conn   net.Conn
}

// helloWaiter collects a renderer connection for each remote pane id the
// caller just spawned. Every mirror path takes one of these rather than the
// connection channel itself: the wait has to keep the control stream moving
// (see waitHellos), and the pump it drains to do that is Run's alone.
type helloWaiter func(want []string) (map[string]net.Conn, error)

// resizePollInterval is how often the resize watcher re-checks the nudge
// file's mtime (an os.Stat, not a fork). It only forks LocalArea's
// display-message/list-clients calls when that mtime has advanced (#433).
// The reveal watcher ticks on the same interval but forks its list-clients
// every tick (see watchReveal), so a daemon's steady state is one fork a
// second, not one stat.
const resizePollInterval = time.Second

// resizeNudgeSuffix names the per-bridge file the mirror session's
// @bridge_nudge option points at (see registerResizeNudge). Its mtime is the
// event watchLocalClient polls for instead of forking a query every tick.
const resizeNudgeSuffix = ".resize"

// resizeFallbackInterval bounds staleness on top of the mtime nudge: a
// filesystem with coarse mtime resolution can make a real touch
// indistinguishable from one already observed (two resizes landing in the
// same rounded second read back as the same mtime), which would otherwise
// leave the mirror capped at a stale size forever if no further resize ever
// lands in a distinguishable bucket. Every tick where the interval has
// elapsed since the last check forces one regardless of the nudge, same as
// the unconditional poll this replaces — just far less often.
const resizeFallbackInterval = 30 * time.Second

// watchLocalClient re-asserts every mirrored window's cap, and re-resolves the
// viewing identity, whenever something about the local client changes — two
// consequences of one nudge, which is why one watcher owns both (renamed from
// watchResize when the second joined). A local terminal/client resize emits no
// control-stream event, so the daemon polls — but cheaply: nudged reports the
// resize-hook file's mtime via a plain os.Stat, and area's fork-per-call query
// only runs once that mtime has advanced past the last one observed,
// collapsing the steady-state cost from one fork/sec to one stat/sec (plus one
// fork every resizeFallbackInterval as a safety net — see its doc). A tick
// whose stat misses a touch is not lost: mtime persists on disk, so the next
// tick's stat still sees it and converges — one poll cycle later than the hook
// itself.
//
// The reveal poll (watchReveal) is a second, hook-independent trigger: the
// mirror window is pinned to the remote's size, so a local client grow fires
// no window-resized and leaves no nudge at all (#1266). clientsMoved reports
// whether the reveal poll saw a client-geometry change since the last tick.
// Every tick consumes it, so a nudge and a mark for one event cost one area
// read.
//
// On a size change it re-pushes ConvergeCmd per mirrored window, which resizes
// the remote and makes it emit %layout-change per window, driving the existing
// reconcile + re-seed (and the re-fit of the local window to the remote's new
// size). send is the same mutex-guarded, no-op-when-closed sender the main
// loop uses; this only injects fire-and-forget commands (their %begin/%end
// acks are consumed harmlessly by the main loop's own nextLine read) — but it
// reports whether the line was written, so a send onto a dead stream undoes
// the converger's record rather than latching a size the remote never got.
//
// On a viewing-identity change (R10): resolveView is a function parameter,
// like area and nudged, so this stays unit-testable with no tmux. A non-empty
// resolution always moves Desired — every dial reads it fresh, so asserting it
// costs nothing — and always refreshes the stored Relay (its raw diagnostic
// included), but a RelayEnvCmd publish fires only when the resolved
// CAPABILITY itself changed: a termname-only change, or no attached client at
// all (R3 — the resolution is empty), publishes nothing. The cell size is
// published the same way, when the resolved one differs from the stored one
// (a size that became unknown unsets the variable). A failed send is
// undone the same way the converger's is above: a write that never reached
// the remote must not be recorded as current, or the next still-different
// resolve would read as already-published and never retry. A guarded write
// the remote skips because another controller owns the session still counts
// as sent: the view keeps the value and the next claim publishes it. This
// watcher must NEVER write Advertised — only a publish site does that (see
// Viewing's State model).
func watchLocalClient(area func() (int, int), nudged func() (time.Time, bool), clientsMoved func() bool, activeWin func() string, resolveView func() (ViewIdentity, bool), view *Viewing, env relayEnv, reg *registry, cv *converger, send func(...string) bool, stop <-chan struct{}, tick <-chan time.Time) {
	var lastNudge time.Time
	lastCheck := time.Now()
	for {
		select {
		case <-stop:
			return
		case now := <-tick:
			nudgeMoved := false
			if mtime, ok := nudged(); ok && mtime.After(lastNudge) {
				lastNudge = mtime
				nudgeMoved = true
			}
			moved := clientsMoved()
			trigger := ""
			switch {
			case nudgeMoved:
				trigger = "nudge"
			case moved:
				trigger = "clients"
			case now.Sub(lastCheck) >= resizeFallbackInterval:
				trigger = "fallback"
			}
			if trigger == "" {
				continue
			}
			lastCheck = now
			w, h := area()
			if sizeDebug.Load() {
				nudgeText := "none"
				if nudgeMoved {
					nudgeText = lastNudge.Format(time.RFC3339Nano)
				}
				sizeDebugf("tick %s nudge=%s area=%dx%d", trigger, nudgeText, w, h)
			}
			// The client size first: it governs what a window created after this
			// point is born at, while the per-window caps below govern the ones
			// that already exist (#449).
			needed := w > 0 && h > 0 && cv.need(clientSizeKey, w, h)
			fmt.Fprintf(os.Stderr, "daemon: local client area %dx%d (%s), client size asserted=%v\n", w, h, trigger, needed)
			if needed {
				if send(ClientSizeCmd(w, h)) {
					sizeDebugf("client size %dx%d sent", w, h)
				} else {
					sizeDebugf("client size %dx%d send failed", w, h)
					fmt.Fprintln(os.Stderr, "daemon: client size send failed, will retry on the next check")
					cv.unrecord(clientSizeKey, w, h)
				}
			} else {
				sizeDebugf("client size %dx%d skipped (asserted)", w, h)
			}
			// Active window first: each converge resizes the remote window,
			// whose %layout-change queues a reconcile — so this order is the
			// order the main loop works through them in (#557).
			for _, remoteID := range activeFirst(reg, activeWin(), reg.remoteIDs()) {
				if !cv.need(remoteID, w, h) {
					sizeDebugf("cap %s %dx%d skipped", remoteID, w, h)
					continue
				}
				if send(ConvergeCmd(remoteID, w, h)) {
					sizeDebugf("cap %s %dx%d sent", remoteID, w, h)
				} else {
					sizeDebugf("cap %s %dx%d send failed", remoteID, w, h)
					cv.unrecord(remoteID, w, h)
				}
			}
			if id, ok := resolveView(); ok {
				view.SetDesired(id.Term)
				prev := view.Relay.Load()
				view.Relay.Store(id.Relay)
				if id.Relay.Sixel() != prev.Sixel() && !send(env.relay(id.Relay.String())) {
					view.Relay.Store(prev)
				}
				if prevCell := view.Cell(); id.Cell != prevCell {
					view.SetCell(id.Cell)
					if !send(env.cell(id.Cell)) {
						view.SetCell(prevCell)
					}
				}
			}
		}
	}
}

// localActiveWindow reports the mirror session's current window — the one the
// local client is looking at — or "" when it can't be learned (detached
// session, query failure). One local tmux fork, never an ssh round-trip.
func localActiveWindow(cfg Config) string {
	if cfg.LocalSess == "" {
		return ""
	}
	out, err := cfg.LocalTmuxOut("display-message", "-p", "-t", cfg.target(), "#{window_id}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// activeFirst returns ids with the window whose local id is activeLocalWin
// moved to the front. Every multi-window pass is serialized round-trips on
// the main loop, so on a slow link the ordering IS the perceived re-attach
// latency: the window under the user's eyes reconciles and reseeds first, the
// rest follow while already-correct content is on screen (#557). "" or an
// unknown window leaves the order untouched.
func activeFirst(reg *registry, activeLocalWin string, ids []string) []string {
	if activeLocalWin == "" {
		return ids
	}
	for i, id := range ids {
		if w, ok := reg.byRemoteID(id); ok && w.localWin == activeLocalWin {
			if i == 0 {
				return ids
			}
			out := make([]string, 0, len(ids))
			out = append(out, id)
			out = append(out, ids[:i]...)
			out = append(out, ids[i+1:]...)
			return out
		}
	}
	return ids
}

// legacyResizeHooks are the session-scoped hook events a pre-#820 daemon
// registered on the mirror session, kept only so registerResizeNudge can clear
// them: a session that outlived the binary swap would otherwise keep shadowing
// the config's global hooks for the new daemon's whole life.
var legacyResizeHooks = [...]string{"client-resized", "window-resized", "client-session-changed", "client-detached"}

// bridgeNudgeOption is the session option carrying the resize-nudge path — the
// file watchLocalClient stats each tick instead of forking a size query
// (#433). The config's own hooks touch it: tmux-reflow-windows for the two
// events that already reflow, gated hooks for window-resized/client-detached.
// Never a session-scoped hook of the daemon's own — one replaces the
// session's view of the global array and shadows every one of them (#647,
// #820; the full account is in docs/agents/bridge-daemon.md).
const bridgeNudgeOption = "@bridge_nudge"

// registerResizeNudge publishes nudgePath as a session option the config's own
// hooks touch — no fork on the daemon's side, just a stat once a tick sees the
// touch. It also clears the session-scoped hooks a pre-#820 daemon left
// behind, so a session reused across the binary swap cannot keep shadowing the
// globals.
func registerResizeNudge(cfg Config, nudgePath string) {
	if cfg.LocalSess == "" {
		return
	}
	if cfg.Placed {
		_ = cfg.LocalTmux("set-option", "-t", cfg.target(), bridgeNudgeOption, nudgePath)
		return
	}
	for _, event := range legacyResizeHooks {
		_ = cfg.LocalTmux("set-hook", "-u", "-t", cfg.LocalSess, event)
	}
	_ = cfg.LocalTmux("set-option", "-t", cfg.LocalSess, bridgeNudgeOption, nudgePath)
}

// unregisterResizeNudge unsets the option registerResizeNudge published, for
// the paths where teardown's own kill-session is not what removes it.
func unregisterResizeNudge(cfg Config) {
	if cfg.LocalSess == "" {
		return
	}
	if cfg.Placed {
		unregisterPlacedNudge(cfg)
		return
	}
	_ = cfg.LocalTmux("set-option", "-u", "-t", cfg.LocalSess, bridgeNudgeOption)
}

// stream owns the command side of the control connection. It serializes writes
// — the setup path, every renderer's input pump and every ctl connection share
// one wire — and numbers the commands, which is what lets a round-trip find its
// own reply.
//
// tmux guards each command a control client sends with a %begin..%end carrying
// ClientCommandFlag, in the order the commands were run, so the Nth such block
// answers the Nth command. Counting is the only way to line them up: most
// commands here are fire-and-forget (a keystroke's send-keys, a ctl gesture, a
// converge) and leave a reply block behind that nobody waits for, and a hook on
// the remote adds blocks flagged 0 on top of those (#276).
type stream struct {
	mu     sync.Mutex
	w      *bufio.Writer
	closed bool
	sent   uint64 // commands written
	seen   uint64 // client-flagged reply blocks consumed
	// fans is the FIFO of if-shell commands whose branch replies are still
	// being swallowed; see fanout.
	fans []fanout
	// awaitHigh is the highest command ordinal any round-trip batch has asked
	// to read, raised in newRoundTrip after stampAll. routeWhile parks a reply
	// at or below it rather than dropping it: it may belong to a batch whose
	// next() hasn't run yet (PaneSeeds' iterator reads lazily). Fire-and-forget
	// sends never raise it.
	awaitHigh uint64
	// parked is the one reply routeWhile set aside to keep reading; see park.
	parked *parkedReply
	// traced maps a size command's ordinal to the command itself, so
	// claimSeq can log the remote's reply against it. Nil unless the size
	// trace is armed, so debug-off costs no allocation (#1266).
	traced map[uint64]string
	// guard, when non-nil, bounds one wait on this connection — a reply read
	// or a flush of the write buffer. A fired guard closes the connection (see
	// ctlConn.armStall), which poisons the stream for every later caller; nil
	// in every direct newStream test construction, and until bind enables it
	// from the ctlConn's configured timeouts. replyTimeout and seedTimeout are
	// the two command classes: a capture-pane reply carries a whole screen (up
	// to controlmode.MaxBody), everything else is small. Zero means unbounded.
	guard        stallGuard
	replyTimeout time.Duration
	seedTimeout  time.Duration
	// stalled is set when a stall guard fires, before the connection is
	// closed: controlmode synthesizes a terminal End for a block left open at
	// EOF, and that synthesized line must never be handed to a waiter as its
	// reply. From then on every read fails.
	stalled atomic.Bool
}

// stallGuard arms a deadline that closes the connection when the wait it
// covers does not finish in time; disarm stops it. Nil, or a zero duration,
// means no deadline.
type stallGuard func(d time.Duration, what string) (disarm func())

// parkedReply is the reply routeWhile parked instead of routing: seq is the
// ordinal claimSeq gave it, l the line itself.
type parkedReply struct {
	seq uint64
	l   controlmode.Line
}

// fanout marks one command written with its own barrier behind it. tmux runs
// an if-shell's branch as further commands of the SAME client, and each of
// them guards a client-flagged reply block of its own, so one command written
// produces 1+N blocks, N being however many branch commands actually ran — a
// failing branch command aborts the rest of its list, so N is not even a
// constant. Counting blocks cannot tell them from the next command's reply, so
// the count would run ahead of the commands for the rest of the connection.
//
// The branch runs immediately after the if-shell's own block and before
// anything written behind it, so the barrier's reply (recognised by its body,
// which no branch command can produce) is the first block after them. Every
// block between the command's own reply and that one takes no ordinal.
//
// EVERY command takes one, not just the verbs known to fan out (#723). The
// swallow window in claim is not an N-block assumption — it consumes whatever
// arrives until the barrier's own reply — so arming it unconditionally leaves
// no verb list to keep in sync with tmux. Measured on tmux next-3.9, one
// control client, counting client-flagged blocks per command written:
// `display-message -p` 1, `run-shell -C` 2, `if-shell` with a two-command
// branch 3. Nothing compares s.seen against s.sent, so an unarmed fan-out
// desyncs the stream for the rest of the connection.
//
// `run-shell -b` needs no barrier: it defers its branch past one, and those
// blocks come back flagged 0, which claim never sees.
type fanout struct {
	after uint64 // ordinal of the command the barrier follows
	tag   string // body of the barrier's reply
}

func newStream(w io.Writer) *stream { return &stream{w: bufio.NewWriter(w)} }

// isClosed reports whether sends are barred on this stream — either a close or
// a write that already failed.
func (s *stream) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// replyDeadline is the deadline for one reply: a capture-pane reply carries a
// whole screen, everything else is small.
func (s *stream) replyDeadline(cmd string) time.Duration {
	if strings.HasPrefix(cmd, "capture-pane ") {
		return s.seedTimeout
	}
	return s.replyTimeout
}

// armReply arms the deadline for one reply read. The disarm is always non-nil,
// and calling it is the caller's job on every path that finishes the read.
func (s *stream) armReply(cmd string) (disarm func()) {
	if s.guard == nil {
		return func() {}
	}
	d := s.replyDeadline(cmd)
	if d <= 0 {
		return func() {}
	}
	return s.guard(d, fmt.Sprintf("reply deadline %v exceeded for %q", d, cmd))
}

// markStalled records that a stall guard has fired on this connection.
func (s *stream) markStalled() { s.stalled.Store(true) }

// stalledOut reports whether a stall guard has fired.
func (s *stream) stalledOut() bool { return s.stalled.Load() }

// stampAll writes every command in cmds and returns their ordinals. ok is false
// once the daemon is tearing down: a ctl request that loses that race must not
// be acked as accepted, or the keybind reports success for a gesture that never
// happened.
//
// One lock for the whole batch, so no foreign command from pumpInput, a ctl
// request or watchLocalClient lands between ours — correctness doesn't need it (the
// ordinals are assigned under the lock either way), but a contiguous batch keeps
// a wire trace legible. The lock is never held across a read: this returns
// before any reply is read, which is what keeps those three deadlock-free while
// a batch is in flight.
func (s *stream) stampAll(cmds ...string) (seqs []uint64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false
	}
	traced := sizeDebug.Load()
	seqs = make([]uint64, 0, len(cmds))
	for _, cmd := range cmds {
		_, _ = fmt.Fprintf(s.w, "%s\n", cmd)
		s.sent++
		seqs = append(seqs, s.sent)
		// Size-decision traffic only, and only when the trace is armed: the
		// ordinal is the command's own s.sent, never the fanout barrier's.
		if traced && isSizeTraced(cmd) {
			if s.traced == nil {
				s.traced = make(map[uint64]string)
			}
			s.traced[s.sent] = cmd
			sizeDebugf("sent #%d %s", s.sent, traceBody([]byte(cmd)))
		}
		// The tag is a format to display-message: keep it a literal, never
		// remote-derived text. No -t either — a target that vanished would
		// answer with an error block and leave the swallow window open.
		f := fanout{after: s.sent, tag: fmt.Sprintf("og-fanout-%d", s.sent)}
		_, _ = fmt.Fprintf(s.w, "display-message -p %s\n", f.tag)
		s.sent++
		s.fans = append(s.fans, f)
	}
	// bufio.Writer latches its first write error and no-ops every later write,
	// so a half-closed ssh stdin mid-batch has to fail the whole batch: s.sent
	// would otherwise keep advancing for commands tmux never received, and the
	// matching next() would block in readReplyRouting awaiting a reply block
	// that can never arrive, freezing the main loop. Closing bars every later
	// ordinal, so the gap is inert by construction. The prefix that did reach
	// tmux leaves reply blocks nobody reads, which desyncs nothing:
	// readReplyRouting walks past any ordinal it isn't waiting for, and s.seen
	// advances in nextLine regardless of who reads.
	//
	// A stalled write is the same freeze as a stalled reply — the far end has
	// stopped draining — so it carries the same deadline. A fired guard closes
	// the transport, which unparks this very Flush (ctlConn.close closes the
	// transport before it takes this mutex again) and bars every later send. A
	// flush that completed as the deadline fired still reports success; the
	// connection is closed underneath it either way, and the next read's EOF
	// surfaces that.
	disarm := func() {}
	if s.guard != nil && s.replyTimeout > 0 {
		disarm = s.guard(s.replyTimeout, fmt.Sprintf("write deadline %v exceeded", s.replyTimeout))
	}
	err := s.w.Flush()
	disarm()
	if err != nil {
		s.closed = true
		return nil, false
	}
	return seqs, true
}

// send writes cmds for callers that don't read the reply. Variadic so a
// caller needing two commands to land together gets one stampAll batch, which
// fails as a unit.
func (s *stream) send(cmds ...string) bool {
	_, ok := s.stampAll(cmds...)
	return ok
}

// claim consumes one client-flagged reply block, whose body is body, and
// returns the ordinal of the command it answers — 0 for a block that answers
// none of ours, which is what the branch of an if-shell does (see fanout).
func (s *stream) claim(body []byte) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.fans) > 0 && s.seen == s.fans[0].after {
		if string(body) != s.fans[0].tag {
			return 0
		}
		s.fans = s.fans[1:]
	}
	s.seen++
	return s.seen
}

// traceReply logs the remote's reply to a traced size command; seq is the
// ordinal claimSeq gave the reply (0 for a block that answers none of ours).
func (s *stream) traceReply(seq uint64, l controlmode.Line) {
	if seq == 0 || !sizeDebug.Load() {
		return
	}
	s.mu.Lock()
	cmd, ok := s.traced[seq]
	if ok {
		delete(s.traced, seq)
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	kind := "%end"
	if l.Kind == controlmode.Error {
		kind = "%error"
	}
	sizeDebugf("reply #%d to %s: %s %s", seq, traceBody([]byte(cmd)), kind, traceBody(l.Data))
}

func (s *stream) close() {
	s.mu.Lock()
	s.closed = true
	s.traced = nil
	s.mu.Unlock()
}

// awaitUpTo raises awaitHigh to seq, monotonically: a later batch's floor
// never retreats one an earlier batch already set.
func (s *stream) awaitUpTo(seq uint64) {
	s.mu.Lock()
	if seq > s.awaitHigh {
		s.awaitHigh = seq
	}
	s.mu.Unlock()
}

// awaited reports whether seq may still be read by some batch's next(): a
// nonzero ordinal at or below awaitHigh.
func (s *stream) awaited(seq uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return seq != 0 && seq <= s.awaitHigh
}

// park sets aside the one reply routeWhile stopped reading at.
func (s *stream) park(seq uint64, l controlmode.Line) {
	s.mu.Lock()
	s.parked = &parkedReply{seq: seq, l: l}
	s.mu.Unlock()
}

// takeParked returns the parked reply and clears the slot, so a stale or
// matched reply is never handed out twice.
func (s *stream) takeParked() (parkedReply, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.parked == nil {
		return parkedReply{}, false
	}
	p := *s.parked
	s.parked = nil
	return p, true
}

// parkedSeq reports the parked reply's ordinal, 0 when the slot is empty.
func (s *stream) parkedSeq() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.parked == nil {
		return 0
	}
	return s.parked.seq
}

// dropParked discards a parked reply without returning it, for a point where
// no round-trip is in flight that could still read it.
func (s *stream) dropParked() {
	s.mu.Lock()
	s.parked = nil
	s.mu.Unlock()
}

// newRoundTrip builds the roundTrip seam over one control connection: the whole
// batch is written first, then each next() reads the reply block of the next
// command in issue order.
func newRoundTrip(reader lineReader, router *Router, async *asyncQueue, st *stream) roundTrip {
	return func(cmds ...string) replies {
		seqs, ok := st.stampAll(cmds...)
		if !ok {
			return func() (controlmode.Line, bool) { return controlmode.Line{}, false }
		}
		// Raise the floor before any reply is read: routeWhile checks it on
		// every line off the stream, including one that arrives before this
		// batch's own next() has run once (PaneSeeds' iterator reads lazily).
		if len(seqs) > 0 {
			st.awaitUpTo(seqs[len(seqs)-1])
		}
		i := 0
		return func() (controlmode.Line, bool) {
			// An index-out-of-range panic in a long-running daemon is worse than
			// one dead-batch report.
			if i >= len(seqs) {
				return controlmode.Line{}, false
			}
			seq := seqs[i]
			cmd := cmds[i]
			i++
			// One deadline per reply, not per batch: a wedge holds the first
			// unanswered reply, while a large PaneSeeds batch must be allowed its
			// many slow replies. A fired guard has already closed the connection,
			// so this read (and every later send) fails closed.
			disarm := st.armReply(cmd)
			l, ok := readReplyRouting(reader, router, async, st, seq)
			disarm()
			if st.stalledOut() {
				// A fired guard poisons the connection: never deliver whatever the
				// reader produced on its way out, since controlmode synthesizes a
				// terminal End for a block left open at EOF and that line is not
				// this command's reply.
				return controlmode.Line{}, false
			}
			return l, ok
		}
	}
}

// errWindowGone marks a readLayout reply that answered for a window other than
// the one asked about: the target window is gone (#826).
var errWindowGone = errors.New("window is gone")

// mirrorStartupWindows mirrors each remote window into its own local window.
// The launcher's initial window is a placeholder the first surviving remote
// window claims; the rest are appended. It returns the placeholder when no
// remote window claimed it.
//
// A remote window that closed before its readLayout (errWindowGone) is dropped
// and the rest are still mirrored (#837). Its placeholder, if it held one, is
// kept for the next window rather than killed, since it may be the session's
// last window.
//
// A placed host session's first window is the user's, never a placeholder:
// only the one a rebuild carried over (cfg.placeholder) is claimed, and with
// none every remote window gets a window of its own.
func mirrorStartupWindows(cfg Config, remoteWins []remoteWindow, send func(string), router *Router, waitHellos helloWaiter, cst *ctlState, reg *registry, cv *converger, rt roundTrip) (placeholder string, err error) {
	if cfg.Placed {
		placeholder = cfg.placeholder
	} else if placeholder, err = firstMirrorWindow(cfg); err != nil {
		return "", err
	}
	// Only captions up to the window that claims the placeholder are seen: its
	// setupWindow's respawn-pane replaces the loading pane with that window's
	// renderer. The rest are written anyway so a bridge whose first window
	// stalls says which one.
	for i, rw := range remoteWins {
		setPhase(cfg, "mirroring window %d/%d", i+1, len(remoteWins))
		localWin := placeholder
		if localWin == "" {
			localWin, err = createMirrorWindow(cfg)
			if err != nil {
				return "", err
			}
		}
		stampMirrorWindow(cfg, localWin, rw.name)
		mw := reg.add(rw.id, localWin)
		if err := setupWindow(cfg, send, router, waitHellos, cst, mw, cv, rt); err != nil {
			if !errors.Is(err, errWindowGone) {
				return "", err
			}
			fmt.Fprintf(os.Stderr, "daemon: mirror %s: %v\n", rw.id, err)
			reg.remove(rw.id)
			cv.forget(rw.id)
			cst.forgetWindow(rw.id)
			if localWin != placeholder {
				_ = cfg.LocalTmux("kill-window", "-t", localWin)
			}
			continue
		}
		if localWin == placeholder {
			placeholder = ""
		}
	}
	return placeholder, nil
}

// dropUnclaimedPlaceholder kills a startup placeholder no remote window
// claimed, once the caller knows the session is not about to go empty — an
// empty registry is already headed for teardown, which takes the whole
// session (placeholder included) with it.
func dropUnclaimedPlaceholder(cfg Config, reg *registry, placeholder string) {
	if placeholder == "" || reg.empty() {
		return
	}
	_ = cfg.LocalTmux("kill-window", "-t", placeholder)
	cfg.reflow()
}

// runMirror is one mirror's lifetime, from the first dial to teardown; Run
// calls it again when a reattach ends on a different tmux server.
func runMirror(cfg Config) error {
	// Arm (or disarm) the size trace before any send. Run never clears it, so a
	// re-open keeps whatever this process was launched with (#1266).
	sizeDebug.Store(cfg.SizeDebug)
	cfg.opts = newMirrorOpts()
	cfg.filter = newWindowFilter(cfg.Select)
	router := NewRouter()
	router.predict = newPredictShared(cfg.Predict)
	// Declared here rather than beside the registry below: the client-size send
	// that follows the first dial is the converger's first user.
	cv := newConverger()
	// hold separates the daemon's session lifetime from its connection lifetime
	// (#482). send, sendCtl and rt are stable closures over it, so the
	// goroutines that capture them — every renderer's input pump, the resize
	// watcher, the ctl accept loop — keep working across a re-dial rather than
	// having to be restarted onto the new connection.
	hold := &connHolder{}
	// send is the fire-and-forget form the mirror paths use; the ctl and resize
	// paths take sendCtl, since they act on whether the line was written.
	send := func(s string) { hold.send(s) }
	sendCtl := hold.send
	router.gfxWake = func() { sendCtl(wakeCmd(cfg.RemoteSession)) }
	rt := hold.roundTrip
	cfg.SendCtl = sendCtl

	term := cfg.View.Desired()
	c, err := dialConn(cfg)
	if err != nil {
		return err
	}

	// The identity read leads every attach, this one included, and runs on the
	// unverified connection — before bind, so nothing the far end says can reach
	// a sink. Here it only records: there is nothing yet to compare against, so
	// newSessionPin never tears down.
	//
	// The deadline it runs under matters even so: attach 1 has no retry budget
	// behind it — that is reattach's — so a far end that accepts the connection
	// and then never answers would park daemon startup here indefinitely. A
	// fired deadline has already closed the connection, so there is nothing
	// left to carry on over.
	disarm := armIdentityDeadline(c, cfg.identityTimeout())
	pin := newSessionPin(cfg, c.rt)
	if !disarm() {
		c.close()
		return fmt.Errorf("daemon: identity read for %s timed out", cfg.RemoteSession)
	}
	// Lifting stays off unless this identity read proves the remote needs it, so
	// a failed first read leaves every in-block line as body.
	if pin.identityKnown {
		c.adoptVersion(pin.identity.version)
	}
	c.bind(router)
	// A dial publishes the term it dialled (reattach's rule). Seed covered only
	// a process's first dial; a re-opened run's raise guard would otherwise
	// compare against the replaced connection's term.
	cfg.View.setAdvertised(term)
	hold.set(c)
	setPhase(cfg, "attached to %s", cfg.RemoteHost)

	// Size ownership needs the pinned session id to target the owner record.
	ownerOn := cfg.own != nil && pin.id != ""
	owner := ownerCtl{own: cfg.own, sessID: pin.id, rt: rt, send: sendCtl, cv: cv, view: cfg.View}
	env := relayEnv{target: cfg.RemoteSession}
	if ownerOn {
		env = owner.relayEnv()
	}
	// Ahead of every size assert on this client, which then recalculate with the
	// flags already in place. A process start is the user acting on this
	// controller; a re-open is not, nobody is at the keyboard.
	if ownerOn {
		if cfg.reopened {
			owner.reopened()
		} else {
			owner.claim()
		}
	}

	// The first thing the remote might act on: give this control client a size,
	// so a window created on the remote is born at the local client's size
	// instead of tmux's 80-column control-client default (#449). It follows the
	// identity read rather than leading it — nothing between the two creates a
	// window. watchLocalClient re-sends this slot only on a CHANGE, so a lost write
	// here has nothing to correct it — every window created afterwards is born
	// at the default — which is why the record is undone when the write did not
	// happen (#481).
	if w, h := cfg.LocalArea(); w > 0 && h > 0 && cv.need(clientSizeKey, w, h) && !sendCtl(ClientSizeCmd(w, h)) {
		cv.unrecord(clientSizeKey, w, h)
	}

	// Reconnect needs both a way to open another connection and a recorded
	// identity to check it against; without either the daemon stays single-shot,
	// exactly the behaviour before #482.
	reconnect := cfg.Dial != nil && pin.identityKnown

	// The implicit attach reply needs no draining: it is flagged 0, so the reply
	// reader skips it like any other block we did not ask for.
	//
	// Enumerate every window of the bridged remote session. Read BOTH index
	// and id: --window is an *index*, the registry is keyed by *id* (@N).
	//
	// These returns, and the identity timeout above, are the only ones that
	// precede teardown: nothing has been built yet to tear down, but Run dialled
	// this connection itself and so owes it a close.
	lw, ok := one(rt, cfg.filter.listCmd(cfg.RemoteSession))
	if !ok || lw.Kind == controlmode.Error {
		hold.close()
		return fmt.Errorf("daemon: list-windows for %s failed", cfg.RemoteSession)
	}
	remoteWins := cfg.filter.parse(string(lw.Data))
	if len(remoteWins) == 0 {
		hold.close()
		return fmt.Errorf("daemon: remote session %s has no windows", cfg.RemoteSession)
	}
	startupWins := remoteWins
	cfg.filter.noteListed(remoteWins)
	cfg.filter.excludeUnselected(cfg, router, rt)
	if cfg.filter != nil {
		startupWins = selectedWindows(remoteWins)
		if len(startupWins) == 0 {
			hold.close()
			return fmt.Errorf("daemon: no window of %s matches %s", cfg.RemoteSession, cfg.Select)
		}
	}

	// One-shot, here rather than in repair: Run() runs exactly once per bridge,
	// so this is what makes the report "once per bridge connect" (#545) with no
	// state of its own to track.
	themeAvailable, themeChecked := themeToggleAvailable(rt, cfg.RemoteSession)
	if themeChecked && !themeAvailable {
		notifyThemeMissing(cfg)
	}
	syncThemeOnConnect(rt, cfg, shouldSyncTheme(themeAvailable, themeChecked))
	// Once per bridge, like the probe above: tmux sets session_path at creation
	// and nothing a mirror follows changes it afterwards.
	sessionPath := readSessionPath(rt, cfg.RemoteSession)

	// A rebuild's dial ran with no listener up, so og-remote-open may have read
	// this daemon as dead and recreated the session under a daemon of its own:
	// this run must neither remove that daemon's socket nor stamp and respawn
	// into a session that is no longer the one it was launched into. The check
	// sits after the three remote reads above — each is a window in which
	// og-remote-open can recreate the session — and everything below it touches
	// the local session or its files.
	if cfg.reopened && !ownsLocalSession(cfg) {
		hold.close()
		return errNotOurs
	}
	// Stamped after the ownership check: a session og-remote-open recreated in
	// the reads above must not receive this mirror's session path. The bare name
	// is safe only because the check just proved it still stands.
	if sessionPath != "" {
		cfg.opts.set(cfg, "@bridge_session_path", sessionPath)
	}

	// Published here for the first attach; repair() (below) re-sends the same
	// read on every later one, since a capability change during an outage has
	// nobody else to tell the remote (R5). Sent unconditionally, empty value
	// included — a prior bridge from a sixel-capable terminal can have left
	// "sixel" in this same session's table, and skipping the write when this
	// one has nothing to say would leave that stale value standing and make
	// the remote emit graphics this proxy only drops. The cell size goes in
	// the same batch and is likewise unconditional: an unknown size unsets a
	// value an earlier bridge left behind. Both writes are guarded by the
	// size-owner record, so a controller that does not own the session leaves
	// the owner's values standing (#1035).
	sendCtl(env.publish(cfg.View)...)

	_ = os.Remove(cfg.SockPath)
	listener, err := net.Listen("unix", cfg.SockPath)
	if err != nil {
		hold.close()
		return fmt.Errorf("daemon: listen %s: %w", cfg.SockPath, err)
	}
	// The socket forwards keystrokes to the remote pane and streams its output,
	// so restrict it to the owning user.
	if err := os.Chmod(cfg.SockPath, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "daemon: chmod %s: %v\n", cfg.SockPath, err)
	}
	// Pidfile beside the socket: the launcher reads it to detect an already-live
	// bridge for this host:session (reuse instead of stacking a rival daemon)
	// and to tell a stale socket from one a running daemon still owns. Removed in
	// teardown so a clean exit leaves neither file behind.
	pidFile := cfg.SockPath + ".pid"
	if err := writeNoFollow(pidFile, []byte(fmt.Sprintf("%d", os.Getpid())), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "daemon: write pidfile %s: %v\n", pidFile, err)
	}
	connCh := make(chan helloConn, 64)
	cst := newMirrorCtlState(cfg.View, env.target, cfg.own, ownerOn)
	pin.unhandled = func() {
		if cst.handoff.take() {
			notifyHost(cfg, noticeSessionNotFollowed)
		}
	}
	// One query construction for the viewing identity, shared by the ctl
	// handler's raise below, watchLocalClient's re-resolve (R10) and the
	// startup seed in cmd/daemon/main.go, rather than building the
	// list-clients argv once per reader.
	resolveView := func() (ViewIdentity, bool) { return ResolveLocalViewIdentity(cfg.LocalTmuxOut, cfg.target()) }
	// Session-lifetime, like loopTick below and for the same reason: runConn
	// selects on its channel, so a seam built per attach would leak one
	// channel per reconnect and the loop could only watch the handle it can
	// see.
	replacer := newViewReplacer(cfg.View, resolveView, reconnect)
	// Session lifetime, like replacer and loopTick: runConn selects on its
	// timer, and one built per attach would leak a timer per reconnect.
	carousel := newCarouselProbe()
	// Session lifetime, like carousel: runConn selects on its timer too, and
	// it is set on cfg here, before any call that might invoke pumpInput (the
	// earliest is inside the mirror-window setup loop, well after this point
	// in Run's body) — cfg is a value parameter, so every later call site that
	// receives a copy of it carries the field once it is set here.
	death := newDeathNudge()
	cfg.RendererDied = death.wake
	// Stamped here for the same reason as RendererDied: every pumpInput is
	// started from a copy of cfg taken after this point.
	waker := newParkWaker()
	cfg.InputSeen = waker.poke
	// Window-set operations (reconcile, add, close, rename) run their local
	// execs under routeWhile so %output keeps flowing to the renderers;
	// pane-shaping paths keep cfg. See routeWhile and Config.routing.
	flowCfg := cfg.routing(func(fn func()) {
		if c := hold.get(); c != nil {
			c.routeWhile(fn)
			return
		}
		fn()
	})
	// The listener outlives a drop, so a keybind pressed mid-outage reaches
	// here and gets nacked by the closed stream rather than hanging. The nack
	// must carry a non-empty error or the keybind claims a gesture landed that
	// never did; `ping` is exempt by construction, since parseCtl returns an
	// empty request for it and submit therefore sends nothing — which is what
	// keeps og-remote-open reusing this bridge instead of stacking a second
	// daemon on the same socket.
	go acceptConns(listener, connCh, func(argv []string) error {
		return handleCtl(cst, replacer, carousel, argv, cfg.RemoteSession, cfg.LocalTmux, sendCtl)
	})

	// @bridge_sock is the carrier a keybind reads to reach this daemon. Stamped
	// on the session before any mirror window exists, so no gate can fire against
	// a bridge window whose session has no socket yet — and stamped by the daemon
	// rather than the launcher so the offline --test-local harness gets it too.
	// A placed host session gets none: it is the user's, and a session-level
	// reader would take it for a mirror session. Its windows carry their own.
	if cfg.LocalSess != "" && !cfg.Placed {
		_ = cfg.LocalTmux("set-option", "-t", cfg.LocalSess, "@bridge_sock", cfg.SockPath)
		// @bridge_host is what the session picker's Host column reads; the local
		// session name can't be split back into host+session (either may hold a "-").
		_ = cfg.LocalTmux("set-option", "-t", cfg.LocalSess, "@bridge_host", cfg.RemoteHost)
		_ = cfg.LocalTmux("set-option", "-t", cfg.LocalSess, "@bridge_session", cfg.RemoteSession)
	}
	// The launcher reuses a mirror session (#474), so a prior daemon killed
	// mid-outage — teardown would have taken the session with it — can leave
	// its disconnected badge behind on a session this one is now attached to.
	clearBridgeState(cfg)

	reg := newRegistry()
	// The one waiter every mirror path gets. connCh goes no further than this
	// closure: draining the stream while waiting needs the pump, and only Run
	// has it. unexpected hellos are reconnects that arrived mid-wait (a
	// respawn whose pane is not in this spawn set); collect them here and
	// rebind after waitHellos returns. rebindRenderer seeds via a round-trip,
	// and waitHellos is already the goroutine reading that stream.
	waitHellosFn := func(want []string) (map[string]net.Conn, error) {
		c := hold.get()
		if c == nil {
			return nil, fmt.Errorf("daemon: hello wait with no control connection")
		}
		var extras []helloConn
		out, err := waitHellos(c.pump.lines, router, c.async, c.st, connCh, want, helloTimeout, func(hc helloConn) {
			extras = append(extras, hc)
		})
		// Adopt extras even when the wait failed: closeConns already dropped
		// the want-set, and these panes reconnect independently of it.
		for _, hc := range extras {
			rebindRenderer(cfg, hc, send, router, reg, rt)
		}
		return out, err
	}
	// nudgePath is the file the @bridge_nudge option points at, touched by the
	// config's hooks; removed here so a stale touch from a prior daemon on this
	// same socket path can't be mistaken for a resize before the option is ever
	// published again.
	nudgePath := nudgePathFor(cfg)
	if !cfg.Placed {
		_ = os.Remove(nudgePath)
	}
	// stopWatch stops the resize watcher (started just before the main loop).
	// Declared here so teardown can close it; teardown runs exactly once per
	// Run return path, so a plain close is safe.
	stopWatch := make(chan struct{})
	// reveals is filled by the reveal watcher and drained by reseedRevealed.
	reveals := &revealQueue{}
	// sessionGone counts consecutive definite negatives from the local-session
	// probe the coarse tick runs. Session-lifetime, like the registry: a
	// reconnect does not bring a gone session back, so the count survives one.
	var sessionGone sessionGoneTracker
	// localSessionVanished records that this run is ending because the local
	// mirror session is gone (the tick's strikes; a placed teardown also asks
	// the pin and has-session itself). teardown then leaves the session name
	// alone — it belongs to nobody now, and a reopen that recreated it in the
	// gap must not have the fresh session killed out from under it. A placed
	// run still kills its registry windows left in other sessions.
	var localSessionVanished bool
	// ending is how the last reattach ended; teardown's final step reads it.
	var ending reattachEnd
	// Assigned once the mirror is up; teardown must drop the status files it
	// wrote, so it is declared ahead of the closure that captures it.
	var agents *agentShipper
	// Same reason for labels; and the coarse tick is created at the main loop,
	// which the three early returns below never reach, so teardown needs a
	// nil-guarded handle to stop it.
	var (
		labels   *labelShipper
		res      *resShipper
		projSnap *projectSnapShipper
		opener   *urlOpener
		loopTick *time.Ticker
	)
	// rebuilt is the placeholder a placed teardown left for the next run.
	var rebuilt string
	teardown := func() {
		close(stopWatch)
		clearPhase(cfg)
		unregisterResizeNudge(cfg)
		if !cfg.Placed {
			_ = os.Remove(nudgePath)
		}
		if agents != nil {
			agents.clear(cfg)
		}
		// Before the kill-session below, which is what makes the -u land: the
		// reg.all() loop between only unregisters sinks and closes conns.
		if labels != nil {
			labels.clear(cfg, reg)
		}
		if res != nil {
			res.clear(cfg)
		}
		if projSnap != nil {
			projSnap.clear()
		}
		if loopTick != nil {
			loopTick.Stop()
		}
		_ = listener.Close()
		_ = os.Remove(cfg.SockPath)
		// The pidfile names this same live process through the rebuild, so
		// og-remote-detach and the picker's stopBridgeDaemon SIGTERM it rather
		// than falling back to a bare kill-session under a half-built mirror;
		// the next run rewrites it.
		if ending != endReplaced {
			_ = os.Remove(pidFile)
		}
		for _, mw := range reg.all() {
			// Unregister closes each pane's output sink, stopping its pump
			// goroutine (mirrors closeWindow); then drop the renderer conns.
			// Floats included, or their sinks outlive the daemon they belong to.
			for _, id := range mw.allRemotePanes() {
				router.Unregister(id)
			}
			for _, c := range mw.conns {
				_ = c.Close()
			}
		}
		// Unset before hold.close(): the variable describes the *local*
		// terminal of a bridge that, after this closure returns, no longer
		// exists. A stale "sixel" read by someone who later attaches to this
		// remote session directly, from a terminal with no sixel, reproduces
		// the #319 garbage-on-screen symptom on a screen the bridge was never
		// part of. This is best-effort, not a guarantee: the dominant teardown
		// path is SIGTERM, whose signal handler kills the transport before Run
		// ever reaches this closure, so send here already fails closed and the
		// unset does not land — it only lands on Run's own early-return
		// teardowns, where the connection is still alive. A residue left by a
		// SIGKILL or a lost race is corrected by the next bridge's
		// unconditional RelayEnvCmd write above; a direct attach in that gap
		// can still read the stale value. The cell size is the same kind of
		// residue and gets the same treatment. With size ownership on, it is
		// unset only when no other control client is attached (#1035);
		// otherwise an exiting owner neutralises its own values until a
		// survivor's release republishes.
		if ownerOn {
			owner.envTeardown()
		} else {
			sendCtl(RelayEnvUnsetCmd(cfg.RemoteSession), CellEnvUnsetCmd(cfg.RemoteSession))
		}
		// Whichever connection is current, which after a reconnect is no longer
		// the one cfg.Ctl named.
		hold.close()
		if cfg.LocalSess == "" {
			return
		}
		// A placed run can end before the tick's strikes with its hub already
		// gone, where every pin-gated kill below refuses and a window moved
		// out of the hub would outlive the daemon. One has-session exit 1 is
		// not evidence on its own, so the pin must read notOwned too: a live
		// hub answers owned and costs this one probe.
		if localSessionVanished || (cfg.Placed && cfg.local.check(cfg) == notOwned && localSessionGone(cfg)) {
			if cfg.Placed {
				killVanishedHubWindows(cfg, reg)
			}
			return
		}
		// The host session is the user's: a placed mirror only ever removes
		// its own windows from it, and a rebuild carries its placeholder on.
		if cfg.Placed {
			switch ending {
			case endReplaced:
				rebuilt, _ = rebuildPlaceholder(cfg)
			case endGone:
				closeOwnWindows(cfg, tombstoneText(cfg.RemoteHost, cfg.RemoteSession))
			default:
				killOwnWindows(cfg)
			}
			return
		}
		switch ending {
		case endReplaced:
			resetMirrorSession(cfg)
		case endGone:
			tombstoneMirror(cfg, tombstoneText(cfg.RemoteHost, cfg.RemoteSession))
		default:
			_ = cfg.LocalTmux("kill-session", "-t", cfg.LocalSess)
		}
	}

	// Before the mirror windows exist, not after they are all set up: the touch
	// only writes one option, so publishing it early costs nothing, while
	// publishing it late drops every resize landing during setup — and setup is
	// the slow part, spanning a spawn/hello/seed round-trip per window plus the
	// reconcile below. A dropped nudge is not lost work but a 30s wait for
	// resizeFallbackInterval, which is the delay the nudge exists to avoid.
	registerResizeNudge(cfg, nudgePath)

	// Mirror each remote window into its own local window. The first reuses the
	// launcher's initial window; the rest are appended.
	placeholder, err := mirrorStartupWindows(cfg, startupWins, send, router, waitHellosFn, cst, reg, cv, rt)
	if err != nil {
		teardown()
		return tornDown{err}
	}

	// Select the initially-requested window. RemoteWindow is a window INDEX
	// (not an id), so resolve index -> id -> local window via the enumerated
	// list; never treat it as id "@<idx>". A placed mirror selects nothing:
	// the host session's current window is the user's, not the remote's.
	if initWin, ok := localWinForRemoteIndex(remoteWins, reg, cfg.RemoteWindow); ok && !cfg.Placed {
		_ = cfg.LocalTmux("select-window", "-t", initWin)
	}

	// Re-read the remote once setup is done. Names were captured by the single
	// enumeration above, but setup spans a spawn/hello/seed round-trip per
	// window and reads its replies with the plain skip reader — so every
	// %window-renamed the remote emits in that interval is discarded (B3). A
	// remote whose windows rename as their shells settle (or, on a real
	// tmux-og host, on every automatic-rename tick) would otherwise keep the
	// name it happened to have at attach for the life of the mirror. Reconcile
	// re-asserts each name from ground truth, and ends in a reflow.
	reconcileWindows(flowCfg, send, router, waitHellosFn, cst, reg, cv, rt)
	if reg.empty() {
		teardown()
		return nil
	}
	dropUnclaimedPlaceholder(cfg, reg, placeholder)
	sweepStrayOwnWindows(cfg, reg)

	// Re-converge the remote whenever the local client resizes. A local resize
	// emits no control-stream event, so poll (cheaply — see watchLocalClient);
	// teardown closes stopWatch and unsets the option registered above.
	nudged := func() (time.Time, bool) {
		fi, err := os.Stat(nudgePath)
		if err != nil {
			return time.Time{}, false
		}
		return fi.ModTime(), true
	}
	// watchReveal marks it, watchLocalClient consumes it (#1266).
	geom := &geomSignal{}
	// The same tick drives the viewing-identity re-resolve (R10), through the
	// resolveView built above.
	ticker := time.NewTicker(resizePollInterval)
	go func() {
		defer ticker.Stop()
		watchLocalClient(cfg.LocalArea, nudged, geom.take, func() string { return localActiveWindow(cfg) }, resolveView, cfg.View, env, reg, cv, sendCtl, stopWatch, ticker.C)
	}()

	// Re-seed mirror panes a local client starts displaying (see watchReveal).
	if cfg.LocalSess != "" {
		isMirror := func(localWin string) bool {
			for _, mw := range reg.all() {
				if mw.localWin == localWin {
					return true
				}
			}
			return false
		}
		// Only marks a claim wanted and wakes the main loop, which claims.
		var activity func(rows []activityRow, now int64)
		if ownerOn {
			activity = cfg.own.noteActivity
		}
		revealTicker := time.NewTicker(resizePollInterval)
		go func() {
			defer revealTicker.Stop()
			watchReveal(func() (string, error) { return cfg.LocalTmuxOut(clientViewsArgs(cfg.target())...) }, isMirror, cfg.Placed, reveals, func() bool { return sendCtl(wakeCmd(cfg.RemoteSession)) }, activity, geom, stopWatch, revealTicker.C)
		}()
	}

	// Ship the remote's agent state into the local claude-status tree, its
	// window labels onto the mirror windows as @bridge_* options, and the remote
	// session's own CPU/mem figures onto the mirror session.
	skew := remoteClockSkew(rt)
	agents = newAgentShipper(cfg.LocalSess, skew)
	labels = newLabelShipper()
	res = newResShipper(pin.id, skew)
	projSnap = newProjectSnapShipper(cfg.RemoteHost, skew)
	opener = newURLOpener(cfg, pin.id, cfg.OpenURL)
	// Subscriptions are per control client, so this runs once per attach — here
	// for the first one, and at the end of repair for every reconnect. The two
	// shippers with a poll mode keep polling if the remote refuses; res has
	// none, and could not trust the answer anyway — a spec tmux cannot
	// parse is dropped with no %error. opener re-seeds and re-registers the
	// og_open subscription the same way.
	subscribe := func() {
		labels.subscribed, agents.subscribed, _ = subscribeFormats(rt)
		sendSubscription(rt, projectSnapSubName, "", projectSnapFormat)
		opener.connect(rt)
		if ownerOn {
			sendSubscription(rt, ownerSubName, "", ownerSelfFormat)
		}
		if cfg.filter != nil && cfg.filter.sel.subscribes() {
			cfg.filter.subscribed = sendSubscription(rt, selectSubName, "@*", "#{window_id}|"+cfg.filter.sel.flag())
		}
	}
	subscribe()
	// Session-lifetime like the tick: a sweeper built per attach would restart
	// its floor on every reconnect.
	sweeper := &windowSweeper{}

	// selectedBeforeAdd is the remote window a %session-window-changed named
	// before its own %window-add: a `new-window` without -d emits the select
	// first, so the registry cannot translate it yet. The WindowAdd branch
	// follows it once the mirror exists.
	var selectedBeforeAdd string

	// dispatch handles one notification, whether it came straight off the stream
	// or a reply reader queued it while awaiting a reply. It reports whether the
	// bridge is finished. Only the main loop calls it: several branches run their
	// own round-trips, which must not nest inside another.
	dispatch := func(l controlmode.Line, burst bool) (done bool) {
		switch l.Kind {
		case controlmode.Output:
			router.Route(l.Pane, l.Data)
		case controlmode.LayoutChange:
			if len(l.Args) > 0 {
				if mw, ok := reg.byRemoteID(l.Args[0]); !ok {
					cfg.filter.excludeLayoutPanes(router, l)
				} else {
					if dispatchLayoutChange(cfg, mw, l, burst, send, router, waitHellosFn, cst, cv, rt) {
						retireMirror(cfg, send, router, waitHellosFn, cst, reg, cv, rt, l.Args[0])
					}
				}
			}
		case controlmode.WindowRenamed:
			if len(l.Args) > 0 {
				if mw, ok := reg.byRemoteID(l.Args[0]); ok {
					applyMirrorName(flowCfg, mw.localWin, string(l.Data))
					flowCfg.reflow()
				}
			}
		case controlmode.SessionChanged:
			return pin.apply(l, reg, router, rt)
		case controlmode.SessionWindowChanged:
			argv, ok := translateWindowNotification(l, reg)
			switch {
			case ok:
				selectedBeforeAdd = ""
				if hostCurrentIsOwn(cfg) {
					cst.handoff.disarm()
					_ = cfg.LocalTmux(argv...)
				}
			case len(l.Args) > 1 && (pin.id == "" || l.Args[0] == pin.id):
				if cfg.filter.excludes(l.Args[1]) {
					if cst.handoff.take() {
						notifyHost(cfg, noticeWindowNotMirrored)
					}
					break
				}
				selectedBeforeAdd = l.Args[1]
			}
		case controlmode.WindowAdd:
			if len(l.Args) > 0 {
				addWindow(flowCfg, send, router, waitHellosFn, cst, reg, cv, rt, l.Args[0])
				if l.Args[0] == selectedBeforeAdd {
					selectedBeforeAdd = ""
					argv, ok := translateWindowNotification(controlmode.Line{Kind: controlmode.SessionWindowChanged, Args: []string{"", l.Args[0]}}, reg)
					switch {
					case !ok:
						if cst.handoff.take() {
							notifyHost(cfg, noticeWindowNotMirrored)
						}
					case hostCurrentIsOwn(cfg):
						cst.handoff.disarm()
						_ = cfg.LocalTmux(argv...)
					}
				}
			}
		case controlmode.WindowClose:
			if len(l.Args) > 0 {
				if closeWindowIfGone(flowCfg, router, cst, reg, cv, rt, l.Args[0]) {
					return reg.empty()
				}
			}
		case controlmode.WindowPaneChanged:
			// The remote's active pane moved. The echo guards decide whether this
			// is our own select-pane coming back or a genuine external change that
			// local focus must follow (focus.go).
			if len(l.Args) > 1 {
				if mw, ok := reg.byRemoteID(l.Args[0]); ok {
					if pane, follow := cst.applyRemoteFocus(mw.remoteID, l.Args[1]); follow {
						focusLocalPane(cfg, cst, mw, mw.remotePanes, pane)
					}
				}
			}
		case controlmode.SubscriptionChanged:
			// Queued, not applied: the loop coalesces a burst — see
			// queuedApplyDue.
			if v, ok := subscriptionValue(l, labelSubName); ok {
				labels.queue(v)
			}
			if v, ok := subscriptionValue(l, agentSubName); ok {
				agents.queue(v)
			}
			if v, ok := subscriptionValue(l, resSubName); ok && len(l.Args) > 1 {
				res.queue(l.Args[1], v)
			}
			if v, ok := subscriptionValue(l, projectSnapSubName); ok {
				projSnap.queue(v)
			}
			// Handled immediately — opener.handle issues no round-trip, unlike
			// the shippers above, which queue for the coalescing loop.
			if v, ok := subscriptionValue(l, openSubName); ok && len(l.Args) > 1 {
				opener.handle(l.Args[1], v)
			}
			// Queued like the shippers: only the newest report is reconciled.
			if v, ok := subscriptionValue(l, ownerSubName); ok && ownerOn {
				cfg.own.queueReport(v)
			}
			// Only marks a reconcile due: the main loop's list-windows snapshot
			// decides what is added or closed.
			cfg.filter.observe(l)
		case controlmode.Pause:
			if len(l.Args) > 0 {
				handlePause(router, rt, l.Args[0])
			}
		case controlmode.Continue:
			// tmux writes %continue only in answer to the refresh-client -A
			// :continue that handlePause sent, and handlePause reseeds from that
			// reply. Acting here too would reseed twice.
		case controlmode.Exit:
			return true
		case controlmode.ClientDetached:
			if ownerOn && len(l.Args) > 0 {
				owner.detached(l.Args[0])
			}
		case controlmode.ClientSessionChanged:
			if ownerOn && len(l.Args) > 1 {
				owner.sessionChanged(l.Args[0], l.Args[1])
			}
		case controlmode.Other, controlmode.Begin, controlmode.End, controlmode.Error:
			// Reply framing and unmodelled lines: reply readers consume them.
		}
		return false
	}

	// settle runs the queued notifications and the reconcile intents a ctl
	// request registered, until neither has anything left: each dispatch and each
	// reconcile does round-trips of its own, which can queue more of both. It
	// takes the connection rather than reaching through hold, because the queue
	// it drains is the one this connection's reply readers fill.
	settle := func(c *ctlConn) (done bool) {
		for {
			wantWindows, layouts, reseeds := cst.takeIntents()
			if len(c.async.lines) == 0 && !wantWindows && len(layouts) == 0 && len(reseeds) == 0 {
				return false
			}
			if c.async.drain(dispatch) {
				return true
			}
			if wantWindows {
				reconcileWindows(flowCfg, send, router, waitHellosFn, cst, reg, cv, rt)
				if reg.empty() {
					return true
				}
			}
			for remoteID, sent := range layouts {
				// A layout intent for a window reconcileWindows just closed has
				// nothing to reconcile.
				if mw, ok := reg.byRemoteID(remoteID); ok {
					mw.noteLocalLayout(sent)
					if reconcileLayout(cfg, mw, send, router, waitHellosFn, cst, cv, rt) {
						retireMirror(cfg, send, router, waitHellosFn, cst, reg, cv, rt, remoteID)
					}
				}
			}
			// After the layout loop, never before: a respawn-window's reconcile
			// removes the lost renderers first, so the re-seed reaches the
			// panes that survive. A window the reconcile retired is gone.
			for _, remoteWin := range reseeds {
				reseedWindow(reg, router, rt, remoteWin, "after respawn")
			}
		}
	}

	// nil unless ownership is on, and a nil channel never fires.
	var ownWake <-chan struct{}
	if ownerOn {
		ownWake = cfg.own.wake
	}
	// runConn is the main loop for one control connection, from a live attach to
	// whichever of the endings finishes it.
	runConn := func(c *ctlConn) connVerdict {
		// pause-after is per control client, so a fresh connection has never
		// been told; re-armed here rather than in repair for the reason the
		// send site below documents.
		pauseAfterSet := false
		// Setup's reads skip notifications, so a client that attached meanwhile
		// never reached sessionChanged; enforce's read refreshes the membership.
		if ownerOn && cfg.own.isOwner() {
			owner.enforce()
		}
		for {
			// Settling before the blocking read is what makes a ctl gesture land
			// without a timer: nextLine wakes on any line, and by the time it
			// returns the intent is already registered, so the next pass through here
			// drains it. It also picks up whatever window setup queued.
			//
			// No operation is in flight at the top of a pass, so a parked
			// reply's reader has gone.
			c.st.dropParked()
			if settle(c) {
				return connEnd
			}
			if ownerOn {
				owner.applyReport()
				// loopTick bounds how late a due release can go out.
				owner.releaseDue(time.Now())
				if cfg.own.takeClaim() {
					owner.claimIfStale()
				}
			}
			// Same wake-up for an agent, which redraws its pane before it changes
			// state; a window option carries no such traffic, which is what the
			// tick below is for.
			gen := reg.gen()
			// A subscription snapshot arrives as one notification per object and
			// this loop runs a pass per line, so the shippers hold their queued
			// rows while more lines are already buffered — see queuedApplyDue.
			drained := len(c.pump.lines) == 0
			agents.flush(cfg, rt, gen, drained)
			labels.flush(cfg, reg, rt, gen, drained)
			// Marked before the read, so a failed or empty one waits a floor
			// rather than re-reading on every pass.
			if now := time.Now(); cfg.filter.due(now, drained) {
				cfg.filter.reconciled(now)
				reconcileWindows(flowCfg, send, router, waitHellosFn, cst, reg, cv, rt)
				if reg.empty() {
					return connEnd
				}
			}
			res.flush(cfg)
			projSnap.flush()
			sweeper.sweep(cfg, send, router, waitHellosFn, cst, reg, cv, rt)
			reseedDropped(router, rt)
			reseedReshaped(router, rt)
			seedPredictModels(router, rt)
			reseedRevealed(reg, router, rt, reveals)
			reseedOwedReplays(reg, router, rt, reveals)
			// Enable pause-after only now that every window is set up. Setup does
			// drain the stream (its round-trips route, and so does the hello wait),
			// but only dispatch runs handlePause — so a %pause arriving mid-setup is
			// merely queued, and its pane would sit paused with no %continue re-seed
			// until setup finished (a deadlock offline bats can't catch). A
			// reattach is a setup pass too, hence the send site being here and not
			// in repair.
			if !pauseAfterSet {
				pauseAfterSet = true
				if cfg.PauseAfterSecs > 0 {
					send(fmt.Sprintf("refresh-client -f pause-after=%d", cfg.PauseAfterSecs))
				}
			}
			select {
			case l, ok := <-c.pump.lines:
				if !ok {
					return c.connStreamEnded(dispatch)
				}
				// Every line taken off this channel must claim its ordinal or the
				// count falls behind sent and no later round-trip recognises its own
				// reply — the guarantee nextLine gives the other readers, and what
				// waitHellos does explicitly for the same reason.
				claimSeq(l, c.st)
				if dispatch(l, false) {
					return connEnd
				}
			case hc := <-connCh:
				// waitHellos is not running here; a hello is a renderer that
				// redialed (bare respawn-pane keeps argv and reconnects).
				rebindRenderer(cfg, hc, send, router, reg, rt)
			case <-carousel.C():
				// A carousel press that found no images changes nothing the
				// mirror can see, so its own reply block is the last thing
				// that would wake this loop — hence a timer of its own rather
				// than waiting out mainLoopTickInterval to tell the user.
				carousel.poll(cfg, rt, sendCtl)
			case <-loopTick.C:
				// A remote window-option change produces no stream traffic at all,
				// so falling through to the top is the only thing that polls it.
				//
				// The same tick asks the one liveness question none of the other
				// endings covers: is the LOCAL mirror session still there? The
				// registry's window ids are remote and all still present, and the
				// control connection is healthy, so a session that has permanently
				// gone reads identically to a transient blip and the daemon runs
				// (keeping its control client, and so the remote's per-window size
				// clamp, in force) forever (#680). Two consecutive definite
				// negatives, so a single spurious one cannot take a healthy mirror
				// down; localSessionGone already refuses a question that could not
				// be asked.
				if sessionGone.observe(localSessionGone(cfg)) {
					localSessionVanished = true
					return connEnd
				}
			case <-replacer.C():
				// The gesture that raised this deliberately sends no command of
				// its own (R6), so nothing else would bring the loop back here
				// before mainLoopTickInterval — every other ctl request rides
				// its own reply block back. The replacement itself runs in the
				// attach loop, the only place a round-trip may run.
				return connReplace
			case <-death.C():
				// deathSweepDelay has now elapsed since the first connection close in
				// this batch, giving tmux time to settle pane_dead. force() ensures
				// the sweep below actually runs this pass instead of being floored by
				// windowSweepInterval — a bare wake-up with no force can be silently
				// swallowed by that floor, which would leave this no faster than the
				// mainLoopTickInterval backstop it exists to shortcut.
				death.fired()
				sweeper.force()
			case <-ownWake:
				// Activity wants a claim; the top of the pass makes it.
			}
		}
	}

	// repair brings the mirror back to remote ground truth after a re-attach,
	// reporting whether it still stands. Every step runs on the main-loop
	// goroutine, the only place a round-trip may run, and the order is
	// load-bearing throughout — see the design spec.
	//
	// Load-bearing, but not exclusive: reattach publishes the connection before
	// calling this, so a watchLocalClient tick can land in the same converger slots
	// mid-pass. Tolerated — cv.reset can only discard a fact this pass re-asserts
	// anyway — and nothing drains the pump until the first round-trip below,
	// which follows the resume loop.
	repair := func() bool {
		// A non-owner must be flagged before its first size assert, or it snaps
		// the windows to its size. Hence before cv.reset too: once every cv.need
		// is true, a watchLocalClient tick during this read would assert on the
		// still-unflagged client.
		if ownerOn {
			owner.reconnected()
		}
		// The converger caches what THIS control client told the remote, and the
		// fresh one has told it nothing. Reset wholesale rather than invalidating
		// a key: only setupWindow and watchLocalClient write it, and neither runs for
		// a window that survived the outage, so nothing else would re-assert
		// those per-window caps. watchLocalClient also records before it sends, so a
		// local resize during the outage left the converger believing a size the
		// remote was never told — carried across, it is not merely stale but
		// actively wrong, and every symptom is a silently 80-column mirror.
		cv.reset()
		// Every step below is serialized ssh round-trips on this goroutine, so
		// the window the user is looking at goes first in each of them (#557).
		activeWin := localActiveWindow(cfg)
		w, h := cfg.LocalArea()
		if w > 0 && h > 0 && cv.need(clientSizeKey, w, h) && !sendCtl(ClientSizeCmd(w, h)) {
			cv.unrecord(clientSizeKey, w, h)
		}
		// These draw %error blocks for windows that died during the outage, since
		// reconcileWindows has not pruned them yet. Inert, and deliberately so:
		// they are fire-and-forget sends, and claimSeq claims End *or* Error
		// carrying ClientCommandFlag, so the ordinals stay exact. Do not route
		// them through a round-trip that treats Kind == Error as fatal.
		for _, remoteID := range activeFirst(reg, activeWin, reg.remoteIDs()) {
			if cv.need(remoteID, w, h) && !sendCtl(ConvergeCmd(remoteID, w, h)) {
				cv.unrecord(remoteID, w, h)
			}
		}
		// %pause is per-control-client state: the new client will never send the
		// paired %continue, so a sink left paused drops every frame forever —
		// and takeDirty skips a paused sink, putting it beyond reseedDropped's
		// reach too. Resume before the reseed below is enqueued into it.
		for _, mw := range reg.all() {
			for _, id := range mw.remotePanes {
				if s := router.sink(id); s != nil {
					s.resume()
				}
			}
		}
		reconcileWindows(flowCfg, send, router, waitHellosFn, cst, reg, cv, rt)
		if reg.empty() {
			return false
		}
		// Asked outright here, where the live path asks only of a pass that
		// already failed (#487): an outage is the one stretch in which a local
		// window can die with no %layout-change to discover it on, since the
		// stream those arrive on is down and the remote need never touch that
		// window again. Short-circuited before reconcileLayout so a doomed pass
		// does not spray commands at a window that is already gone.
		//
		// Iterated by id rather than over reg.all(): retireMirror reconciles the
		// whole registry, so a *mirrorWindow taken before it ran may no longer
		// be the entry for that remote window.
		for _, remoteID := range activeFirst(reg, activeWin, reg.remoteIDs()) {
			mw, ok := reg.byRemoteID(remoteID)
			if !ok {
				continue
			}
			if localWindowGone(cfg, mw.localWin) ||
				reconcileLayout(cfg, mw, send, router, waitHellosFn, cst, cv, rt) {
				retireMirror(cfg, send, router, waitHellosFn, cst, reg, cv, rt, remoteID)
			}
		}
		if reg.empty() {
			return false
		}
		// reconcileLayout early-returns on an unchanged layout, so it cannot be
		// relied on for the repaint; and output produced while disconnected was
		// dropped by the remote, not buffered.
		reseedPanes(reg, router, rt, activeWin, "after reattach")
		skew := remoteClockSkew(rt)
		agents.reskew(skew)
		res.reskew(skew)
		projSnap.reskew(skew)
		// Before the re-subscribe below, whose re-report is the only thing that
		// puts the figures back: reattach dropped the stamp, and a shipper that
		// still remembered writing it would suppress the write as unchanged.
		res.reset()
		projSnap.reset()
		// Last, and after the registry has settled: the fresh client carries no
		// subscriptions, and re-subscribing re-reports every window and pane —
		// so this doubles as the label/agent-state half of the repair.
		subscribe()
		// R5's second half: the remote session's environment table survives
		// the outage (same server — see newSessionPin above), so the only gap
		// this closes is a capability change that happened WHILE disconnected
		// — watchLocalClient's own immediate publish had no live connection to
		// send it on. Re-sent unconditionally, same as the one-shot at Run()'s
		// own startup and for the same reason: a stale value must not stand.
		// Guarded by the size-owner record like the startup publish, so a
		// non-owner's write does not land (#1035).
		sendCtl(env.publish(cfg.View)...)
		syncThemeOnConnect(rt, cfg, shouldSyncTheme(themeAvailable, themeChecked))
		return true
	}

	// Session-lifetime, not per attach: runConn selects on it, but a ticker built
	// per attach would leak one per reconnect, and teardown can only stop the
	// handle it can see.
	loopTick = time.NewTicker(mainLoopTickInterval)

	// park holds an unreachable mirror open until the user comes back to it,
	// answering parkWoken to buy one more reattach cycle and parkStop to tear
	// down. It blocks this goroutine — nothing else may round-trip while parked
	// anyway, and every other goroutine (renderers, ctl, the resize watcher)
	// keeps running off the empty connHolder slot.
	dimmed := false
	afterProbe := false
	park := func() parkVerdict {
		// A re-park straight after a failed probe finds the windows still
		// dimmed and the badge still parked, so it stays quiet. Consumed here,
		// and cleared by the attach loop when a probe reconnects.
		quiet := afterProbe
		afterProbe = false
		// Armed before the badge goes up: a key pressed the instant it says
		// "press a key" must not land in a disarmed waker and vanish.
		waker.arm()
		defer waker.disarm()
		setBridgeState(cfg, bridgeStateParked)
		if !quiet {
			dimMirror(cfg, reg)
			dimmed = true
		}
		// waiting/error/denied never fade on their own, so an unbounded park
		// would otherwise report a remote agent needing input indefinitely.
		// The repair's re-subscribe re-stamps every row, since clear forgets
		// what was written.
		agents.clear(cfg)
		if !quiet {
			fmt.Fprintf(os.Stderr, "daemon: %s unreachable; parked until the mirror is focused or typed into\n", cfg.RemoteHost)
		}
		focus := focusEdge{nudged: nudged, viewing: func() bool { return localViewing(cfg) }}
		focus.reset()
		ft := time.NewTicker(parkFocusInterval)
		defer ft.Stop()
		probe := time.NewTicker(cfg.parkProbeEvery())
		defer probe.Stop()
		for {
			select {
			case <-probe.C:
				fmt.Fprintf(os.Stderr, "daemon: %s: probing\n", cfg.RemoteHost)
				afterProbe = true
				return parkProbe
			case <-waker.C():
				fmt.Fprintf(os.Stderr, "daemon: %s: waking on input\n", cfg.RemoteHost)
				return parkWoken
			case <-cfg.Shutdown:
				return parkStop
			case <-ft.C:
				if focus.poll() {
					fmt.Fprintf(os.Stderr, "daemon: %s: waking on focus\n", cfg.RemoteHost)
					return parkWoken
				}
			case <-loopTick.C:
				// runConn's tick is not running while parked, and a park is
				// unbounded, so the #680 probe has to run here too.
				if sessionGone.observe(localSessionGone(cfg)) {
					localSessionVanished = true
					return parkStop
				}
			}
		}
	}

	if cfg.reopened {
		go showReopenNotice(cfg, nudged, stopWatch)
	}

attach:
	for {
		switch runConn(c) {
		case connReplace:
			next, outcome := replaceConn(cfg, router, hold, pin.identity, reg, repair)
			// After replaceConn returns, on every outcome: the Advertised
			// write happens at its publish point, so clearing the flag any
			// earlier would let a press in that window read the stale value
			// and raise a second, redundant dial and repair().
			replacer.done()
			switch outcome {
			case replaced:
				c = next
			case notReplaced:
				// Nothing was closed — c is still the mirror's connection, so
				// re-enter the loop on it and the gesture merely cost a dial.
			case mirrorGone:
				break attach
			}
		case connDrop:
			// A raise that lost runConn's select to this drop is moot, and
			// leaving it queued costs a redundant dial and reseed right after
			// the outage's own — see viewReplacer.cancel.
			replacer.cancel()
			if !reconnect {
				break attach
			}
			projSnap.clear()
			if c, ending = reattach(cfg, router, hold, pin.identity, repair, park); c == nil {
				// A reset or tombstone is for this mirror's own session only;
				// with it gone there is nothing to rebuild into, so end as for
				// a vanished session and leave the name alone (#680).
				if ending != endTeardown && !ownsLocalSession(cfg) {
					ending = endTeardown
					localSessionVanished = true
				}
				break attach
			}
			// The dial that just succeeded read View.Desired, so a raise that
			// landed while parked or reconnecting would only cost a second dial
			// and repair for nothing.
			replacer.cancel()
			if dimmed {
				undimMirror(cfg, reg)
				dimmed = false
			}
			// A probe that reconnected never reached park again to consume
			// this, and the next outage's park must dim what was just undimmed.
			afterProbe = false
		default:
			// connEnd: the remote ended this control client, the local mirror
			// session is gone, the mirror was left with no windows, or the pinned
			// remote session was destroyed — either way there is nothing to
			// re-dial into.
			break attach
		}
	}
	teardown()
	if ending == endReplaced {
		if cfg.Placed {
			return serverReplaced{placeholder: rebuilt}
		}
		return errServerReplaced
	}
	return nil
}

// setupWindow runs the per-window plan/spawn/hello/seed pipeline for mw: it
// reads the remote window's layout, shapes mw.localWin to match, spawns one
// renderer per pane, waits for their Hellos, then seeds each and wires it into
// the router. It records the remote pane ids and their conns on mw.
//
// For a 1-pane remote window this is exactly M1's behavior — no split, one
// renderer, matching dims — since PlanWindow emits zero splits for a 1-pane
// layout.
func setupWindow(cfg Config, send func(string), router *Router, waitHellos helloWaiter, cst *ctlState, mw *mirrorWindow, cv *converger, rt roundTrip) error {
	mw.spawned = false
	// Cap the remote window at what the local clients can show before reading
	// its layout, so the layout that gets mirrored is the converged one. The
	// opt-out first, and unconditionally: it is a property of the window's whole
	// life, not of a size, so a re-setup of a window whose size the converger
	// already records must still assert it.
	send(AggressiveResizeOffCmd(mw.remoteID))
	// Same shape and the same reason to be unconditional: a property of the
	// window's whole life, and the only client the mirrored session has is a
	// control client, which no visibility test passes (#529).
	send(PassthroughAllCmd(mw.remoteID))
	// reg.add publishes the window before this runs, so watchLocalClient can already
	// have capped it — a cap tmux discarded, since the opt-out above had not
	// landed yet, and which cv.need would then read as asserted. Changing a
	// window's sizing eligibility invalidates any record made against it by
	// definition: whatever was recorded was recorded against a window that could
	// not accept it.
	cv.forget(mw.remoteID)
	if w, h := cfg.LocalArea(); cv.need(mw.remoteID, w, h) {
		if _, ok := one(rt, ConvergeCmd(mw.remoteID, w, h)); !ok {
			cv.unrecord(mw.remoteID, w, h)
		}
	}

	L, remoteActive, zoomed, err := readLayout(rt, cfg, mw.remoteID)
	if err != nil {
		return err
	}

	// Apply the mirror shape to the local window.
	for _, c := range PlanWindow(mw.localWin, L) {
		if err := cfg.LocalTmux(c...); err != nil {
			return fmt.Errorf("daemon: apply mirror for %s: %w", mw.remoteID, err)
		}
	}

	mw.remotePanes = RemotePaneOrder(L)
	mw.layout = L.Raw // PlanWindow's last command is this select-layout
	cst.setWindowPanes(mw.remoteID, mw.remotePanes)

	// PlanWindow's splits create panes in RemotePaneOrder position (see
	// mirror.go), so the tiled list lines up index-for-index with remotePanes.
	if err := refreshLocalPanes(cfg, mw); err != nil {
		return fmt.Errorf("daemon: mirror panes for %s: %w", mw.remoteID, err)
	}
	if assertMirrorZoom(cfg, mw, zoomed, remoteActive, mw.remotePanes) {
		mw.appliedZoom = zoomed
	}
	if len(mw.localPanes) != len(mw.remotePanes) {
		return fmt.Errorf("daemon: mirror for %s: %d local panes for %d remote",
			mw.remoteID, len(mw.localPanes), len(mw.remotePanes))
	}
	// Past here respawn-pane -k has killed any kept pane's old renderer; a
	// mid-spawn failure must not merge that dead conn back.
	mw.spawned = true
	for i, remotePane := range mw.remotePanes {
		if err := spawnRenderer(cfg, mw.localPanes[i], remotePane); err != nil {
			return fmt.Errorf("daemon: spawn renderer for %s: %w", remotePane, err)
		}
	}

	// Collect a hello for every remote pane (any order) before seeding —
	// seeding is sequential over the single control stream, so all renderers
	// must be connected (and hence writable) first.
	byRemote, err := waitHellos(mw.remotePanes)
	if err != nil {
		return err
	}
	maps.Copy(mw.conns, byRemote)

	// Seed every connected pane in one batch. Panes that never hello'd are
	// filtered out rather than skipped in the loop, so no command is issued for
	// a pane nobody will wire; idxs carries each batch entry back to its
	// position in remotePanes, which is the index space L.Panes uses.
	paneIDs := make([]string, 0, len(mw.remotePanes))
	idxs := make([]int, 0, len(mw.remotePanes))
	for i, remotePane := range mw.remotePanes {
		if mw.conns[remotePane] == nil {
			continue // didn't connect; the hello wait reported the shortfall
		}
		paneIDs = append(paneIDs, remotePane)
		idxs = append(idxs, i)
	}
	wired := make([]bool, len(paneIDs))
	PaneSeeds(rt, paneIDs, func(i int, seed []byte, err error) {
		idx := idxs[i]
		remotePane := paneIDs[i]
		wired[i] = wireRenderer(router, mw.conns[remotePane], remotePane, seed, err,
			L.Panes[idx], cfg.graphicsFor(remotePane))
	})

	for i, remotePane := range paneIDs {
		if wired[i] {
			go pumpInput(mw.conns[remotePane], remotePane, send, cfg.paster(), cfg.RendererDied, cfg.InputSeen, sinkResolver(router, remotePane))
			continue
		}
		// A sole pane's failure is fatal: this error is what makes addWindow /
		// mirrorNewWindow tear the half-created mirror window down instead of
		// leaving a blank one behind a live registry entry.
		if len(mw.remotePanes) == 1 {
			router.Unregister(remotePane)
			if c := mw.conns[remotePane]; c != nil {
				_ = c.Close()
			}
			delete(mw.conns, remotePane)
			return fmt.Errorf("daemon: seed failed for sole pane %s", remotePane)
		}
		go pumpInput(mw.conns[remotePane], remotePane, send, cfg.paster(), cfg.RendererDied, cfg.InputSeen, sinkResolver(router, remotePane))
	}

	// A window that already holds a float when the bridge opens mirrors it now
	// rather than waiting for an unrelated %layout-change.
	reconcileFloats(cfg, mw, L, send, router, waitHellos, rt)
	// The setWindowPanes above asserted the TILED set, before any float
	// existed, and setWindowPanes clears every pane mapped to the window before
	// re-setting — so the float-inclusive set has to be asserted after the
	// floats are created. Without it parseCtl cannot map a float's pane to a
	// window and refuses the first keybind pressed inside one, including the
	// focus ctl after-select-pane fires on a mere click, with a visible
	// --display-error banner.
	cst.setWindowPanes(mw.remoteID, mw.allRemotePanes())
	return nil
}

// addWindow B2-confirms a %window-add notification with a list-windows re-read.
// If remoteID is now in the bridged session, selected and not already mirrored,
// it runs the same plan/spawn/hello/seed pipeline as startup. Otherwise (the
// window belongs elsewhere, the selector does not match it, or a duplicate
// notification for an already-registered window) it's a no-op.
func addWindow(cfg Config, send func(string), router *Router, waitHellos helloWaiter, cst *ctlState, reg *registry, cv *converger, rt roundTrip, remoteID string) {
	if _, already := reg.byRemoteID(remoteID); already {
		return
	}

	lw, ok := one(rt, cfg.filter.listCmd(cfg.RemoteSession))
	if !ok || lw.Kind == controlmode.Error {
		fmt.Fprintf(os.Stderr, "daemon: window-add %s: list-windows failed\n", remoteID)
		return
	}
	selected := false
	var addedName string
	wins := cfg.filter.parse(string(lw.Data))
	for _, rw := range wins {
		if rw.id == remoteID {
			selected = rw.sel == selYes
			addedName = rw.name
			break
		}
	}
	if !selected {
		cfg.filter.noteListed(wins)
		cfg.filter.excludeUnselected(cfg, router, rt)
		return
	}

	localWin, err := createMirrorWindow(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon: window-add %s: %v\n", remoteID, err)
		return
	}
	stampMirrorWindow(cfg, localWin, addedName)
	mw := reg.add(remoteID, localWin)
	if err := setupWindow(cfg, send, router, waitHellos, cst, mw, cv, rt); err != nil {
		// Drop the half-created entry + local window so the already-registered
		// guard doesn't block a later %window-add retry for this id.
		fmt.Fprintf(os.Stderr, "daemon: window-add %s: %v\n", remoteID, err)
		reg.remove(remoteID)
		cv.forget(remoteID)
		_ = cfg.LocalTmux("kill-window", "-t", localWin)
		return
	}
	cfg.reflow()
}

// closeWindow tears down remoteID's local mirror: unregisters (and thereby
// closes) each pane's output sink, closes each renderer conn, and kills the
// local window. A notification for a window outside the registry is a no-op
// (B2) — kill-window must never run against a window this daemon doesn't own.
func closeWindow(cfg Config, router *Router, cst *ctlState, reg *registry, cv *converger, remoteID string) {
	mw, ok := reg.remove(remoteID)
	if !ok {
		return
	}
	cv.forget(remoteID)
	cst.forgetWindow(remoteID)
	for _, id := range mw.allRemotePanes() {
		router.Unregister(id)
	}
	for _, c := range mw.conns {
		_ = c.Close()
	}
	_ = cfg.LocalTmux("kill-window", "-t", mw.localWin)
}

// retireMirror drops the mirror for a remote window whose LOCAL window is gone,
// then rebuilds it from the remote's own window list. The remote window is
// still there — only this side's rendering of it died — so leaving the entry
// retired would silently lose a window the remote still has.
//
// Teardown reuses closeWindow: its trailing kill-window against an
// already-dead window is a no-op, and every other step (registry, converger,
// ctl state, sinks, conns) has to happen either way. The rebuild goes through
// reconcileWindows rather than a create here, so the replacement is made by
// mirrorNewWindow — the one path that stamps @bridge_win, names the window from
// the remote's own name, and rolls back a half-built mirror.
func retireMirror(cfg Config, send func(string), router *Router, waitHellos helloWaiter, cst *ctlState, reg *registry, cv *converger, rt roundTrip, remoteID string) {
	closeWindow(cfg, router, cst, reg, cv, remoteID)
	reconcileWindows(cfg, send, router, waitHellos, cst, reg, cv, rt)
}

// asyncQueue holds the notifications a reply reader met while awaiting a reply.
// Only the main loop dispatches them: %window-add and friends run their own
// round-trips, which must not execute reentrantly from inside one. It needs no
// mutex — the main loop's goroutine is the only one that touches it, directly or
// through the reply readers it calls.
type asyncQueue struct{ lines []controlmode.Line }

func (q *asyncQueue) push(l controlmode.Line) { q.lines = append(q.lines, l) }

// drain dispatches the lines queued at entry, in order, stopping on the first
// dispatch that reports done. Each line leaves the queue only as its own
// dispatch starts, so a %layout-change behind it is still visible to
// holdsLayoutChange while that dispatch runs routeWhile. Lines a dispatch
// queues wait for the next drain. The bool handed to dispatch is
// coalesceLayoutBursts' burst flag for that line.
func (q *asyncQueue) drain(dispatch func(controlmode.Line, bool) bool) (done bool) {
	var burst map[int]bool
	q.lines, burst = coalesceLayoutBursts(q.lines)
	total := len(q.lines)
	for n := total; n > 0; n-- {
		l := q.lines[0]
		q.lines = q.lines[1:]
		if dispatch(l, burst[total-n]) {
			return true
		}
	}
	return false
}

// holdsLayoutChange reports whether a %layout-change is waiting for settle,
// which routeWhile must not read past (see its doc).
func (q *asyncQueue) holdsLayoutChange() bool {
	for _, l := range q.lines {
		if l.Kind == controlmode.LayoutChange {
			return true
		}
	}
	return false
}

// lineReader is the control stream as its consumers see it: one blocking read
// that ends with the stream. Both *controlmode.Reader and *ctlPump satisfy it.
type lineReader interface {
	Next() (controlmode.Line, bool)
}

// ctlPumpBuf is the depth of the pump's line channel. It is slack for every
// stretch where the consuming goroutine is busy rather than reading — LocalTmux
// execs outside the window-set operations (those route via routeWhile), window
// shaping, per-pane seeding, the hello wait — which is what keeps the remote's
// output moving out of the socket and so keeps a pane below tmux's pause-after
// age. Deliberately looser than the one-line-at-a-time backpressure
// a synchronous reader gave: the slack IS the fix. Once it is full the pump
// blocks on the send and the remote feels the stall as it always did.
//
// The bound is a line count, so what it costs is 256 × one control-mode line —
// an %output chunk, or a reply block's joined body. Both are small in practice;
// the worst case is 256 × controlmode.MaxBody (16 MiB) for a reply's Data — an
// over-cap reply arrives as an Error carrying controlmode.ErrReplyTooLarge with
// its body dropped — and 256 × controlmode.MaxLine (1 MiB) for any other line.
const ctlPumpBuf = 256

// ctlPump is the daemon's one caller of controlmode.Reader.Next() for the life
// of one control connection; a reconnect builds a new reader and a new pump
// beside it (#482). Reading on a goroutine of its own is what lets a consumer
// select over the stream alongside other events (see waitHellos) — Next()
// blocks, so a select cannot include it directly.
//
// The goroutine ends when the stream does, and otherwise dies with the process:
// closing the connection closes only the ssh stdin, so a pump parked on a send
// to a channel nobody is draining is not woken by it. Harmless — the reader of
// a connection the daemon has moved on from has nothing left to deliver.
type ctlPump struct {
	lines chan controlmode.Line
	// done is set once the reading goroutine has returned, so live() can tell a
	// poisoned connection (our own close or a remote EOF) from a healthy one
	// without touching the channel.
	done atomic.Bool
}

func startCtlPump(rd *controlmode.Reader, closed *atomic.Bool) *ctlPump {
	p := &ctlPump{lines: make(chan controlmode.Line, ctlPumpBuf)}
	go func() {
		defer p.done.Store(true)
		defer close(p.lines)
		for {
			l, ok := rd.Next()
			if !ok {
				return
			}
			// Once the daemon has closed the connection itself, a %exit is the
			// transport client's echo of that close, not the remote ending it;
			// delivering it would turn a reattachable drop into a teardown. A
			// genuine %exit racing the close degrades to a drop.
			if l.Kind == controlmode.Exit && closed.Load() {
				continue
			}
			p.lines <- l
		}
	}()
	return p
}

// alive reports whether the pump's reader is still running.
func (p *ctlPump) alive() bool { return !p.done.Load() }

func (p *ctlPump) Next() (controlmode.Line, bool) {
	l, ok := <-p.lines
	return l, ok
}

// claimSeq gives a reply block the ordinal of the command it answers, and 0 to
// everything else. Every line a consumer takes off the stream must pass through
// here so the count stays exact: most of our commands are fire-and-forget and
// their reply blocks are consumed by the main loop, so counting only inside
// round-trips would let seen fall behind sent and no round-trip would ever
// recognise its reply again.
func claimSeq(l controlmode.Line, st *stream) uint64 {
	// A block flagged 0 answers a command we never sent, so it takes no ordinal.
	if (l.Kind == controlmode.End || l.Kind == controlmode.Error) && l.Flags == controlmode.ClientCommandFlag {
		seq := st.claim(l.Data)
		st.traceReply(seq, l)
		return seq
	}
	return 0
}

// handleAsideLine disposes of a line nobody is waiting for. %output is routed as
// it goes past, so a wait for one pane never drops live output for another (B3);
// every other notification is queued for the main loop rather than dropped,
// since a swallowed %pause leaves its pane paused on the remote with no
// %continue ever answered. A reply block is dropped whatever its ordinal: it
// answers a command whose caller has already moved on.
func handleAsideLine(l controlmode.Line, router *Router, async *asyncQueue) {
	switch l.Kind {
	case controlmode.End, controlmode.Error:
	case controlmode.Output:
		router.Route(l.Pane, l.Data)
	case controlmode.Other:
	default:
		async.push(l)
	}
}

// nextLine reads one line and claims its ordinal. For a reply block one of our
// own commands produced it returns that command's ordinal; seq is 0 for
// everything else.
func nextLine(reader lineReader, st *stream) (l controlmode.Line, seq uint64, ok bool) {
	l, ok = reader.Next()
	if !ok {
		return controlmode.Line{}, 0, false
	}
	return l, claimSeq(l, st), true
}

// readReplyRouting returns the reply block to command number want, passing every
// other line to handleAsideLine.
//
// A parked reply is checked first, before any read: routeWhile may have
// stopped reading with want's own reply already off the stream and set aside.
// takeParked always clears the slot, matched or not: an earlier ordinal in it
// is one this walk would have dropped in passing, and the reply order in the
// stream means it can never hold an ordinal above want.
func readReplyRouting(reader lineReader, router *Router, async *asyncQueue, st *stream, want uint64) (controlmode.Line, bool) {
	if p, ok := st.takeParked(); ok && p.seq == want {
		return p.l, true
	}
	for {
		l, seq, ok := nextLine(reader, st)
		if !ok {
			return controlmode.Line{}, false
		}
		if (l.Kind == controlmode.End || l.Kind == controlmode.Error) && seq == want {
			return l, true
		}
		handleAsideLine(l, router, async)
	}
}

// handlePause answers a %pause %N: mark the pane's sink paused (Write drops
// output while paused), ask tmux to unblock it with refresh-client -A :continue,
// and reseed from that command's reply. tmux resumes the pane synchronously
// inside the command; up to 3.7c it writes %continue inside the reply's block,
// where the reader leaves it as body, so the reseed follows the reply and not
// the notification. Any reply Kind (End or Error) reseeds and resumes; only a
// lost reply leaves the sink paused.
//
// A pane with no sink (an unselected pane of a filtered daemon) is still
// continued, with no reseed: tmux keeps it paused for this client otherwise,
// and a window selected later would be seeded once and never stream.
func handlePause(router *Router, rt roundTrip, paneID string) {
	s := router.sink(paneID)
	if s == nil {
		one(rt, fmt.Sprintf("refresh-client -A '%s:continue'", paneID))
		return
	}
	s.pause()
	if _, ok := one(rt, fmt.Sprintf("refresh-client -A '%s:continue'", paneID)); !ok {
		return
	}
	handleContinue(router, rt, paneID)
}

// handleContinue captures a fresh screen (routing-aware,
// so sibling panes keep streaming during the round-trip — B3) and enqueues it as
// a FrameSeed BEFORE resuming, so the full repaint lands ahead of any resumed
// output and closes the %pause gap. handlePause calls it once the
// refresh-client reply has arrived.
func handleContinue(router *Router, rt roundTrip, paneID string) {
	s := router.sink(paneID)
	if s == nil {
		return
	}
	if seed, err := PaneSeed(rt, paneID); err == nil {
		enqueueSeedWithReplay(s, seed)
	} else {
		fmt.Fprintf(os.Stderr, "daemon: %%continue reseed for %s: %v\n", paneID, err)
	}
	s.resume()
}

// reseedWindow repaints every mirrored pane of one remote window from the
// remote's own screens. It is the respawn re-seed: respawn-* clears the remote
// screen, control mode carries no clear, and without this the mirror keeps the
// old program's bytes until the new one repaints over them. Reuses PaneSeeds so
// the seed-before-output ordering holds and #802's mouse-mode reassert applies.
//
// Called from the main loop (settle), the only place a round-trip may run.
func reseedWindow(reg *registry, router *Router, rt roundTrip, remoteWin, reason string) {
	mw, ok := reg.byRemoteID(remoteWin)
	if !ok {
		return
	}
	panes := mw.allRemotePanes()
	ids := make([]string, 0, len(panes))
	sinks := make([]*outputSink, 0, len(panes))
	for _, id := range panes {
		if s := router.sink(id); s != nil {
			ids = append(ids, id)
			sinks = append(sinks, s)
		}
	}
	PaneSeeds(rt, ids, func(i int, seed []byte, err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "daemon: reseed %s %s: %v\n", ids[i], reason, err)
			return
		}
		enqueueSeedWithReplay(sinks[i], seed)
	})
}

// reseedDropped repaints every pane that lost frames to a full buffer.
//
// The drop itself is deliberate: blocking the control-stream loop on one
// stalled renderer would stall every other pane with it. But terminal output is
// positional, so a frame lost mid-repaint leaves those cells wrong until
// something happens to overwrite them — for an agent pane that has just
// finished a turn, that can be a very long time, and what the human sees is
// debris that never clears (#412). capture-pane is ground truth, so the re-seed
// takes the debris with it.
//
// Called from the main loop, which is the only place a round-trip may run, and
// reached without a timer for the same reason everything else here is: the
// output that caused the drop has already woken the loop.
func reseedDropped(router *Router, rt roundTrip) {
	dirty := router.dirtyPanes()
	ids := make([]string, 0, len(dirty))
	sinks := make([]*outputSink, 0, len(dirty))
	for _, paneID := range dirty {
		if s := router.sink(paneID); s != nil {
			ids = append(ids, paneID)
			sinks = append(sinks, s)
		}
	}
	PaneSeeds(rt, ids, func(i int, seed []byte, err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "daemon: re-seed after drop for %s: %v\n", ids[i], err)
			return
		}
		enqueueSeedWithReplay(sinks[i], seed)
	})
}

// reseedReshaped repaints every pane whose confirmation re-seed has come due —
// the second half of markReshaped's story, and the half that actually shows the
// user the application's repaint rather than tmux's rewrap of it.
//
// Called from the main loop beside reseedDropped, which is the only place a
// round-trip may run, and reached without a timer for the same reason: the
// repaint that makes the second capture worth taking is itself output, and
// output wakes the loop.
func reseedReshaped(router *Router, rt roundTrip) {
	due := router.reshapedPanes()
	ids := make([]string, 0, len(due))
	sinks := make([]*outputSink, 0, len(due))
	for _, paneID := range due {
		if s := router.sink(paneID); s != nil {
			ids = append(ids, paneID)
			sinks = append(sinks, s)
		}
	}
	PaneSeeds(rt, ids, func(i int, seed []byte, err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "daemon: re-seed after reshape for %s: %v\n", ids[i], err)
			return
		}
		enqueueSeedWithReplay(sinks[i], seed)
	})
}

// remoteWinTarget builds the tmux target for a remote window by its id (@N),
// quoting the session name so a name with spaces (e.g. "my proj") stays one
// token. The id is used verbatim — never TrimPrefix'd to a bare N, which tmux
// would read as window INDEX N (a different window).
func remoteWinTarget(cfg Config, remoteID string) string {
	return fmt.Sprintf("%s:%s", tmuxQuote(cfg.RemoteSession), remoteID)
}

// tmuxQuote single-quotes s for a tmux control-mode command line, escaping
// any embedded single quote the tmux-safe way.
func tmuxQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// readLayout reads remoteID's layout string and, in the same round-trip, the
// remote window's active pane id — #{pane_id} in window scope — and whether it
// is zoomed. Layout strings contain no spaces, so one space-separated reply
// carries them all, and every reconcile gets the remote's focus and zoom from
// ground truth instead of a belief.
//
// #{window_layout} is deliberately the UNZOOMED geometry. #{window_visible_layout}
// would report a zoomed window as single-pane, and reconcile would read the
// hidden panes as closed and kill their renderers on every zoom toggle; the
// flag rides alongside instead, and zoom is applied locally as zoom (#413).
//
// The reply leads with #{window_id} because display-message's target is
// CMD_FIND_CANFAIL: from the control client a dead session-qualified @N
// resolves to the session's current window instead of erroring (#826).
func readLayout(rt roundTrip, cfg Config, remoteID string) (l0 controlmode.Layout, active string, zoomed bool, err error) {
	target := remoteWinTarget(cfg, remoteID)
	l, ok := one(rt, fmt.Sprintf("display-message -p -t %s -F '#{window_id} #{window_layout} #{pane_id} #{window_zoomed_flag}'", target))
	if !ok {
		return controlmode.Layout{}, "", false, fmt.Errorf("daemon: control connection closed reading layout for %s", target)
	}
	if l.Kind == controlmode.Error {
		return controlmode.Layout{}, "", false, fmt.Errorf("daemon: display-message window_layout -t %s: %s", target, l.Data)
	}
	fields := strings.Fields(string(l.Data))
	if len(fields) < 2 {
		return controlmode.Layout{}, "", false, fmt.Errorf("daemon: empty layout reply for %s", target)
	}
	if fields[0] != remoteID {
		return controlmode.Layout{}, "", false, fmt.Errorf("daemon: layout read for %s answered window %s: %w", target, fields[0], errWindowGone)
	}
	if len(fields) > 2 {
		active = fields[2]
	}
	zoomed = len(fields) > 3 && fields[3] == "1"
	L, err := controlmode.ParseLayout(fields[1])
	return L, active, zoomed, err
}

// spawnRenderer respawns the local pane target (a %N pane id) with the
// renderer binary, wired to dial back with remotePane's id.
//
// It also stamps the pane's remote id into the @bridge_pane pane option: that
// is the carrier a local keybind reads to tell the daemon which remote pane a
// structural gesture applies to. Pane options survive respawn-pane -k and ride
// with the pane through select-layout and swap-pane (verified), so this is the
// only place it needs writing.
func spawnRenderer(cfg Config, target, remotePane string) error {
	if err := cfg.LocalTmux(append([]string{"respawn-pane", "-k", "-t", target, "--"},
		rendererSpawnArgs(cfg, remotePane)...)...); err != nil {
		return err
	}
	markRendererPane(cfg, target, remotePane)
	return nil
}

// rendererSpawnArgs is the command a renderer pane runs, shared by
// respawn-pane (an existing pane) and split-window (a pane created to run it
// directly, which is how a mirrored split avoids painting a shell first).
// Sock paths are daemon-pid-derived absolute paths and remote pane ids are
// %N, so neither is a tmux flag today; callers still pass -- before this
// slice so a future path cannot become one.
func rendererSpawnArgs(cfg Config, remotePane string) []string {
	return []string{cfg.RendererBin, cfg.SockPath, remotePane}
}

// markRendererPane stamps the reverse mapping a keybind reads to reach the
// remote pane this local one renders, and opts the pane into unrestricted
// passthrough.
//
// allow-passthrough is per pane, and the global stays `on`: with `on`, tmux
// hands a passthrough sequence to a client only while the pane's window is that
// client's current one, and a kitty image store dropped that way is gone —
// tmux stores nothing and never retransmits, while the placeholders naming the
// image are grid text and redraw without it, so the pane paints chrome around
// an empty picture. A mirror carousel would trip that on nearly every open,
// since the split is created by reconcile rather than by the keypress.
//
// `all` here rather than globally because a mirror pane replays a remote host's
// bytes verbatim: the widened reach is confined to the panes that already carry
// remote output by design (#464). It does not help a client attached to a
// *different* session — `all` still requires session_has — which is why #465
// and #468 exist.
//
// Both creation paths reach this function (respawn-pane and the mirrored
// split), and pane options survive respawn-pane -k, select-layout and
// swap-pane, so this is the only place either option needs writing.
func markRendererPane(cfg Config, target, remotePane string) {
	_ = cfg.LocalTmux("set-option", "-p", "-t", target, "@bridge_pane", remotePane)
	_ = cfg.LocalTmux("set-option", "-p", "-t", target, "allow-passthrough", "all")
}

// acceptConns accepts connections on l until it's closed and dispatches each on
// its FIRST frame: a FrameHello is a renderer, delivered to out and kept open for
// the life of its pane; a FrameCtl is a one-shot structural request from a local
// keybind, answered with a FrameCtlAck and closed. Anything else is dropped.
//
// onCtl reports an error to send back in the ack; an empty ack means accepted.
func acceptConns(l net.Listener, out chan<- helloConn, onCtl func(argv []string) error) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			f, err := wire.ReadFrame(conn)
			if err != nil {
				_ = conn.Close()
				return
			}
			switch f.Type {
			case wire.FrameHello:
				out <- helloConn{paneID: string(f.Payload), conn: conn}
			case wire.FrameCtl:
				defer func() { _ = conn.Close() }()
				msg := ""
				if err := onCtl(wire.DecodeArgv(f.Payload)); err != nil {
					msg = err.Error()
				}
				_ = wire.WriteFrame(conn, wire.FrameCtlAck, []byte(msg))
			default:
				_ = conn.Close()
			}
		}()
	}
}

// waitHellos reads renderer connections off connCh until every id in want has
// announced, keyed by the remote pane id each hello carries, while keeping the
// control stream draining: every mirror path that waits here runs on the
// goroutine that owns the stream, so a wait that only watched connCh would let
// the remote's output back up for its whole duration and tmux would %pause
// every busy pane behind it (#434).
//
// Bounded by timeout so a renderer that never dials back can't wedge the caller
// forever (see helloTimeout); on timeout, or once the stream ends, any
// connections already collected are closed here (nothing else owns them yet)
// and an error is returned.
//
// A second hello for an id already in out replaces the previous conn (closed)
// and does not fill an extra slot. A hello whose pane is not in want is handed
// to unexpected — a reconnect mid-wait — never counted; nil unexpected closes
// it.
func waitHellos(lines <-chan controlmode.Line, router *Router, async *asyncQueue, st *stream, connCh <-chan helloConn, want []string, timeout time.Duration, unexpected func(helloConn)) (map[string]net.Conn, error) {
	wanted := make(map[string]struct{}, len(want))
	for _, id := range want {
		wanted[id] = struct{}{}
	}
	out := map[string]net.Conn{}
	deadline := time.After(timeout)
	for len(out) < len(wanted) {
		select {
		case hc, ok := <-connCh:
			if !ok {
				closeConns(out)
				return nil, fmt.Errorf("daemon: renderer socket closed after %d/%d connections", len(out), len(wanted))
			}
			if _, ok := wanted[hc.paneID]; !ok {
				if unexpected != nil {
					unexpected(hc)
				} else {
					_ = hc.conn.Close()
				}
				continue
			}
			if prev := out[hc.paneID]; prev != nil {
				_ = prev.Close()
			}
			out[hc.paneID] = hc.conn
		case l, ok := <-lines:
			if !ok {
				closeConns(out)
				return nil, fmt.Errorf("daemon: control stream ended after %d/%d connections", len(out), len(wanted))
			}
			claimSeq(l, st)
			handleAsideLine(l, router, async)
		case <-deadline:
			closeConns(out)
			return nil, fmt.Errorf("daemon: timed out after %s waiting for renderers (%d/%d connected)", timeout, len(out), len(wanted))
		}
	}
	return out, nil
}

// rebindRenderer adopts a reconnect hello: a bare respawn-pane re-execs the
// renderer argv and redials, and nothing else would replace the dead sink
// (the pane is live, so heal does not fire). Called from the main loop when
// waitHellos is not running, and from waitHellosFn after the wait returns
// for extras collected mid-wait — never from inside waitHellos, which would
// nest a seed round-trip on the stream reader.
func rebindRenderer(cfg Config, hc helloConn, send func(string), router *Router, reg *registry, rt roundTrip) {
	var mw *mirrorWindow
	for _, w := range reg.all() {
		if slices.Contains(w.allRemotePanes(), hc.paneID) {
			mw = w
		}
		if mw != nil {
			break
		}
	}
	if mw == nil {
		_ = hc.conn.Close()
		return
	}
	if old := mw.conns[hc.paneID]; old != nil {
		_ = old.Close()
	}
	mw.conns[hc.paneID] = hc.conn
	router.Unregister(hc.paneID)
	seedRenderer(rt, router, hc.conn, hc.paneID, rendererDims(mw, hc.paneID), cfg.graphicsFor(hc.paneID))
	go pumpInput(hc.conn, hc.paneID, send, cfg.paster(), cfg.RendererDied, cfg.InputSeen, sinkResolver(router, hc.paneID))
}

func rendererDims(mw *mirrorWindow, paneID string) controlmode.PaneCell {
	if g, ok := mw.floatGeom[paneID]; ok {
		return g.cell
	}
	if mw.layout == "" {
		return controlmode.PaneCell{}
	}
	L, err := controlmode.ParseLayout(mw.layout)
	if err != nil {
		return controlmode.PaneCell{}
	}
	for _, c := range L.Panes {
		if c.ID == paneID {
			return c
		}
	}
	return controlmode.PaneCell{}
}

func closeConns(conns map[string]net.Conn) {
	for _, c := range conns {
		_ = c.Close()
	}
}

// seedRenderer produces the initial screen for remotePane and wires it in.
// The halves are separable so a batched caller can wire each pane from inside
// onSeed instead.
func seedRenderer(rt roundTrip, router *Router, conn net.Conn, remotePane string, dims controlmode.PaneCell, gfx *graphics.Proxy) bool {
	seed, err := PaneSeed(rt, remotePane)
	return wireRenderer(router, conn, remotePane, seed, err, dims, gfx)
}

// wireRenderer registers conn's output sink with router, then enqueues frames
// through that sink. On a successful seed it enqueues FrameSeed followed by
// FrameResize (dims from the pane's layout cell). Register-then-enqueue keeps
// the seed the sink's first frame (FIFO), so it precedes any routed output —
// no frame bypasses the sink (frozen wire invariant).
//
// On seed failure the pane is wired unseeded: only FrameResize is enqueued, the
// conn stays open, and false is returned. For such a pane there is no seed, so
// its sink's first frame may legitimately be a FrameOutput or FrameResize; the
// seed-before-output guarantee binds a seed and the output of the same pane, it
// does not require a seed to exist. The pane starts blank rather than stale.
func wireRenderer(router *Router, conn net.Conn, remotePane string, seed []byte, err error, dims controlmode.PaneCell, gfx *graphics.Proxy) bool {
	sink := newPredictingSink(conn, gfx, router.predict, router.gfxWake)
	router.Register(remotePane, sink)
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon: seed %s: %v (wired unseeded; trailing reseed will repair)\n", remotePane, err)
		sink.enqueue(wire.FrameResize, wire.EncodeResize(dims.W, dims.H))
		return false
	}
	sink.enqueue(wire.FrameSeed, seed)
	sink.enqueue(wire.FrameResize, wire.EncodeResize(dims.W, dims.H))
	return true
}

// sinkFrame is a typed daemon->renderer frame queued on an outputSink. Once
// pause-after flow control lets a mid-stream re-seed happen, the seed is a
// second writer of the conn alongside the output pump, so every frame type
// (seed, output, resize) serializes through the one pump goroutine (frozen
// wire invariant: no frame bypasses the sink).
type sinkFrame struct {
	typ     wire.FrameType
	payload []byte
	// modes rides only on a framePredictSeed.
	modes *predictModes
	// park rides only on a frameHold: its cursor move alone, which a pump
	// already held writes in place of the whole hold.
	park []byte
}

// framePredictKeys, framePredictSeed, frameHold and frameRelease are
// daemon-internal: they never reach the wire, and the pump consumes them. A key
// frame shares the channel with output so a key is ordered before its own echo;
// a hold or release shares it so the pump alone knows what reached the renderer
// in what order.
const (
	framePredictKeys wire.FrameType = 0xf0
	framePredictSeed wire.FrameType = 0xf1
	frameHold        wire.FrameType = 0xf2
	frameRelease     wire.FrameType = 0xf3
)

// outputSink serializes all daemon->renderer frames for one pane through a
// single pump goroutine so a slow reader can't block Router.Route (which runs
// on the single main control-stream loop) and the seed/resize/output writers
// never race. A full buffer or a paused pane drops the frame; a paused pane's
// state is recovered by the mandatory fresh FrameSeed that every %continue
// enqueues, an overflow's by reseedDropped (dropped, below).
type outputSink struct {
	mu     sync.Mutex
	ch     chan sinkFrame
	gfx    *graphics.Proxy
	closed bool
	paused bool
	// dropped counts frames lost to a full buffer since the last re-seed.
	// Nonzero means this pane's screen no longer follows from what it was
	// sent, and only a re-seed can put that right — terminal output is
	// positional, so the bytes that would have repaired those cells are the
	// ones that went missing.
	dropped int
	// reshaped tracks the confirmation re-seed a pane is owed after its
	// geometry moved; see markReshaped.
	reshaped reshapeState
	// hasImages mirrors gfx.Retained(), written only by the pump after every
	// gfx.Filter and gfx.Replay call; the main loop's reveal pass reads it to
	// decide whether a revealed pane is worth re-seeding.
	hasImages atomic.Bool
	// gfxDeferred mirrors gfx.Deferred(), published by the pump beside
	// hasImages: some retained image was left out of a replay and awaits a
	// retry. reseedOwedReplays only re-seeds a pane that still has one.
	gfxDeferred atomic.Bool
	// replayOwed is set by gfx's retry hook when a background fetch landed for
	// a deferred replay and taken by the main loop's reseedOwedReplays.
	replayOwed atomic.Bool
	// mouse reconstructs the pane's negotiated mouse encoding from the bytes
	// this sink writes to the renderer, so pumpInput can disambiguate an
	// ESC[M report the bytes alone cannot (#814).
	mouse mouseModeTracker
	// bidi is the Router's tracker for this pane, set by Register; nil for a
	// sink never registered.
	bidi atomic.Pointer[bidiTracker]
	// pred draws typed keys ahead of the remote's echo; nil means
	// prediction is off and every pump path is the plain one. Pump-owned.
	pred *predictor
	// modelWanted is the predictor asking the main loop for a model seed;
	// see takeModelWanted.
	modelWanted atomic.Bool
	// keysLost records a key frame dropped to a full buffer; the predictor
	// resets at its next key. It never counts toward dropped.
	keysLost atomic.Bool
	// heldScreen publishes the pump's held flag; see isHeld.
	heldScreen atomic.Bool
	// holdTok numbers this sink's holds; see parkCol.
	holdTok int
	// done closes when the pump goroutine returns. Close only signals the
	// pump to stop; the pump may still be mid-flush (draining kn/gfx state on
	// teardown) after Close returns. Wait is how a caller that needs to
	// inspect gfx directly — outside the pump's own goroutine confinement —
	// gets a happens-before edge instead of racing that flush.
	done chan struct{}
}

// newOutputSink constructs the sink and starts its pump immediately; see
// start's doc for what the pump does and why it's a separate method.
func newOutputSink(conn net.Conn, gfx *graphics.Proxy) *outputSink {
	return newPredictingSink(conn, gfx, nil, nil)
}

// newPredictingSink is newOutputSink with a predictor fed by shared; a nil
// shared (prediction off) builds the plain sink. The predictor's paused probe
// takes s.mu from the pump, which never holds it, so it cannot deadlock.
// A non-nil wake with a gfx installs gfx's retry hook: a deferred image replay
// that later becomes fetchable marks the sink owed and wakes the main loop.
func newPredictingSink(conn net.Conn, gfx *graphics.Proxy, shared *predictShared, wake func()) *outputSink {
	s := &outputSink{ch: make(chan sinkFrame, outputSinkBuf), gfx: gfx}
	if shared != nil {
		s.pred = newPredictor(shared,
			func() { s.modelWanted.Store(true) },
			s.isPaused,
			func() bool { return s.keysLost.Swap(false) })
	}
	if gfx != nil && wake != nil {
		// The hook stores gfxDeferred itself: its waiter starts inside Replay,
		// before the pump's own publish, and a main-loop pass winning that race
		// would otherwise see !gfxDeferred and drop the retry.
		gfx.SetRetryHook(func() {
			s.gfxDeferred.Store(true)
			s.replayOwed.Store(true)
			wake()
		})
	}
	s.start(conn)
	return s
}

// Wait blocks until the pump goroutine has exited. See done's doc: this is
// the synchronization a caller needs before touching gfx after Close.
func (s *outputSink) Wait() { <-s.done }

// start launches the pump goroutine, which batch-drains queued FrameOutput
// frames before handing them to gfx: coalescing can only drop a store a later
// one supersedes if it can see that later store, and with the proxy on this
// goroutine, fetches are serial per pane, so there's never a second store
// arriving mid-fetch — the only way it sees a burst is by draining what's
// already queued behind the frame it woke on. gfx == nil skips filtering
// entirely (tests, and any transport with no remote filesystem to localise
// from).
//
// start is split from newOutputSink so a test can construct the sink,
// enqueue frames directly onto s.ch, and only then call start —
// guaranteeing the pump's first receive sees the whole burst instead of
// racing its startup against the writer.
func (s *outputSink) start(conn net.Conn) {
	if s.done == nil {
		s.done = make(chan struct{})
	}
	go func() {
		defer close(s.done)
		if s.pred != nil {
			// Every write-error return would otherwise leak the model.
			defer s.pred.release()
		}
		gfx := s.gfx
		// kn strips the terminal queries a remote pane's occupant asked ITS
		// terminal — key negotiation (#338), cursor position, colours, window
		// size (#544) — before they reach the local mirror pane's pty, where
		// local tmux would otherwise answer them a second time as if the
		// renderer had asked. Unconditional: unlike gfx, this runs regardless
		// of whether graphics localisation is wired in. FrameSeed bypasses it
		// entirely (see the FrameOutput guard below), which is correct: a seed
		// is capture-pane's rendered cells, never a query.
		kn := keyneg.NewFilter()
		// held is true from a written frameHold until a seed or the deadline
		// ends it. Pump-owned: only the pump knows what reached the renderer in
		// what order. holdTimer is the deadline, nil unless held.
		held := false
		var holdTimer *time.Timer
		setHeld := func(v bool) {
			held = v
			s.heldScreen.Store(v)
			if !v && holdTimer != nil {
				holdTimer.Stop()
				holdTimer = nil
			}
		}
		var pending *sinkFrame
		for {
			var f sinkFrame
			if pending != nil {
				f, pending = *pending, nil
			} else {
				var holdC <-chan time.Time
				if holdTimer != nil {
					holdC = holdTimer.C
				}
				select {
				case v, ok := <-s.ch:
					if !ok {
						// No ?1049l for a held pane: a sink closes only when its
						// pane is torn down, or when resetWindow hands its conn
						// to a fresh sink, which it marks owed a reseed whose
						// seed releases the pane.
						setHeld(false)
						// The pane is gone: flush whatever the proxies were
						// still holding (a partial sequence cut mid-stream)
						// rather than silently dropping it. kn only ever holds
						// the newest unprocessed tail, so its leftover is
						// chronologically after anything gfx is already
						// holding — route it through gfx.Filter first, same as
						// the steady-state order, so the tail comes out in the
						// original byte order.
						tail := kn.Flush()
						if gfx != nil {
							tail = append(gfx.Filter(tail), gfx.Close()...)
						}
						if len(tail) > 0 {
							s.mouse.Feed(tail)
						}
						// The unpaint precedes the tail: the paint sits after
						// the last byte written, the tail was never written.
						if s.pred != nil {
							tail = append(s.pred.shutdown(), tail...)
						}
						if len(tail) > 0 {
							_ = wire.WriteStream(conn, wire.FrameOutput, tail)
						}
						return
					}
					f = v
				case <-s.pred.timerC():
					if writeOutputIfAny(conn, s.pred.onExpire()) != nil {
						return
					}
					continue
				case <-holdC:
					// The seed never came in time. ?1049l restores the real
					// cursor and pen so live output can flow again; what was
					// discarded meanwhile only a reseed brings back.
					setHeld(false)
					kn.EndRegion()
					const leaveAlt = "\x1b[?1049l"
					var out []byte
					if s.pred != nil {
						out = s.pred.reset()
						s.pred.observe([]byte(leaveAlt))
					}
					out = append(out, leaveAlt...)
					if err := wire.WriteStream(conn, wire.FrameOutput, out); err != nil {
						return
					}
					s.mu.Lock()
					s.dropped++
					s.mu.Unlock()
					continue
				}
			}
			switch f.typ {
			case framePredictKeys:
				var out []byte
				if held {
					// A paint would land on the held copy.
					out = s.pred.reset()
				} else {
					out = s.pred.onKeys(f.payload)
				}
				if writeOutputIfAny(conn, out) != nil {
					return
				}
				continue
			case framePredictSeed:
				// A model built while held would paint onto the held copy.
				if !held {
					s.pred.onModelSeed(f.payload, *f.modes)
				}
				continue
			case frameHold:
				// Rewriting a held pane would copy the held copy, now possibly
				// cut by a shrink, and restart the deadline. Its park still
				// moves the cursor, so the barrier sees the newest hold.
				if held {
					if s.pred != nil {
						s.pred.observe(f.park)
					}
					if err := wire.WriteStream(conn, wire.FrameOutput, f.park); err != nil {
						return
					}
					continue
				}
				// A lone ESC forwarded inside a DCS leaves the local parser in
				// dcs_escape, where the hold's own ESC \ reads as DCS payload
				// and swallows the whole hold. One bare \ returns it to ground
				// first; kn.EndRegion below clears the filter's matching state.
				payload := f.payload
				if kn.PendingDCSEscape() {
					payload = append([]byte{'\\'}, payload...)
				}
				if s.pred != nil {
					if writeOutputIfAny(conn, s.pred.onHold()) != nil {
						return
					}
					// Observe exactly what is written: the predictor's ground
					// tracker would otherwise stay mid-DCS while the real parser
					// is back in ground, withholding every key prediction until
					// the remote's next ST.
					s.pred.observe(payload)
				}
				setHeld(true)
				if err := wire.WriteStream(conn, wire.FrameOutput, payload); err != nil {
					return
				}
				// The hold's leading ST returned local tmux to ground, so kn
				// must not stay in a region local tmux has left: it would
				// forward a query local tmux then answers.
				kn.EndRegion()
				holdTimer = time.NewTimer(holdFreezeMax)
				continue
			case frameRelease:
				// ?1049l here would expose the main screen screen_alternate_off
				// reflowed, so the pane stays held for the reseed's seed to
				// release.
				if held {
					s.mu.Lock()
					s.dropped++
					s.mu.Unlock()
				}
				continue
			case wire.FrameOutput:
				// drainOutput can append more queued FrameOutput frames'
				// raw payload onto buf, and any of those can carry a
				// negotiation sequence too, so kn.Feed runs on the fully
				// drained batch.
				buf := append([]byte(nil), f.payload...)
				buf, pending = drainOutput(s.ch, buf)
				buf = kn.Feed(buf)
				if gfx != nil {
					buf = gfx.Filter(buf)
					s.hasImages.Store(gfx.Retained())
					s.gfxDeferred.Store(gfx.Deferred())
				}
				f.payload = buf
				// While held, nothing but the release may move the parked
				// cursor. The filters above still keep their state, and the
				// seed's capture carries the screen effects; the mouse tracker
				// and the predictor follow only bytes the renderer gets.
				if held || len(f.payload) == 0 {
					continue
				}
				s.mouse.Feed(f.payload)
				if s.pred != nil {
					f.payload = s.pred.onOutput(f.payload)
				}
			case wire.FrameSeed:
				// Last in the seed: render.Seed opens with ?1049l/?1049h, which
				// the fork treats as a bidi save/restore, so earlier bytes would
				// be undone. A mode the tracker knows overrides a token-set one.
				if b := s.bidi.Load().seedBytes(); len(b) > 0 {
					f.payload = append(slices.Clip(f.payload), b...)
				}
				// The seed leads with ?1049l, which ends a hold. Output
				// discarded while held may have opened a region in kn that
				// local tmux, in ground since the hold, never entered.
				if held {
					kn.EndRegion()
				}
				setHeld(false)
				if s.pred != nil && writeOutputIfAny(conn, s.pred.onSeed(f.payload)) != nil {
					return
				}
				if gfx != nil {
					if replay := gfx.Replay(); len(replay) > 0 {
						if s.pred != nil {
							s.pred.observe(replay)
						}
						if err := wire.WriteStream(conn, wire.FrameOutput, replay); err != nil {
							return
						}
					}
					s.hasImages.Store(gfx.Retained())
					s.gfxDeferred.Store(gfx.Deferred())
				}
				if s.pred != nil {
					s.pred.observe(f.payload)
				}
				s.mouse.Feed(f.payload)
			case wire.FrameResize:
				if s.pred != nil {
					if w, h, err := wire.DecodeResize(f.payload); err == nil && writeOutputIfAny(conn, s.pred.onResize(w, h)) != nil {
						return
					}
				}
			default:
				// No other frame type is queued on a sink.
			}
			write := wire.WriteFrame
			if f.typ == wire.FrameOutput || f.typ == wire.FrameSeed {
				write = wire.WriteStream
			}
			if err := write(conn, f.typ, f.payload); err != nil {
				return
			}
		}
	}()
}

// drainOutput appends every FrameOutput already queued on ch to buf, so the
// proxy sees a whole burst at once and can drop stores a later frame
// supersedes. It stops at the first non-output frame and hands it back to be
// written next: reordering a seed or resize past output would break the
// frozen wire invariant (sinkFrame's doc above).
func drainOutput(ch chan sinkFrame, buf []byte) ([]byte, *sinkFrame) {
	for {
		select {
		case v, ok := <-ch:
			if !ok {
				return buf, nil
			}
			if v.typ != wire.FrameOutput {
				return buf, &v
			}
			buf = append(buf, v.payload...)
		default:
			return buf, nil
		}
	}
}

func writeOutputIfAny(conn net.Conn, p []byte) error {
	if len(p) == 0 {
		return nil
	}
	return wire.WriteStream(conn, wire.FrameOutput, p)
}

// keys hands a chunk of typed bytes to the predictor through the pump. Its own
// non-blocking send: a full buffer only sets keysLost, never dropped, since a
// lost key costs the predictor a reset and not the pane a re-seed.
func (s *outputSink) keys(p []byte) {
	if s == nil || s.pred == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.ch <- sinkFrame{typ: framePredictKeys, payload: append([]byte(nil), p...)}:
	default:
		s.keysLost.Store(true)
	}
}

// hold queues the bytes that switch the local pane to the alternate screen
// holding a copy of r's rows, and returns the column the hold parks the cursor
// in. A full channel loses nothing from the remote stream, so it never touches
// dropped; the caller just reshapes without a hold.
func (s *outputSink) hold(r holdRead) (int, bool) {
	if s == nil {
		return 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.paused {
		return 0, false
	}
	col := parkCol(s.holdTok, r.w)
	select {
	case s.ch <- sinkFrame{typ: frameHold, payload: holdBytes(r.rows, r.h, col, r.wrap), park: parkBytes(col)}:
		s.holdTok++
		return col, true
	default:
		return 0, false
	}
}

// release asks for a reseed of a pane still held: the pump drops it when a seed
// already released, else marks the sink dropped so reseedDropped's seed
// releases it. A full channel counts as dropped for the same reason.
func (s *outputSink) release() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.ch <- sinkFrame{typ: frameRelease}:
	default:
		s.dropped++
	}
}

// oweReseed marks the pane for reseedDropped, whose seed repaints it and, for a
// pane left on a hold's alternate screen, releases it.
func (s *outputSink) oweReseed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropped++
}

// predictSeed hands the predictor a model seed, which the pump never writes to
// the renderer. A full buffer drops it silently: a later key asks again.
func (s *outputSink) predictSeed(seed []byte, m predictModes) {
	if s == nil || s.pred == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.ch <- sinkFrame{typ: framePredictSeed, payload: seed, modes: &m}:
	default:
	}
}

// takeModelWanted reports whether the predictor asked for a model seed and
// spends the request. The gates are takeDirty's, for takeDirty's reasons, and
// like takeReshaped they leave the request standing for a later pass.
func (s *outputSink) takeModelWanted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.paused || len(s.ch) > 0 {
		return false
	}
	return s.modelWanted.CompareAndSwap(true, false)
}

// isHeld reports the pump's held flag as last published. A snapshot can miss a
// queued hold or seed, so it is for tests and logging only, never a decision.
func (s *outputSink) isHeld() bool {
	return s != nil && s.heldScreen.Load()
}

func (s *outputSink) isPaused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}

// writeOwned enqueues p as a FrameOutput without copying. Callers must
// guarantee p is freshly allocated and never retained or mutated after this
// call returns. Non-blocking, like Write: a full buffer or a paused/closed
// sink drops the frame.
func (s *outputSink) writeOwned(p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.paused {
		return
	}
	select {
	case s.ch <- sinkFrame{typ: wire.FrameOutput, payload: p}:
	default:
		s.dropped++
	}
}

// Write is the router-facing io.Writer path: it enqueues a FrameOutput. While
// paused, output is dropped (tmux is discarding it remote-side anyway) and
// recovered by the fresh FrameSeed on the paired %continue. A full buffer drops
// the frame too; the pane self-heals on its next %output or the next re-seed.
func (s *outputSink) Write(p []byte) (int, error) {
	s.writeOwned(append([]byte(nil), p...))
	return len(p), nil
}

// enqueue serializes a non-output frame (seed, resize) through the same pump so
// it never races the output writer. It must NOT block: a stalled (not dead)
// renderer with a full buffer would otherwise wedge the control-stream loop, so
// it uses the same bounded non-blocking select + drop as Write.
func (s *outputSink) enqueue(typ wire.FrameType, payload []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.ch <- sinkFrame{typ: typ, payload: append([]byte(nil), payload...)}:
	default:
		s.dropped++
	}
}

// enqueueSeedWithReplay enqueues a FrameSeed; the sink pump writes any
// retained kitty stores immediately before the seed (same goroutine as
// gfx.Filter, so Replay stays race-free).
func enqueueSeedWithReplay(s *outputSink, seed []byte) {
	if s == nil {
		return
	}
	s.enqueue(wire.FrameSeed, seed)
}

// reshapeState is the two-step life of a pane's confirmation re-seed: marked on
// the pass that reshaped it, due on the next one. The step is what makes the
// second capture later than the first — see markReshaped.
type reshapeState uint8

const (
	reshapeNone reshapeState = iota
	reshapeMarked
	reshapeDue
)

// markReshaped records that this pane's geometry just moved and its screen was
// repainted from a capture taken at that instant.
//
// That capture is too early to be the last word. tmux rewraps a pane's grid the
// moment it resizes, while the application's own repaint waits on SIGWINCH and
// lands whenever it lands — measured on a live remote, capture-pane immediately
// after an unzoom returns a screen the app replaces ~150ms later. The mirror
// paints what it is given, so the user watches the rewrap until something
// overwrites it.
//
// The repair is one more capture, taken late enough to catch the repaint. Which
// is what the step exists for: takeReshaped only comes due on a LATER main-loop
// pass, and the app's own repaint output is what wakes that pass — so the timing
// needs no timer, exactly as reseedDropped needs none.
func (s *outputSink) markReshaped() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.reshaped = reshapeMarked
}

// takeReshaped reports whether this pane is due its confirmation re-seed,
// advancing the mark one step when it is not.
//
// The gates are takeDirty's, for takeDirty's reasons: a paused pane is already
// owed a seed by its %continue, and re-seeding a pane that has not drained is a
// whole extra screen on a queue already behind. Neither spends the mark — it
// waits and comes due on a later pass.
func (s *outputSink) takeReshaped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reshaped == reshapeNone || s.closed || s.paused || len(s.ch) > 0 {
		return false
	}
	if s.reshaped == reshapeMarked {
		s.reshaped = reshapeDue
		return false
	}
	s.reshaped = reshapeNone
	return true
}

// takeDirty reports how many frames this sink dropped, and clears the count, but
// only once the sink has drained: while a pane is still congested a re-seed
// would be dropped in its turn, and it is a whole extra screen on a queue that
// is already behind. A paused pane is left alone too — its %continue owes it a
// seed already.
func (s *outputSink) takeDirty() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dropped == 0 || s.closed || s.paused || len(s.ch) > 0 {
		return 0, false
	}
	n := s.dropped
	s.dropped = 0
	return n, true
}

func (s *outputSink) pause()  { s.mu.Lock(); s.paused = true; s.mu.Unlock() }
func (s *outputSink) resume() { s.mu.Lock(); s.paused = false; s.mu.Unlock() }

// Close stops the sink's pump goroutine so it doesn't leak once its pane is
// torn down (reconcile-removal, teardown); the channel is otherwise never
// closed and an idle sink would linger until process exit. Safe to call more
// than once, and safe to race with a concurrent Write. Close only asks the
// pump to stop — it does not wait for it; a caller that needs to know gfx has
// gone quiet (there is no other reason to) must Wait too.
func (s *outputSink) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	close(s.ch)
}

// escCarryGrace bounds how long a trailing incomplete escape sequence waits for
// the rest of its bytes before it is delivered as a lone key. The renderer's
// read boundary is not a key boundary, so a sequence held for this long must not
// stall input forever; tmux uses a similar escape-time window.
var escCarryGrace = 50 * time.Millisecond

// sinkResolver returns a per-chunk lookup of paneID's registered renderer sink,
// nil when the pane has none. A resolver rather than a value because
// resetWindow can register a fresh sink on the surviving conn while its
// pumpInput keeps reading it.
func sinkResolver(router *Router, paneID string) func() *outputSink {
	return func() *outputSink { return router.sink(paneID) }
}

// pumpInput forwards conn's FrameInput frames to the remote pane as
// send-keys commands, until conn closes. A non-nil paste handler intercepts
// ctrl+v image pastes first (see paste.go); nil forwards input verbatim.
//
// A frame boundary is not an input-event boundary: the renderer reads its pty
// 4096 bytes at a time, so a mouse report or other escape sequence can straddle
// two frames. An incomplete trailing escape sequence is carried over to the next
// frame, where classification and the paste scan see it whole. A carry no later
// frame completes is flushed after escCarryGrace, so a real lone Escape is still
// delivered.
//
// died fires for every connection close, not just crashes — the caller
// (sweeper.sweep, once the debounced timer forces it) re-derives which
// window is actually dead, so a spurious wake costs one no-op forced sweep
// pass, never a wrong repair.
//
// seen fires for every input frame, before it is forwarded: it is what wakes a
// parked mirror (Config.InputSeen). The keystroke itself is not held for the
// reconnect — send fails closed with no connection, as it does for any outage.
//
// sink resolves the pane's renderer sink once per chunk: its mouse tracker
// classifies dismiss keys and its predictor is fed the typed bytes. It may be
// nil, and may return nil.
func pumpInput(conn net.Conn, remotePane string, send func(string), paste *pasteHandler, died func(), seen func(), sink func() *outputSink) {
	// Read the grace once, before the reader goroutine exists, so the mutable
	// package var is never read concurrently with a test that sets it.
	grace := escCarryGrace

	// A dedicated reader goroutine so a pending escape sequence can be flushed
	// on a timer while this goroutine is otherwise blocked on the next frame.
	// The channel is small and the reader exits with the read error, so it
	// cannot outlive pumpInput; quit unblocks a reader parked on the send.
	type frameOrErr struct {
		f   wire.Frame
		err error
	}
	results := make(chan frameOrErr, 4)
	quit := make(chan struct{})
	defer close(quit)
	go func() {
		for {
			f, err := wire.ReadFrame(conn)
			select {
			case results <- frameOrErr{f, err}:
			case <-quit:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	// deliver classifies and forwards one reassembled input chunk. The dead-key
	// guard goes first: tmux checks deadness before it delivers the key.
	deliver := func(payload []byte) {
		if len(payload) == 0 {
			return
		}
		if paste != nil {
			payload = paste.handle(remotePane, payload)
		}
		// isDismissKey is documented for a non-empty slice; paste.handle can
		// return an empty one when it swallows the payload (paste.go).
		if len(payload) > 0 {
			var s *outputSink
			if sink != nil {
				s = sink()
			}
			var m *mouseModeTracker
			if s != nil {
				m = &s.mouse
			}
			s.keys(payload)
			if isDismissKey(payload, m) {
				send(deadKeyCmd(remotePane))
			}
		}
		for _, args := range controlmode.SendKeysArgs(remotePane, payload, controlmode.InputChunkBytes) {
			send(strings.Join(args, " "))
		}
		if isCancelKey(payload) {
			send(modalClearCmd(remotePane))
		}
	}

	var (
		carry []byte
		timer *time.Timer
		fire  <-chan time.Time
	)
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
			timer = nil
			fire = nil
		}
	}
	defer stopTimer()

	for {
		select {
		case r := <-results:
			if r.err != nil {
				// Deliver whatever is still carried, then report the close.
				stopTimer()
				deliver(carry)
				if died != nil {
					died()
				}
				// A paste still in flight owns bytes only this goroutine may
				// send: settle it through its ready and its final so the path,
				// a failure's erase and the held input are not lost. This
				// waits for every extract and upload, so the return can
				// block up to N * (clipTimeout + pasteTimeout) for N images.
				for paste != nil && paste.pumping() {
					paste.settle(remotePane, <-paste.results(), deliver)
				}
				return
			}
			if r.f.Type != wire.FrameInput {
				continue
			}
			if seen != nil {
				seen()
			}
			stopTimer()
			payload := r.f.Payload
			if len(carry) > 0 {
				payload = append(append([]byte(nil), carry...), payload...)
				carry = nil
			}
			complete, tail := splitIncompleteEscape(payload)
			if len(tail) > 0 {
				carry = append([]byte(nil), tail...)
				timer = time.NewTimer(grace)
				fire = timer.C
			}
			deliver(complete)
		case <-fire:
			timer = nil
			fire = nil
			deliver(carry)
			carry = nil
		case r := <-paste.results():
			// The path, a failure's erase and the input held behind them go
			// out from here, the one goroutine that sends this pane's typing,
			// so their order is fixed.
			if paste != nil {
				paste.settle(remotePane, r, deliver)
			}
		}
	}
}

// isCancelKey reports a frame that is one lone cancel key — the two keys
// tmux's own PANE_CLOSEONCANCEL rule answers (server-client.c). A leading
// 0x1b inside an escape sequence is not one.
func isCancelKey(b []byte) bool {
	return len(b) == 1 && (b[0] == 0x1b || b[0] == 0x03)
}

// modalClearCmd dismisses pane if it is its window's dead modal float. A popup
// opened without -E lingers dead, and until it is removed w->modal stays set, so
// every later display-popup in that window is a no-op. tmux clears it on a
// client's cancel key, which never sees pane input; display-popup -C does it
// server-side. Unlike tmux, a live modal pane keeps its cancel key.
func modalClearCmd(pane string) string {
	return fmt.Sprintf("if -F -t %s '#{&&:#{pane_dead},#{pane_modal_flag}}' 'display-popup -C -t %s'", pane, pane)
}

// isDismissKey reports whether a frame has a key left once every mouse report
// and paste marker is skipped — all server_client_handle_dead_key excludes. A
// paste body counts: tmux checks for a dead pane before its bracket-paste
// diversion. Focus reports are skipped too, a bridge-only choice: a dead pane
// never gets one locally, so one here is local tmux's pane-focus notification.
// Callers never pass it an empty slice. mode carries the pane's negotiated
// mouse encoding; nil means unknown, and the mode-blind heuristic in
// skipX10Mouse applies.
func isDismissKey(b []byte, mode *mouseModeTracker) bool {
	utf8, known := mode.MouseUTF8()
	for len(b) > 0 {
		switch {
		case bytes.HasPrefix(b, []byte("\x1b[I")), bytes.HasPrefix(b, []byte("\x1b[O")):
			b = b[3:]
		case bytes.HasPrefix(b, []byte("\x1b[200~")), bytes.HasPrefix(b, []byte("\x1b[201~")):
			b = b[6:]
		case bytes.HasPrefix(b, []byte("\x1b[<")):
			b = skipSGRMouse(b)
		case bytes.HasPrefix(b, []byte("\x1b[M")):
			b = skipX10Mouse(b, utf8, known)
		default:
			return true
		}
	}
	return false
}

// skipSGRMouse consumes a "\x1b[<" mouse report through its 'M'/'m', or to
// the end of b if the terminator never arrives.
func skipSGRMouse(b []byte) []byte {
	i := 3
	for i < len(b) {
		c := b[i]
		i++
		if c == 'M' || c == 'm' {
			break
		}
	}
	return b[i:]
}

// x10UTF8End reports where the three X10/1005 parameters at b[3:] end (end)
// and how many UTF-8 steps that took (params); incomp is true when a step hit a
// rune truncated by the end of the buffer. end is byte-identical to decoding
// three runes in a loop — a truncated rune still advances by one byte. The
// splitter uses params/incomp to hold a still-open report; skipX10Mouse uses
// end, so both share one length rule and cannot drift.
func x10UTF8End(b []byte) (end, params int, incomp bool) {
	end = 3
	for params = 0; params < 3 && end < len(b); params++ {
		if incompleteUTF8(b[end:]) {
			incomp = true
		}
		_, size := utf8.DecodeRune(b[end:])
		end += size
	}
	return end, params, incomp
}

// incompleteUTF8 reports whether p is a strict, valid prefix of a multi-byte
// UTF-8 rune ending mid-rune: the lead byte needs more bytes, and every present
// byte after it is a valid continuation. An invalid sequence (a wrong
// continuation byte) is not incomplete, so it resolves rather than waits.
func incompleteUTF8(p []byte) bool {
	if len(p) == 0 {
		return false
	}
	first := p[0]
	var need int
	switch {
	case first < 0x80:
		return false
	case first < 0xc2:
		return false // continuation byte or overlong lead
	case first < 0xe0:
		need = 2
	case first < 0xf0:
		need = 3
	case first < 0xf5:
		need = 4
	default:
		return false
	}
	if len(p) >= need {
		return false
	}
	for i := 1; i < len(p); i++ {
		if p[i]&0xc0 != 0x80 {
			return false
		}
	}
	return true
}

// splitIncompleteEscape splits b at the start of a trailing incomplete escape
// sequence: complete is everything safe to classify and forward now, tail is the
// suffix a later frame may complete. It walks b consuming each plain byte and
// each complete sequence, and stops at the first still-open one.
func splitIncompleteEscape(b []byte) (complete, tail []byte) {
	i := 0
	for i < len(b) {
		if b[i] != 0x1b {
			i++
			continue
		}
		end, ok := escapeEnd(b[i:])
		if !ok {
			return b[:i], b[i:]
		}
		i += end
	}
	return b, nil
}

// escapeEnd returns the length of the complete escape sequence at the start of
// b, or ok=false when b is a prefix of one a later byte could complete.
func escapeEnd(b []byte) (int, bool) {
	if len(b) < 2 {
		return 0, false // a lone ESC may open a sequence
	}
	switch b[1] {
	case '[':
		return csiEnd(b)
	case 'O':
		if len(b) < 3 {
			return 0, false // SS3 introducer awaiting its final byte
		}
		return 3, true
	default:
		return 2, true // ESC + one byte (Alt), or ESC ESC
	}
}

// csiEnd returns the length of the CSI sequence at the start of b (which begins
// ESC '['), or ok=false when it is still open.
func csiEnd(b []byte) (int, bool) {
	if len(b) >= 3 && b[2] == 'M' {
		// X10/1005 mouse. Cannot resolve the report until all three UTF-8 params
		// are present: a 6-byte legacy report (three raw bytes) is also a valid
		// prefix of a 7-byte 1005 report, so a still-short one waits for the next
		// frame or the grace flush, which delivers it without re-splitting.
		end, params, incomp := x10UTF8End(b)
		if params < 3 || incomp {
			return 0, false
		}
		raw := min(3+3, len(b))
		if end != raw && (b[3] >= 0xc2 || (raw < len(b) && b[raw]&0xc0 == 0x80)) {
			return end, true
		}
		return raw, true
	}
	if len(b) >= 3 && b[2] == '<' {
		// SGR mouse: private marker '<', terminated by 'M' or 'm'.
		for j := 3; j < len(b); j++ {
			if b[j] == 'M' || b[j] == 'm' {
				return j + 1, true
			}
		}
		return 0, false
	}
	// Generic CSI: parameter/intermediate bytes 0x20-0x3f, then a final byte
	// 0x40-0x7e.
	for j := 2; j < len(b); j++ {
		c := b[j]
		if c >= 0x40 && c <= 0x7e {
			return j + 1, true
		}
		if c < 0x20 || c > 0x3f {
			return j + 1, true // malformed; consume it so the walk advances
		}
	}
	return 0, false
}

// skipX10Mouse consumes a "\x1b[M" report and its three parameters, returning
// the frame after it. tmux writes this report in one of two encodings: the
// legacy X10 form, three raw bytes (button, x, y, each offset by 32), and the
// UTF-8 (1005) form, the same three values written as UTF-8 runes. The pane's
// negotiated mode (utf8, known) resolves the two when the bytes alone cannot.
//
// With the mode known the encoding is exact: a pane in 1005 mode produced the
// UTF-8 reading, one not in it produced the legacy reading.
//
// With the mode unknown (no seed processed yet, or a caller with no tracker) it
// falls back to where the legacy reading cannot be right:
//
//   - a UTF-8 lead byte at the button position cannot be a legacy button (a
//     small value), so the report is 1005; and
//   - a leftover that starts with a UTF-8 continuation byte means the legacy
//     reading split a 1005 rune, so the report is 1005.
//
// Otherwise the legacy reading wins, matching tmux's own input parser, which
// reads the three parameters as raw bytes. Fewer than three params left in b
// consumes to the end. The UTF-8 length comes from x10UTF8End, the same rule
// splitIncompleteEscape uses.
func skipX10Mouse(b []byte, utf8, known bool) []byte {
	raw := min(3+3, len(b))
	utf8End, _, _ := x10UTF8End(b)
	if known {
		if utf8 {
			return b[utf8End:]
		}
		return b[raw:]
	}
	if utf8End != raw && (b[3] >= 0xc2 || (raw < len(b) && b[raw]&0xc0 == 0x80)) {
		return b[utf8End:]
	}
	return b[raw:]
}

// deadKeyCmd mirrors server_client_handle_dead_key: a dead pane whose
// remain-on-exit is key or failed-key is killed by any key. A dead on/failed
// pane is left for the ctl kill-pane verb (prefix + x), as locally.
func deadKeyCmd(pane string) string {
	return fmt.Sprintf("if -F -t %s '#{&&:#{pane_dead},#{||:#{==:#{remain-on-exit},key},#{==:#{remain-on-exit},failed-key}}}' 'kill-pane -t %s'", pane, pane)
}
