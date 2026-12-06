package daemon

import (
	"fmt"
	"os"
	"strings"
)

// serverReplaced is a placed runMirror's errServerReplaced: it carries the
// placeholder window the rebuild left in the host session, which the next run
// claims for its first remote window.
type serverReplaced struct{ placeholder string }

func (serverReplaced) Error() string { return errServerReplaced.Error() }

func (serverReplaced) Unwrap() error { return errServerReplaced }

// killOwnWindows closes every window of the host session stamped with this
// daemon's socket — its mirrors, a placeholder, a half-built window — and
// nothing else. Gated on the pin: a restarted local server reuses window ids,
// so an unguarded kill-window could land on an unrelated window. One call per
// window, since a failed command in a `;` chain skips the rest.
func killOwnWindows(cfg Config) {
	if !ownsLocalSession(cfg) {
		return
	}
	own, ok := ownWindows(cfg)
	if !ok {
		fmt.Fprintf(os.Stderr, "daemon: list-windows %s failed; own windows not killed\n", cfg.target())
		return
	}
	for _, w := range own {
		_ = cfg.LocalTmux("kill-window", "-t", w)
	}
}

// closeOwnWindows ends a placed mirror that will not come back. No tombstone
// window is left in the user's session, so why, when set, goes to a client on
// it before every own window is killed.
func closeOwnWindows(cfg Config, why string) {
	if why != "" {
		notifyLocal(cfg, why)
		fmt.Fprintf(os.Stderr, "daemon: %s\n", why)
	}
	killOwnWindows(cfg)
}

// sweepStrayOwnWindows kills every own window a placed startup did not mirror
// into: a daemon that died without its teardown (SIGKILL, a crash) left its
// windows in the host session stamped with the socket path a relaunch reuses,
// so they would otherwise count as this run's. It runs once the registry's
// windows stand — the claimed placeholder among them, an unclaimed one already
// dropped — so the host session never empties. Gated on the pin, as
// killOwnWindows is.
func sweepStrayOwnWindows(cfg Config, reg *registry) {
	if !cfg.Placed || !ownsLocalSession(cfg) {
		return
	}
	own, ok := ownWindows(cfg)
	if !ok {
		fmt.Fprintf(os.Stderr, "daemon: list-windows %s failed; stray own windows kept\n", cfg.target())
		return
	}
	keep := map[string]bool{}
	for _, w := range reg.all() {
		keep[w.localWin] = true
	}
	swept := false
	for _, w := range own {
		if !keep[w] {
			_ = cfg.LocalTmux("kill-window", "-t", w)
			swept = true
		}
	}
	if swept {
		cfg.reflow()
	}
}

// rebuildPlaceholder is a placed rebuild's resetMirrorSession: it replaces the
// own windows with one placeholder (see placeholderArgs) stamped with this
// daemon's identity but no @bridge_win, and returns its id for the next run to
// claim. The
// placeholder goes in before the kills so a host session made only of our
// windows never empties; the listing precedes both, so one that fails adds
// nothing.
func rebuildPlaceholder(cfg Config) (string, bool) {
	if !ownsLocalSession(cfg) {
		return "", false
	}
	own, ok := ownWindows(cfg)
	if !ok {
		fmt.Fprintf(os.Stderr, "daemon: list-windows %s failed; no rebuild placeholder\n", cfg.target())
		return "", false
	}
	end := cfg.target() + ":{end}"
	args := placeholderArgs(cfg, end)
	for _, o := range mirrorIdentity(cfg) {
		args = append(args, ";", "set-option", "-w", "-t", end, o[0], o[1])
	}
	out, err := cfg.LocalTmuxOut(args...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon: new-window in %s: %v\n", cfg.target(), err)
		return "", false
	}
	id, err := parseWindowID(out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return "", false
	}
	for _, w := range own {
		_ = cfg.LocalTmux("kill-window", "-t", w)
	}
	return id, true
}

// vanishedHubFormat lists a window with the server that holds it and the socket
// that stamped it. The sock goes last because a socket path may hold '|'.
const vanishedHubFormat = "#{pid}|#{window_id}|#{@bridge_sock}"

// killVanishedHubWindows kills the registry's windows still standing in other
// sessions once the hub is gone. It runs when the hub vanished: the pin can no
// longer answer, since its session is gone, so the same server pid stands in
// for it — a restarted server reuses window ids but has another pid — and
// registry membership excludes any window a later daemon with the same socket
// path created. Each window is killed once, however many sessions list it.
func killVanishedHubWindows(cfg Config, reg *registry) {
	if !cfg.Placed || cfg.local.serverPID == "" || cfg.LocalTmuxOut == nil {
		return
	}
	out, err := cfg.LocalTmuxOut("list-windows", "-a", "-F", vanishedHubFormat)
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon: list-windows -a failed; windows outside the hub not killed\n")
		return
	}
	tracked := map[string]bool{}
	for _, w := range reg.all() {
		tracked[w.localWin] = true
	}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.SplitN(line, "|", 3)
		if len(f) != 3 || f[0] != cfg.local.serverPID || f[2] != cfg.SockPath || !tracked[f[1]] {
			continue
		}
		tracked[f[1]] = false
		_ = cfg.LocalTmux("kill-window", "-t", f[1])
	}
}
