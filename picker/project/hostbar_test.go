package project

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestHostBarChips(t *testing.T) {
	marked := map[string]bool{"lab": true}
	got := HostBar([]string{LocalHost, "lab", "argon", "dead"}, marked, "lab", func(h string) bool { return h == "dead" })
	want := "#[range=user|ogh:0]#[fg=#{@thm_subtext_0},nobold] local #[norange]" +
		"#[range=user|ogh:1]#[fg=#{@thm_mauve},bold] [lab] #[norange]" +
		"#[range=user|ogh:2]#[fg=#{@og_c_dim},nobold] argon #[norange]" +
		"#[range=user|ogh:3]#[fg=#{@thm_red},nobold] dead #[norange]" +
		"#[default] "
	if got != want {
		t.Errorf("HostBar =\n%q\nwant\n%q", got, want)
	}
}

func TestHostBarNeedsAChoice(t *testing.T) {
	if got := HostBar([]string{LocalHost}, nil, "", func(string) bool { return false }); got != "" {
		t.Errorf("one host: %q, want no bar", got)
	}
}

func TestHostBarKeysAreIndexesNeverNames(t *testing.T) {
	long := "a-very-long-host-name.example.com"
	got := HostBar([]string{LocalHost, long}, map[string]bool{long: true}, "", func(string) bool { return false })
	if strings.Contains(got, "range=user|"+long) || !strings.Contains(got, "range=user|ogh:1]") {
		t.Errorf("chip key: %q", got)
	}
}

func TestHostBarSkipsInvalidHosts(t *testing.T) {
	got := HostBar([]string{LocalHost, "a#{x}", "lab"}, map[string]bool{"lab": true}, "", func(string) bool { return false })
	if strings.Contains(got, "#{x}") || !strings.Contains(got, " lab ") {
		t.Errorf("invalid host leaked: %q", got)
	}
}

func lastBar(v *viewFix) string {
	var bar string
	for _, c := range v.f.log() {
		if hasPrefix(c.Argv, []string{"tmux", "set-option"}) && len(c.Argv) >= 6 && c.Argv[4] == hostBarOpt {
			bar = c.Argv[5]
		}
	}
	return bar
}

func TestViewCycleRestampsBar(t *testing.T) {
	v := batchFix(t)
	v.active = LocalHost
	v.run("cycle")
	bar := lastBar(v)
	if !strings.Contains(bar, "[lab]") || strings.Contains(bar, "[local]") {
		t.Errorf("active chip after cycle: %q", bar)
	}
}

func TestViewSyncStampsNothing(t *testing.T) {
	v := batchFix(t)
	v.run("sync")
	if bar := lastBar(v); bar != "" {
		t.Errorf("sync stamped %q", bar)
	}
}

func TestStampBarsEveryHub(t *testing.T) {
	v := newViewFix(t)
	v.f.on([]string{"tmux", "list-sessions"}, "", fakeOut("$7|github.com/o/r|lab|lab\n$8||\n$9|github.com/o/q||local\n"))
	v.rows = []viewRow{{SessionID: "$7", WindowID: "@1", BridgeHost: "lab", BridgeScope: "stamp"}}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	if err := StampBars(context.Background(), v.f, Config{}); err != nil {
		t.Fatal(err)
	}
	var stamped []string
	for _, c := range v.f.log() {
		if hasPrefix(c.Argv, []string{"tmux", "set-option"}) && c.Argv[4] == hostBarOpt {
			stamped = append(stamped, c.Argv[3])
		}
	}
	if strings.Join(stamped, ",") != "$7,$9" {
		t.Errorf("stamped hubs %v, want $7,$9 (the session with no @og_project is no hub)", stamped)
	}
}

func TestStampBarsNoServer(t *testing.T) {
	v := newViewFix(t)
	v.f.on([]string{"tmux", "list-sessions"}, "", func(fakeCall) (string, string, error) {
		return "", "no server running", errors.New("exit status 1")
	})
	if err := StampBars(context.Background(), v.f, Config{}); err != nil {
		t.Errorf("no server: %v", err)
	}
}

func TestStampBarsReportsOtherListFailures(t *testing.T) {
	v := newViewFix(t)
	v.f.on([]string{"tmux", "list-sessions"}, "", func(fakeCall) (string, string, error) {
		return "", "context deadline exceeded", errors.New("signal: killed")
	})
	if err := StampBars(context.Background(), v.f, Config{}); err == nil {
		t.Error("a list-sessions failure that is not 'no server' was swallowed")
	}
}

func TestViewAcceptsChipRangeName(t *testing.T) {
	v := batchFix(t)
	v.active = LocalHost
	if code := v.run(ChipKey(1)); code != 0 {
		t.Fatalf("view %s = %d, stderr %q", ChipKey(1), code, v.stderr.String())
	}
	if bar := lastBar(v); !strings.Contains(bar, "[lab]") {
		t.Errorf("chip 1 did not become active: %q", bar)
	}
	if code := v.run("ogh:"); code != 2 {
		t.Errorf("bare ogh: = %d, want usage error 2", code)
	}
}
