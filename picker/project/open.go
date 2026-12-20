package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	mirrorWait = 5 * time.Second
	mirrorPoll = 100 * time.Millisecond
	// pickupTimeout bounds the og-remote-open exec: its own placed budget plus slack.
	pickupTimeout = lockWait + 30*time.Second
	// remoteScriptTimeout bounds one remote script, sized like the snapshot probe, so a wedged ssh
	// cannot hold the project lock.
	remoteScriptTimeout = 8 * time.Second
)

// OpenOptions selects what Open opens and carries its seams.
type OpenOptions struct {
	Branch     string
	Project    string // --project query; "" resolves from the current session, then the cwd's origin
	Host       string // --host; "" routes over every host
	RemoteOpen string // og-remote-open path; "" looks it up on PATH
	Getenv     func(string) string
	Wait, Poll time.Duration // the mirror wait; zero means mirrorWait/mirrorPoll
	Probe      ProbeFunc     // nil means probeHosts
	// HostVisible runs after the mirror exists and before focus; nil is a no-op.
	HostVisible func(host string)
	// Phase reports progress ("probe", "open", ...); nil is a no-op.
	Phase func(string)
	// Client is the tmux client focus switches; "" lets tmux pick the current one.
	Client string
}

// ProbeFunc is the routing probe: it probes hosts and reports the ones that failed.
type ProbeFunc func(ctx context.Context, c Config, r Runner, hosts []string) (folded []HostProbe, unreachable []string)

// usageError is an invocation Open refuses before touching anything; it exits 2.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// focusTarget is a local window and its session id.
type focusTarget struct{ window, session string }

// mirrorWaitSpec is the local mirror pane an open waits for once the lock is released.
type mirrorWaitSpec struct {
	host, sess string
	panes      []string // remote pane ids, any of which marks the window's mirror
	what       string   // the remote window, for the timeout error
}

type opener struct {
	stdout, stderr io.Writer
	cfg            Config
	r              ScriptRunner
	opt            OpenOptions
	force          bool // New: create a branch already checked out elsewhere
	offline        bool // New: branch from the last-fetched origin/<default> without fetching
	tmpdir         string
}

// Open opens or focuses the worktree of opt.Branch on the host that owns it and returns the exit
// code. Every tmux, ssh and og-remote-open call goes through r.
func Open(ctx context.Context, stdout, stderr io.Writer, cfg Config, r ScriptRunner, opt OpenOptions) int {
	return exitCode(stderr, RunOpen(ctx, stdout, stderr, cfg, r, opt))
}

// RunOpen is Open returning the error instead of printing it. Warnings still go to stderr.
func RunOpen(ctx context.Context, stdout, stderr io.Writer, cfg Config, r ScriptRunner, opt OpenOptions) error {
	return newOpener(stdout, stderr, cfg, r, opt).open(ctx)
}

func newOpener(stdout, stderr io.Writer, cfg Config, r ScriptRunner, opt OpenOptions) *opener {
	if opt.Getenv == nil {
		opt.Getenv = os.Getenv
	}
	if opt.Probe == nil {
		opt.Probe = probeHosts
	}
	if opt.HostVisible == nil {
		opt.HostVisible = func(string) {}
	}
	if opt.Phase == nil {
		opt.Phase = func(string) {}
	}
	if opt.Wait == 0 {
		opt.Wait = mirrorWait
	}
	if opt.Poll == 0 {
		opt.Poll = mirrorPoll
	}
	return &opener{stdout: stdout, stderr: stderr, cfg: cfg, r: r, opt: opt}
}

// exitCode reports err on stderr and maps it to an exit code: 0 for nil, 2 for a usageError, else 1.
func exitCode(stderr io.Writer, err error) int {
	if err == nil {
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "og project: %s\n", clean(err.Error()))
	if _, ok := errors.AsType[usageError](err); ok {
		return 2
	}
	return 1
}

