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

// newScriptTimeout is far above remoteScriptTimeout: the prep fetches over the network and the
// create runs the host's blocking worktrunk hooks (pre-switch/pre-start).
const newScriptTimeout = 10 * time.Minute

var ErrApprovalNeeded = errors.New("unapproved worktrunk project hooks")

// ApprovalNeededError reports a checkout whose worktrunk project hooks are unapproved on its host,
// so a non-interactive wt switch there would refuse to create the worktree.
type ApprovalNeededError struct{ Host, RepoPath string }

func (e *ApprovalNeededError) Error() string {
	return e.Host + ": " + clean(e.RepoPath) + " has unapproved worktrunk project hooks — approve them there with 'wt config approvals add' (or from the worktree picker), then re-run"
}

func (*ApprovalNeededError) Unwrap() error { return ErrApprovalNeeded }

// CreatedError is an open that failed after New created the worktree at Path on Host. The worktree
// stays, so a caller can say where it is.
type CreatedError struct {
	Host, Path string
	Err        error
}

func (e *CreatedError) Error() string { return e.Err.Error() }

func (e *CreatedError) Unwrap() error { return e.Err }

// CreateUnknownError is a failure once the create script had started: wt switch may have created
// Branch's worktree on Host anyway, so a caller must not offer a blind retry.
type CreateUnknownError struct {
	Host, Branch string
	Err          error
}

func (e *CreateUnknownError) Error() string { return e.Err.Error() }

func (e *CreateUnknownError) Unwrap() error { return e.Err }

// NewOptions selects the branch New creates a worktree for, on which host, and carries its seams.
type NewOptions struct {
	Branch      string
	Project     string // --project query; "" resolves from the current session, then the cwd's origin
	Host        string // --host; "" means the local host
	Force       bool   // create the branch even when it is checked out elsewhere
	Offline     bool   // skip the fetch and branch from the host's last-fetched origin/<default>
	RemoteOpen  string // og-remote-open path; "" looks it up on PATH
	Getenv      func(string) string
	Wait, Poll  time.Duration // the mirror wait; zero means mirrorWait/mirrorPoll
	Probe       ProbeFunc     // nil means probeHosts
	HostVisible func(host string)
	Phase       func(string) // nil is a no-op
	Client      string       // the tmux client focus switches; "" lets tmux pick
}

// New creates branch's worktree on a host from that host's fresh origin/<default branch> and opens
// it.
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
	o.offline = opt.Offline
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
		o.warn(fmt.Sprintf("could not check %s for %s; it may be checked out there", strings.Join(unreachable, ", "), o.opt.Branch))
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
	path, err := o.createWorktree(ctx, host, repoPath)
	if err != nil {
		return err
	}
	o.opt.Phase("open")
	if err := o.openRoute(ctx, p, Route{Host: host, Path: path}, remoteOpen); err != nil {
		return &CreatedError{Host: host, Path: path, Err: err}
	}
	return nil
}

// createWorktree runs the prep then the create script on host and returns the worktree path git
// reports.
func (o *opener) createWorktree(ctx context.Context, host, repoPath string) (string, error) {
	prepFn := newPrepScript
	if o.offline {
		prepFn = newOfflinePrepScript
	}
	prep, err := prepFn(repoPath)
	if err != nil {
		return "", err
	}
	create, err := newCreateScript(repoPath, o.opt.Branch)
	if err != nil {
		return "", err
	}
	argv := []string{"sh", "-s"}
	if host != LocalHost {
		argv = remoteScriptArgv(host)
	}
	out, err := o.runNewScript(ctx, host, argv, prep)
	if err != nil {
		return "", err
	}
	if o.offline {
		note, err := parseOfflinePrep(out, host, repoPath)
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprintln(o.stderr, note)
	} else if err := parsePrep(out, host, repoPath); err != nil {
		return "", err
	}
	// A cancel that lands as the prep exits must still create nothing.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	o.opt.Phase("create")
	unknown := func(err error) error { return &CreateUnknownError{Host: host, Branch: o.opt.Branch, Err: err} }
	// Once started, wt switch is never group-killed half-way: the create ignores the caller's cancel.
	if out, err = o.runNewScript(context.WithoutCancel(ctx), host, argv, create); err != nil {
		return "", unknown(err)
	}
	path, err := parseNewWorktree(out, o.opt.Branch, host)
	if err != nil {
		return "", unknown(err)
	}
	if !SafePath(path) {
		return "", unknown(fmt.Errorf("refusing an unsafe worktree path on %s", host))
	}
	return path, nil
}

