package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// watchEvent is the forged watch line's JSON shape.
const (
	watchEventList = "checks.completed,state.changed,head.changed"

	forgedIdentPrefix  = "pr list --state open --limit 100 --json " + identityBatchField
	forgedChecksPrefix = "pr list --state open --limit 100 --json " + checksBatchFields
)

// newWatchEnv is a forged+gh fake runner and an enricher over a temp cache,
// with tiny watch intervals so the supervisor ticks instantly.
func newWatchEnv(t *testing.T) *passEnv {
	t.Helper()
	f := newFakeRunner("forged", "gh")
	e := testEnricher(t, f, opts{icons: testIcons})
	e.watchRecheck = 5 * time.Millisecond
	e.watchBackoff = 5 * time.Millisecond
	return &passEnv{t: t, f: f, e: e}
}

// pendingRow is a non-mirror window whose checks are pending and that names a
// real PR, the only rows pendingGroups keeps.
func pendingRow(target, dir, br, pr string) string {
	return row(target, dir, "", br, "", "", pr, "open", "pending", "", "", "", "")
}

// forgedCalls returns the forged calls whose "args..." start with prefix.
func forgedCalls(f *fakeRunner, prefix string) []call {
	var out []call
	for _, c := range f.byName("forged") {
		if strings.HasPrefix(strings.Join(c.args, " "), prefix) {
			out = append(out, c)
		}
	}
	return out
}

func (p *passEnv) forged(prefix, out string, err error) {
	p.f.on("forged "+prefix, out, err)
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("runPendingWatch did not return")
	}
}

// TestWatch_EventTriggersFreshReads: one onStart read plus one event read, both
// at --max-age 0, and the settled state written back to the window.
func TestWatch_EventTriggersFreshReads(t *testing.T) {
	p := newWatchEnv(t)
	p.windows(pendingRow("$1:@1", "/a", "feat/x", "7"))
	p.repo("/a", "/a/.git")
	p.forged(forgedIdentPrefix, "["+prObj("feat/x")+"]", nil)
	p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", pendingRollup)+"]", nil)

	var seqMu sync.Mutex
	var seq []string
	record := func(s string) { seqMu.Lock(); seq = append(seq, s); seqMu.Unlock() }

	lineDone := make(chan struct{})
	var lineOnce sync.Once
	p.f.watchFn = func(ctx context.Context, dir, name string, args []string, onStart func(), onLine func(string) bool) error {
		record("watch")
		onStart()
		record("onStart")
		p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", successRollup)+"]", nil)
		record("line")
		onLine(`{"seq":1,"type":"checks.completed","number":7}`)
		lineOnce.Do(func() { close(lineDone) })
		<-ctx.Done()
		return nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); p.e.runPendingWatch(ctx) }()

	select {
	case <-lineDone:
	case <-time.After(3 * time.Second):
		t.Fatal("watch event was never consumed")
	}
	cancel()
	waitDone(t, done)

	// (a) the watch argv names the three events.
	watches := p.f.kind("watch")
	if len(watches) == 0 {
		t.Fatal("no watch call recorded")
	}
	if got := watches[0].args; !slices.Contains(got, watchEventList) {
		t.Errorf("watch args = %v, want the three events", got)
	}
	// (b) onStart ran before the first line was consumed.
	seqMu.Lock()
	got := append([]string(nil), seq...)
	seqMu.Unlock()
	i, j := slices.Index(got, "onStart"), slices.Index(got, "line")
	if i < 0 || j < 0 || i > j {
		t.Errorf("order = %v, want onStart before line", got)
	}
	// (c) exactly two checks reads, both fresh.
	checks := forgedCalls(p.f, forgedChecksPrefix)
	if len(checks) != 2 {
		t.Fatalf("checks reads = %d, want 2", len(checks))
	}
	for _, c := range checks {
		if n := len(c.args); n < 2 || c.args[n-2] != "--max-age" || c.args[n-1] != "0" {
			t.Errorf("checks read %v missing --max-age 0", c.args)
		}
	}
	// (d) the event's settled rollup was applied.
	if got := lastOpt(t, p, "@pr_check_state"); got != "success" {
		t.Errorf("@pr_check_state = %q, want success", got)
	}
}