func (o *opener) open(ctx context.Context) error {
	if !SafeBranch(o.opt.Branch) {
		return usageError{"unsafe branch name " + strconv.Quote(o.opt.Branch)}
	}
	if err := o.checkEnv(); err != nil {
		return err
	}
	query, currentHost, err := o.callerContext(ctx)
	if err != nil {
		return err
	}
	o.opt.Phase("probe")
	projects, _, unreachable, err := o.discover(ctx, routeHosts(o.cfg, o.opt.Host), o.opt.Host)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(projects, func(p Project) bool { return p.Matches(query) })
	if i < 0 {
		return fmt.Errorf("no project matches %s", query)
	}
	p := projects[i]
	leaf := LeafName(p.Key)
	route, err := ResolveHost(p.Hosts, o.opt.Branch, currentHost, leaf, unreachable)
	if err != nil {
		return err
	}
	var remoteOpen string
	if route.Host != LocalHost {
		if remoteOpen, err = o.remoteOpenBin(); err != nil {
			return err
		}
	}
	o.opt.Phase("open")
	return o.openRoute(ctx, p, route, remoteOpen)
}

// openRoute opens a resolved route: it validates the worktree, ensures the hub, opens the local
// window, the native mirror or the leaf, waits for a mirror, then focuses it. It is shared by Open
// and New.
func (o *opener) openRoute(ctx context.Context, p Project, route Route, remoteOpen string) error {
	if !validHostAlias(route.Host) || !SafePath(route.Path) {
		return fmt.Errorf("unsafe worktree %s on %s", strconv.Quote(route.Path), strconv.Quote(route.Host))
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
	var target focusTarget
	var wait *mirrorWaitSpec
	switch {
	case route.Host == LocalHost:
		target, err = o.openLocal(ctx, hub, route)
	case route.Native != nil:
		wait, err = o.openNative(ctx, hub, route, remoteOpen)
	default:
		target, wait, err = o.openLeaf(ctx, hub, route, remoteOpen, p.Key, leaf)
	}
	if err != nil {
		return err
	}
	release()
	if wait != nil {
		if target, err = o.waitMirror(ctx, *wait); err != nil {
			return err
		}
	}
	o.opt.HostVisible(route.Host)
	return o.focus(ctx, target)
}

// checkEnv validates --host and OG_REMOTE_TMPDIR before any runner call, and records the latter.
func (o *opener) checkEnv() error {
	if o.opt.Host != "" && !validHostAlias(o.opt.Host) {
		return usageError{"invalid host alias " + strconv.Quote(o.opt.Host)}
	}
	o.tmpdir = o.opt.Getenv("OG_REMOTE_TMPDIR")
	if o.tmpdir != "" && !SafePath(o.tmpdir) {
		return usageError{"unsafe OG_REMOTE_TMPDIR " + strconv.Quote(o.tmpdir)}
	}
	if o.opt.Client != "" && (o.opt.Client[0] == '-' || strings.ContainsFunc(o.opt.Client, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })) {
		return usageError{"invalid client " + strconv.Quote(o.opt.Client)}
	}
	return nil
}

// discover probes hosts, merges them into projects, and returns the host asked resolves to: the
// probe whose Host is asked, or the probe whose Aliases contains it (a folded machine). A failed
// probe of asked fails the whole command with its state text; any other failed probe only lands in
// unreachable.
func (o *opener) discover(ctx context.Context, hosts []string, asked string) (projects []Project, resolved string, unreachable []string, err error) {
	probes, unreachable := o.opt.Probe(ctx, o.cfg, o.r, hosts)
	resolved = asked
	if asked != "" {
		for _, p := range probes {
			if p.Host != asked && !slices.Contains(p.Aliases, asked) {
				continue
			}
			if p.Err != nil {
				return nil, "", nil, fmt.Errorf("%s: %s", asked, probeState(p))
			}
			resolved = p.Host
			break
		}
	}
	projects, errs := Merge(o.cfg, probes)
	for _, err := range errs {
		_, _ = fmt.Fprintf(o.stderr, "og project: %s\n", clean(err.Error()))
	}
	return projects, resolved, unreachable, nil
}

