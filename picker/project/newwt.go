package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

// newScriptTimeout bounds the create script: it fetches over the network and runs the host's
// blocking worktrunk hooks (pre-switch/pre-start), so it gets far more time than the routing
// scripts' remoteScriptTimeout. The fetch keeps its own 60 s cap inside the script where timeout(1)
// is present.
const newScriptTimeout = 10 * time.Minute

// NewOptions selects the branch New creates a worktree for, on which host, and carries its seams.
type NewOptions struct {
	Branch      string
	Project     string // --project query; "" resolves from the current session, then the cwd's origin
	Host        string // --host; "" means the local host
	Force       bool   // create the branch even when it is checked out elsewhere
	RemoteOpen  string // og-remote-open path; "" looks it up on PATH
	Getenv      func(string) string
	Wait, Poll  time.Duration // the mirror wait; zero means mirrorWait/mirrorPoll
	Probe       ProbeFunc     // nil means probeHosts
	HostVisible func(host string)
	Phase       func(string) // nil is a no-op
	Client      string       // the tmux client focus switches; "" lets tmux pick
}

// New creates branch's worktree on a host from that host's fresh origin/<default branch> and opens
// it. Every tmux, ssh and og-remote-open call goes through r.
func New(ctx context.Context, stdout, stderr io.Writer, cfg Config, r ScriptRunner, opt NewOptions) int {
	return exitCode(stderr, RunNew(ctx, stdout, stderr, cfg, r, opt))
}

// RunNew is New returning the error instead of printing it. Warnings still go to stderr.
func RunNew(ctx context.Context, stdout, stderr io.Writer, cfg Config, r ScriptRunner, opt NewOptions) error {
	o := newOpener(stdout, stderr, cfg, r, OpenOptions{
		Branch:      opt.Branch,
		Project:     opt.Project,
		Host:        opt.Host,
		RemoteOpen:  opt.RemoteOpen,
		Getenv:      opt.Getenv,
		Wait:        opt.Wait,
		Poll:        opt.Poll,
		Probe:       opt.Probe,
		HostVisible: opt.HostVisible,
		Phase:       opt.Phase,
		Client:      opt.Client,
	})
	o.force = opt.Force
	return o.new(ctx)
}

func (o *opener) new(ctx context.Context) error {
	if !SafeBranch(o.opt.Branch) {
		return usageError{"unsafe branch name " + strconv.Quote(o.opt.Branch)}
	}
	if err := o.checkEnv(); err != nil {
		return err
	}
	query, _, err := o.callerContext(ctx)
	if err != nil {
		return err
	}
	hosts := routeHosts(o.cfg, "")
	if o.opt.Host != "" && !slices.Contains(hosts, o.opt.Host) {
		hosts = append(hosts, o.opt.Host)
	}
	o.opt.Phase("fetch")
	projects, resolved, unreachable, err := o.discover(ctx, hosts, o.opt.Host)
	if err != nil {
		return err
	}
	host := resolved
	if host == "" {
		host = LocalHost
	}
	if !validHostAlias(host) {
		return usageError{"invalid host alias " + strconv.Quote(host)}
	}
	i := slices.IndexFunc(projects, func(p Project) bool { return p.Matches(query) })
	if i < 0 {
		return fmt.Errorf("no project matches %s", query)
	}
	p := projects[i]
	if !o.force {
		var checkedOut []string
		for _, s := range p.Hosts {
			if s.Err != nil {
				continue
			}
			for _, w := range s.Worktrees {
				if w.Branch == o.opt.Branch {
					checkedOut = append(checkedOut, s.Host)
					break
				}
			}
		}
		if len(checkedOut) > 0 {
			return fmt.Errorf("%s is already checked out on %s — pass --force to create it anyway", o.opt.Branch, strings.Join(checkedOut, " and "))
		}
	}
	if len(unreachable) > 0 {
		o.opt.Phase("warn|could not check " + strings.Join(unreachable, ", ") + " for " + o.opt.Branch + "; it may be checked out there")
		_, _ = fmt.Fprintf(o.stderr, "og project: warning: could not check %s for %s; it may be checked out there\n", strings.Join(unreachable, ", "), o.opt.Branch)
	}
	repoPath := ""
	for _, s := range p.Hosts {
		if s.Host == host && s.Err == nil {
			repoPath = s.RepoPath
			break
		}
	}
	if repoPath == "" {
		return fmt.Errorf("no checkout of %s on %s", p.Key, host)
	}
	if !SafePath(repoPath) {
		return fmt.Errorf("unsafe checkout %s on %s", strconv.Quote(repoPath), strconv.Quote(host))
	}
	var remoteOpen string
	if host != LocalHost {
		if remoteOpen, err = o.remoteOpenBin(); err != nil {
			return err
		}
	}
	o.opt.Phase("create")
	path, err := o.createWorktree(ctx, host, repoPath)
	if err != nil {
		return err
	}
	o.opt.Phase("open")
	return o.openRoute(ctx, p, Route{Host: host, Path: path}, remoteOpen)
}

