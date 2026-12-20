package daemon

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/tmux-og/controlmode"
	"github.com/noamsto/tmux-og/picker/project"
)

func TestProjectSnapShipperFlush(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	// Remote clock lags ours by skew seconds, so a live tick is now-skew and
	// writing the remote tick instead of local receive time would fail ReadShipped.
	const skew = 1000
	base := time.Unix(1_700_000_100, 0)
	cur := base

	rawA := "I|0123456789abcdef|noams\n" +
		"R|/srv/work/alpha/.git|main|https://github.com/org/alpha\n" +
		"W|/srv/work/alpha/.git|1111111111111111111111111111111111111111|/srv/work/alpha|main\n"
	rawB := "I|0123456789abcdef|noams\n" +
		"R|/srv/work/beta/.git|main|https://github.com/org/beta\n" +
		"W|/srv/work/beta/.git|2222222222222222222222222222222222222222|/srv/work/beta|main\n"

	encode := func(raw string, remoteTime time.Time) string {
		t.Helper()
		w, ok := project.EncodeShipped(raw, remoteTime)
		if !ok {
			t.Fatalf("EncodeShipped failed for %q", raw)
		}
		return w
	}
	wantA := project.ParseProbe("lab", rawA)
	wantB := project.ParseProbe("lab", rawB)

	s := newProjectSnapShipper("lab", skew)
	s.now = func() time.Time { return cur }

	assertWrittenAt := func(t *testing.T, want project.HostProbe, writtenAt time.Time) {
		t.Helper()
		got, ok := project.ReadShipped("lab", writtenAt.Add(project.ShippedLocalMaxAge))
		if !ok {
			t.Fatalf("ReadShipped at exact max age (%v) returned false", writtenAt.Add(project.ShippedLocalMaxAge))
		}
		if _, ok := project.ReadShipped("lab", writtenAt.Add(project.ShippedLocalMaxAge+time.Millisecond)); ok {
			t.Fatalf("ReadShipped succeeded 1ms past max age for write time %v", writtenAt)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ReadShipped mismatch:\n got %+v\nwant %+v", got, want)
		}
	}

	assertCleared := func(t *testing.T) {
		t.Helper()
		if _, ok := project.ReadShipped("lab", cur); ok {
			t.Fatal("ReadShipped succeeded after clear, want false")
		}
	}

	lastWrite := cur
	lastWant := wantA

	steps := []struct {
		name      string
		advance   time.Duration
		queue     func(now time.Time) string
		silent    bool
		reset     bool
		clear     bool
		reskew    *int64
		wantWrite *project.HostProbe
		wantClear bool
	}{
		{
			name:      "first valid report writes with local receive time",
			queue:     func(now time.Time) string { return encode(rawA, now.Add(-skew*time.Second)) },
			wantWrite: &wantA,
		},
		{
			name:    "same payload with newer remote tick inside floor does not rewrite",
			advance: 10 * time.Second,
			queue:   func(now time.Time) string { return encode(rawA, now.Add(-skew*time.Second)) },
		},
		{
			name:      "changed payload inside floor writes immediately",
			advance:   5 * time.Second,
			queue:     func(now time.Time) string { return encode(rawB, now.Add(-skew*time.Second)) },
			wantWrite: &wantB,
		},
		{
			name:    "nothing pending writes nothing",
			advance: 5 * time.Second,
			silent:  true,
		},
		{
			name:      "same payload past refresh floor rewrites",
			advance:   project.ShippedRefreshFloor,
			queue:     func(now time.Time) string { return encode(rawB, now.Add(-skew*time.Second)) },
			wantWrite: &wantB,
		},
		{
			name:    "oversized sentinel dropped without overwriting",
			advance: time.Second,
			queue:   func(time.Time) string { return "!oversized" },
		},
		{
			name:    "over-max-wire-len string dropped without overwriting",
			advance: time.Second,
			queue: func(now time.Time) string {
				return encode(rawA, now.Add(-skew*time.Second)) + strings.Repeat("A", project.ShippedMaxWireLen)
			},
		},
		{
			name:    "malformed string dropped without overwriting",
			advance: time.Second,
			queue:   func(time.Time) string { return "v1 not-a-tick !!!" },
		},
		{
			name:    "stale remote tick dropped without overwriting",
			advance: time.Second,
			queue: func(now time.Time) string {
				return encode(rawA, now.Add(-skew*time.Second-project.ShippedRemoteTickMaxAge-time.Second))
			},
		},
		{
			name:    "future remote tick dropped without overwriting",
			advance: time.Second,
			queue: func(now time.Time) string {
				return encode(rawA, now.Add(-skew*time.Second+project.ShippedRemoteTickMaxFuture+time.Second))
			},
		},
		{
			name:      "empty value clears shipped file and resets dedup",
			advance:   time.Second,
			queue:     func(time.Time) string { return "" },
			wantClear: true,
		},
		{
			name:      "identical payload after empty clear rewrites immediately",
			advance:   time.Second,
			queue:     func(now time.Time) string { return encode(rawB, now.Add(-skew*time.Second)) },
			wantWrite: &wantB,
		},
		{
			name:    "reset drops queued stale value",
			advance: time.Second,
			queue:   func(now time.Time) string { return encode(rawA, now.Add(-skew*time.Second)) },
			reset:   true,
		},
		{
			name:      "identical payload after reset writes immediately",
			advance:   time.Second,
			queue:     func(now time.Time) string { return encode(rawB, now.Add(-skew*time.Second)) },
			wantWrite: &wantB,
		},
		{
			name:    "reskew updates clock offset for tick validation",
			advance: time.Second,
			reskew:  new(int64),
			queue:   func(now time.Time) string { return encode(rawA, now.Add(-skew*time.Second)) },
		},
		{
			name:      "clear removes shipped file and resets dedup",
			advance:   time.Second,
			clear:     true,
			wantClear: true,
		},
	}

	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			cur = cur.Add(st.advance)
			if st.reskew != nil {
				s.reskew(*st.reskew)
			}
			if st.clear {
				s.clear()
				assertCleared(t)
				return
			}
			if !st.silent {
				s.queue(st.queue(cur))
			}
			if st.reset {
				s.reset()
			}
			s.flush()

			switch {
			case st.wantClear:
				assertCleared(t)
			case st.wantWrite != nil:
				lastWrite = cur
				lastWant = *st.wantWrite
				assertWrittenAt(t, lastWant, lastWrite)
			default:
				assertWrittenAt(t, lastWant, lastWrite)
			}
		})
	}

	// Empty host never touches disk.
	t.Run("empty host is a no-op", func(t *testing.T) {
		emptyCache := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", emptyCache)
		noop := newProjectSnapShipper("", 0)
		noop.now = func() time.Time { return cur }
		noop.queue(encode(rawA, cur))
		noop.flush()
		noop.clear()
		if _, err := os.Stat(filepath.Join(emptyCache, "tmux-og")); !os.IsNotExist(err) {
			t.Fatalf("empty host touched disk: stat err = %v", err)
		}
	})
}

