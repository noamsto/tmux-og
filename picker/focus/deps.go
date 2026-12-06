// Package focus puts a branch, or a project's session, in front of the user.
package focus

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// Usage is the `og focus` help text.
const Usage = `usage: og focus <repo> [<branch|pr:N>]
       og-focus-bin place --repo R --worktree W --pane %N

<repo> is an absolute git path, host/owner/repo, owner/repo or a bare repo
name checked out on this host. With no ref the repo's tmux session is
focused (created on the main checkout when missing).
`

// Deps is the seam to the outside world: tmux, crew and wt all go through it.
type Deps struct {
	// Run captures stdout and stderr; unsetEnv names variables removed from the child's environment.
	Run func(ctx context.Context, dir string, unsetEnv []string, argv ...string) (stdout, stderr string, err error)
	// Foreground runs argv with the caller's stdio.
	Foreground func(ctx context.Context, dir string, unsetEnv []string, argv ...string) error
	// InTmux is whether $TMUX is set, so switch-client has a client to move.
	InTmux bool
}

// ExecDeps runs real processes.
func ExecDeps() Deps {
	return Deps{
		Run: func(ctx context.Context, dir string, unsetEnv []string, argv ...string) (string, string, error) {
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // argv is built by this package from resolved ids and paths
			cmd.Dir = dir
			cmd.Env = envWithout(unsetEnv)
			var out, errb bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &errb
			err := cmd.Run()
			return out.String(), errb.String(), err
		},
		Foreground: func(ctx context.Context, dir string, unsetEnv []string, argv ...string) error {
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // argv is built by this package from resolved ids and paths
			cmd.Dir = dir
			cmd.Env = envWithout(unsetEnv)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			return cmd.Run()
		},
		InTmux: os.Getenv("TMUX") != "",
	}
}

func envWithout(names []string) []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(names, name)
	})
}
