package project

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// refreshRunner is statusRunner plus the hub-detection tmux call.
type refreshRunner struct {
	*statusRunner
	hubs    string
	hubsErr error
}

func (r *refreshRunner) Run(ctx context.Context, argv []string) (string, string, error) {
	if argv[0] != "tmux" {
		return r.statusRunner.Run(ctx, argv)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, argv)
	return r.hubs, "", r.hubsErr
}

func newRefreshRunner() *refreshRunner {
	return &refreshRunner{statusRunner: twoHosts()}
}

func (r *refreshRunner) argvs() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func isHeadsCall(c []string) bool {
	return c[0] == "sh" && c[2] == HeadsScript || c[0] == "ssh" && c[1] != "-G" && strings.Contains(c[len(c)-1], "ls-remote")
}

// probedHosts lists the hosts a probe argv was recorded for.
func (r *refreshRunner) probedHosts() []string {
	var hosts []string
	for _, c := range r.argvs() {
		switch {
		case c[0] == "tmux" || c[0] == "tailscale" || isHeadsCall(c):
		case c[0] == "sh":
			hosts = append(hosts, LocalHost)
		case c[0] == "ssh" && c[1] != "-G":
			hosts = append(hosts, c[slices.Index(c, "--")-1])
		}
	}
	slices.Sort(hosts)
	return hosts
}

func (r *refreshRunner) count(f func([]string) bool) int {
	n := 0
	for _, c := range r.argvs() {
		if f(c) {
			n++
		}
	}
	return n
}

var fixedNow = time.UnixMilli(1_800_000_000_000)

func runRefresh(t *testing.T, c Config, r Runner, opt RefreshOptions) (out, errOut string, code int) {
	t.Helper()
	var so, se bytes.Buffer
	opt.Now = func() time.Time { return fixedNow }
	code = Refresh(context.Background(), &so, &se, c, r, opt)
	return so.String(), se.String(), code
}

func declaredLab() Config {
	return Config{Projects: map[string]Declared{
		"widget": {Remote: "github.com/acme/widget", Hosts: map[string]DeclaredHost{"lab": {Path: "/srv/widget"}}},
	}}
}

