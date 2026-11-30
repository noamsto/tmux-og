package project

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCall is one recorded Run or RunScript call.
type fakeCall struct {
	Argv     []string
	Script   string    // empty for Run
	Deadline time.Time // the call's context deadline; zero when it has none
}

// fakeReply answers one matched call.
type fakeReply func(c fakeCall) (stdout, stderr string, err error)

type fakeHandler struct {
	prefix []string
	script string // substring the script must contain; "" matches any
	reply  fakeReply
}

// fakeTmux is a ScriptRunner that answers calls from handlers matched in registration order. A call
// no handler matches fails the test. Safe for the parallel host probes open runs.
type fakeTmux struct {
	t *testing.T

	mu       sync.Mutex
	calls    []fakeCall
	handlers []fakeHandler
}

func newFakeTmux(t *testing.T) *fakeTmux { return &fakeTmux{t: t} }

// on answers a call whose argv starts with prefix and whose script contains script (any when "").
func (f *fakeTmux) on(prefix []string, script string, reply fakeReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers = append(f.handlers, fakeHandler{prefix: prefix, script: script, reply: reply})
}

// fakeOut replies with stdout and no error.
func fakeOut(stdout string) fakeReply {
	return func(fakeCall) (string, string, error) { return stdout, "", nil }
}

// fakeFail replies with stderr and err.
func fakeFail(stderr string, err error) fakeReply {
	return func(fakeCall) (string, string, error) { return "", stderr, err }
}

// fakeSeq replies with each reply in turn, repeating the last.
func fakeSeq(replies ...fakeReply) fakeReply {
	var mu sync.Mutex
	i := 0
	return func(c fakeCall) (string, string, error) {
		mu.Lock()
		r := replies[min(i, len(replies)-1)]
		i++
		mu.Unlock()
		return r(c)
	}
}

func (f *fakeTmux) Run(ctx context.Context, argv []string) (string, string, error) {
	return f.dispatch(ctx, fakeCall{Argv: slices.Clone(argv)})
}

func (f *fakeTmux) RunScript(ctx context.Context, argv []string, script string) (string, string, error) {
	return f.dispatch(ctx, fakeCall{Argv: slices.Clone(argv), Script: script})
}

func (f *fakeTmux) dispatch(ctx context.Context, c fakeCall) (string, string, error) {
	c.Deadline, _ = ctx.Deadline()
	f.mu.Lock()
	f.calls = append(f.calls, c)
	var reply fakeReply
	for _, h := range f.handlers {
		if hasPrefix(c.Argv, h.prefix) && strings.Contains(c.Script, h.script) {
			reply = h.reply
			break
		}
	}
	f.mu.Unlock()
	if reply == nil {
		f.t.Errorf("unexpected call: %q script=%q", c.Argv, c.Script)
		return "", "", ctx.Err()
	}
	return reply(c)
}

func hasPrefix(argv, prefix []string) bool {
	return len(argv) >= len(prefix) && slices.Equal(argv[:len(prefix)], prefix)
}

// log returns a copy of the calls so far, in order.
func (f *fakeTmux) log() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// count is the number of calls whose argv starts with prefix.
func (f *fakeTmux) count(prefix ...string) int {
	n := 0
	for _, c := range f.log() {
		if hasPrefix(c.Argv, prefix) {
			n++
		}
	}
	return n
}

// index is the position of the first call whose argv starts with prefix, or -1.
func (f *fakeTmux) index(prefix ...string) int {
	return slices.IndexFunc(f.log(), func(c fakeCall) bool { return hasPrefix(c.Argv, prefix) })
}

// assertCount fails unless exactly want calls start with prefix.
func (f *fakeTmux) assertCount(t *testing.T, want int, prefix ...string) {
	t.Helper()
	if got := f.count(prefix...); got != want {
		t.Errorf("calls %q = %d, want %d; log %q", prefix, got, want, f.log())
	}
}

// assertNoCallBefore fails if a call starting with forbidden precedes the first call starting with
// marker (or exists at all when marker never ran).
func (f *fakeTmux) assertNoCallBefore(t *testing.T, marker, forbidden []string) {
	t.Helper()
	log := f.log()
	end := slices.IndexFunc(log, func(c fakeCall) bool { return hasPrefix(c.Argv, marker) })
	if end < 0 {
		end = len(log)
	}
	for _, c := range log[:end] {
		if hasPrefix(c.Argv, forbidden) {
			t.Errorf("call %q ran before %q", c.Argv, marker)
		}
	}
}

func TestFakeTmuxMatchesInOrderAndRecords(t *testing.T) {
	f := newFakeTmux(t)
	f.on([]string{"ssh"}, "echo one", fakeOut("one\n"))
	f.on([]string{"ssh"}, "", fakeOut("any\n"))
	f.on([]string{"tmux", "list-panes"}, "", fakeSeq(fakeOut("a"), fakeOut("b")))
	ctx := context.Background()

	if out, _, _ := f.RunScript(ctx, []string{"ssh", "lab"}, "echo one"); out != "one\n" {
		t.Errorf("script match = %q", out)
	}
	if out, _, _ := f.RunScript(ctx, []string{"ssh", "lab"}, "other"); out != "any\n" {
		t.Errorf("fallthrough = %q", out)
	}
	var got []string
	for range 3 {
		out, _, _ := f.Run(ctx, []string{"tmux", "list-panes", "-a"})
		got = append(got, out)
	}
	if !slices.Equal(got, []string{"a", "b", "b"}) {
		t.Errorf("seq = %q", got)
	}
	f.assertCount(t, 3, "tmux", "list-panes")
	f.assertNoCallBefore(t, []string{"tmux"}, []string{"nothing"})
	if f.index("tmux") != 2 {
		t.Errorf("index = %d", f.index("tmux"))
	}
}

func TestFakeTmuxIsRaceSafe(t *testing.T) {
	f := newFakeTmux(t)
	f.on([]string{"ssh"}, "", fakeOut("x"))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { _, _, _ = f.Run(context.Background(), []string{"ssh", "h"}) })
	}
	wg.Wait()
	f.assertCount(t, 8, "ssh")
}
