package project

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

const hubKey = "github.com/noamsto/tmux-og"

var (
	listSessions = []string{"tmux", "list-sessions"}
	showStamp    = []string{"tmux", "show-options", "-qv", "-t"}
)

func stampOf(id string) []string { return append(slices.Clone(showStamp), id) }

func TestFindHubMatchesStampNotName(t *testing.T) {
	f := newFakeTmux(t)
	f.on(listSessions, "", fakeOut("$1|main\n$2|renamed\n$3|other\n"))
	f.on(stampOf("$1"), "", fakeOut("\n"))
	f.on(stampOf("$2"), "", fakeOut(hubKey+"\n"))

	h, ok, err := FindHub(context.Background(), f, hubKey)
	if err != nil || !ok || h != (Hub{ID: "$2", Name: "renamed"}) {
		t.Fatalf("FindHub = %+v %v %v", h, ok, err)
	}
	f.assertCount(t, 0, "tmux", "show-options", "-qv", "-t", "$3")
}

func TestFindHubNeverReadsWindowOptions(t *testing.T) {
	f := newFakeTmux(t)
	f.on(listSessions, "", fakeOut("$1|a\n"))
	f.on(showStamp, "", fakeOut(""))
	if _, ok, err := FindHub(context.Background(), f, hubKey); ok || err != nil {
		t.Fatalf("FindHub = %v %v", ok, err)
	}
	for _, c := range f.log() {
		if slices.Contains(c.Argv, "-w") {
			t.Errorf("window option read: %q", c.Argv)
		}
		for _, a := range c.Argv {
			if strings.HasPrefix(a, "=") {
				t.Errorf("= prefix target: %q", c.Argv)
			}
		}
	}
}

func TestFindHubNoServerIsAbsent(t *testing.T) {
	f := newFakeTmux(t)
	f.on(listSessions, "", fakeFail("no server running on /tmp/x\n", errors.New("exit 1")))
	if _, ok, err := FindHub(context.Background(), f, hubKey); ok || err != nil {
		t.Fatalf("FindHub = %v %v", ok, err)
	}
}

func TestFindHubListErrorSurfaces(t *testing.T) {
	f := newFakeTmux(t)
	f.on(listSessions, "", fakeFail("boom\n", errors.New("exit 1")))
	if _, _, err := FindHub(context.Background(), f, hubKey); err == nil {
		t.Fatal("want error")
	}
}

func TestEnsureHubFoundCreatesNothing(t *testing.T) {
	f := newFakeTmux(t)
	f.on(listSessions, "", fakeOut("$4|tmux-og\n"))
	f.on(stampOf("$4"), "", fakeOut(hubKey))
	h, err := EnsureHub(context.Background(), f, hubKey, "/home/x")
	if err != nil || h != (Hub{ID: "$4", Name: "tmux-og"}) {
		t.Fatalf("EnsureHub = %+v %v", h, err)
	}
	f.assertCount(t, 0, "tmux", "new-session")
}

func TestEnsureHubCreatesWithSlugAndStampsByID(t *testing.T) {
	f := newFakeTmux(t)
	f.on(listSessions, "", fakeOut("$1|main\n"))
	f.on(stampOf("$1"), "", fakeOut(""))
	f.on([]string{"tmux", "new-session"}, "", fakeOut("$7\n"))
	f.on([]string{"tmux", "set-option"}, "", fakeOut(""))

	h, err := EnsureHub(context.Background(), f, hubKey, "/src/tmux-og")
	if err != nil || h != (Hub{ID: "$7", Name: "tmux-og"}) {
		t.Fatalf("EnsureHub = %+v %v", h, err)
	}
	log := f.log()
	wantNew := []string{"tmux", "new-session", "-d", "-P", "-F", "#{session_id}", "-s", "tmux-og", "-c", "/src/tmux-og"}
	wantSet := []string{"tmux", "set-option", "-t", "$7", "@og_project", hubKey}
	if n := len(log); n < 2 || !slices.Equal(log[n-2].Argv, wantNew) || !slices.Equal(log[n-1].Argv, wantSet) {
		t.Errorf("tail of log = %q", log)
	}
}

func TestEnsureHubSlugTakenByUnrelatedSession(t *testing.T) {
	f := newFakeTmux(t)
	f.on(listSessions, "", fakeOut("$1|tmux-og\n"))
	f.on(stampOf("$1"), "", fakeOut("github.com/other/tmux-og"))
	f.on([]string{"tmux", "new-session"}, "", fakeOut("$2"))
	f.on([]string{"tmux", "set-option"}, "", fakeOut(""))

	h, err := EnsureHub(context.Background(), f, hubKey, "/home/x")
	if err != nil || h.Name != "noamsto-tmux-og" {
		t.Fatalf("EnsureHub = %+v %v", h, err)
	}
}

func TestEnsureHubRejectsBadSessionID(t *testing.T) {
	f := newFakeTmux(t)
	f.on(listSessions, "", fakeFail("no server running\n", errors.New("exit 1")))
	f.on([]string{"tmux", "new-session"}, "", fakeOut("garbage\n"))
	if _, err := EnsureHub(context.Background(), f, hubKey, "/home/x"); err == nil {
		t.Fatal("want error")
	}
	f.assertCount(t, 0, "tmux", "set-option")
}

func TestEnsureHubStampFailureKillsSession(t *testing.T) {
	f := newFakeTmux(t)
	f.on(listSessions, "", fakeFail("no server running\n", errors.New("exit 1")))
	f.on([]string{"tmux", "new-session"}, "", fakeOut("$3"))
	f.on([]string{"tmux", "set-option"}, "", fakeFail("nope", errors.New("exit 1")))
	f.on([]string{"tmux", "kill-session", "-t", "$3"}, "", fakeOut(""))
	if _, err := EnsureHub(context.Background(), f, hubKey, "/home/x"); err == nil {
		t.Fatal("want error")
	}
	f.assertCount(t, 1, "tmux", "kill-session", "-t", "$3")
}

func TestHubName(t *testing.T) {
	f := newFakeTmux(t)
	f.on([]string{"tmux", "display-message", "-p", "-t", "$2", "#{session_name}"}, "", fakeOut("renamed\n"))
	name, err := HubName(context.Background(), f, "$2")
	if err != nil || name != "renamed" {
		t.Fatalf("HubName = %q %v", name, err)
	}
}
