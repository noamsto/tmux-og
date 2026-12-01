package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

type attachFixture struct {
	*openFixture
	signal  func(pid int) error
	signals []int
}

func newAttachFixture(t *testing.T, probes ...HostProbe) *attachFixture {
	x := &attachFixture{openFixture: newOpenFixture(t, probes...)}
	x.opt.Host = "lab"
	return x
}

func (x *attachFixture) options() AttachOptions {
	return AttachOptions{
		Project:    x.opt.Project,
		Host:       x.opt.Host,
		RemoteOpen: x.opt.RemoteOpen,
		Getenv:     x.opt.Getenv,
		Probe:      x.opt.Probe,
		Signal: func(pid int) error {
			x.signals = append(x.signals, pid)
			if x.signal != nil {
				return x.signal(pid)
			}
			return nil
		},
		DetachWait: 50 * time.Millisecond,
		Poll:       time.Millisecond,
	}
}

func (x *attachFixture) attach() int {
	return Attach(context.Background(), &x.stdout, &x.stderr, Config{BridgeHosts: []string{"lab"}}, x.f, x.options())
}

func (x *attachFixture) detach() int {
	return Detach(context.Background(), &x.stdout, &x.stderr, Config{BridgeHosts: []string{"lab"}}, x.f, x.options())
}

func TestAttachRefusesBadHostBeforeAnyCall(t *testing.T) {
	for name, host := range map[string]string{"empty": "", "local": LocalHost, "unsafe": "-oProxyCommand=x"} {
		t.Run(name, func(t *testing.T) {
			x := newAttachFixture(t, openLab())
			x.opt.Host = host
			if code := x.attach(); code != 2 {
				t.Fatalf("exit %d, want 2; stderr %q", code, x.stderr.String())
			}
			if n := len(x.f.log()); n != 0 {
				t.Errorf("%d runner calls, want 0: %q", n, x.f.log())
			}
		})
	}
}

func TestAttachUnreachableHostFailsFast(t *testing.T) {
	lab := HostProbe{Host: "lab", Err: errors.New("ssh: connect to host lab: timed out")}
	x := newAttachFixture(t, openLocal(openHomePath), lab)
	if code := x.attach(); code == 0 {
		t.Fatal("exit 0, want failure")
	}
	if !slices.Equal(x.asked, []string{"lab"}) {
		t.Errorf("probed %q, want only lab", x.asked)
	}
	if want := probeState(lab); !strings.Contains(x.stderr.String(), clean(want)) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	if n := len(x.f.log()); n != 0 {
		t.Errorf("%d runner calls after the probe, want 0: %q", n, x.f.log())
	}
}

func TestAttachAbsentLeafSaysOpenFirst(t *testing.T) {
	x := newAttachFixture(t, openLab())
	x.hub()
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("absent\n"))
	if code := x.attach(); code == 0 {
		t.Fatal("exit 0, want failure")
	}
	want := "no leaf for " + openKey + " on lab — open a worktree there first: og project open --host lab <branch>"
	if !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	if s := x.f.log()[x.scriptIndex(leafScriptMark)].Script; strings.Contains(s, "new-session") {
		t.Errorf("attach's leaf script can create: %q", s)
	}
	x.f.assertCount(t, 0, openRO)
	x.f.assertCount(t, 1, "ssh")
}

func TestAttachForeignLeafRefused(t *testing.T) {
	x := newAttachFixture(t, openLab())
	x.hub()
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("foreign\n"))
	if code := x.attach(); code == 0 {
		t.Fatal("exit 0, want refusal")
	}
	if want := "lab/" + openLeaf + " exists but is not this project's leaf"; !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	x.f.assertCount(t, 0, openRO)
}

func TestAttachPresentLeafPicksUpWithoutWindowOrWait(t *testing.T) {
	x := newAttachFixture(t, openLab())
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("present\nW|@4|%9|0|"+openLabPath+"|"+openLabPath+"\n"))
	x.f.on([]string{openRO}, "", fakeOut(""))
	lockHeld := false
	x.f.on([]string{"tmux", "display-message", "-p", "-t", openHubID}, "", func(fakeCall) (string, string, error) {
		l, err := AcquireLock(context.Background(), LockPath(openKey, x.opt.Getenv), 0, time.Millisecond)
		if err == nil {
			_ = l.Release()
		}
		lockHeld = errors.Is(err, ErrLockTimeout)
		return "tmux-og\n", "", nil
	})
	x.hub()
	if code := x.attach(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	want := []string{openRO, "lab", openLeaf, "--into", "tmux-og", "--project", openKey}
	if got := x.remoteOpenArgv(); !slices.Equal(got, want) {
		t.Errorf("remote-open argv = %q, want %q", got, want)
	}
	if x.scriptCount(newWindowMark) != 0 {
		t.Error("attach created a remote window")
	}
	x.f.assertCount(t, 0, "tmux", "list-panes")
	x.f.assertCount(t, 0, "tmux", "select-window")
	x.f.assertCount(t, 1, "ssh")
	if !lockHeld {
		t.Error("the project lock was not held during the pickup")
	}
}

