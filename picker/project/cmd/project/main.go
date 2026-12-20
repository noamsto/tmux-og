// Command project is og-project-bin, the Go side of og project: the shim passes its store paths as
// flags, then the public argv after "--".
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/noamsto/tmux-og/picker/project"
)

// options holds what the shim pinned.
type options struct{ remoteOpen, reflow string }

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	opts, args, ok := parseShimFlags(args, exec.LookPath)
	if !ok {
		_, _ = fmt.Fprint(stderr, project.Usage)
		return 2
	}
	if len(args) >= 1 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, project.Usage)
		return 2
	}
	switch args[0] {
	case "help", "--help", "-h":
		_, _ = fmt.Fprint(stdout, project.Usage)
		return 0
	case "status":
		return status(args[1:], opts, stdout, stderr)
	case "view":
		return view(args[1:], opts, stdout, stderr)
	case "refresh":
		return refresh(args[1:], opts, stdout, stderr)
	case "open":
		return open(args[1:], opts, stdout, stderr)
	case "new":
		return newBranch(args[1:], opts, stdout, stderr)
	case "attach":
		return attachDetach(args[1:], opts, stdout, stderr, project.Attach)
	case "detach":
		return attachDetach(args[1:], opts, stdout, stderr, project.Detach)
	}
	_, _ = fmt.Fprint(stderr, project.Usage)
	return 2
}

// parseShimFlags reads the shim's --remote-open and --reflow in either order. A missing or empty
// --reflow falls back to tmux-reflow-windows on PATH, "" when absent.
func parseShimFlags(args []string, lookPath func(string) (string, error)) (opts options, rest []string, ok bool) {
	for len(args) >= 1 && (args[0] == "--remote-open" || args[0] == "--reflow") {
		if len(args) < 2 {
			return options{}, nil, false
		}
		if args[0] == "--remote-open" {
			opts.remoteOpen = args[1]
		} else {
			opts.reflow = args[1]
		}
		args = args[2:]
	}
	if opts.reflow == "" {
		opts.reflow, _ = lookPath("tmux-reflow-windows")
	}
	return opts, args, true
}

func status(args []string, _ options, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = fmt.Fprint(stdout, project.Usage)
		return 0
	}
	if len(args) > 1 {
		_, _ = fmt.Fprint(stderr, project.Usage)
		return 2
	}
	cfg, err := project.LoadConfig()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "og project: %v\n", err)
		return 1
	}
	var opt project.StatusOptions
	if len(args) == 1 {
		opt.Query = args[0]
	}
	return project.Status(context.Background(), stdout, stderr, cfg, project.ExecRunner{}, opt)
}

func view(args []string, opts options, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = fmt.Fprint(stdout, project.Usage)
		return 0
	}
	if len(args) != 1 {
		_, _ = fmt.Fprint(stderr, project.Usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	return project.View(ctx, stdout, stderr, project.ExecRunner{}, os.Getenv, opts.reflow, args[0])
}

func hostVisible(opts options, stderr io.Writer) func(string) {
	return func(host string) {
		err := withSignalCancel(func(ctx context.Context) error {
			return project.EnsureHostVisible(ctx, project.ExecRunner{}, os.Getenv, opts.reflow, host)
		}, killSelf)
		if err == nil {
			return
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, "og project:") {
			msg = "og project: " + msg
		}
		_, _ = fmt.Fprintln(stderr, msg)
	}
}

// withSignalCancel runs fn with a context cancelled by SIGTERM, SIGINT or SIGHUP, then hands a received signal to die so the process still ends by it once fn's cleanup has run.
func withSignalCancel(fn func(context.Context) error, die func(syscall.Signal)) error {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan os.Signal, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case s := <-sig:
			got <- s
			cancel()
		case <-ctx.Done():
		}
	}()
	err := fn(ctx)
	cancel()
	<-stopped
	signal.Stop(sig)
	var s os.Signal
	select {
	case s = <-got:
	case s = <-sig:
	default:
	}
	if ss, ok := s.(syscall.Signal); ok {
		die(ss)
	}
	return err
}

