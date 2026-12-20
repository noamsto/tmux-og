package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/noamsto/tmux-og/picker/project"
)

func runArgs(args ...string) (code int, stdout, stderr string) {
	var so, se bytes.Buffer
	code = run(args, &so, &se)
	return code, so.String(), se.String()
}

func TestRunHelp(t *testing.T) {
	for _, args := range [][]string{
		{"help"}, {"--help"}, {"-h"},
		{"--", "--help"},
		{"--remote-open", "/x/og-remote-open", "--", "help"},
	} {
		code, out, errOut := runArgs(args...)
		if code != 0 || out != project.Usage || errOut != "" {
			t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
	if !strings.Contains(project.Usage, "Usage: og project <subcommand>") || !strings.Contains(project.Usage, "status [<project>]") || !strings.Contains(project.Usage, "view [") {
		t.Errorf("usage text drifted:\n%s", project.Usage)
	}
}

func TestRunStatusHelpDoesNotProbe(t *testing.T) {
	t.Setenv("TMUX_OG_PROJECTS", filepath.Join(t.TempDir(), "missing.json"))
	for _, flag := range []string{"--help", "-h"} {
		code, out, errOut := runArgs("status", flag)
		if code != 0 || out != project.Usage || errOut != "" {
			t.Errorf("status %s: code %d, stdout %q, stderr %q", flag, code, out, errOut)
		}
	}
}

func TestRunUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"no subcommand":    {},
		"only separator":   {"--"},
		"unknown":          {"frobnicate"},
		"remote-open only": {"--remote-open", "/x", "--"},
		"missing value":    {"--remote-open"},
		"too many args":    {"status", "a", "b"},
		"unknown flag":     {"--bogus", "status"},
	} {
		code, out, errOut := runArgs(args...)
		if code != 2 || out != "" || !strings.Contains(errOut, "Usage: og project <subcommand>") {
			t.Errorf("%s: code %d, stdout %q, stderr %q", name, code, out, errOut)
		}
	}
}