func TestProjectSnapShipperWriteFailureDoesNotSuppressRetry(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	shippedDir := project.ShippedDir()
	if err := os.MkdirAll(shippedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shippedDir, 0o770); err != nil { //nolint:gosec // G302: test needs group-writable dir
		t.Fatal(err)
	}

	cur := time.Unix(1_700_000_100, 0)
	raw := "I|0123456789abcdef|noams\n" +
		"R|/srv/work/alpha/.git|main|https://github.com/org/alpha\n" +
		"W|/srv/work/alpha/.git|1111111111111111111111111111111111111111|/srv/work/alpha|main\n"
	wire, ok := project.EncodeShipped(raw, cur)
	if !ok {
		t.Fatal("EncodeShipped failed")
	}

	s := newProjectSnapShipper("lab", 0)
	s.now = func() time.Time { return cur }
	s.queue(wire)
	s.flush()

	if s.wrote {
		t.Fatal("s.wrote = true after failed WriteShipped, want false")
	}

	if err := os.Chmod(shippedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cur = cur.Add(time.Second)
	s.queue(wire)
	s.flush()

	if !s.wrote {
		t.Fatal("s.wrote = false after retry on fixed dir, want true")
	}
	got, ok := project.ReadShipped("lab", cur)
	if !ok {
		t.Fatal("ReadShipped returned false after retry")
	}
	want := project.ParseProbe("lab", raw)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadShipped mismatch:\n got %+v\nwant %+v", got, want)
	}
}