// lock takes the project's per-key lock and returns an idempotent release; the caller defers it
// and may call it earlier.
func (o *opener) lock(ctx context.Context, key string) (release func(), err error) {
	l, err := AcquireLock(ctx, LockPath(key, o.opt.Getenv), lockWait, lockPoll)
	if errors.Is(err, ErrLockTimeout) {
		return nil, fmt.Errorf("another og project command for %s is still running", key)
	}
	if err != nil {
		return nil, err
	}
	held := true
	return func() {
		if held {
			held = false
			_ = l.Release()
		}
	}, nil
}

// callerContext returns the project query (--project, else the current session's @og_project,
// else the cwd's origin key) and the host the caller is looking at (the invoking window's
// @bridge_host when it is a mirror, else LocalHost).
func (o *opener) callerContext(ctx context.Context) (query, currentHost string, err error) {
	currentHost = LocalHost
	var sid string
	if pane := o.opt.Getenv("TMUX_PANE"); pane != "" {
		out, stderr, err := o.r.Run(ctx, []string{"tmux", "display-message", "-p", "-t", pane, "#{session_id}|#{@bridge_host}"})
		if err != nil {
			return "", "", fmt.Errorf("read the current session: %w: %s", err, strings.TrimSpace(stderr))
		}
		var host string
		sid, host, _ = strings.Cut(strings.TrimSpace(out), "|")
		if host != "" {
			currentHost = host
		}
	}
	if o.opt.Project != "" {
		return o.opt.Project, currentHost, nil
	}
	if isSessionID(sid) {
		out, stderr, err := o.r.Run(ctx, []string{"tmux", "show-options", "-qv", "-t", sid, "@og_project"})
		if err != nil {
			return "", "", fmt.Errorf("read @og_project of %s: %w: %s", sid, err, strings.TrimSpace(stderr))
		}
		if key := strings.TrimSpace(out); key != "" {
			return key, currentHost, nil
		}
	}
	if out, _, err := o.r.Run(ctx, []string{"git", "remote", "get-url", "origin"}); err == nil {
		if key, ok := NormalizeKey(strings.TrimSpace(out)); ok {
			return key, currentHost, nil
		}
	}
	return "", "", usageError{"no project: pass --project, or run inside a project's session or checkout"}
}

// hubStartDir is the local checkout when there is one, else $HOME.
func (o *opener) hubStartDir(p Project) string {
	for _, s := range p.Hosts {
		if s.Host == LocalHost && s.Err == nil {
			return s.RepoPath
		}
	}
	return o.opt.Getenv("HOME")
}

func (o *opener) remoteOpenBin() (string, error) {
	if o.opt.RemoteOpen != "" {
		return o.opt.RemoteOpen, nil
	}
	path, err := exec.LookPath("og-remote-open")
	if err != nil {
		return "", fmt.Errorf("og-remote-open: %w", err)
	}
	return path, nil
}

// openLocal focuses a local window already showing the path (the snapshot's native window, or a
// live @git_root match), else creates one in the hub and stamps its @git_root.
func (o *opener) openLocal(ctx context.Context, hub Hub, route Route) (focusTarget, error) {
	out, stderr, err := o.r.Run(ctx, []string{"tmux", "list-windows", "-a", "-F", "#{session_id}|#{window_id}|#{@git_root}"})
	if err != nil {
		return focusTarget{}, fmt.Errorf("list local windows: %w: %s", err, strings.TrimSpace(stderr))
	}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.SplitN(line, "|", 3)
		if len(f) != 3 {
			continue
		}
		if (route.Native != nil && f[1] == route.Native.WindowID) || f[2] == route.Path {
			return focusTarget{window: f[1], session: f[0]}, nil
		}
	}
	out, stderr, err = o.r.Run(ctx, []string{"tmux", "new-window", "-d", "-P", "-F", "#{window_id}", "-t", hub.ID + ":", "-c", route.Path})
	if err != nil {
		return focusTarget{}, fmt.Errorf("create a window in %s: %w: %s", hub.Name, err, strings.TrimSpace(stderr))
	}
	win := strings.TrimSpace(out)
	if !isWindowID(win) {
		return focusTarget{}, fmt.Errorf("create a window in %s: unexpected window id %q", hub.Name, win)
	}
	// tmux-og's own @git_root stamp lags; stamping now lets an open within that delay find the window.
	if _, _, err := o.r.Run(ctx, []string{"tmux", "set-option", "-w", "-t", win, "@git_root", route.Path}); err != nil {
		o.warnStamp(LocalHost, win)
	}
	return focusTarget{window: win, session: hub.ID}, nil
}