// TestWatch_NoTimedReread: a re-check tick with no event must not re-read. The
// tick hook makes the assertion deterministic: it waits for real supervisor
// iterations instead of racing a wall-clock sleep.
func TestWatch_NoTimedReread(t *testing.T) {
	p := newWatchEnv(t)
	p.windows(pendingRow("$1:@1", "/a", "feat/x", "7"))
	p.repo("/a", "/a/.git")
	p.forged(forgedIdentPrefix, "["+prObj("feat/x")+"]", nil)
	p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", pendingRollup)+"]", nil)

	lineDone := make(chan struct{})
	var once sync.Once
	p.f.watchFn = func(ctx context.Context, dir, name string, args []string, onStart func(), onLine func(string) bool) error {
		onStart()
		onLine(`{"seq":1,"type":"checks.completed","number":7}`)
		once.Do(func() { close(lineDone) })
		<-ctx.Done()
		return nil
	}
	ticks := make(chan struct{}, 8)
	p.e.watchTickHook = func() {
		select {
		case ticks <- struct{}{}:
		default:
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); p.e.runPendingWatch(ctx) }()

	select {
	case <-lineDone:
	case <-time.After(3 * time.Second):
		t.Fatal("watch event was never consumed")
	}
	// Block until at least two re-check ticks have run with no events.
	for i := 0; i < 2; i++ {
		select {
		case <-ticks:
		case <-time.After(3 * time.Second):
			t.Fatalf("only %d re-check ticks fired", i)
		}
	}
	if got := len(forgedCalls(p.f, forgedChecksPrefix)); got != 2 {
		t.Errorf("checks reads = %d, want 2 (no timed re-read)", got)
	}
	cancel()
	waitDone(t, done)
}

// TestWatch_ExitsWhenPendingClears: a settled rollup ends the watcher and
// removes the pidfile, without a second incarnation.
func TestWatch_ExitsWhenPendingClears(t *testing.T) {
	p := newWatchEnv(t)
	p.windows(pendingRow("$1:@1", "/a", "feat/x", "7"))
	p.repo("/a", "/a/.git")
	p.forged(forgedIdentPrefix, "["+prObj("feat/x")+"]", nil)
	p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", pendingRollup)+"]", nil)

	p.f.watchFn = func(ctx context.Context, dir, name string, args []string, onStart func(), onLine func(string) bool) error {
		onStart()
		p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", successRollup)+"]", nil)
		p.windows(row("$1:@1", "/a", "", "feat/x", "", "", "7", "open", "success", "", "", "", ""))
		onLine(`{"seq":1,"type":"checks.completed","number":7}`)
		<-ctx.Done()
		return nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); p.e.runPendingWatch(ctx) }()

	waitDone(t, done)
	if exists(p.e.pidPath()) {
		t.Error("pidfile not removed on exit")
	}
	if n := len(p.f.kind("watch")); n != 1 {
		t.Errorf("watch incarnations = %d, want 1", n)
	}
}

// TestWatch_RekeysOnNewPendingPR: a changed pending set cancels the old handle
// and starts a repo-wide watch, with exactly one new onStart read.
func TestWatch_RekeysOnNewPendingPR(t *testing.T) {
	p := newWatchEnv(t)
	p.windows(pendingRow("$1:@1", "/a", "feat/x", "7"))
	p.repo("/a", "/a/.git")
	p.forged(forgedIdentPrefix, "["+prObj("feat/x")+"]", nil)
	p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", pendingRollup)+"]", nil)

	firstStarted := make(chan struct{})
	firstDone := make(chan struct{})
	secondStarted := make(chan []string, 1)
	var mu sync.Mutex
	var readDeltas []int
	p.f.watchFn = func(ctx context.Context, dir, name string, args []string, onStart func(), onLine func(string) bool) error {
		before := len(forgedCalls(p.f, forgedChecksPrefix))
		onStart()
		after := len(forgedCalls(p.f, forgedChecksPrefix))
		mu.Lock()
		readDeltas = append(readDeltas, after-before)
		n := len(readDeltas)
		mu.Unlock()
		if n == 1 {
			close(firstStarted)
			<-ctx.Done()
			close(firstDone)
			return nil
		}
		secondStarted <- append([]string(nil), args...)
		<-ctx.Done()
		return nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); p.e.runPendingWatch(ctx) }()

	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first watch did not start")
	}
	p.windows(
		pendingRow("$1:@1", "/a", "feat/x", "7"),
		pendingRow("$1:@2", "/a", "feat/y", "8"),
	)
	p.forged(forgedIdentPrefix, "["+prObj("feat/x")+","+prObj("feat/y")+"]", nil)
	p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", pendingRollup)+","+checksObj("feat/y", "bbbb", pendingRollup)+"]", nil)

	var secondArgs []string
	select {
	case secondArgs = <-secondStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("second watch did not start")
	}
	select {
	case <-firstDone:
	case <-time.After(3 * time.Second):
		t.Fatal("old watch was not cancelled")
	}
	if slices.Contains(secondArgs, "--pr") {
		t.Errorf("second watch argv = %v, want repo-wide", secondArgs)
	}
	if !slices.Contains(secondArgs, watchEventList) {
		t.Errorf("second watch argv = %v, missing events", secondArgs)
	}
	mu.Lock()
	deltas := append([]int(nil), readDeltas...)
	mu.Unlock()
	if len(deltas) != 2 || deltas[1] != 1 {
		t.Errorf("onStart read deltas = %v, want [1 1]", deltas)
	}
	cancel()
	waitDone(t, done)
}

