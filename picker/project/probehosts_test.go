package project

import (
	"context"
	"reflect"
	"testing"
)

func TestProbeHostsFoldsAliasesOfOneMachine(t *testing.T) {
	r := &statusRunner{probes: map[string]string{
		LocalHost: localProbe("m-local"),
		"lab":     labProbe("m-lab"),
		"lab-ts":  labProbe("m-lab"),
	}}
	folded, unreachable := probeHosts(context.Background(), Config{}, r, []string{LocalHost, "lab", "lab-ts"})
	if len(unreachable) != 0 {
		t.Errorf("unreachable = %v, want none", unreachable)
	}
	if len(folded) != 2 || folded[0].Host != LocalHost || folded[1].Host != "lab" {
		t.Fatalf("folded = %+v, want local and lab", folded)
	}
	if !reflect.DeepEqual(folded[1].Aliases, []string{"lab-ts"}) {
		t.Errorf("lab aliases = %v, want [lab-ts]", folded[1].Aliases)
	}
}

func TestProbeHostsListsUnreachable(t *testing.T) {
	r := &statusRunner{probes: map[string]string{LocalHost: localProbe("m-local")}}
	folded, unreachable := probeHosts(context.Background(), Config{}, r, []string{LocalHost, "lab"})
	if !reflect.DeepEqual(unreachable, []string{"lab"}) {
		t.Errorf("unreachable = %v, want [lab]", unreachable)
	}
	if len(folded) != 2 {
		t.Errorf("folded = %d probes, want 2", len(folded))
	}
}

func TestProbeHostsRouteHosts(t *testing.T) {
	c := Config{BridgeHosts: []string{"lab", "box"}}
	if got := routeHosts(c, "lab"); !reflect.DeepEqual(got, []string{"lab"}) {
		t.Errorf("--host lab = %v, want [lab]", got)
	}
	if got := routeHosts(c, ""); !reflect.DeepEqual(got, []string{LocalHost, "lab", "box"}) {
		t.Errorf("no --host = %v, want local plus remotes", got)
	}

	r := &statusRunner{probes: map[string]string{"lab": labProbe("m-lab")}}
	probeHosts(context.Background(), c, r, routeHosts(c, "lab"))
	if n := len(r.calls); n != 1 {
		t.Errorf("--host lab ran %d probes, want 1", n)
	}
}