// killSelf re-raises sig under its default disposition so the exit status reflects the signal.
// kill is asynchronous, so the sleep lets the signal land; the 128+sig exit is only a fallback.
func killSelf(sig syscall.Signal) {
	signal.Reset(sig)
	_ = syscall.Kill(os.Getpid(), sig)
	time.Sleep(time.Second)
	os.Exit(128 + int(sig))
}

// parseInterspersed parses fs over args with flags and positionals in any order: flag.FlagSet stops at the first positional.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	positionals := []string{}
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return []string{}, err
		}
		if fs.NArg() == 0 {
			break
		}
		positionals = append(positionals, fs.Arg(0))
		args = fs.Args()[1:]
	}
	return positionals, nil
}

func parseOpenArgs(args []string) (branch, projectQuery, host string, err error) {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	fs.StringVar(&projectQuery, "project", "", "")
	fs.StringVar(&host, "host", "", "")
	positionals, err := parseInterspersed(fs, args)
	if err != nil {
		return "", "", "", err
	}
	if len(positionals) != 1 {
		return "", "", "", fmt.Errorf("open takes exactly one branch, got %d", len(positionals))
	}
	return positionals[0], projectQuery, host, nil
}

// usageFailure prints the usage text for a parse error: help goes to stdout with 0, anything else to stderr with 2.
func usageFailure(err error, stdout, stderr io.Writer) int {
	if errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprint(stdout, project.Usage)
		return 0
	}
	_, _ = fmt.Fprint(stderr, project.Usage)
	return 2
}

func open(args []string, opts options, stdout, stderr io.Writer) int {
	branch, projectQuery, host, err := parseOpenArgs(args)
	if err != nil {
		return usageFailure(err, stdout, stderr)
	}
	cfg, err := project.LoadConfig()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "og project: %v\n", err)
		return 1
	}
	return project.Open(context.Background(), stdout, stderr, cfg, project.ExecRunner{}, project.OpenOptions{
		Branch: branch, Project: projectQuery, Host: host, RemoteOpen: opts.remoteOpen,
		HostVisible: hostVisible(opts, stderr),
	})
}

func parseNewArgs(args []string) (branch, projectQuery, host string, force, offline bool, err error) {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	fs.StringVar(&projectQuery, "project", "", "")
	fs.StringVar(&host, "host", "", "")
	fs.BoolVar(&force, "force", false, "")
	fs.BoolVar(&offline, "offline", false, "")
	positionals, err := parseInterspersed(fs, args)
	if err != nil {
		return "", "", "", false, false, err
	}
	if len(positionals) != 1 {
		return "", "", "", false, false, fmt.Errorf("new takes exactly one branch, got %d", len(positionals))
	}
	return positionals[0], projectQuery, host, force, offline, nil
}

func newBranch(args []string, opts options, stdout, stderr io.Writer) int {
	branch, projectQuery, host, force, offline, err := parseNewArgs(args)
	if err != nil {
		return usageFailure(err, stdout, stderr)
	}
	cfg, err := project.LoadConfig()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "og project: %v\n", err)
		return 1
	}
	return project.New(context.Background(), stdout, stderr, cfg, project.ExecRunner{}, project.NewOptions{
		Branch: branch, Project: projectQuery, Host: host, Force: force, Offline: offline, RemoteOpen: opts.remoteOpen,
		HostVisible: hostVisible(opts, stderr),
	})
}

type attachFunc func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.AttachOptions) int

func attachDetach(args []string, opts options, stdout, stderr io.Writer, verb attachFunc) int {
	positionals, err := parseInterspersed(flag.NewFlagSet("attach", flag.ContinueOnError), args)
	if err != nil {
		return usageFailure(err, stdout, stderr)
	}
	if len(positionals) != 2 {
		return usageFailure(fmt.Errorf("want <project> <host>, got %d arguments", len(positionals)), stdout, stderr)
	}
	cfg, err := project.LoadConfig()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "og project: %v\n", err)
		return 1
	}
	return verb(context.Background(), stdout, stderr, cfg, project.ExecRunner{}, project.AttachOptions{
		Project: positionals[0], Host: positionals[1], RemoteOpen: opts.remoteOpen,
	})
}