func (o *opener) runNewScript(ctx context.Context, host string, argv []string, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, newScriptTimeout)
	defer cancel()
	out, stderr, err := o.r.RunScript(ctx, argv, script)
	if err != nil {
		return "", scriptErr(ctx, host, newScriptTimeout, stderr, err)
	}
	return out, nil
}

// newScriptPreamble enters $repo, finds wt and resolves the host's default branch into d, validated
// before any fetch or wt call because it comes from the remote.
const newScriptPreamble = `cd "$repo" 2>/dev/null || { echo "err|repo-missing"; exit 0; }
wt_bin=$(command -v wt 2>/dev/null || echo /etc/profiles/per-user/$(id -un)/bin/wt)
[ -x "$wt_bin" ] || { echo "err|wt-not-found"; exit 0; }
d=$(git symbolic-ref --short refs/remotes/origin/HEAD 2>/dev/null); d=${d#origin/}; [ -n "$d" ] || d=main
case "$d" in *[!A-Za-z0-9._/-]*) echo "err|bad-default-branch"; exit 0;; esac
git check-ref-format --branch "$d" >/dev/null 2>&1 || { echo "err|bad-default-branch"; exit 0; }
`

// newPrepScript is the cancellable half of creation: it refuses a repo with unapproved worktrunk
// project hooks, which a non-interactive wt switch cannot prompt for, then fetches origin/<default
// branch> with every credential prompt refused. The approval match is on the state field itself: a
// template quoting that text carries its quotes escaped as \" in the JSON, and an older wt without
// --format prints nothing that matches.
func newPrepScript(repo string) (string, error) {
	if !SafePath(repo) {
		return "", errors.New("unsafe worktree script argument")
	}
	return `repo=` + shQuote(repo) + "\n" + newScriptPreamble +
		`a=$("$wt_bin" config approvals list --format=json 2>/dev/null </dev/null)
case "$a" in *'"state": "approval_required"'*|*'"state":"approval_required"'*) echo "err|approval-needed"; exit 0;; esac
t=; command -v timeout >/dev/null 2>&1 && t="timeout 60"
GIT_TERMINAL_PROMPT=0 GIT_ASKPASS=true SSH_ASKPASS=true SSH_ASKPASS_REQUIRE=never GCM_INTERACTIVE=never $t git fetch origin "+refs/heads/$d:refs/remotes/origin/$d" >/dev/null 2>&1 </dev/null || { echo "err|fetch-failed"; exit 0; }
echo "ok|fetched"
`, nil
}

// newOfflinePrepScript is newPrepScript without the fetch: it keeps the approval pre-check, then
// reports the short sha origin/<default branch> holds on the host and how long ago that ref last
// moved (its loose ref file's mtime in the common git dir, "-" when packed or unknown; FETCH_HEAD
// is per-worktree and touched by any fetch, so it would overstate freshness). The sha and age are
// checked here, so Go never receives a free-form remote value.
func newOfflinePrepScript(repo string) (string, error) {
	if !SafePath(repo) {
		return "", errors.New("unsafe worktree script argument")
	}
	return `repo=` + shQuote(repo) + "\n" + newScriptPreamble +
		`a=$("$wt_bin" config approvals list --format=json 2>/dev/null </dev/null)
case "$a" in *'"state": "approval_required"'*|*'"state":"approval_required"'*) echo "err|approval-needed"; exit 0;; esac
sha=$(git rev-parse --verify --quiet --short "refs/remotes/origin/$d^{commit}" 2>/dev/null </dev/null)
case "$sha" in ""|*[!0-9a-f]*) echo "err|no-origin-ref"; exit 0;; esac
age=-
cd_=$(git rev-parse --git-common-dir 2>/dev/null)
rf="$cd_/refs/remotes/origin/$d"
if [ -n "$cd_" ] && [ -f "$rf" ]; then
	m=$(stat -c %Y "$rf" 2>/dev/null || stat -f %m "$rf" 2>/dev/null)
	n=$(date +%s)
	case "$m" in ""|*[!0-9]*) ;; *) case "$n" in ""|*[!0-9]*) ;; *) [ "$n" -ge "$m" ] && age=$((n - m));; esac;; esac
fi
echo "ok|offline|$d|$sha|$age"
`, nil
}

