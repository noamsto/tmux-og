package main

import (
	"context"
	"errors"
	"os"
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

// TestWatch_NoTimedReread: a re-check tick with no event must not re-read.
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

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); p.e.runPendingWatch(ctx) }()

	select {
	case <-lineDone:
	case <-time.After(3 * time.Second):
		t.Fatal("watch event was never consumed")
	}
	time.Sleep(60 * time.Millisecond) // many re-check ticks, no events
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

// TestWatch_ClassifiesReconnect: stderr drives --since, or a bare rerun after
// the backoff.
func TestWatch_ClassifiesReconnect(t *testing.T) {
	cases := []struct {
		name    string
		stderr  string
		want    int
		backoff bool
	}{
		{"after seq", "stream ended after seq 5; reconnect with --since 5", 5, false},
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