func TestRunRemoteOpenIsParsedNotRun(t *testing.T) {
	code, out, errOut := runArgs("--remote-open", "", "--", "frobnicate")
	if code != 2 || out != "" || errOut == "" {
		t.Errorf("empty --remote-open value: code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestRunStatusRegistryErrorExitsBeforeProbing(t *testing.T) {
	t.Setenv("TMUX_OG_PROJECTS", filepath.Join(t.TempDir(), "missing.json"))
	code, out, errOut := runArgs("status")
	if code != 1 || out != "" || !strings.HasPrefix(errOut, "og project: ") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestParseOpenArgs(t *testing.T) {
	for _, args := range [][]string{
		{"feat/x", "--project", "demo", "--host", "lab"},
		{"--host", "lab", "feat/x", "--project", "demo"},
		{"--project=demo", "feat/x", "--host=lab"},
	} {
		branch, proj, host, err := parseOpenArgs(args)
		if err != nil || branch != "feat/x" || proj != "demo" || host != "lab" {
			t.Errorf("%q: got %q %q %q, err %v", args, branch, proj, host, err)
		}
	}
	for name, args := range map[string][]string{
		"two positionals": {"a", "b"},
		"none":            {"--project", "demo"},
		"unknown flag":    {"--bogus", "a"},
	} {
		if _, _, _, err := parseOpenArgs(args); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestParseNewArgs(t *testing.T) {
	for _, args := range [][]string{
		{"feat/x", "--project", "demo", "--host", "lab", "--force"},
		{"--host", "lab", "--force", "feat/x", "--project", "demo"},
		{"--project=demo", "--force", "feat/x", "--host=lab"},
	} {
		branch, proj, host, force, _, err := parseNewArgs(args)
		if err != nil || branch != "feat/x" || proj != "demo" || host != "lab" || !force {
			t.Errorf("%q: got %q %q %q %v, err %v", args, branch, proj, host, force, err)
		}
	}
	if _, _, _, force, _, err := parseNewArgs([]string{"feat/x"}); err != nil || force {
		t.Errorf("no --force: got force %v, err %v", force, err)
	}
	for name, args := range map[string][]string{
		"two positionals": {"a", "b"},
		"none":            {"--project", "demo"},
		"unknown flag":    {"--bogus", "a"},
	} {
		if _, _, _, _, _, err := parseNewArgs(args); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestParseNewArgsOffline(t *testing.T) {
	b, _, _, _, off, err := parseNewArgs([]string{"--offline", "feat/x"})
	if err != nil || b != "feat/x" || !off {
		t.Errorf("got %q offline=%v err=%v", b, off, err)
	}
	if _, _, _, _, off, _ = parseNewArgs([]string{"feat/x"}); off {
		t.Error("offline set without the flag")
	}
}

func TestRunVerbUsage(t *testing.T) {
	for name, args := range map[string][]string{
		"open no branch":    {"open"},
		"open two branches": {"open", "a", "b"},
		"new no branch":     {"new"},
		"new two branches":  {"new", "a", "b"},
		"attach one arg":    {"attach", "demo"},
		"detach three args": {"detach", "demo", "lab", "x"},
	} {
		code, out, errOut := runArgs(args...)
		if code != 2 || out != "" || !strings.Contains(errOut, "Usage: og project <subcommand>") {
			t.Errorf("%s: code %d, stdout %q, stderr %q", name, code, out, errOut)
		}
	}
	for _, args := range [][]string{{"open", "--help"}, {"new", "--help"}, {"attach", "-h"}, {"detach", "--help"}} {
		code, out, errOut := runArgs(args...)
		if code != 0 || out != project.Usage || errOut != "" {
			t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
}

func TestParseShimFlags(t *testing.T) {
	look := func(name string) (string, error) {
		if name != "tmux-reflow-windows" {
			t.Errorf("looked up %q", name)
		}
		return "/bin/tmux-reflow-windows", nil
	}
	missing := func(string) (string, error) { return "", errors.New("not found") }
	for name, tc := range map[string]struct {
		args     []string
		look     func(string) (string, error)
		want     options
		wantRest []string
		ok       bool
	}{
		"open then reflow": {[]string{"--remote-open", "/o", "--reflow", "/r", "--", "view", "all"}, look, options{"/o", "/r"}, []string{"--", "view", "all"}, true},
		"reflow then open": {[]string{"--reflow", "/r", "--remote-open", "/o", "--", "status"}, look, options{"/o", "/r"}, []string{"--", "status"}, true},
		"reflow only":      {[]string{"--reflow", "/r", "--", "status"}, look, options{"", "/r"}, []string{"--", "status"}, true},
		"empty looks up":   {[]string{"--remote-open", "/o", "--reflow", "", "--", "status"}, look, options{"/o", "/bin/tmux-reflow-windows"}, []string{"--", "status"}, true},
		"absent looks up":  {[]string{"--", "status"}, look, options{"", "/bin/tmux-reflow-windows"}, []string{"--", "status"}, true},
		"absent not found": {[]string{"--", "status"}, missing, options{}, []string{"--", "status"}, true},
		"empty not found":  {[]string{"--reflow", "", "status"}, missing, options{}, []string{"status"}, true},
		"no value":         {[]string{"--reflow"}, look, options{}, nil, false},
		"no value after":   {[]string{"--remote-open", "/o", "--reflow"}, look, options{}, nil, false},
	} {
		got, rest, ok := parseShimFlags(tc.args, tc.look)
		if ok != tc.ok || (ok && (got != tc.want || !slices.Equal(rest, tc.wantRest))) {
			t.Errorf("%s: got %+v %q %v, want %+v %q %v", name, got, rest, ok, tc.want, tc.wantRest, tc.ok)
		}
	}
}

func TestRunReflowWithoutValueIsUsageError(t *testing.T) {
	code, out, errOut := runArgs("--reflow")
	if code != 2 || out != "" || !strings.Contains(errOut, "Usage: og project <subcommand>") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestWithSignalCancelReRaisesReceivedSignal(t *testing.T) {
	var died syscall.Signal
	var cleaned bool
	err := withSignalCancel(func(ctx context.Context) error {
		if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
			return err
		}
		<-ctx.Done()
		cleaned = true
		return ctx.Err()
	}, func(s syscall.Signal) { died = s })
	if !errors.Is(err, context.Canceled) || !cleaned {
		t.Fatalf("err %v, cleaned %v", err, cleaned)
	}
	if died != syscall.SIGHUP {
		t.Fatalf("die got %v, want SIGHUP", died)
	}
}

func TestWithSignalCancelNoSignalDoesNotDie(t *testing.T) {
	err := withSignalCancel(func(context.Context) error { return nil }, func(s syscall.Signal) {
		t.Errorf("die called with %v", s)
	})
	if err != nil {
		t.Fatal(err)
	}
}