// createWorktree runs the create script on host and returns the worktree path git reports. A
// created worktree is never rolled back: creation order is create then open (design 7).
func (o *opener) createWorktree(ctx context.Context, host, repoPath string) (string, error) {
	script, err := newWorktreeScript(repoPath, o.opt.Branch)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, newScriptTimeout)
	defer cancel()
	argv := []string{"sh", "-s"}
	if host != LocalHost {
		argv = remoteScriptArgv(host)
	}
	out, stderr, err := o.r.RunScript(ctx, argv, script)
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", host, err, clean(stderr))
	}
	path, err := parseNewWorktree(out, o.opt.Branch, host)
	if err != nil {
		return "", err
	}
	if !SafePath(path) {
		return "", fmt.Errorf("refusing an unsafe worktree path on %s", host)
	}
	return path, nil
}

// newWorktreeScript creates branch from the host's freshly fetched origin/<default branch> and runs
// the host's worktrunk hooks (TMUX/TMUX_PANE unset so a tmux post-switch hook stays out of the way).
// The remote symbolic-ref output is validated inside the script before any fetch, and only ever
// expanded as "$d"; the branch passed SafeBranch in Go and is quoted here.
func newWorktreeScript(repo, branch string) (string, error) {
	if !SafePath(repo) || !SafeBranch(branch) {
		return "", errors.New("unsafe worktree script argument")
	}
	return `repo=` + shQuote(repo) + `
branch=` + shQuote(branch) + `
cd "$repo" 2>/dev/null || { echo "err|repo-missing"; exit 0; }
wt_bin=$(command -v wt 2>/dev/null || echo /etc/profiles/per-user/$(id -un)/bin/wt)
[ -x "$wt_bin" ] || { echo "err|wt-not-found"; exit 0; }
d=$(git symbolic-ref --short refs/remotes/origin/HEAD 2>/dev/null); d=${d#origin/}; [ -n "$d" ] || d=main
case "$d" in *[!A-Za-z0-9._/-]*) echo "err|bad-default-branch"; exit 0;; esac
git check-ref-format --branch "$d" >/dev/null 2>&1 || { echo "err|bad-default-branch"; exit 0; }
t=; command -v timeout >/dev/null 2>&1 && t="timeout 60"
GIT_TERMINAL_PROMPT=0 GIT_ASKPASS=true SSH_ASKPASS=true SSH_ASKPASS_REQUIRE=never GCM_INTERACTIVE=never $t git fetch origin "+refs/heads/$d:refs/remotes/origin/$d" >/dev/null 2>&1 </dev/null || { echo "err|fetch-failed"; exit 0; }
# TMUX/TMUX_PANE are unset so a tmux post-switch hook guarded by '[ -z "$TMUX" ]' stays out of the
# way — the routing's openRoute owns the window. wt cannot prompt to approve an unapproved project
# hook here, so a repo with one must be approved beforehand; an approved project hook runs.
unset TMUX TMUX_PANE
"$wt_bin" switch -c "$branch" --base "origin/$d" --no-cd >/dev/null 2>&1 </dev/null || { echo "err|create-failed"; exit 0; }
git worktree list --porcelain 2>/dev/null
`, nil
}

// parseNewWorktree maps the create script's output to the created worktree path, or to a fixed
// error naming host; an unknown remote value is never echoed back.
func parseNewWorktree(out, branch, host string) (string, error) {
	candidate := ""
	for line := range strings.SplitSeq(out, "\n") {
		if msg, ok := strings.CutPrefix(line, "err|"); ok {
			switch msg {
			case "wt-not-found":
				return "", fmt.Errorf("wt not found on %s", host)
			case "bad-default-branch":
				return "", fmt.Errorf("refusing to create on %s: its default branch is not a safe name", host)
			case "fetch-failed":
				return "", fmt.Errorf("git fetch failed on %s", host)
			case "create-failed":
				return "", fmt.Errorf("wt switch failed on %s (a repo with unapproved project hooks needs 'wt config approvals add' on that host)", host)
			case "repo-missing":
				return "", fmt.Errorf("the checkout is gone on %s", host)
			default:
				return "", fmt.Errorf("wt failed on %s", host)
			}
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			candidate = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "branch "):
			b := strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
			if b == branch {
				return candidate, nil
			}
			candidate = ""
		}
	}
	return "", errors.New("the worktree was not created")
}
