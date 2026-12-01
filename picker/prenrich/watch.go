package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// watchEvents is the forged watch event set: anything that can flip a pending
// rollup or move the head the rollup belongs to.
const watchEvents = "checks.completed,state.changed,head.changed"

// pendingGroup is one repo's live pending set, derived from the window listing:
// the checkout dir used for exec (a real worktree), the git common dir cache
// key, the branches and sorted PRs whose checks are pending, and the windows
// whose @pr_* options applyCache rewrites.
type pendingGroup struct {
	dir      string
	repoID   string
	branches []string
	prs      []string
	windows  []groupWindow
}

// watchKey identifies one forged watch incarnation: a repo plus its sorted PR
// set, so a changed set re-keys the handle and restarts the watch.
type watchKey string

// watchHandle is one running forged watch, cancellable across re-check ticks.
type watchHandle struct {
	key    watchKey
	cancel context.CancelFunc
	done   chan struct{}
}

// watchArgs is the argv after "forged" for a repo watch: one repo watch, or
// --pr N when exactly one PR is pending, over the lifecycle events. --since is
// the reconnect cursor and is only passed once positive.
func watchArgs(prs []string, since int) []string {
	args := []string{"watch"}
	if len(prs) == 1 {
		args = append(args, "--pr", prs[0])
	}
	args = append(args, "--event", watchEvents)
	if since > 0 {
		args = append(args, "--since", strconv.Itoa(since))
	}
	return args
}

// pidPath is this tmux server's watcher pidfile.
func (e *enricher) pidPath() string {
	return filepath.Join(e.cacheDir, ".pending-watch.pid"+e.srv)
}

// watchKeyOf is the handle key: a repo plus the whole group identity it
// captured (dir, sorted PRs, sorted branches and sorted window targets), so a
// window opened on an already-pending branch mid-episode re-keys the handle
// (cancel old, start a new incarnation) rather than being silently uncovered.
func watchKeyOf(g pendingGroup) watchKey {
	prs := slices.Clone(g.prs)
	slices.Sort(prs)
	branches := slices.Clone(g.branches)
	slices.Sort(branches)
	targets := make([]string, 0, len(g.windows))
	for _, w := range g.windows {
		targets = append(targets, w.target)
	}
	slices.Sort(targets)
	return watchKey(sha1Key(g.repoID) + "|" + g.dir + "|" + strings.Join(prs, ",") + "|" +
		strings.Join(branches, ",") + "|" + strings.Join(targets, ","))
}

// watchInterval clamps a zero or negative ticker/backoff, which NewTicker and
// NewTimer reject (NewTicker(0) panics).
func watchInterval(d time.Duration) time.Duration {
	if d <= 0 {
		return 30 * time.Second
	}
	return d
}

