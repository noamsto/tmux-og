package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A source host that mirrors a third host holds that host's state only under
// @bridge_* names; both carried formats must read it from there.
func TestCarriedFormatsOnAMirrorOfAMirror(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	dir, err := os.MkdirTemp("", "og-nm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("tmux", append([]string{"-S", sock, "-f", "/dev/null"}, args...)...) //nolint:gosec // G204: test argv
		cmd.Env = append(os.Environ(), "TMUX=", "XDG_DATA_HOME="+dir)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("tmux %v: %v", args, err)
		}
		return string(out)
	}
	run("new-session", "-d", "-s", "s", "sleep 60")
	t.Cleanup(func() {
		cmd := exec.Command("tmux", "-S", sock, "kill-server") //nolint:gosec // G204: the private test socket
		cmd.Env = append(os.Environ(), "TMUX=")
		_ = cmd.Run()
	})
	for k, v := range map[string]string{
		"@bridge_win": "1", "@bridge_host": "mbp", "@bridge_repo": "noamsto/nix-config",
		"@bridge_crew_name": "cobalt", "@bridge_crew_color": "colour68",
		"@bridge_crew_model_short": "sonnet", "@bridge_crew_tier": "std",
		"@bridge_crew_phase": "execute", "@bridge_crew_phase_step": "3/6",
		"@bridge_label_id": "#498", "@bridge_label_rest_long": " package Tern",
		"@bridge_issue_id": "#498", "@bridge_dir": "/Users/x/wt",
		// Residue of the launcher's cwd on a mirror window must not cross.
		"@worktree": "/home/x/launcher", "@crew_name": "stale",
		"@og_bridge_origin": "github.com:o/launcher.git /home/x/launcher",
	} {
		run("set-option", "-w", "-t", "s:", k, v)
	}
	rows := parseWindowLabels(run("list-windows", "-t", "s", "-F", windowLabelFormat))
	if len(rows) != 1 {
		t.Fatalf("got %d rows", len(rows))
	}
	got := rows[0]
	got.id = ""
	want := labelRow{
		crewName: "cobalt", crewColor: "colour68", crewModelShort: "sonnet", crewTier: "std",
		crewPhase: "execute", crewPhaseStep: "3/6", repo: "noamsto/nix-config", originHost: "mbp",
		issueID: "#498", labelID: "#498", labelRest: " package Tern",
	}
	if got != want {
		t.Errorf("window row = %+v, want %+v", got, want)
	}

	for k, v := range map[string]string{
		"@bridge_pane": "%7", "@bridge_proc": "claude",
		"@bridge_claude_status": "processing 1700000000 1",
		"@bridge_agent_screen":  "waiting 1700000001 tools=2",
	} {
		run("set-option", "-p", "-t", "s:", k, v)
	}
	panes := parseAgentStatus(run("list-panes", "-t", "s", "-F", agentStatusFormat))
	if len(panes) != 1 {
		t.Fatalf("got %d panes", len(panes))
	}
	p := panes[0]
	if p.proc != "claude" || p.state != "processing" || p.ts != 1700000000 || !p.unseen ||
		p.screenState != "waiting" || p.screenFlags != "tools=2" {
		t.Errorf("pane row = %+v", p)
	}
}

// A worker's card names the host the worker runs on; other windows name none.
func TestLabelShipperCardHost(t *testing.T) {
	for _, c := range []struct {
		name string
		row    labelRow
		placed bool
		want   string
	}{
		{"direct worker", labelRow{id: "@1", crewName: "cobalt"}, false, "halo"},
		{"mirror of a mirror", labelRow{id: "@1", crewName: "cobalt", originHost: "mbp"}, false, "mbp"},
		{"plain window", labelRow{id: "@1"}, false, ""},
		{"IPv6 origin", oneRow(t, 31, "2001:db8::1"), false, "2001:db8::1"},
		{"placed plain window", labelRow{id: "@1"}, true, "halo"},
	} {
		var calls []string
		cfg := Config{RemoteHost: "halo", Placed: c.placed, LocalTmux: func(args ...string) error {
			calls = append(calls, strings.Join(args, " "))
			return nil
		}}
		reg := newRegistry()
		reg.add("@1", "@9")
		newLabelShipper().apply(cfg, reg, []labelRow{c.row})
		got := strings.Join(calls, " ; ")
		want := "set-option -w -t @9 @bridge_card_host " + c.want
		if c.want == "" {
			want = "set-option -w -t @9 -u @bridge_card_host"
		}
		if !strings.Contains(got, want) {
			t.Errorf("%s: %q lacks %q", c.name, got, want)
		}
	}
}

// The option copies follow the shipper's files: stamped on this host's clock,
// re-stamped on a new skew without rewriting the file, and unset on clear.
func TestAgentShipperShipsStateOptions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "status")
	t.Setenv("CLAUDE_STATUS_DIR", dir)
	var calls [][]string
	cfg := mirrorCfg(&calls)
	a := newAgentShipper("lab-mono", 10)
	row := []paneStatus{{pane: "%1", proc: "claude", state: "waiting", ts: 100, unseen: true}}

	has := func(args ...string) bool {
		for _, c := range calls {
			if strings.Contains(" "+strings.Join(c, " ")+" ", " "+strings.Join(args, " ")+" ") {
				return true
			}
		}
		return false
	}
	a.apply(cfg, row)
	if !has("@bridge_claude_status", "waiting 110 1") {
		t.Fatalf("status not stamped: %v", calls)
	}

	pane := filepath.Join(dir, "panes", "7")
	if err := os.WriteFile(pane, []byte("seen\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls = nil
	a.reskew(11)
	a.apply(cfg, row)
	if !has("@bridge_claude_status", "waiting 111 1") {
		t.Errorf("new skew not re-stamped: %v", calls)
	}
	if b, err := os.ReadFile(pane); err != nil || string(b) != "seen\n" { //nolint:gosec // G304: test tempdir
		t.Errorf("a skew change rewrote the pane file: %q, %v", b, err)
	}

	calls = nil
	a.clear(cfg)
	if !has("-u", "@bridge_claude_status") {
		t.Errorf("clear left the status option: %v", calls)
	}
	calls = nil
	a.apply(cfg, row)
	if !has("@bridge_claude_status", "waiting 111 1") {
		t.Errorf("not re-stamped after clear: %v", calls)
	}

	// An untrusted status dir keeps the rows but not the options.
	if err := os.Chmod(dir, 0o777); err != nil { //nolint:gosec // G302: the loose root under test
		t.Fatal(err)
	}
	a.clear(cfg)
	calls = nil
	a.apply(cfg, row)
	if !has("@bridge_claude_status", "waiting 111 1") {
		t.Errorf("not re-stamped after a clear on a loose root: %v", calls)
	}
}