// openNative places a mirror of the remote window already showing the path outside the leaf.
func (o *opener) openNative(ctx context.Context, hub Hub, route Route, remoteOpen string) (*mirrorWaitSpec, error) {
	win := route.Native.WindowID
	script, err := windowPanesScript(o.tmpdir, win)
	if err != nil {
		return nil, err
	}
	out, err := o.remote(ctx, route.Host, script)
	if err != nil {
		return nil, err
	}
	panes := parsePanes(out)
	if len(panes) == 0 {
		return nil, fmt.Errorf("window %s is gone on %s — the snapshot is stale, re-run", win, route.Host)
	}
	if err := o.pickup(ctx, remoteOpen, hub, route.Host, route.Native.Session, "--window", win, "--expect-root", route.Path); err != nil {
		return nil, err
	}
	return &mirrorWaitSpec{host: route.Host, sess: route.Native.Session, panes: panes, what: "window " + win + " is open on " + route.Host}, nil
}

// openLeaf focuses the leaf window of the path when its mirror already exists; else it ensures the
// leaf and a window of the path there and picks the leaf up into the hub.
func (o *opener) openLeaf(ctx context.Context, hub Hub, route Route, remoteOpen, key, leaf string) (focusTarget, *mirrorWaitSpec, error) {
	rows, err := ScanLocal(ctx, o.r)
	if err != nil {
		return focusTarget{}, nil, err
	}
	if row, ok := DirMirror(rows, route.Host, leaf, route.Path); ok {
		return focusTarget{window: row.WindowID, session: row.SessionID}, nil, nil
	}
	script, err := leafCreateScript(o.tmpdir, leaf, key, route.Path)
	if err != nil {
		return focusTarget{}, nil, err
	}
	out, err := o.remote(ctx, route.Host, script)
	if err != nil {
		return focusTarget{}, nil, err
	}
	st, err := parseLeaf(out)
	if err != nil {
		return focusTarget{}, nil, fmt.Errorf("inspect %s/%s: %w", route.Host, leaf, err)
	}
	wait := func(win, pane, verb string) *mirrorWaitSpec {
		return &mirrorWaitSpec{host: route.Host, sess: leaf, panes: []string{pane}, what: "window " + win + " " + verb + " " + route.Host}
	}
	switch st.Kind {
	case LeafForeign:
		return focusTarget{}, nil, fmt.Errorf("%s/%s exists but is not this project's leaf", route.Host, leaf)
	case LeafCreated:
		if st.StampFailed {
			o.warnStamp(route.Host, st.Window)
		}
		if err := o.pickup(ctx, remoteOpen, hub, route.Host, leaf, "--project", key); err != nil {
			return focusTarget{}, nil, err
		}
		return focusTarget{}, wait(st.Window, st.Pane, "created on"), nil
	case LeafPresent:
	default:
		return focusTarget{}, nil, fmt.Errorf("inspect %s/%s: unexpected leaf state %s", route.Host, leaf, st.Kind)
	}
	if err := o.pickup(ctx, remoteOpen, hub, route.Host, leaf, "--project", key); err != nil {
		return focusTarget{}, nil, err
	}
	if w, ok := st.WindowFor(route.Path); ok {
		return focusTarget{}, wait(w.ID, w.FirstPane, "is on"), nil
	}
	script, err = newWindowScript(o.tmpdir, leaf, route.Path)
	if err != nil {
		return focusTarget{}, nil, err
	}
	if out, err = o.remote(ctx, route.Host, script); err != nil {
		return focusTarget{}, nil, err
	}
	created, err := parseCreated(out)
	if err != nil {
		return focusTarget{}, nil, fmt.Errorf("create a window in %s/%s: %w", route.Host, leaf, err)
	}
	if created.StampFailed {
		o.warnStamp(route.Host, created.Window)
	}
	return focusTarget{}, wait(created.Window, created.Pane, "created on"), nil
}