// TestWatch_StalePidIsReplaced: a dead pid is cleared and a watcher started;
// a live pid suppresses a second start.
func TestWatch_StalePidIsReplaced(t *testing.T) {
	p := newWatchEnv(t)
	if err := os.WriteFile(p.e.pidPath(), []byte("99999999\n"+strconv.FormatInt(testNowUnix, 10)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.e.ensurePendingWatcher("/bin/self")
	det := p.f.kind("detach")
	if len(det) != 1 || !slices.Contains(det[0].args, "--watch-pending") {
		t.Fatalf("detach = %v, want one --watch-pending", det)
	}
	if err := os.WriteFile(p.e.pidPath(), []byte(strconv.Itoa(os.Getpid())+"\n"+strconv.FormatInt(testNowUnix, 10)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.e.ensurePendingWatcher("/bin/self")
	if n := len(p.f.kind("detach")); n != 1 {
		t.Errorf("detach calls = %d, want 1 (live pid replaced)", n)
	}
}

// TestWatch_StaleMtimeLivePidIsReplaced: a live PID whose pidfile mtime is old
// is a recycled PID, not a watcher (SIGKILL skips the deferred remove); a fresh
// mtime still suppresses the detach.
func TestWatch_StaleMtimeLivePidIsReplaced(t *testing.T) {
	p := newWatchEnv(t)
	p.e.watchRecheck = time.Second // freshness window = 2s
	body := []byte(strconv.Itoa(os.Getpid()) + "\n" + strconv.FormatInt(testNowUnix, 10) + "\n")
	if err := os.WriteFile(p.e.pidPath(), body, 0o644); err != nil {
		t.Fatal(err)
	}
	touchAt(p.e.pidPath(), time.Unix(testNowUnix-3, 0))
	p.e.ensurePendingWatcher("/bin/self")
	det := p.f.kind("detach")
	if len(det) != 1 || !slices.Contains(det[0].args, "--watch-pending") {
		t.Fatalf("detach = %v, want one --watch-pending (stale mtime, live pid)", det)
	}
	// A fresh mtime on the same live PID suppresses a second detach.
	if err := os.WriteFile(p.e.pidPath(), body, 0o644); err != nil {
		t.Fatal(err)
	}
	touchAt(p.e.pidPath(), p.e.now())
	p.e.ensurePendingWatcher("/bin/self")
	if n := len(p.f.kind("detach")); n != 1 {
		t.Errorf("detach calls = %d, want 1 (fresh mtime suppresses)", n)
	}
}

// TestRemoveOwnPidfile_LeavesSuccessor: the deferred removal must not delete a
// pidfile a successor watcher has already overwritten, but must remove one that
// still records this process.
func TestRemoveOwnPidfile_LeavesSuccessor(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".pending-watch.pid")
	body := func(pid int) []byte {
		return []byte(strconv.Itoa(pid) + "\n" + strconv.FormatInt(testNowUnix, 10) + "\n")
	}
	if err := os.WriteFile(p, body(os.Getpid()+1), 0o644); err != nil {
		t.Fatal(err)
	}
	removeOwnPidfile(p)
	if !exists(p) {
		t.Error("removed a pidfile recording another pid")
	}
	if err := os.WriteFile(p, body(os.Getpid()), 0o644); err != nil {
		t.Fatal(err)
	}
	removeOwnPidfile(p)
	if exists(p) {
		t.Error("did not remove the pidfile recording this process")
	}
}

// TestWatch_ClassifiesReconnect: stderr drives --since, or a bare rerun after
// the backoff.
func TestWatch_ClassifiesReconnect(t *testing.T) {
	cases := []struct {
		name    string
		stderr  string
		want    int
		backoff bool
	}{
		{"after seq", "stream ended after seq 5; reconnect with --since 5", 5, true},
		{"before any event", "stream ended before any event", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newWatchEnv(t)
			p.e.watchBackoff = 40 * time.Millisecond
			p.windows(pendingRow("$1:@1", "/a", "feat/x", "7"))
			p.repo("/a", "/a/.git")
			p.forged(forgedIdentPrefix, "["+prObj("feat/x")+"]", nil)
			p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", pendingRollup)+"]", nil)

			var mu sync.Mutex
			var starts []time.Time
			second := make(chan []string, 1)
			p.f.watchFn = func(ctx context.Context, dir, name string, args []string, onStart func(), onLine func(string) bool) error {
				mu.Lock()
				starts = append(starts, time.Now())
				n := len(starts)
				mu.Unlock()
				onStart()
				if n == 1 {
					return &watchExitError{line: tc.stderr, code: 1}
				}
				second <- append([]string(nil), args...)
				<-ctx.Done()
				return nil
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); p.e.runPendingWatch(ctx) }()

			var args []string
			select {
			case args = <-second:
			case <-time.After(3 * time.Second):
				t.Fatal("no reconnect")
			}
			mu.Lock()
			gap := starts[1].Sub(starts[0])
			mu.Unlock()
			if tc.want > 0 {
				if !slices.Contains(args, "--since") || !slices.Contains(args, strconv.Itoa(tc.want)) {
					t.Errorf("reconnect args = %v, want --since %d", args, tc.want)
				}
			} else if slices.Contains(args, "--since") {
				t.Errorf("reconnect args = %v, want no --since", args)
			}
			if tc.backoff && gap < p.e.watchBackoff {
				t.Errorf("reconnect gap = %v, want >= %v", gap, p.e.watchBackoff)
			}
			cancel()
			waitDone(t, done)
		})
	}
}