func TestRefreshUnconfiguredNoHubDoesNothing(t *testing.T) {
	dir := useCache(t)
	r := newRefreshRunner()
	r.hubs = "$1|\n$2|\n"
	out, errOut, code := runRefresh(t, Config{Tailscale: true}, r, RefreshOptions{})
	if code != 0 || out != "" || errOut != "" {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	calls := r.argvs()
	if len(calls) != 1 || calls[0][0] != "tmux" || calls[0][1] != "list-sessions" {
		t.Errorf("calls = %v, want only the tmux hub call", calls)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("cache dir created: %v", err)
	}
}

func TestRefreshHubKeysAreRevalidated(t *testing.T) {
	useCache(t)
	r := newRefreshRunner()
	r.hubs = "$1|GitHub.com/acme/widget.git\n$2|not a key\n$3\n"
	runRefresh(t, Config{}, r, RefreshOptions{})
	if n := len(r.argvs()); n != 1 {
		t.Errorf("a non-normalized hub key opened the gate: %d calls", n)
	}
}

func TestRefreshTickSkipsCachedHostNoLongerConfigured(t *testing.T) {
	useCache(t)
	WriteCache("lab", HostCache{State: CacheOK, SavedAt: 5, Snapshots: []Snapshot{{Host: "lab", Key: "github.com/acme/widget", RepoPath: "/srv/widget"}}})
	r := newRefreshRunner()
	r.hubs = "$1|github.com/acme/widget\n"
	_, errOut, code := runRefresh(t, Config{BridgeHosts: []string{"other"}}, r, RefreshOptions{Tick: true})
	if code != 0 || errOut != "" {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	if got, want := r.probedHosts(), []string{LocalHost}; !slices.Equal(got, want) {
		t.Errorf("probed %v, want %v", got, want)
	}
}

func TestRefreshTickProbesCachedConfiguredHub(t *testing.T) {
	useCache(t)
	WriteCache("lab", HostCache{State: CacheOK, SavedAt: 5, Snapshots: []Snapshot{{Host: "lab", Key: "github.com/acme/widget", RepoPath: "/srv/widget"}}})
	r := newRefreshRunner()
	r.hubs = "$1|github.com/acme/widget\n"
	runRefresh(t, Config{BridgeHosts: []string{"lab"}}, r, RefreshOptions{Tick: true})
	if got, want := r.probedHosts(), []string{"lab", LocalHost}; !slices.Equal(got, want) {
		t.Errorf("probed %v, want %v", got, want)
	}
}

func TestRefreshDeclaredHostsWriteOneFileEach(t *testing.T) {
	useCache(t)
	r := newRefreshRunner()
	_, errOut, code := runRefresh(t, declaredLab(), r, RefreshOptions{Tick: true})
	if code != 0 || errOut != "" {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	if got, want := r.probedHosts(), []string{"lab", LocalHost}; !slices.Equal(got, want) {
		t.Errorf("probed %v, want each host once: %v", got, want)
	}
	lab, ok := ReadCache("lab")
	if !ok || lab.State != CacheOK || lab.SavedAt != fixedNow.UnixMilli() || lab.CheckedAt != fixedNow.UnixMilli() || lab.Offline {
		t.Fatalf("lab cache = %+v, %v", lab, ok)
	}
	if len(lab.Snapshots) != 1 || lab.Snapshots[0].Host != "lab" || lab.Snapshots[0].Key != "github.com/acme/widget" {
		t.Errorf("lab snapshots = %+v", lab.Snapshots)
	}
	local, ok := ReadCache(LocalHost)
	if !ok || local.State != CacheOK || len(local.Snapshots) != 1 || local.Snapshots[0].Host != LocalHost {
		t.Errorf("local cache = %+v, %v", local, ok)
	}
}

func TestRefreshTickSkipsUndeclaredBridgeHosts(t *testing.T) {
	useCache(t)
	r := newRefreshRunner()
	r.probes["cold"] = labProbe("m-cold")
	r.probes["warm"] = labProbe("m-warm")
	r.probes["empty"] = "I|m-empty|u\n"
	WriteCache("warm", HostCache{State: CacheOK, SavedAt: 5, Snapshots: []Snapshot{{Host: "warm", Key: "github.com/acme/widget", RepoPath: "/srv/widget"}}})
	WriteCache("empty", HostCache{State: CacheOK, SavedAt: 5})
	WriteCache("broken", HostCache{State: "unreachable — x", SavedAt: 5, Snapshots: []Snapshot{{Host: "broken", Err: errors.New("down")}}})
	cfg := declaredLab()
	cfg.BridgeHosts = []string{"cold", "warm", "empty", "broken"}
	runRefresh(t, cfg, r, RefreshOptions{Tick: true})
	if got, want := r.probedHosts(), []string{"lab", LocalHost, "warm"}; !slices.Equal(got, want) {
		t.Errorf("probed %v, want %v", got, want)
	}
}

func TestRefreshManualProbesEveryConfiguredHost(t *testing.T) {
	useCache(t)
	r := newRefreshRunner()
	r.probes["cold"] = labProbe("m-cold")
	cfg := declaredLab()
	cfg.BridgeHosts = []string{"cold"}
	runRefresh(t, cfg, r, RefreshOptions{})
	if got, want := r.probedHosts(), []string{"cold", "lab", LocalHost}; !slices.Equal(got, want) {
		t.Errorf("probed %v, want %v", got, want)
	}
}

func TestRefreshTickIsSilent(t *testing.T) {
	useCache(t)
	r := newRefreshRunner()
	r.hubsErr = errors.New("no server running")
	cfg := Config{Projects: map[string]Declared{"bad": {Remote: "/not/a/key"}}}
	r.failures = map[string]hostFailure{"lab": {stderr: "boom", err: statusExitErr(255)}}
	cfg.Projects["widget"] = declaredLab().Projects["widget"]
	out, errOut, code := runRefresh(t, cfg, r, RefreshOptions{Tick: true})
	if code != 0 || out != "" || errOut != "" {
		t.Errorf("tick printed: code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestRefreshManualPrintsMergeErrorsToStderrOnly(t *testing.T) {
	useCache(t)
	cfg := Config{Projects: map[string]Declared{"bad": {Remote: "/not/a/key"}}}
	out, errOut, code := runRefresh(t, cfg, newRefreshRunner(), RefreshOptions{})
	if code != 0 || out != "" || !strings.HasPrefix(errOut, "og project: project ") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestRefreshHeadsOnlyOnManual(t *testing.T) {
	useCache(t)
	r := newRefreshRunner()
	runRefresh(t, declaredLab(), r, RefreshOptions{Tick: true})
	if n := r.count(isHeadsCall); n != 0 {
		t.Errorf("tick issued %d heads calls", n)
	}
	if lab, _ := ReadCache("lab"); len(lab.Snapshots) != 1 || !lab.Snapshots[0].Drift.Stale {
		t.Errorf("tick rows should keep Drift.Stale: %+v", lab.Snapshots)
	}

	r = newRefreshRunner()
	runRefresh(t, declaredLab(), r, RefreshOptions{})
	if n := r.count(isHeadsCall); n != 2 {
		t.Errorf("manual refresh issued %d heads calls, want one per host", n)
	}
	if lab, _ := ReadCache("lab"); len(lab.Snapshots) != 1 || lab.Snapshots[0].Drift.Stale {
		t.Errorf("manual rows should carry heads: %+v", lab.Snapshots)
	}
}

func TestRefreshFailedProbeKeepsRowsAndSavedAt(t *testing.T) {
	useCache(t)
	rows := []Snapshot{{Host: "lab", Key: "github.com/acme/widget", RepoPath: "/srv/widget"}}
	WriteCache("lab", HostCache{State: CacheOK, SavedAt: 1234, CheckedAt: 1234, Snapshots: rows})
	r := newRefreshRunner()
	r.failures = map[string]hostFailure{"lab": {stderr: "ssh: connect: refused", err: statusExitErr(255)}}
	runRefresh(t, declaredLab(), r, RefreshOptions{Tick: true})
	lab, ok := ReadCache("lab")
	if !ok || lab.SavedAt != 1234 || lab.CheckedAt != fixedNow.UnixMilli() || lab.State == CacheOK || lab.State == "" {
		t.Fatalf("lab = %+v", lab)
	}
	if len(lab.Snapshots) != 1 || lab.Snapshots[0].RepoPath != "/srv/widget" {
		t.Errorf("rows lost: %+v", lab.Snapshots)
	}
}

func TestRefreshFailedProbeWithoutPriorFileIsVisible(t *testing.T) {
	useCache(t)
	r := newRefreshRunner()
	r.failures = map[string]hostFailure{"lab": {stderr: "refused", err: statusExitErr(255)}}
	runRefresh(t, declaredLab(), r, RefreshOptions{Tick: true})
	lab, ok := ReadCache("lab")
	if !ok || lab.State == CacheOK || lab.SavedAt != 0 || len(lab.Snapshots) != 0 {
		t.Errorf("lab = %+v, %v", lab, ok)
	}
}

func tailscaleConfig() Config {
	cfg := declaredLab()
	cfg.Tailscale = true
	cfg.BridgeHosts = []string{"argon"}
	return cfg
}

func tailscaleRunner() *refreshRunner {
	r := newRefreshRunner()
	r.tailscale = tailscaleJSON
	r.sshG = map[string]string{"lab": "lab.t.ts.net", "argon": "argon.t.ts.net"}
	r.probes["argon"] = labProbe("m-argon")
	return r
}

func TestRefreshTailscaleOfflineHostIsSkipped(t *testing.T) {
	useCache(t)
	rows := []Snapshot{{Host: "argon", Key: "github.com/acme/widget", RepoPath: "/srv/widget"}}
	WriteCache("argon", HostCache{State: CacheOK, SavedAt: 99, CheckedAt: 99, Snapshots: rows})
	r := tailscaleRunner()
	_, errOut, code := runRefresh(t, tailscaleConfig(), r, RefreshOptions{})
	if code != 1 || errOut != "og project: argon: offline (Tailscale), not probed\n" {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	if got, want := r.probedHosts(), []string{"lab", LocalHost}; !slices.Equal(got, want) {
		t.Errorf("probed %v, want %v", got, want)
	}
	argon, ok := ReadCache("argon")
	if !ok || !argon.Offline || argon.SavedAt != 99 || len(argon.Snapshots) != 1 {
		t.Errorf("argon = %+v, %v", argon, ok)
	}
	if lab, _ := ReadCache("lab"); lab.Offline || lab.State != CacheOK {
		t.Errorf("lab = %+v", lab)
	}
}

func TestRefreshTailscaleOfflineWithoutCacheWritesNothing(t *testing.T) {
	useCache(t)
	_, errOut, code := runRefresh(t, tailscaleConfig(), tailscaleRunner(), RefreshOptions{})
	if _, ok := ReadCache("argon"); ok {
		t.Error("a cache file appeared for a host that was never probed")
	}
	if code != 1 || errOut != "og project: argon: offline (Tailscale), not probed\n" {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
}

func TestRefreshTailscaleOfflineTickIsSilent(t *testing.T) {
	for name, seed := range map[string]bool{"no cache": false, "with cache": true} {
		t.Run(name, func(t *testing.T) {
			useCache(t)
			if seed {
				WriteCache("argon", HostCache{State: CacheOK, SavedAt: 99, CheckedAt: 99, Snapshots: []Snapshot{{Host: "argon", Key: "github.com/acme/widget"}}})
			}
			out, errOut, code := runRefresh(t, tailscaleConfig(), tailscaleRunner(), RefreshOptions{Tick: true})
			if code != 0 || out != "" || errOut != "" {
				t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
			}
			if got, ok := ReadCache("argon"); ok != seed || ok && !got.Offline {
				t.Errorf("argon = %+v, %v", got, ok)
			}
		})
	}
}

func TestRefreshTailscaleOnlineIsNotReachable(t *testing.T) {
	useCache(t)
	WriteCache("lab", HostCache{State: CacheOK, Offline: true, SavedAt: 7, Snapshots: []Snapshot{{Host: "lab", Key: "github.com/acme/widget"}}})
	r := tailscaleRunner()
	r.failures = map[string]hostFailure{"lab": {stderr: "timed out", err: context.DeadlineExceeded}}
	runRefresh(t, tailscaleConfig(), r, RefreshOptions{})
	lab, ok := ReadCache("lab")
	if !ok || lab.State == CacheOK || lab.Offline || lab.SavedAt != 7 {
		t.Errorf("lab = %+v, %v", lab, ok)
	}
}

func TestRefreshTailscaleDisabledNeverExecs(t *testing.T) {
	useCache(t)
	r := tailscaleRunner()
	cfg := tailscaleConfig()
	cfg.Tailscale = false
	runRefresh(t, cfg, r, RefreshOptions{})
	if n := r.count(func(c []string) bool { return c[0] == "tailscale" || c[0] == "ssh" && c[1] == "-G" }); n != 0 {
		t.Errorf("tailscale machinery ran %d times while disabled", n)
	}
}

func TestRefreshHostProbesOnlyThatHost(t *testing.T) {
	useCache(t)
	r := newRefreshRunner()
	r.probes["adhoc"] = labProbe("m-adhoc")
	_, errOut, code := runRefresh(t, declaredLab(), r, RefreshOptions{Host: "adhoc"})
	if code != 0 || errOut != "" {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	if got, want := r.probedHosts(), []string{"adhoc"}; !slices.Equal(got, want) {
		t.Errorf("probed %v, want %v", got, want)
	}
	if _, ok := ReadCache("adhoc"); !ok {
		t.Error("no cache for the refreshed host")
	}
	if _, ok := ReadCache(LocalHost); ok {
		t.Error("local cache written by a --host refresh")
	}
}

func TestRefreshInvalidHostIsRefusedBeforeExec(t *testing.T) {
	dir := useCache(t)
	r := newRefreshRunner()
	_, errOut, code := runRefresh(t, declaredLab(), r, RefreshOptions{Host: "-oProxyCommand=x"})
	if code == 0 || !strings.Contains(errOut, "invalid host alias") {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
	if n := len(r.argvs()); n != 0 {
		t.Errorf("exec before refusal: %v", r.argvs())
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("cache dir created: %v", err)
	}
}

func TestRefreshFoldedAliasGetsEmptySuccessfulFile(t *testing.T) {
	useCache(t)
	r := newRefreshRunner()
	r.probes["lab-ts"] = labProbe("m-lab")
	cfg := Config{BridgeHosts: []string{"lab", "lab-ts"}, Projects: map[string]Declared{
		"widget": {Remote: "github.com/acme/widget", Hosts: map[string]DeclaredHost{"lab-ts": {Path: "/srv/widget"}}},
	}}
	_, errOut, code := runRefresh(t, cfg, r, RefreshOptions{})
	if code != 0 || errOut != "" {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	alias, ok := ReadCache("lab-ts")
	if !ok || alias.State != CacheOK || len(alias.Snapshots) != 0 {
		t.Errorf("lab-ts = %+v, %v", alias, ok)
	}
	if lab, _ := ReadCache("lab"); len(lab.Snapshots) != 1 {
		t.Errorf("lab = %+v", lab)
	}
}

func failingLab() *refreshRunner {
	r := newRefreshRunner()
	r.failures = map[string]hostFailure{"lab": {stderr: "ssh: connect: refused", err: statusExitErr(255)}}
	return r
}

func TestRefreshManualFailedProbeReportsAndFails(t *testing.T) {
	useCache(t)
	out, errOut, code := runRefresh(t, declaredLab(), failingLab(), RefreshOptions{})
	if code != 1 || out != "" || !strings.HasPrefix(errOut, "og project: lab: ") || strings.Count(errOut, "\n") != 1 {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if lab, ok := ReadCache("lab"); !ok || lab.State == CacheOK {
		t.Errorf("unreachable marker not written: %+v, %v", lab, ok)
	}
}

func TestRefreshManualHostFlagFailedProbeReportsAndFails(t *testing.T) {
	useCache(t)
	_, errOut, code := runRefresh(t, declaredLab(), failingLab(), RefreshOptions{Host: "lab"})
	if code != 1 || !strings.HasPrefix(errOut, "og project: lab: ") {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
}

func TestRefreshManualHealthyIsSilent(t *testing.T) {
	useCache(t)
	out, errOut, code := runRefresh(t, declaredLab(), newRefreshRunner(), RefreshOptions{})
	if code != 0 || out != "" || errOut != "" {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// lockedCache leaves a cache dir that probekit refuses to read or write.
func lockedCache(t *testing.T) {
	t.Helper()
	dir := useCache(t)
	WriteCache("seed", HostCache{State: CacheOK})
	if err := os.Chmod(dir, 0o770); err != nil { //nolint:gosec // the test needs a group-writable dir
		t.Fatal(err)
	}
}

func TestRefreshManualUnwritableCacheReportsAndFails(t *testing.T) {
	lockedCache(t)
	_, errOut, code := runRefresh(t, declaredLab(), newRefreshRunner(), RefreshOptions{})
	if code != 1 || !strings.Contains(errOut, "og project: lab: cache not written\n") || !strings.Contains(errOut, "og project: "+LocalHost+": cache not written\n") {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
}

func TestRefreshTickStaysSilentAndZeroOnFailures(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T) *refreshRunner{
		"probe failure":  func(t *testing.T) *refreshRunner { useCache(t); return failingLab() },
		"unwritable dir": func(t *testing.T) *refreshRunner { lockedCache(t); return newRefreshRunner() },
	} {
		t.Run(name, func(t *testing.T) {
			r := setup(t)
			out, errOut, code := runRefresh(t, declaredLab(), r, RefreshOptions{Tick: true})
			if code != 0 || out != "" || errOut != "" {
				t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
			}
		})
	}
}

func setSnapPayloads(r *refreshRunner) []string {
	var vals []string
	for _, c := range r.argvs() {
		if len(c) == 5 && c[0] == "tmux" && c[1] == "set-option" && c[2] == "-g" && c[3] == ShippedOption {
			vals = append(vals, c[4])
		}
	}
	return vals
}

func TestRefreshPrefersFreshShippedSnapshot(t *testing.T) {
	useCache(t)
	shippedRaw := "I|m-lab-shipped|u\n" +
		"R|/srv/widget/.git|main|https://github.com/acme/widget\n" +
		"W|/srv/widget/.git|" + shaMoved + "|/srv/widget|feat/ship\n" +
		"W|/srv/widget/.git|" + shaMoved + "|/srv/widget-ship|feat/ship2\n" +
		"D|/srv/widget/.git|1|1|" + shaMoved + "\n"
	WriteShipped("lab", ParseProbe("lab", shippedRaw), fixedNow)

	r := newRefreshRunner()
	_, errOut, code := runRefresh(t, declaredLab(), r, RefreshOptions{Tick: true})
	if code != 0 || errOut != "" {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	if got, want := r.probedHosts(), []string{LocalHost}; !slices.Equal(got, want) {
		t.Errorf("probed %v, want %v (0 ssh calls for lab)", got, want)
	}
	lab, ok := ReadCache("lab")
	if !ok || lab.State != CacheOK || len(lab.Snapshots) != 1 {
		t.Fatalf("lab cache = %+v, %v", lab, ok)
	}
	snap := lab.Snapshots[0]
	if snap.RepoPath != "/srv/widget" || len(snap.Worktrees) != 2 || snap.Worktrees[1].Path != "/srv/widget-ship" || snap.Worktrees[0].Head != shaMoved {
		t.Errorf("lab snapshot = %+v, want shipped worktrees", snap)
	}
}

func TestRefreshFallsBackToSSHWhenShippedStaleOrAbsent(t *testing.T) {
	for name, seed := range map[string]bool{"stale": true, "absent": false} {
		t.Run(name, func(t *testing.T) {
			useCache(t)
			if seed {
				WriteShipped("lab", ParseProbe("lab", labProbe("m-lab")), fixedNow.Add(-ShippedLocalMaxAge-time.Second))
			}
			r := newRefreshRunner()
			_, errOut, code := runRefresh(t, declaredLab(), r, RefreshOptions{Tick: true})
			if code != 0 || errOut != "" {
				t.Fatalf("code %d, stderr %q", code, errOut)
			}
			if got := r.probedHosts(); !slices.Contains(got, "lab") {
				t.Errorf("probed %v, want lab probed via ssh fallback", got)
			}
		})
	}
}

func TestRefreshFallsBackToSSHWhenShippedMalformed(t *testing.T) {
	cases := map[string]string{
		"corrupt":  "{not-valid-json",
		"tampered": `{"host":"other","received_at":1800000000000,"snapshots":[]}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			useCache(t)
			dir := ShippedDir()
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, cacheName("lab")), []byte(payload), 0o600); err != nil {
				t.Fatal(err)
			}
			r := newRefreshRunner()
			_, errOut, code := runRefresh(t, declaredLab(), r, RefreshOptions{Tick: true})
			if code != 0 || errOut != "" {
				t.Fatalf("code %d, stderr %q", code, errOut)
			}
			if got := r.probedHosts(); !slices.Contains(got, "lab") {
				t.Errorf("probed %v, want lab probed via ssh fallback", got)
			}
			if lab, ok := ReadCache("lab"); !ok || lab.State != CacheOK {
				t.Errorf("lab cache = %+v, %v", lab, ok)
			}
		})
	}
}

func TestRefreshTickPublishesWhenBridgedUnconfigured(t *testing.T) {
	t.Run("publishes local when Host empty", func(t *testing.T) {
		dir := useCache(t)
		r := newRefreshRunner()
		r.hubs = "$1|\nC|1\n"
		out, errOut, code := runRefresh(t, Config{}, r, RefreshOptions{Tick: true, Host: ""})
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
		}
		if got, want := r.probedHosts(), []string{LocalHost}; !slices.Equal(got, want) {
			t.Errorf("probed %v, want %v", got, want)
		}
		vals := setSnapPayloads(r)
		if len(vals) != 1 || !strings.HasPrefix(vals[0], "v1 ") {
			t.Fatalf("set-option payloads = %v, want one v1 payload", vals)
		}
		hp, _, ok := DecodeShipped("origin", vals[0], fixedNow, 0)
		if !ok || len(hp.Snapshots) != 1 {
			t.Errorf("DecodeShipped = (%+v, %v), want valid decoded probe", hp, ok)
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("cache dir created: %v", err)
		}
	})

	t.Run("skips when Host set", func(t *testing.T) {
		dir := useCache(t)
		r := newRefreshRunner()
		r.hubs = "$1|\nC|1\n"
		out, errOut, code := runRefresh(t, Config{}, r, RefreshOptions{Tick: true, Host: "lab"})
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
		}
		if got := r.probedHosts(); len(got) != 0 {
			t.Errorf("probed %v, want none", got)
		}
		if vals := setSnapPayloads(r); len(vals) != 0 {
			t.Errorf("set-option payloads = %v, want none", vals)
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("cache dir created: %v", err)
		}
	})

	t.Run("unsets option when raw exceeds limits", func(t *testing.T) {
		useCache(t)
		r := newRefreshRunner()
		r.hubs = "$1|\nC|1\n"
		r.probes[LocalHost] = "I|0123456789abcdef|noams\n" +
			strings.Repeat("R|/srv/work/alpha/.git|main|https://github.com/org/alpha\n", 12000)
		out, errOut, code := runRefresh(t, Config{}, r, RefreshOptions{Tick: true, Host: ""})
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
		}
		if vals := setSnapPayloads(r); len(vals) != 0 {
			t.Errorf("set-option payloads = %v, want none", vals)
		}
		if n := r.count(func(c []string) bool {
			return slices.Equal(c, []string{"tmux", "set-option", "-gu", ShippedOption})
		}); n != 1 {
			t.Errorf("unset calls = %d, want 1; argvs = %v", n, r.argvs())
		}
	})
}

func TestRefreshTickReusesLocalProbeWhenConfiguredAndBridged(t *testing.T) {
	useCache(t)
	r := newRefreshRunner()
	r.hubs = "C|1\n"
	out, errOut, code := runRefresh(t, declaredLab(), r, RefreshOptions{Tick: true})
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if n := r.count(func(c []string) bool { return c[0] == "sh" }); n != 1 {
		t.Errorf("local sh probe ran %d times, want 1", n)
	}
	vals := setSnapPayloads(r)
	if len(vals) != 1 || !strings.HasPrefix(vals[0], "v1 ") {
		t.Fatalf("set-option payloads = %v, want one v1 payload", vals)
	}
	hp, _, ok := DecodeShipped("origin", vals[0], fixedNow, 0)
	if !ok || len(hp.Snapshots) != 1 {
		t.Errorf("DecodeShipped = (%+v, %v), want valid decoded probe", hp, ok)
	}
}
