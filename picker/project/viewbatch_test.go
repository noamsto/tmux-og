package project

import (
	"context"
	"strconv"
	"testing"
)

func batchFix(t *testing.T) *viewFix {
	t.Helper()
	v := newViewFix(t)
	v.active = "lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	return v
}

func TestViewBatchSetAndCleared(t *testing.T) {
	v := batchFix(t)
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	w := callIndex(v.f, []string{"tmux", "set-option"}, "@og_view_hosts")
	set := v.f.index("tmux", "set-option", "-t", viewHub, "@og_view_batch")
	m := callIndex(v.f, []string{"tmux", "move-window"})
	unset := v.f.index("tmux", "set-option", "-u", "-t", viewHub, "@og_view_batch")
	re := v.f.index("/x/reflow", "--force", "proj")
	if w < 0 || set < 0 || m < 0 || unset < 0 || re < 0 || w >= set || set >= m || m >= unset || unset >= re {
		t.Fatalf("write %d, set %d, move %d, unset %d, reflow %d; log %q", w, set, m, unset, re, v.f.log())
	}
	argv := v.f.log()[set].Argv
	if n, err := strconv.ParseInt(argv[len(argv)-1], 10, 64); err != nil || n <= 0 {
		t.Errorf("batch value %q is not epoch seconds", argv[len(argv)-1])
	}
	if got := v.f.count("tmux", "set-option", "-t", viewHub, "@og_view_batch"); got != 1 {
		t.Errorf("batch set %d times, want 1", got)
	}
}

func TestViewBatchNotSetWhenNothingMoves(t *testing.T) {
	v := batchFix(t)
	v.rows = v.rows[:1]
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "set-option", "-t", viewHub, "@og_view_batch")+v.f.count("tmux", "set-option", "-u")+v.f.count("/x/reflow") != 0 {
		t.Errorf("batch calls without a move: %q", v.f.log())
	}
}

func TestViewBatchClearedOnError(t *testing.T) {
	v := batchFix(t)
	v.moveFail = "exhaust"
	if code := v.run("toggle"); code == 0 {
		t.Fatal("toggle succeeded with failing moves")
	}
	if v.f.count("tmux", "set-option", "-u", "-t", viewHub, "@og_view_batch") != 1 || v.f.count("/x/reflow", "--force", "proj") != 1 {
		t.Errorf("cleanup missing; log %q", v.f.log())
	}
}

// cancelOnMove fails calls made with a cancelled context and cancels on the first move-window,
// so only cleanup calls made with a live context reach the fake.
type cancelOnMove struct {
	ScriptRunner
	cancel context.CancelFunc
}

func (c cancelOnMove) Run(ctx context.Context, argv []string) (string, string, error) {
	if ctx.Err() != nil {
		return "", "", ctx.Err()
	}
	if hasPrefix(argv, []string{"tmux", "move-window"}) {
		c.cancel()
		return "", "", context.Canceled
	}
	return c.ScriptRunner.Run(ctx, argv)
}

func TestViewBatchClearedOnCancel(t *testing.T) {
	v := batchFix(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	code := View(ctx, &v.stdout, &v.stderr, cancelOnMove{v.f, cancel}, v.getenv, v.reflow, "toggle")
	if code == 0 {
		t.Fatal("toggle succeeded after cancel")
	}
	if v.f.count("tmux", "set-option", "-u", "-t", viewHub, "@og_view_batch") != 1 || v.f.count("/x/reflow", "--force", "proj") != 1 {
		t.Errorf("cleanup missing after cancel; log %q", v.f.log())
	}
}

func TestViewHubNameWithPipe(t *testing.T) {
	v := batchFix(t)
	v.hubName = "a|b"
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("/x/reflow", "--force", "a|b") != 1 {
		t.Errorf("reflow lacks the intact hub name; log %q", v.f.log())
	}
}