// TestWatch_DialFailureBacksOff: a dial error retries with a backoff and stops
// on cancellation rather than spinning.
func TestWatch_DialFailureBacksOff(t *testing.T) {
	p := newWatchEnv(t)
	p.e.watchBackoff = 5 * time.Millisecond
	p.windows(pendingRow("$1:@1", "/a", "feat/x", "7"))
	p.repo("/a", "/a/.git")
	p.forged(forgedIdentPrefix, "["+prObj("feat/x")+"]", nil)
	p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", pendingRollup)+"]", nil)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var mu sync.Mutex
	calls := 0
	p.f.watchFn = func(c context.Context, dir, name string, args []string, onStart func(), onLine func(string) bool) error {
		onStart()
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n >= 3 {
			cancel()
		}
		return errors.New("dial tcp 127.0.0.1:9: connect: connection refused")
	}

	done := make(chan struct{})
	go func() { defer close(done); p.e.runPendingWatch(ctx) }()
	waitDone(t, done)
	mu.Lock()
	n := calls
	mu.Unlock()
	if n < 3 {
		t.Errorf("watch invocations = %d, want >= 3 retries", n)
	}
	if n > 50 {
		t.Errorf("watch invocations = %d, looks like a busy loop", n)
	}
}

// TestExecWatch_OverCapLineReturnsError: a >1 MiB stdout line must not wedge
// the handle. watch returns promptly with a *watchExitError and kills the
// child, rather than parking on Wait while it sleeps.
func TestExecWatch_OverCapLineReturnsError(t *testing.T) {
	start := time.Now()
	err := (execRunner{}).watch(t.Context(), t.TempDir(), "sh", []string{"-c",
		"head -c 2000000 /dev/zero | tr '\\0' x; echo; exec sleep 30"},
		nil, func(string) bool { return true })
	if err == nil {
		t.Fatal("watch returned nil, want *watchExitError")
	}
	var we *watchExitError
	if !errors.As(err, &we) {
		t.Fatalf("watch error = %T (%v), want *watchExitError", err, err)
	}
	if !strings.Contains(we.line, "watch stdout") {
		t.Errorf("watchExitError.line = %q, want a watch stdout error", we.line)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("watch returned after %v; the over-cap line wedged the handle", elapsed)
	}
}

