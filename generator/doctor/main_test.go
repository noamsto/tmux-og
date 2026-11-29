package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoRemoteHostsConfigured(t *testing.T) {
	if got := splitHosts(""); len(got) != 0 {
		t.Fatalf("splitHosts(\"\") = %v, want empty", got)
	}
	if got := splitHosts("   "); len(got) != 0 {
		t.Fatalf("splitHosts(whitespace) = %v, want empty", got)
	}
	if got := splitHosts("halo  laptop"); len(got) != 2 {
		t.Fatalf("splitHosts(two hosts) = %v, want 2 entries", got)
	}
}

// TestExplicitConfigSkipsDefaultPath: an explicit --config must not require
// config.DefaultPath() to succeed, since og-doctor exists precisely for
// minimal environments where $HOME may be unset.
func TestExplicitConfigSkipsDefaultPath(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// code may be 1 if the local machine is missing checklist tools (that's
	// an unrelated, environment-dependent local-check result) — the fix
	// under test is that no *error* comes back from a missing $HOME.
	var stdout bytes.Buffer
	if _, err := run([]string{"--config", cfgPath}, &stdout, io.Discard); err != nil {
		t.Fatalf("run with explicit --config should not need $HOME: %v", err)
	}
}

func TestWarnsOnDeprecatedAgentUsage(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[agent_usage]\nenable = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if _, err := run([]string{"--config", cfgPath}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(stderr.String(), "[agent_usage] is deprecated"); got != 1 || strings.Count(stderr.String(), "\n") != 1 {
		t.Fatalf("stderr = %q, want exactly one agent_usage deprecation line", stderr.String())
	}
}