// runPendingWatch multiplexes one forged watch per pending repo until the set
// empties, the ctx is cancelled, or pendingMaxSeconds elapses.
func (e *enricher) runPendingWatch(ctx context.Context) {
	e.mkCacheDir()
	pid := e.pidPath()
	// Fail closed: without the pidfile every 5s tick would detach another
	// long-lived watcher, so a write failure must not run the supervisor.
	if err := os.WriteFile(pid, []byte(strconv.Itoa(os.Getpid())+"\n"+strconv.FormatInt(e.now().Unix(), 10)+"\n"), 0o644); err != nil { //nolint:gosec // pidfile under the poller's own cache dir
		return
	}
	defer removeOwnPidfile(pid)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ticker := time.NewTicker(watchInterval(e.watchRecheck))
	defer ticker.Stop()

	deadline := e.now().Add(pendingMaxSeconds * time.Second)
	handles := map[watchKey]*watchHandle{}
	finished := make(chan struct{}, 1)
	var wg sync.WaitGroup

	for {
		groups := e.pendingGroups()
		live := make(map[string]bool, len(groups))
		for _, g := range groups {
			live[e.pendingMarker(g.repoID)] = true
		}
		e.sweepMarkers(live)

		wanted := make(map[watchKey]pendingGroup, len(groups))
		for _, g := range groups {
			wanted[watchKeyOf(g)] = g
		}
		// Reap finished handles, then cancel handles whose pending set changed.
		for key, h := range handles {
			select {
			case <-h.done:
				delete(handles, key)
			default:
			}
		}
		for key, h := range handles {
			if _, ok := wanted[key]; !ok {
				h.cancel()
				delete(handles, key)
			}
		}
		// Start the wanted handles that are not running.
		for key, g := range wanted {
			if _, ok := handles[key]; ok {
				continue
			}
			if len(handles) >= maxPassEntries {
				break
			}
			hctx, hcancel := context.WithCancel(ctx)
			h := &watchHandle{key: key, cancel: hcancel, done: make(chan struct{})}
			handles[key] = h
			gg := g
			wg.Go(func() {
				e.watchRepo(hctx, gg)
				close(h.done)
				select {
				case finished <- struct{}{}:
				default:
				}
			})
		}

		if len(wanted) == 0 && len(handles) == 0 {
			break
		}
		if !e.now().Before(deadline) {
			for _, h := range handles {
				h.cancel()
			}
			break
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case <-finished:
		}
		if ctx.Err() != nil {
			for _, h := range handles {
				h.cancel()
			}
			break
		}
		// Keep the pidfile mtime fresh so a recycled PID cannot be mistaken for
		// a live watcher after this one is SIGKILLed (its deferred remove never
		// runs).
		touchAt(pid, e.now())
		// Test seam: one call per supervisor loop iteration, after each wakeup.
		if e.watchTickHook != nil {
			e.watchTickHook()
		}
	}
	cancel()
	wg.Wait()
}

// watchRepo runs one repo's watch to completion, reconnecting per the stderr
// classification until the repo settles (a false onLine return) or ctx is
// cancelled.
func (e *enricher) watchRepo(ctx context.Context, g pendingGroup) {
	since := 0
	terminal := false
	for {
		if ctx.Err() != nil {
			return
		}
		err := e.r.watch(ctx, g.dir, "forged", watchArgs(g.prs, since), func() {
			// Watch-then-read: the read must not race the event it is meant to
			// catch, so it runs once the process is live and before any line.
			e.refreshPendingRepo(g, true)
		}, func(line string) bool {
			ev, ok := parseWatchEvent(line)
			if !ok {
				return true
			}
			if ev.Seq > 0 {
				since = ev.Seq
			}
			if ev.Type == "resync" {
				since = 0
			}
			if ev.Type != "resync" && ev.Number != 0 && !slices.Contains(g.prs, strconv.Itoa(ev.Number)) {
				// An event for a PR outside this group's pending set: no read, keep
				// watching while the marker survives. If it is gone the group has
				// settled, so mark terminal and stop rather than reconnect for a
				// pointless forced read.
				if !e.stillPending(g) {
					terminal = true
					return false
				}
				return true
			}
			e.refreshPendingRepo(g, true)
			if !e.stillPending(g) {
				terminal = true
				return false
			}
			return true
		})
		if ctx.Err() != nil {
			return
		}
		if terminal {
			return
		}
		if err == nil {
			// A clean exit with no terminal line: reconnect after a backoff
			// rather than spin.
			if !e.sleep(ctx, watchInterval(e.watchBackoff)) {
				return
			}
			continue
		}
		if we, ok := errors.AsType[*watchExitError](err); ok {
			switch {
			case strings.Contains(we.line, "stream ended after seq"):
				if n, ok := reconnectSince(we.line); ok {
					since = n
				}
				if !e.sleep(ctx, watchInterval(e.watchBackoff)) {
					return
				}
			case strings.Contains(we.line, "stream ended before any event"):
				since = 0
				if !e.sleep(ctx, watchInterval(e.watchBackoff)) {
					return
				}
			default:
				// Bad repo or dial failure: unusable daemon for now. Back off so
				// the marker is left to the normal full pass.
				if !e.sleep(ctx, watchInterval(e.watchBackoff)) {
					return
				}
			}
		} else if !e.sleep(ctx, watchInterval(e.watchBackoff)) {
			return
		}
	}
}