// TestWatch_PidfileWriteFailsClosed: a pidfile write failure must stop the
// supervisor instead of detaching a watcher on every tick.
func TestWatch_PidfileWriteFailsClosed(t *testing.T) {
	p := newWatchEnv(t)
	// A regular file where the cache dir must be makes the pidfile write fail.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.e.cacheDir = blocker
	p.windows(pendingRow("$1:@1", "/a", "feat/x", "7"))
	p.repo("/a", "/a/.git")
	p.forged(forgedIdentPrefix, "["+prObj("feat/x")+"]", nil)
	p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", pendingRollup)+"]", nil)
	p.f.watchFn = func(ctx context.Context, dir, name string, args []string, onStart func(), onLine func(string) bool) error {
		t.Error("watch started despite the pidfile write failing")
		return nil
	}

	done := make(chan struct{})
	go func() { defer close(done); p.e.runPendingWatch(t.Context()) }()
	waitDone(t, done)
	if n := len(p.f.kind("watch")); n != 0 {
		t.Errorf("watch incarnations = %d, want 0", n)
	}
}

// TestWatch_SpawnThrottle: a tick must not re-detach while a start is in
// flight, and the throttle lifts after watchRecheck.
func TestWatch_SpawnThrottle(t *testing.T) {
	p := newWatchEnv(t)
	p.e.watchRecheck = 30 * time.Second
	p.e.ensurePendingWatcher("/bin/self")
	if n := len(p.f.kind("detach")); n != 1 {
		t.Fatalf("detach calls = %d, want 1", n)
	}
	p.e.ensurePendingWatcher("/bin/self")
	if n := len(p.f.kind("detach")); n != 1 {
		t.Errorf("detach calls = %d, want 1 (throttled)", n)
	}
	stamp := filepath.Join(p.e.cacheDir, ".last-watch-spawn"+p.e.srv)
	touchAt(stamp, time.Unix(testNowUnix-31, 0))
	p.e.ensurePendingWatcher("/bin/self")
	if n := len(p.f.kind("detach")); n != 2 {
		t.Errorf("detach calls = %d, want 2 after the throttle window", n)
	}
}

// TestWatch_RekeysOnNewWindow: a window added on an already-pending branch
// changes the group identity, so the handle re-keys and the new incarnation's
// onStart writes the new window's options.
func TestWatch_RekeysOnNewWindow(t *testing.T) {
	p := newWatchEnv(t)
	p.windows(pendingRow("$1:@1", "/a", "feat/x", "7"))
	p.repo("/a", "/a/.git")
	p.forged(forgedIdentPrefix, "["+prObj("feat/x")+"]", nil)
	p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", pendingRollup)+"]", nil)

	firstStarted := make(chan struct{})
	firstDone := make(chan struct{})
	secondStarted := make(chan struct{})
	var mu sync.Mutex
	n := 0
	p.f.watchFn = func(ctx context.Context, dir, name string, args []string, onStart func(), onLine func(string) bool) error {
		mu.Lock()
		n++
		cur := n
		mu.Unlock()
		onStart()
		if cur == 1 {
			close(firstStarted)
			<-ctx.Done()
			close(firstDone)
			return nil
		}
		close(secondStarted)
		<-ctx.Done()
		return nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); p.e.runPendingWatch(ctx) }()

	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first watch did not start")
	}
	// Same branch and PR: only the window set changes.
	p.windows(
		pendingRow("$1:@1", "/a", "feat/x", "7"),
		pendingRow("$1:@2", "/a", "feat/x", "7"),
	)
	select {
	case <-secondStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("second watch did not start after the window set changed")
	}
	select {
	case <-firstDone:
	case <-time.After(3 * time.Second):
		t.Fatal("old watch was not cancelled")
	}
	if got, ok := setOptForTarget(p.f, "$1:@2", "@pr_number"); !ok || got != "7" {
		t.Errorf("new window @pr_number = %q (found=%v), want 7", got, ok)
	}
	cancel()
	waitDone(t, done)
}

