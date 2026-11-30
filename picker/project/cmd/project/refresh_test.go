package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/tmux-og/picker/project"
)

// refreshEnv isolates the cache and PATH: the fake tmux reports no hub keys, nothing real is exec'd.
func refreshEnv(t *testing.T) (cacheHome string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil { //nolint:gosec // test stub must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	cacheHome = t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	return cacheHome
}

func badRegistry(t *testing.T) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "projects.json")
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_OG_PROJECTS", p)
}

func TestRefreshTickNoRegistryIsSilent(t *testing.T) {
	cache := refreshEnv(t)
	t.Setenv("TMUX_OG_PROJECTS", "")
	code, out, errOut := runArgs("refresh", "--tick")
	if code != 0 || out != "" || errOut != "" {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(cache, "projects")); !os.IsNotExist(err) {
		t.Errorf("cache dir created: %v", err)
	}
}

func TestRefreshTickBadRegistryIsSilent(t *testing.T) {
	refreshEnv(t)
	badRegistry(t)
	code, out, errOut := runArgs("refresh", "--tick")
	if code != 0 || out != "" || errOut != "" {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestRefreshManualBadRegistryFails(t *testing.T) {
	refreshEnv(t)
	badRegistry(t)
	code, out, errOut := runArgs("refresh")
	if code != 1 || out != "" || !strings.HasPrefix(errOut, "og project: ") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestRefreshUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"unknown flag":       {"refresh", "--bogus"},
		"tick unknown flag":  {"refresh", "--tick", "--bogus"},
		"host missing value": {"refresh", "--host"},
		"positional":         {"refresh", "proj"},
	} {
		code, out, errOut := runArgs(args...)
		if code != 2 || out != "" || !strings.Contains(errOut, "Usage: og project <subcommand>") {
			t.Errorf("%s: code %d, stdout %q, stderr %q", name, code, out, errOut)
		}
	}
}

func TestRefreshHelpDoesNotLoadConfig(t *testing.T) {
	t.Setenv("TMUX_OG_PROJECTS", filepath.Join(t.TempDir(), "missing.json"))
	for _, flag := range []string{"--help", "-h"} {
		code, out, errOut := runArgs("refresh", flag)
		if code != 0 || out != project.Usage || errOut != "" {
			t.Errorf("refresh %s: code %d, stdout %q, stderr %q", flag, code, out, errOut)
		}
	}
}

func TestUsageListsRefresh(t *testing.T) {
	if !strings.Contains(project.Usage, "refresh [--host H] [--tick]") {
		t.Errorf("usage lacks refresh:\n%s", project.Usage)
	}
}

func TestRefreshHostEqualsForm(t *testing.T) {
	refreshEnv(t)
	t.Setenv("TMUX_OG_PROJECTS", "")
	code, out, errOut := runArgs("refresh", "--tick", "--host=h1")
	if code != 0 || out != "" || errOut != "" {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// failingProbes leaves PATH without sh or ssh, so every probe fails to exec.
func failingProbes(t *testing.T) {
	t.Helper()
	refreshEnv(t)
	p := filepath.Join(t.TempDir(), "projects.json")
	reg := `{"projects":{"widget":{"remote":"github.com/acme/widget","hosts":{"lab":{"path":"/srv/widget"}}}}}`
	if err := os.WriteFile(p, []byte(reg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_OG_PROJECTS", p)
}

func TestRefreshManualPassesFailureExitCodeThrough(t *testing.T) {
	failingProbes(t)
	code, out, errOut := runArgs("refresh")
	if code != 1 || out != "" || !strings.Contains(errOut, "og project: lab: ") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestRefreshTickHostFailuresAreSilentAndZero(t *testing.T) {
	failingProbes(t)
	code, out, errOut := runArgs("refresh", "--tick")
	if code != 0 || out != "" || errOut != "" {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}
