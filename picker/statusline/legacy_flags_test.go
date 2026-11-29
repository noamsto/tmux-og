package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// runMainSubprocess re-enters main in a child test process: main parses the
// global flag set and registers flags, so it cannot run twice in one process.
// The statusline args follow "--" so the testing package's own flag parse
// leaves them alone.
func runMainSubprocess(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestLegacyUsageFlagsIgnored$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), "STATUSLINE_LEGACY_MAIN=1", "OG_STATUSLINE_CACHE_DIR="+t.TempDir())
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("statusline %v: %v", args, err)
	}
	return string(out)
}

func TestLegacyUsageFlagsIgnored(t *testing.T) {
	if os.Getenv("STATUSLINE_LEGACY_MAIN") == "1" {
		os.Args = append(os.Args[:1], os.Args[slices.Index(os.Args, "--")+1:]...)
		main()
		return
	}

	base := []string{"-session=legacy-test"}
	legacy := append(append([]string{}, base...),
		"-icon-usage-claude=x",
		"-icon-usage-codex=x",
		"-icon-usage-cursor=x",
		"-icon-usage-pi=x",
		"-agent-usage-monthly-threshold=5",
	)

	want := runMainSubprocess(t, base...)
	got := runMainSubprocess(t, legacy...)
	if got != want {
		t.Fatalf("legacy flags changed the render:\n got %q\nwant %q", got, want)
	}

	help := runMainSubprocess(t, "-h")
	for _, name := range []string{"icon-usage", "agent-usage-monthly-threshold"} {
		if strings.Contains(help, name) {
			t.Fatalf("-h lists removed flag %q:\n%s", name, help)
		}
	}
}