// refreshPendingRepo re-runs the repo-group refresh with --max-age 0, then
// applies the cache to its windows and reconciles the pending marker.
func (e *enricher) refreshPendingRepo(g pendingGroup, fresh bool) {
	e.enrichRepoGroup(g.dir, g.repoID, g.branches, g.windows, true, true, fresh)
}

// stillPending reports whether the repo's pending marker survived the refresh
// the watcher just ran.
func (e *enricher) stillPending(g pendingGroup) bool {
	_, err := os.Stat(e.pendingMarker(g.repoID))
	return err == nil
}

// ensurePendingWatcher starts one detached --watch-pending process unless a
// live pidfile already records one.
func (e *enricher) ensurePendingWatcher(self string) {
	p := e.pidPath()
	// A recorded pid is live only while its pidfile is also fresh: a SIGKILLed
	// watcher leaves the pidfile behind, and the OS may recycle that PID to an
	// unrelated long-lived process.
	if pid, ok := readPidfile(p); ok && pidAlive(pid) &&
		e.now().Unix()-fileMtime(p) < int64(2*watchInterval(e.watchRecheck)/time.Second) {
		return
	}
	// Throttle a re-detach while a start is still in flight: the child has not
	// written its pidfile yet, so a tick would otherwise spawn a second watcher.
	stamp := filepath.Join(e.cacheDir, ".last-watch-spawn"+e.srv)
	if m := fileMtime(stamp); m != 0 && e.now().Unix()-m < int64(watchInterval(e.watchRecheck)/time.Second) {
		return
	}
	touchAt(stamp, e.now())
	_ = os.Remove(p)
	e.r.detach(self, append(append([]string(nil), e.o.cfgArgs...), "--watch-pending")...)
}

// removeOwnPidfile removes the watcher pidfile only while it still records this
// process. A successor watcher may have overwritten it (its own start), and an
// unconditional remove would delete the successor's pidfile and let two
// watchers churn against each other.
func removeOwnPidfile(p string) {
	if got, ok := readPidfile(p); ok && got == os.Getpid() {
		_ = os.Remove(p)
	}
}

// readPidfile parses the "<pid>\n<start epoch>\n" watcher pidfile.
func readPidfile(p string) (int, bool) {
	b, err := os.ReadFile(p) //nolint:gosec // pidfile under the poller's own cache dir
	if err != nil {
		return 0, false
	}
	line, _, _ := strings.Cut(string(b), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

// pidAlive reports whether pid names a live process; EPERM still means it
// exists but belongs to another user.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// watchEvent is the subset of forged's watch line the supervisor needs.
type watchEvent struct {
	Seq    int    `json:"seq"`
	Type   string `json:"type"`
	Number int    `json:"number"`
}

// parseWatchEvent decodes one JSON event line; anything else (a log line, a
// blank) is ignored.
func parseWatchEvent(line string) (watchEvent, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") {
		return watchEvent{}, false
	}
	var ev watchEvent
	if json.Unmarshal([]byte(line), &ev) != nil {
		return watchEvent{}, false
	}
	return ev, true
}

// reconnectSince extracts N from "stream ended after seq N; reconnect ...".
func reconnectSince(line string) (int, bool) {
	const marker = "stream ended after seq "
	_, rest, ok := strings.Cut(line, marker)
	if !ok {
		return 0, false
	}
	rest = strings.TrimSpace(rest)
	if end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' }); end >= 0 {
		rest = rest[:end]
	}
	n, err := strconv.Atoi(rest)
	if err != nil {
		return 0, false
	}
	return n, true
}

// sleep waits d, or returns false as soon as ctx is cancelled.
func (e *enricher) sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		d = time.Millisecond
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