// newCreateScript creates branch from the local origin/<default branch> (fetched by the prep unless
// offline) and runs the host's worktrunk hooks. Hangup and a broken pipe are ignored (and inherited
// by wt), so a caller that goes away mid-create never cuts wt switch short. TMUX/TMUX_PANE are unset
// so a tmux post-switch hook guarded by '[ -z "$TMUX" ]' stays out of the way: openRoute owns the
// window.
func newCreateScript(repo, branch string) (string, error) {
	if !SafePath(repo) || !SafeBranch(branch) {
		return "", errors.New("unsafe worktree script argument")
	}
	return `repo=` + shQuote(repo) + `
branch=` + shQuote(branch) + "\n" + newScriptPreamble + `trap "" HUP PIPE
unset TMUX TMUX_PANE
"$wt_bin" switch -c "$branch" --base "origin/$d" --no-cd >/dev/null 2>&1 </dev/null || { echo "err|create-failed"; exit 0; }
git worktree list --porcelain 2>/dev/null
`, nil
}

// parsePrep and parseNewWorktree never echo a remote value back in an error.
func parsePrep(out, host, repoPath string) error {
	for line := range strings.SplitSeq(out, "\n") {
		if line == "ok|fetched" {
			return nil
		}
		msg, ok := strings.CutPrefix(line, "err|")
		if !ok {
			continue
		}
		if msg == "approval-needed" {
			return &ApprovalNeededError{Host: host, RepoPath: repoPath}
		}
		return newScriptError(msg, host)
	}
	return fmt.Errorf("wt failed on %s", host)
}

// parseOfflinePrep returns the notice printed before an offline create.
func parseOfflinePrep(out, host, repoPath string) (string, error) {
	for line := range strings.SplitSeq(out, "\n") {
		if f, ok := strings.CutPrefix(line, "ok|offline|"); ok {
			parts := strings.Split(f, "|")
			if len(parts) != 3 {
				break
			}
			age := "unknown"
			if n, err := strconv.ParseInt(parts[2], 10, 64); err == nil && n >= 0 {
				age = humanAge(time.Duration(n)*time.Second) + " ago"
			}
			return fmt.Sprintf("offline: %s branching from origin/%s at %s (last fetched %s)", host, parts[0], parts[1], age), nil
		}
		if msg, ok := strings.CutPrefix(line, "err|"); ok {
			if msg == "approval-needed" {
				return "", &ApprovalNeededError{Host: host, RepoPath: repoPath}
			}
			return "", newScriptError(msg, host)
		}
	}
	return "", fmt.Errorf("wt failed on %s", host)
}

func humanAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(d.Seconds())) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d"
}

func newScriptError(msg, host string) error {
	switch msg {
	case "wt-not-found":
		return fmt.Errorf("wt not found on %s", host)
	case "bad-default-branch":
		return fmt.Errorf("refusing to create on %s: its default branch is not a safe name", host)
	case "no-origin-ref":
		return fmt.Errorf("no local origin/<default branch> on %s to branch from offline; fetch once while online", host)
	case "fetch-failed":
		return fmt.Errorf("git fetch failed on %s", host)
	case "create-failed":
		return fmt.Errorf("wt switch failed on %s (a repo with unapproved project hooks needs 'wt config approvals add' on that host)", host)
	case "repo-missing":
		return fmt.Errorf("the checkout is gone on %s", host)
	default:
		return fmt.Errorf("wt failed on %s", host)
	}
}

// parseNewWorktree returns the path of the worktree checked out on branch.
func parseNewWorktree(out, branch, host string) (string, error) {
	candidate := ""
	for line := range strings.SplitSeq(out, "\n") {
		if msg, ok := strings.CutPrefix(line, "err|"); ok {
			return "", newScriptError(msg, host)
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
