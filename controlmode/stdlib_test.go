package controlmode

import (
	"os/exec"
	"strings"
	"testing"
)

// TestStdlibOnly keeps the package extractable: a non-test import of anything
// outside the standard library fails the build of every consumer module that
// vendors only this one.
func TestStdlibOnly(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("go binary not found: %v", err)
	}
	cmd := exec.Command(goBin, "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps: %v\n%s", err, out)
	}
	const self = "github.com/noamsto/tmux-og/controlmode"
	for pkg := range strings.FieldsSeq(string(out)) {
		if pkg != self {
			t.Errorf("non-stdlib dependency %q: controlmode must import only the standard library", pkg)
		}
	}
}
