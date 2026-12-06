package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/noamsto/tmux-og/picker/focus"
)

func TestRunUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"a", "b", "c"}, {"place", "--repo", "r"}} {
		var out, errb bytes.Buffer
		if code := run(t.Context(), args, &out, &errb, focus.Deps{}); code != 2 {
			t.Fatalf("%v: code = %d", args, code)
		}
	}
}

func TestRunHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(t.Context(), []string{"--help"}, &out, &errb, focus.Deps{}); code != 0 || out.String() != focus.Usage {
		t.Fatalf("code = %d, out = %q", code, out.String())
	}
}

func TestRunUnresolvable(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	var out, errb bytes.Buffer
	if code := run(t.Context(), []string{"nosuch-repo"}, &out, &errb, focus.Deps{}); code != 1 {
		t.Fatalf("code = %d", code)
	}
	if !strings.Contains(errb.String(), "no project snapshot on this host for nosuch-repo") {
		t.Fatalf("stderr = %q", errb.String())
	}
}

func TestPlaceFailurePrintsNothing(t *testing.T) {
	var out, errb bytes.Buffer
	args := []string{"place", "--repo", "/r", "--worktree", "/w", "--pane", "%1"}
	if code := run(t.Context(), args, &out, &errb, focus.Deps{}); code != 1 || out.Len() != 0 {
		t.Fatalf("code = %d, out = %q", code, out.String())
	}
}