// TestWatch_UnrelatedEventSkipsRead: an event for a PR outside the group's
// pending set must not force a checks read.
func TestWatch_UnrelatedEventSkipsRead(t *testing.T) {
	p := newWatchEnv(t)
	p.windows(pendingRow("$1:@1", "/a", "feat/x", "7"))
	p.repo("/a", "/a/.git")
	p.forged(forgedIdentPrefix, "["+prObj("feat/x")+"]", nil)
	p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", pendingRollup)+"]", nil)

	lineDone := make(chan struct{})
	var once sync.Once
	p.f.watchFn = func(ctx context.Context, dir, name string, args []string, onStart func(), onLine func(string) bool) error {
		onStart()
		onLine(`{"seq":1,"type":"checks.completed","number":999}`)
		once.Do(func() { close(lineDone) })
		<-ctx.Done()
		return nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); p.e.runPendingWatch(ctx) }()

	select {
	case <-lineDone:
	case <-time.After(3 * time.Second):
		t.Fatal("watch event was never consumed")
	}
	if got := len(forgedCalls(p.f, forgedChecksPrefix)); got != 1 {
		t.Errorf("checks reads = %d, want 1 (unrelated event skipped)", got)
	}
	cancel()
	waitDone(t, done)
}

// TestWatch_UnrelatedEventMarkerGoneIsTerminal: an unrelated event whose group
// marker is already gone must end the repo watch, not reconnect for a forced
// onStart read. Exercised on watchRepo directly so the assertion is about the
// terminal flag, not the supervisor's re-keying.
func TestWatch_UnrelatedEventMarkerGoneIsTerminal(t *testing.T) {
	p := newWatchEnv(t)
	p.repo("/a", "/a/.git")
	p.forged(forgedIdentPrefix, "["+prObj("feat/x")+"]", nil)
	p.forged(forgedChecksPrefix, "["+checksObj("feat/x", "aaaa", pendingRollup)+"]", nil)

	g := pendingGroup{
		dir:      "/a",
		repoID:   "/a/.git",
		branches: []string{"feat/x"},
		prs:      []string{"7"},
		windows:  []groupWindow{{target: "$1:@1", branch: "feat/x"}},
	}

	var mu sync.Mutex
	starts := 0
	p.f.watchFn = func(ctx context.Context, dir, name string, args []string, onStart func(), onLine func(string) bool) error {
		mu.Lock()
		starts++
		mu.Unlock()
		onStart()
		// The repo settled elsewhere: its marker is gone by the time the
		// unrelated event lands.
		_ = os.Remove(p.marker("/a/.git"))
		onLine(`{"seq":1,"type":"checks.completed","number":999}`)
		return nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); p.e.watchRepo(ctx, g) }()
	waitDone(t, done)
	mu.Lock()
	n := starts
	mu.Unlock()
	if n != 1 {
		t.Errorf("watch starts = %d, want 1 (marker gone must be terminal)", n)
	}
}

// setOptForTarget returns the last @-option value written to one window target.
func setOptForTarget(f *fakeRunner, target, opt string) (string, bool) {
	var val string
	found := false
	for _, c := range setOptCalls(f) {
		if len(c.args) >= 6 && c.args[2] == target && c.args[4] == opt {
			val, found = c.args[5], true
		}
	}
	return val, found
}

// TestWatchArgs is the no-daemon rule: repo-wide for several PRs, --pr N for
// one, --since N only when the cursor is positive.
func TestWatchArgs(t *testing.T) {
	cases := []struct {
		name  string
		prs   []string
		since int
		want  []string
	}{
		{"repo-wide", []string{"7", "8"}, 0, []string{"watch", "--event", watchEventList}},
		{"single PR", []string{"7"}, 0, []string{"watch", "--pr", "7", "--event", watchEventList}},
		{"single PR with since", []string{"7"}, 5, []string{"watch", "--pr", "7", "--event", watchEventList, "--since", "5"}},
		{"repo-wide with since", []string{"7", "8"}, 9, []string{"watch", "--event", watchEventList, "--since", "9"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := watchArgs(tc.prs, tc.since); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("watchArgs(%v, %d) = %v, want %v", tc.prs, tc.since, got, tc.want)
			}
		})
	}
}
