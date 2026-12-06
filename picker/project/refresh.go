package project

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// RefreshOptions selects what Refresh probes and how loudly.
type RefreshOptions struct {
	Tick bool   // the periodic hook: known hosts only, no heads call, never prints
	Host string // probe only this host; "" probes the set Tick or a manual refresh implies
	Now  func() time.Time
}

// Refresh probes hosts and rewrites their snapshot cache files. It returns the exit code.
func Refresh(ctx context.Context, stdout, stderr io.Writer, c Config, r Runner, opt RefreshOptions) int {
	_ = stdout // refresh reports through the cache; the parameter keeps Status's shape
	if opt.Host != "" && !validHostAlias(opt.Host) {
		if !opt.Tick {
			_, _ = fmt.Fprintf(stderr, "og project: %s %q\n", ErrInvalidHost, clean(opt.Host))
		}
		return 1
	}
	if len(c.Projects) == 0 && len(hubKeys(ctx, r)) == 0 {
		return 0
	}
	now := time.Now
	if opt.Now != nil {
		now = opt.Now
	}

	hosts := refreshHosts(c, opt)
	remotes := slices.DeleteFunc(slices.Clone(hosts), func(h string) bool { return h == LocalHost })
	var offline []string
	if peers := TailscalePeers(ctx, c.Tailscale, r); len(peers) > 0 {
		offline, _ = MatchPeers(peers, remotes, func(a string) string { return SSHHostname(ctx, r, a) })
	}
	stamp := now()
	code := 0
	for _, h := range offline {
		prev, had := ReadCache(h)
		if had {
			prev.Offline = true
			WriteCache(h, prev)
		}
		if opt.Tick {
			continue
		}
		code = 1
		_, _ = fmt.Fprintf(stderr, "og project: %s: offline (Tailscale), not probed\n", clean(h))
		if !had {
			continue
		}
		if got, ok := ReadCache(h); !ok || !got.Offline {
			_, _ = fmt.Fprintf(stderr, "og project: %s: cache not written\n", clean(h))
		}
	}
	hosts = slices.DeleteFunc(hosts, func(h string) bool { return slices.Contains(offline, h) })

	probes := make([]HostProbe, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Go(func() { probes[i] = ProbeHost(ctx, r, h, c.PathsFor(h)) })
	}
	wg.Wait()

	merged := probes
	if opt.Host == "" {
		_, merged = hostStates(probes, nil)
	}
	projects, errs := Merge(c, merged)
	if !opt.Tick {
		for _, err := range errs {
			_, _ = fmt.Fprintf(stderr, "og project: %s\n", clean(err.Error()))
		}
		applyHeads(ctx, r, projects)
	}

	rows := map[string][]Snapshot{}
	for _, p := range projects {
		for _, s := range p.Hosts {
			rows[s.Host] = append(rows[s.Host], s)
		}
	}
	for _, p := range probes {
		var hc HostCache
		if p.Err != nil {
			prev, _ := ReadCache(p.Host)
			prev.Offline = false
			hc = MarkUnreachable(p.Host, prev, probeState(p), stamp)
		} else {
			ms := stamp.UnixMilli()
			hc = HostCache{Host: p.Host, SavedAt: ms, CheckedAt: ms, State: CacheOK, Snapshots: rows[p.Host]}
		}
		WriteCache(p.Host, hc)
		if opt.Tick {
			continue
		}
		if p.Err != nil {
			code = 1
			_, _ = fmt.Fprintf(stderr, "og project: %s: %s\n", clean(p.Host), clean(probeState(p)))
		}
		// WriteCache drops a write silently; a stale file would pass a SavedAt check but not CheckedAt.
		if got, ok := ReadCache(p.Host); !ok || got.CheckedAt != hc.CheckedAt {
			code = 1
			_, _ = fmt.Fprintf(stderr, "og project: %s: cache not written\n", clean(p.Host))
		}
	}
	return code
}

// refreshHosts is the ordered, deduped set of hosts to probe. A tick limits itself to hosts of known
// projects; a manual refresh probes every configured host and is what seeds discovery.
func refreshHosts(c Config, opt RefreshOptions) []string {
	if opt.Host != "" {
		return []string{opt.Host}
	}
	hosts := []string{LocalHost}
	add := func(h string) {
		if validHostAlias(h) && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	if !opt.Tick {
		for _, h := range c.RemoteHosts() {
			add(h)
		}
		return hosts
	}
	declared := map[string]bool{}
	for _, d := range c.Projects {
		for h := range d.Hosts {
			declared[h] = true
		}
	}
	for _, h := range slices.Sorted(maps.Keys(declared)) {
		add(h)
	}
	configured := c.RemoteHosts()
	for _, hc := range ReadAllCaches() {
		if slices.Contains(configured, hc.Host) && slices.ContainsFunc(hc.Snapshots, func(s Snapshot) bool { return s.Err == nil }) {
			add(hc.Host)
		}
	}
	return hosts
}

// hubKeys lists the project keys of the sessions tmux reports as project hubs. No server or any
// failure means no hubs; a key that does not survive NormalizeKey unchanged is ignored.
func hubKeys(ctx context.Context, r Runner) []string {
	out, _, err := r.Run(ctx, []string{"tmux", "list-sessions", "-F", "#{session_id}|#{@og_project}"})
	if err != nil {
		return nil
	}
	var keys []string
	for line := range strings.Lines(out) {
		_, v, _ := strings.Cut(strings.TrimRight(line, "\r\n"), "|")
		if key, ok := NormalizeKey(v); ok && key == v {
			keys = append(keys, v)
		}
	}
	return keys
}
