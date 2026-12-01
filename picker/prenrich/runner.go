package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// runner is the seam between the poller and every external command, so tests
// can script gh/tmux without PATH shims.
type runner interface {
	// output returns stdout with trailing newlines trimmed, like bash $(...);
	// cmd.Dir is dir when non-empty.
	output(dir, name string, args ...string) (string, error)
	run(name string, args ...string) error
	// detach starts the command fully detached and never waits on it.
	detach(name string, args ...string)
	lookPath(name string) bool
	// watch execs name in dir and calls onStart once the process is running,
	// then onLine for each stdout line until the process exits or onLine
	// returns false (which kills the process); returns nil or a watchExitError
	// carrying the last stderr line.
	watch(ctx context.Context, dir, name string, args []string, onStart func(), onLine func(line string) bool) error
}

// watchExitError reports a watched process that exited non-zero; line is the
// last line it wrote to stderr, which the reconnect classifier keys on.
type watchExitError struct {
	line string
	code int
}

func (e *watchExitError) Error() string {
	if e.line == "" {
		return fmt.Sprintf("watch exited with status %d", e.code)
	}
	return fmt.Sprintf("watch exited with status %d: %s", e.code, e.line)
}

type execRunner struct{}

func (execRunner) output(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...) //nolint:gosec // argv is fixed or config-derived and exec'd directly, no shell
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimRight(string(out), "\n"), err
}

func (execRunner) run(name string, args ...string) error {
	return exec.Command(name, args...).Run() //nolint:gosec // argv is fixed or config-derived and exec'd directly, no shell
}

func (execRunner) detach(name string, args ...string) {
	cmd := exec.Command(name, args...) //nolint:gosec // argv is fixed or config-derived and exec'd directly, no shell
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() != nil {
		return
	}
	_ = cmd.Process.Release()
}

func (execRunner) lookPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// watch streams a long-running command's stdout lines to onLine. onStart runs
// after Start and before the first line is read, so the caller's read-then-watch
// ordering cannot miss an event. onLine returning false kills the child and is
// reported as a clean exit.
func (execRunner) watch(ctx context.Context, dir, name string, args []string, onStart func(), onLine func(line string) bool) error {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // argv is fixed or config-derived and exec'd directly, no shell
	cmd.Dir = dir
	cmd.SysProcAttr = watchProcAttr()
	// Bound Wait's pipe draining: a child that leaks an inherited stdout/stderr
	// (a forked grandchild) must not park the reconnect loop on an open pipe.
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	var lastStderr string
	var wg sync.WaitGroup
	wg.Go(func() {
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			lastStderr = sc.Text()
		}
		if sc.Err() != nil {
			// An over-cap or errored stderr line stops the drain while the child
			// may still run; kill it so Wait cannot park on the open pipe.
			_ = cmd.Process.Kill()
		}
	})
	if onStart != nil {
		onStart()
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	stopped := false
	for scanner.Scan() {
		if !onLine(scanner.Text()) {
			stopped = true
			_ = cmd.Process.Kill()
			break
		}
	}
	if err := scanner.Err(); err != nil {
		// An over-cap stdout line (or a pipe error) ends the scan as if EOF while
		// the child may still run; kill it and report so the caller reconnects
		// instead of parking on Wait.
		_ = cmd.Process.Kill()
		return &watchExitError{line: "watch stdout: " + err.Error(), code: 1}
	}
	wg.Wait()
	werr := cmd.Wait()
	if stopped {
		return nil
	}
	if werr != nil {
		code := 0
		if ee, ok := errors.AsType[*exec.ExitError](werr); ok {
			code = ee.ExitCode()
		}
		return &watchExitError{line: lastStderr, code: code}
	}
	return nil
}
