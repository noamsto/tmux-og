package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const detachWait = 2 * time.Second

// AttachOptions selects the project and host of an attach or detach and carries their seams.
type AttachOptions struct {
	Project    string // "" resolves from the current session, then the cwd's origin
	Host       string // required, and never the local machine
	RemoteOpen string // og-remote-open path; "" looks it up on PATH
	Getenv     func(string) string
	Probe      ProbeFunc // attach only; nil means probeHosts
	// Signal sends SIGTERM to a daemon pid (detach only); nil means syscall.Kill.
	Signal     func(pid int) error
	DetachWait time.Duration // how long a signalled daemon may take to drop its windows; zero means detachWait
	Poll       time.Duration // zero means mirrorPoll
}

func (a AttachOptions) opener(stdout, stderr io.Writer, cfg Config, r ScriptRunner) *opener {
	return newOpener(stdout, stderr, cfg, r, OpenOptions{
		Project: a.Project, Host: a.Host, RemoteOpen: a.RemoteOpen, Getenv: a.Getenv, Probe: a.Probe,
	})
}

// requireHost refuses a missing or local host; checkEnv covers its syntax.
func (o *opener) requireHost() error {
	if o.opt.Host == "" || o.opt.Host == LocalHost {
		return usageError{"pass a remote host"}
	}
	return o.checkEnv()
}

// matchProject finds the project query names. A project that is not declared and has no checkout
// on a probed host still resolves when query is itself a repository key.
func matchProject(projects []Project, query string) (Project, error) {
	if i := slices.IndexFunc(projects, func(p Project) bool { return p.Matches(query) }); i >= 0 {
		return projects[i], nil
	}
	if key, ok := NormalizeKey(query); ok {
		return Project{Key: key}, nil
	}
	return Project{}, fmt.Errorf("no project matches %s", query)
}

// Attach starts the pickup of project's leaf on host without creating a window, and returns the
// exit code.
func Attach(ctx context.Context, stdout, stderr io.Writer, cfg Config, r ScriptRunner, opt AttachOptions) int {
	return exitCode(stderr, opt.opener(stdout, stderr, cfg, r).attach(ctx))
}

func (o *opener) attach(ctx context.Context) error {
	if err := o.requireHost(); err != nil {
		return err
	}
	query, _, err := o.callerContext(ctx)
	if err != nil {
		return err
	}
	projects, _, _, err := o.discover(ctx, routeHosts(o.cfg, o.opt.Host), o.opt.Host)
	if err != nil {
		return err
	}
	p, err := matchProject(projects, query)
	if err != nil {
		return err
	}
	remoteOpen, err := o.remoteOpenBin()
	if err != nil {
		return err
	}
	release, err := o.lock(ctx, p.Key)
	if err != nil {
		return err
	}
	defer release()

	hub, err := EnsureHub(ctx, o.r, p.Key, o.hubStartDir(p))
	if err != nil {
		return err
	}
	leaf := LeafName(p.Key)
	script, err := leafInspectScript(o.tmpdir, leaf, p.Key)
	if err != nil {
		return err
	}
	out, err := o.remote(ctx, o.opt.Host, script)
	if err != nil {
		return err
	}
	st, err := parseLeaf(out)
	if err != nil {
		return fmt.Errorf("inspect %s/%s: %w", o.opt.Host, leaf, err)
	}
	switch st.Kind {
	case LeafAbsent:
		return fmt.Errorf("no leaf for %s on %s — open a worktree there first: og project open --host %s <branch>", p.Key, o.opt.Host, o.opt.Host)
	case LeafForeign:
		return fmt.Errorf("%s/%s exists but is not this project's leaf", o.opt.Host, leaf)
	case LeafPresent:
		return o.pickup(ctx, remoteOpen, hub, o.opt.Host, leaf, "--project", p.Key)
	}
	return fmt.Errorf("inspect %s/%s: unexpected leaf state %s", o.opt.Host, leaf, st.Kind)
}

