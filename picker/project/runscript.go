package project

import (
	"context"
	"strings"

	"github.com/noamsto/tmux-og/picker/probekit"
)

// ScriptRunner runs argv with a script fed on stdin, so the remote side never sees the script in
// its argv or in a shell-quoted command line.
type ScriptRunner interface {
	Runner
	RunScript(ctx context.Context, argv []string, script string) (stdout, stderr string, err error)
}

// RunScript runs argv with script on stdin under the same session and group-kill rules as Run.
func (ExecRunner) RunScript(ctx context.Context, argv []string, script string) (string, string, error) {
	return runArgv(ctx, argv, strings.NewReader(script))
}

// remoteScriptArgv is the argv that runs a script read from stdin under sh on host.
func remoteScriptArgv(host string) []string {
	return append([]string{"ssh"}, probekit.SSHArgv(host, "sh -s")...)
}
