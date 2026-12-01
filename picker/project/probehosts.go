package project

import (
	"context"
	"sync"
)

// probeHosts probes hosts in parallel and folds aliases of one machine so Merge never sees the
// same worktree twice. unreachable lists the hosts whose probe failed, in hosts order.
func probeHosts(ctx context.Context, c Config, r Runner, hosts []string) (folded []HostProbe, unreachable []string) {
	probes := make([]HostProbe, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Go(func() { probes[i] = ProbeHost(ctx, r, h, c.PathsFor(h)) })
	}
	wg.Wait()
	for _, p := range probes {
		if p.Err != nil {
			unreachable = append(unreachable, p.Host)
		}
	}
	_, folded = hostStates(probes, nil)
	return folded, unreachable
}

// routeHosts lists the hosts a routing probe asks: the one --host names, else all of them.
func routeHosts(c Config, host string) []string {
	if host != "" {
		return []string{host}
	}
	return append([]string{LocalHost}, c.RemoteHosts()...)
}
