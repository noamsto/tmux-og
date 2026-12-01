package daemon

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestNewWindowTakesE(t *testing.T) {
	tests := []struct {
		v    string
		want bool
	}{
		{"3.8", true},
		{"3.8a", true},
		{"3.10", true},
		{"4.0", true},
		{"next-3.9", true},
		{"next-3.10", true},
		{"next-4.0", true},
		{"next-3.8", false},
		{"3.8-rc1", false},
		{"3.8-rc", false},
		{"3.7c", false},
		{"3.7", false},
		{"2.9", false},
		{"", false},
		{"garbage", false},
		{"next-", false},
		{"100|$1", false},
		{"38", false},
		{"3.", false},
		{"3.8ab", false},
		{"master", false},
	}
	for _, tc := range tests {
		if got := newWindowTakesE(tc.v); got != tc.want {
			t.Errorf("newWindowTakesE(%q) = %v, want %v", tc.v, got, tc.want)
		}
	}
}

func TestEmptyPaneSupportedProbesEveryCall(t *testing.T) {
	version, err := "3.7c", error(nil)
	var probes []string
	cfg := Config{LocalTmuxOut: func(args ...string) (string, error) {
		probes = append(probes, strings.Join(args, " "))
		return version + "\n", err
	}}
	if emptyPaneSupported(cfg) {
		t.Error("3.7c supported")
	}
	version = "next-3.9"
	if !emptyPaneSupported(cfg) {
		t.Error("a server that became next-3.9 is not supported: the probe was cached")
	}
	err = errors.New("no server")
	if emptyPaneSupported(cfg) {
		t.Error("a failed probe counted as supported")
	}
	if len(probes) != 3 || probes[0] != "display-message -p -F #{version}" {
		t.Errorf("probes = %q", probes)
	}
}

// Through the production entry points on a real server: the placeholder is an
// empty pane (alive, no process), and respawn-pane -k into it, as setupWindow
// does, keeps the window and pane ids and gives it a process.
func TestEmptyPlaceholderRespawnsInPlace(t *testing.T) {
	tmux := startIsolatedTmux(t)
	run := func(args ...string) (string, error) {
		out, err := tmux(args...).Output()
		return strings.TrimSpace(string(out)), err
	}
	ver, err := run("display-message", "-p", "-F", "#{version}")
	if err != nil {
		t.Fatal(err)
	}
	if !newWindowTakesE(ver) {
		t.Skipf("tmux %s has no new-window -E", ver)
	}
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("no sleep")
	}
	sid, err := run("display-message", "-p", "-t", "w", "#{session_id}")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		LocalSess:    "w",
		local:        localPin{id: sid},
		LocalTmuxOut: run,
		LocalTmux: func(args ...string) error {
			_, err := run(args...)
			return err
		},
	}
	pid, err := run("display-message", "-p", "#{pid}")
	if err != nil {
		t.Fatal(err)
	}
	cfg.local.serverPID = pid

	check := func(name, id string) {
		t.Helper()
		if n, _ := run("list-windows", "-t", sid, "-F", "#{window_id}"); n != id {
			t.Fatalf("%s: windows = %q, want only %q", name, n, id)
		}
		pane, err := run("list-panes", "-t", id, "-F", "#{pane_id}")
		if err != nil || pane == "" {
			t.Fatalf("%s: list-panes: %q %v", name, pane, err)
		}
		state := func() string {
			s, _ := run("display-message", "-p", "-t", pane, "#{pane_dead}|#{pane_pid}")
			return s
		}
		if got := state(); got != "0|" && got != "0|0" {
			t.Fatalf("%s: empty pane state = %q, want alive with no pid", name, got)
		}
		if _, err := run("respawn-pane", "-k", "-t", pane, "--", "sleep", "600"); err != nil {
			t.Fatalf("%s: respawn-pane: %v", name, err)
		}
		if got := state(); !strings.HasPrefix(got, "0|") || got == "0|" || got == "0|0" {
			t.Fatalf("%s: respawned pane state = %q, want a pid", name, got)
		}
		if p, _ := run("list-panes", "-t", id, "-F", "#{pane_id}"); p != pane {
			t.Fatalf("%s: pane id changed %q -> %q", name, pane, p)
		}
		if n, _ := run("list-windows", "-t", sid, "-F", "#{window_id}"); n != id {
			t.Fatalf("%s: window set changed to %q", name, n)
		}
	}

	id, ok := resetMirrorSession(cfg)
	if !ok {
		t.Fatal("resetMirrorSession failed")
	}
	check("resetMirrorSession", id)

	pcfg := cfg
	pcfg.Placed, pcfg.LocalTarget, pcfg.SockPath = true, sid, "/tmp/og-test.sock"
	pcfg.RemoteHost, pcfg.RemoteSession = "h", "api"
	// rebuildPlaceholder kills only windows stamped with this daemon's identity.
	for _, o := range mirrorIdentity(pcfg) {
		if _, err := run("set-option", "-w", "-t", id, o[0], o[1]); err != nil {
			t.Fatal(err)
		}
	}
	id2, ok := rebuildPlaceholder(pcfg)
	if !ok {
		t.Fatal("rebuildPlaceholder failed")
	}
	if id2 == id {
		t.Fatalf("rebuildPlaceholder reused window %s", id)
	}
	check("rebuildPlaceholder", id2)
}