// Detach stops the daemons mirroring project from host and removes their windows, and returns the
// exit code. It never touches the remote: the leaf and its processes keep running.
func Detach(ctx context.Context, stdout, stderr io.Writer, cfg Config, r ScriptRunner, opt AttachOptions) int {
	if opt.Signal == nil {
		opt.Signal = func(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
	}
	if opt.DetachWait == 0 {
		opt.DetachWait = detachWait
	}
	if opt.Poll == 0 {
		opt.Poll = mirrorPoll
	}
	d := &detacher{opener: opt.opener(stdout, stderr, cfg, r), opt: opt}
	return exitCode(stderr, d.detach(ctx))
}

type detacher struct {
	*opener
	opt AttachOptions
}

func (d *detacher) detach(ctx context.Context) error {
	host := d.opener.opt.Host
	if err := d.requireHost(); err != nil {
		return err
	}
	query, _, err := d.callerContext(ctx)
	if err != nil {
		return err
	}
	declared, _ := Merge(d.cfg, nil)
	p, err := matchProject(declared, query)
	if err != nil {
		return err
	}
	release, err := d.lock(ctx, p.Key)
	if err != nil {
		return err
	}
	defer release()

	hub, ok, err := FindHub(ctx, d.r, p.Key)
	if err != nil {
		return err
	}
	if !ok {
		_, _ = fmt.Fprintf(d.stdout, "no hub for %s\n", p.Key)
		return nil
	}
	rows, err := ScanLocal(ctx, d.r)
	if err != nil {
		return err
	}
	targets := append(MirrorsOf(rows, host, LeafName(p.Key)), HostMirrorsIn(rows, hub.ID, host)...)
	if len(targets) == 0 {
		_, _ = fmt.Fprintf(d.stdout, "nothing of %s is mirrored from %s\n", p.Key, host)
		return nil
	}

	var socks []string
	var killNow []string // windows with no daemon socket to stop
	for _, t := range targets {
		switch {
		case t.Sock == "":
			if !slices.Contains(killNow, t.WindowID) {
				killNow = append(killNow, t.WindowID)
			}
		case !slices.Contains(socks, t.Sock):
			socks = append(socks, t.Sock)
		}
	}
	var errs []error
	for _, sock := range socks {
		errs = append(errs, d.stop(ctx, sock))
	}
	for _, win := range killNow {
		errs = append(errs, d.killWindow(ctx, win))
	}
	return errors.Join(errs...)
}

// stop SIGTERMs the daemon behind sock, gives it detachWait to drop its windows, then kills the
// windows still carrying sock. A sock that is not launcher-shaped is refused untouched.
func (d *detacher) stop(ctx context.Context, sock string) error {
	if !launcherSock(sock) {
		return fmt.Errorf("refusing mirror daemon socket %s: not an absolute og-into-<n>.sock path", strconv.Quote(sock))
	}
	wait := time.Duration(0)
	if pid, ok := readPid(sock + ".pid"); ok {
		if err := d.opt.Signal(pid); err != nil {
			_, _ = fmt.Fprintf(d.stderr, "og project: warning: signal pid %d: %s\n", pid, clean(err.Error()))
		} else {
			wait = d.opt.DetachWait
		}
	}
	deadline := time.Now().Add(wait)
	for {
		rows, err := ScanLocal(ctx, d.r)
		if err != nil {
			return err
		}
		var left []string
		for _, r := range rows {
			if r.Sock == sock && !slices.Contains(left, r.WindowID) {
				left = append(left, r.WindowID)
			}
		}
		if len(left) == 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			var errs []error
			for _, win := range left {
				errs = append(errs, d.killWindow(ctx, win))
			}
			return errors.Join(errs...)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d.opt.Poll):
		}
	}
}

func (d *detacher) killWindow(ctx context.Context, win string) error {
	if _, stderr, err := d.r.Run(ctx, []string{"tmux", "kill-window", "-t", win}); err != nil {
		return fmt.Errorf("kill %s: %w: %s", win, err, strings.TrimSpace(stderr))
	}
	return nil
}

// launcherSock reports whether sock has the shape og-remote-open gives a daemon socket: an absolute
// <base>/og-into-<n>.sock. Its pidfile is read and signalled, so nothing else qualifies.
func launcherSock(sock string) bool {
	n, ok := strings.CutPrefix(filepath.Base(sock), "og-into-")
	n, ok2 := strings.CutSuffix(n, ".sock")
	return ok && ok2 && n != "" && allBytes(n, isDigit) && filepath.IsAbs(sock)
}

// readPid reads a launcher-written pidfile: digits only, and above 1 so a corrupt file can never
// signal init or a process group.
func readPid(path string) (int, bool) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: path is a local mirror's own @bridge_sock plus ".pid"
	if err != nil {
		return 0, false
	}
	s := strings.TrimSpace(string(b))
	if s == "" || !allBytes(s, isDigit) {
		return 0, false
	}
	pid, err := strconv.Atoi(s)
	return pid, err == nil && pid > 1
}