// detachRow is a local pane with explicit sock; an empty host makes it a native window.
func detachRow(sid, win, pane, host, sess, placed, sock string) string {
	return sid + "|" + win + "|" + pane + "|" + placed + "|%1|" + sock + "|" + host + "|" + sess + "\n" + pane + "|/d\n"
}

// pidFile writes <sock>.pid for the launcher-shaped sock og-into-<n>.sock under a temp dir and
// returns the sock path.
func pidFile(t *testing.T, n, content string) string {
	t.Helper()
	sock := t.TempDir() + "/og-into-" + n + ".sock"
	if err := os.WriteFile(sock+".pid", []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return sock
}

func (x *attachFixture) noRemoteCalls() {
	x.t.Helper()
	x.f.assertCount(x.t, 0, "ssh")
	x.f.assertCount(x.t, 0, "tmux", "kill-session")
}

func TestDetachNoHub(t *testing.T) {
	x := newAttachFixture(t)
	x.f.on(listSessions, "", fakeOut("$1|main\n"))
	x.f.on(stampOf("$1"), "", fakeOut("\n"))
	if code := x.detach(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if want := "no hub for " + openKey; !strings.Contains(x.stdout.String(), want) {
		t.Errorf("stdout %q lacks %q", x.stdout.String(), want)
	}
	x.f.assertCount(t, 0, "tmux", "list-panes")
	x.noRemoteCalls()
}

func TestDetachNothingMirrored(t *testing.T) {
	x := newAttachFixture(t)
	x.hub()
	x.scan(fakeOut(detachRow(openHubID, "@1", "%1", "", "", "0", "") + detachRow(openHubID, "@2", "%2", "other", "s", "1", "/x.sock")))
	if code := x.detach(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if want := "nothing of " + openKey + " is mirrored from lab"; !strings.Contains(x.stdout.String(), want) {
		t.Errorf("stdout %q lacks %q", x.stdout.String(), want)
	}
	if len(x.signals) != 0 {
		t.Errorf("signals %v, want none", x.signals)
	}
	x.f.assertCount(t, 0, "tmux", "kill-window")
	x.noRemoteCalls()
}

func TestDetachSignalsEachSockOnceAndLeavesGoneWindows(t *testing.T) {
	sockA, sockB := pidFile(t, "1", "4242\n"), pidFile(t, "2", "4343")
	scanRows := detachRow("$3", "@10", "%10", "lab", openLeaf, "0", sockA) +
		detachRow("$3", "@10", "%11", "lab", openLeaf, "0", sockA) +
		detachRow(openHubID, "@11", "%12", "lab", "work", "1", sockB) +
		detachRow(openHubID, "@12", "%13", "other", "work", "1", "/other.sock") +
		detachRow(openHubID, "@13", "%14", "", "", "0", "")
	x := newAttachFixture(t)
	x.hub()
	exited := false
	x.signal = func(int) error { exited = true; return nil }
	x.f.on([]string{"tmux", "list-panes", "-a"}, "", func(fakeCall) (string, string, error) {
		if exited {
			return detachRow(openHubID, "@12", "%13", "other", "work", "1", "/other.sock") +
				detachRow(openHubID, "@13", "%14", "", "", "0", ""), "", nil
		}
		return scanRows, "", nil
	})
	if code := x.detach(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if !slices.Equal(x.signals, []int{4242, 4343}) {
		t.Errorf("signals = %v, want one SIGTERM per sock", x.signals)
	}
	x.f.assertCount(t, 0, "tmux", "kill-window")
	x.noRemoteCalls()
}

func TestDetachFallsBackToKillWindowWhenDaemonLingers(t *testing.T) {
	sockA, sockB := pidFile(t, "1", "4242"), pidFile(t, "2", "4343")
	rows := detachRow("$3", "@10", "%10", "lab", openLeaf, "0", sockA) +
		detachRow("$3", "@10", "%11", "lab", openLeaf, "0", sockA) +
		detachRow(openHubID, "@11", "%12", "lab", "work", "1", sockB) +
		detachRow(openHubID, "@12", "%13", "other", "work", "1", "/other.sock") +
		detachRow(openHubID, "@13", "%14", "", "", "0", "")
	x := newAttachFixture(t)
	x.hub()
	// sockB's daemon exits on its SIGTERM; sockA's lingers.
	var bGone bool
	x.signal = func(pid int) error { bGone = bGone || pid == 4343; return nil }
	x.f.on([]string{"tmux", "list-panes", "-a"}, "", func(fakeCall) (string, string, error) {
		if !bGone {
			return rows, "", nil
		}
		return strings.ReplaceAll(rows, detachRow(openHubID, "@11", "%12", "lab", "work", "1", sockB), ""), "", nil
	})
	x.f.on([]string{"tmux", "kill-window"}, "", fakeOut(""))
	if code := x.detach(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if !slices.Equal(x.signals, []int{4242, 4343}) {
		t.Errorf("signals = %v", x.signals)
	}
	x.f.assertCount(t, 1, "tmux", "kill-window")
	if x.f.index("tmux", "kill-window", "-t", "@10") < 0 {
		t.Errorf("window @10 not killed; log %q", x.f.log())
	}
	x.noRemoteCalls()
}

func TestDetachBadPidfileIsNotSignalledButWindowsAreKilled(t *testing.T) {
	for name, content := range map[string]string{"non-digits": "12abc", "pid one": "1", "empty": "", "negative": "-5"} {
		t.Run(name, func(t *testing.T) {
			sock := pidFile(t, "1", content)
			x := newAttachFixture(t)
			x.hub()
			x.scan(fakeOut(detachRow("$3", "@10", "%10", "lab", openLeaf, "0", sock)))
			x.f.on([]string{"tmux", "kill-window"}, "", fakeOut(""))
			if code := x.detach(); code != 0 {
				t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
			}
			if len(x.signals) != 0 {
				t.Errorf("signalled %v", x.signals)
			}
			if x.f.index("tmux", "kill-window", "-t", "@10") < 0 {
				t.Errorf("window @10 not killed; log %q", x.f.log())
			}
		})
	}
}

func TestDetachMissingPidfileAndSignalErrorStillKill(t *testing.T) {
	missing := t.TempDir() + "/og-into-9.sock"
	stale := pidFile(t, "3", "4242")
	x := newAttachFixture(t)
	x.hub()
	x.signal = func(int) error { return syscall.ESRCH }
	x.scan(fakeOut(detachRow("$3", "@10", "%10", "lab", openLeaf, "0", missing) + detachRow("$3", "@11", "%11", "lab", openLeaf, "0", stale)))
	x.f.on([]string{"tmux", "kill-window"}, "", fakeOut(""))
	if code := x.detach(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	x.f.assertCount(t, 2, "tmux", "kill-window")
	if !slices.Equal(x.signals, []int{4242}) {
		t.Errorf("signals = %v", x.signals)
	}
}

func TestDetachRefusesUnexpectedSock(t *testing.T) {
	dir := t.TempDir()
	for name, sock := range map[string]string{
		"not og-into":   dir + "/evil",
		"relative":      "og-into-1.sock",
		"suffix":        dir + "/og-into-1.sock.bak",
		"no digits":     dir + "/og-into-.sock",
		"non-digit":     dir + "/og-into-1a.sock",
		"dir component": dir + "/og-into-1.sock/x",
	} {
		t.Run(name, func(t *testing.T) {
			if filepath.IsAbs(sock) {
				if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(sock+".pid", []byte("4242"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			x := newAttachFixture(t)
			x.hub()
			x.scan(fakeOut(detachRow("$3", "@10", "%10", "lab", openLeaf, "0", sock)))
			if code := x.detach(); code != 1 {
				t.Errorf("exit %d, want 1; stderr %q", code, x.stderr.String())
			}
			if len(x.signals) != 0 {
				t.Errorf("signalled %v for sock %q", x.signals, sock)
			}
			x.f.assertCount(t, 0, "tmux", "kill-window")
		})
	}
}

func TestDetachMirrorWithoutSockIsKilledDirectly(t *testing.T) {
	x := newAttachFixture(t)
	x.hub()
	x.scan(fakeOut(detachRow(openHubID, "@11", "%12", "lab", "work", "1", "")))
	x.f.on([]string{"tmux", "kill-window"}, "", fakeOut(""))
	if code := x.detach(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if len(x.signals) != 0 {
		t.Errorf("signalled %v", x.signals)
	}
	if x.f.index("tmux", "kill-window", "-t", "@11") < 0 {
		t.Errorf("window @11 not killed; log %q", x.f.log())
	}
}

func TestDetachHoldsTheProjectLock(t *testing.T) {
	x := newAttachFixture(t)
	x.hub()
	held := false
	x.f.on([]string{"tmux", "list-panes", "-a"}, "", func(fakeCall) (string, string, error) {
		l, err := AcquireLock(context.Background(), LockPath(openKey, x.opt.Getenv), 0, time.Millisecond)
		if err == nil {
			_ = l.Release()
		}
		held = errors.Is(err, ErrLockTimeout)
		return "", "", nil
	})
	if code := x.detach(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if !held {
		t.Error("the project lock was not held during the scan")
	}
	if l, err := AcquireLock(context.Background(), LockPath(openKey, x.opt.Getenv), 0, time.Millisecond); err != nil {
		t.Errorf("lock still held after detach: %v", err)
	} else {
		_ = l.Release()
	}
}

func TestDetachRefusesBadHostBeforeAnyCall(t *testing.T) {
	for _, host := range []string{"", LocalHost, "-x"} {
		x := newAttachFixture(t)
		x.opt.Host = host
		if code := x.detach(); code != 2 || len(x.f.log()) != 0 {
			t.Errorf("host %q: exit %d, calls %q", host, code, x.f.log())
		}
	}
}