func TestProjectSnapSubscriptionLive(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	requireLiveTmux(t)

	t.Setenv("TMUX", "")
	if err := os.Unsetenv("TMUX"); err != nil {
		t.Fatal(err)
	}
	tmux := startIsolatedTmux(t, "CLAUDE_STATUS_DIR="+privateDir(t))

	for _, clear := range [][]string{
		{"set-hook", "-g", "-u", "-B", "@og-project-tick"},
		{"set", "-gu", "@og-project-tick"},
	} {
		if out, err := tmux(clear...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", clear, err, out)
		}
	}

	ctl := tmux("-C", "attach-session", "-t", "w")
	stdin, err := ctl.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := ctl.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := ctl.Start(); err != nil {
		t.Fatalf("control client: %v", err)
	}
	t.Cleanup(func() {
		_ = ctl.Process.Kill()
		_ = ctl.Wait()
	})

	lines := make(chan string, 256)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()

	if _, err := fmt.Fprintln(stdin, subscribeCmd(projectSnapSubName, "", ctlSafe(projectSnapFormat))); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	prefix := "%subscription-changed " + projectSnapSubName + " "
	initial := waitForLine(t, lines, func(l string) bool { return strings.HasPrefix(l, prefix) })
	if v, ok := subscriptionValue(controlmode.ParseLine(initial), projectSnapSubName); !ok || v != "" {
		t.Fatalf("initial report = %q, %v; want empty value for unset option", v, ok)
	}

	now := time.Now()
	raw := "I|0123456789abcdef|noams\n" +
		"R|/srv/work/alpha/.git|main|https://github.com/org/alpha\n" +
		"W|/srv/work/alpha/.git|1111111111111111111111111111111111111111|/srv/work/alpha|main\n"
	wire, ok := project.EncodeShipped(raw, now)
	if !ok {
		t.Fatal("EncodeShipped failed")
	}
	tmuxMust(t, tmux, "set-option", "-g", project.ShippedOption, wire)

	gotLine := waitForLine(t, lines, func(l string) bool {
		return strings.HasPrefix(l, prefix) && strings.HasSuffix(l, wire)
	})
	if !regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `\$\d+ - - - : `).MatchString(gotLine) {
		t.Errorf("line = %q, want session-scoped '%s$N - - - : ' report", gotLine, prefix)
	}
	val, ok := subscriptionValue(controlmode.ParseLine(gotLine), projectSnapSubName)
	if !ok || val != wire {
		t.Fatalf("value = %q, %v; want %q", val, ok, wire)
	}

	shipper := newProjectSnapShipper("lab", 0)
	shipper.now = func() time.Time { return now }
	shipper.queue(val)
	shipper.flush()

	want := project.ParseProbe("lab", raw)
	got, ok := project.ReadShipped("lab", now)
	if !ok {
		t.Fatal("ReadShipped returned false after valid subscription delivery")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadShipped mismatch:\n got %+v\nwant %+v", got, want)
	}

	// Append past ShippedMaxWireLen (12288) in two 7000-byte chunks and confirm !oversized.
	chunk := strings.Repeat("x", 7000)
	tmuxMust(t, tmux, "set-option", "-g", project.ShippedOption, chunk)
	tmuxMust(t, tmux, "set-option", "-g", "-a", project.ShippedOption, chunk)

	overLine := waitForLine(t, lines, func(l string) bool {
		return strings.HasPrefix(l, prefix) && strings.HasSuffix(l, "!oversized")
	})
	overVal, ok := subscriptionValue(controlmode.ParseLine(overLine), projectSnapSubName)
	if !ok || overVal != "!oversized" {
		t.Fatalf("oversized report = %q, %v; want !oversized", overVal, ok)
	}
	shipper.queue(overVal)
	shipper.flush()

	still, ok := project.ReadShipped("lab", now)
	if !ok {
		t.Fatal("ReadShipped returned false after !oversized delivery")
	}
	if !reflect.DeepEqual(still, want) {
		t.Fatalf("valid shipped file was overwritten after !oversized:\n got %+v\nwant %+v", still, want)
	}
}