func (o *opener) warnStamp(host, win string) {
	o.warn(fmt.Sprintf("could not stamp @git_root on %s window %s; it is matched by its pane path", host, win))
}

// warn reports on stderr for the CLI and as a warn phase for the picker, whose stderr also carries
// every host's declaration errors.
func (o *opener) warn(msg string) {
	o.opt.Phase("warn|" + msg)
	_, _ = fmt.Fprintf(o.stderr, "og project: warning: %s\n", msg)
}

// remote runs script under sh on host, for at most remoteScriptTimeout.
func (o *opener) remote(ctx context.Context, host, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, remoteScriptTimeout)
	defer cancel()
	out, stderr, err := o.r.RunScript(ctx, remoteScriptArgv(host), script)
	if err != nil {
		return "", scriptErr(ctx, "ssh "+host, remoteScriptTimeout, stderr, err)
	}
	return out, nil
}

// scriptErr words a failed script run. A deadline kill surfaces as "signal: killed", which hides that
// the host simply did not answer.
func scriptErr(ctx context.Context, prefix string, timeout time.Duration, stderr string, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s: no answer within %s: %s", prefix, timeout, clean(stderr))
	}
	return fmt.Errorf("%s: %w: %s", prefix, err, clean(stderr))
}

// pickup runs og-remote-open into the hub, by the name the hub has right now.
func (o *opener) pickup(ctx context.Context, remoteOpen string, hub Hub, host, sess string, extra ...string) error {
	name, err := HubName(ctx, o.r, hub.ID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, pickupTimeout)
	defer cancel()
	argv := make([]string, 5+len(extra))
	copy(argv, []string{remoteOpen, host, sess, "--into", name})
	copy(argv[5:], extra)
	if _, stderr, err := o.r.Run(ctx, argv); err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("pickup failed: %s", msg)
	}
	return nil
}

// waitMirror polls the local panes until the mirror of one of w.panes appears.
func (o *opener) waitMirror(ctx context.Context, w mirrorWaitSpec) (focusTarget, error) {
	deadline := time.Now().Add(o.opt.Wait)
	for {
		rows, err := ScanLocal(ctx, o.r)
		if err != nil {
			return focusTarget{}, err
		}
		if row, ok := PaneMirror(rows, w.host, w.sess, w.panes...); ok {
			return focusTarget{window: row.WindowID, session: row.SessionID}, nil
		}
		if !time.Now().Before(deadline) {
			return focusTarget{}, fmt.Errorf("%s, but its mirror did not appear within %s — re-run og project open", w.what, o.opt.Wait)
		}
		select {
		case <-ctx.Done():
			return focusTarget{}, ctx.Err()
		case <-time.After(o.opt.Poll):
		}
	}
}

// focus selects the window and switches the client to its session; outside tmux it prints how to
// attach instead. A failed switch leaves the window opened, so it only warns.
func (o *opener) focus(ctx context.Context, t focusTarget) error {
	inTmux := o.opt.Getenv("TMUX") != ""
	var name string
	if !inTmux {
		var err error
		if name, err = HubName(ctx, o.r, t.session); err != nil {
			return err
		}
	}
	if _, stderr, err := o.r.Run(ctx, []string{"tmux", "select-window", "-t", t.window}); err != nil {
		return fmt.Errorf("select %s: %w: %s", t.window, err, strings.TrimSpace(stderr))
	}
	if inTmux {
		argv := []string{"tmux", "switch-client", "-t", t.session}
		if o.opt.Client != "" {
			argv = []string{"tmux", "switch-client", "-c", o.opt.Client, "-t", t.session}
		}
		if _, stderr, err := o.r.Run(ctx, argv); err != nil {
			o.warn(fmt.Sprintf("could not switch to %s: %s", t.session, clean(stderr)))
		}
		return nil
	}
	name = clean(name)
	_, _ = fmt.Fprintf(o.stdout, "opened in session %s; attach with: tmux attach -t %s\n", name, name)
	return nil
}
