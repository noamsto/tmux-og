package project

import (
	"errors"
	"strings"
	"testing"
)

func routeSnap(host, branch, path string, wins ...Window) Snapshot {
	return Snapshot{Host: host, Worktrees: []Worktree{{Path: path, Branch: branch, Windows: wins}}}
}

func TestRouteOneHost(t *testing.T) {
	snaps := []Snapshot{routeSnap("a", "main", "/a/main"), routeSnap("b", "dev", "/b/dev")}
	got, err := ResolveHost(snaps, "dev", "a", "leaf", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "b" || got.Path != "/b/dev" || got.Native != nil {
		t.Fatalf("got %+v", got)
	}
}

func TestRouteCurrentAmongMany(t *testing.T) {
	snaps := []Snapshot{routeSnap("a", "dev", "/a/dev"), routeSnap("b", "dev", "/b/dev")}
	got, err := ResolveHost(snaps, "dev", "b", "leaf", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "b" || got.Path != "/b/dev" {
		t.Fatalf("got %+v", got)
	}
}

func TestRouteAmbiguous(t *testing.T) {
	snaps := []Snapshot{routeSnap("a", "dev", "/a/dev"), routeSnap("b", "dev", "/b/dev")}
	_, err := ResolveHost(snaps, "dev", "c", "leaf", nil)
	if !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"dev", "a and b", "--host"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q missing %q", err, want)
		}
	}
}

func TestRouteNoBranch(t *testing.T) {
	snaps := []Snapshot{routeSnap("a", "main", "/a/main")}
	_, err := ResolveHost(snaps, "dev", "a", "leaf", []string{"lab", "box"})
	if !errors.Is(err, ErrNoBranch) {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"dev", "lab", "box"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q missing %q", err, want)
		}
	}
	_, err = ResolveHost(snaps, "dev", "a", "leaf", nil)
	if !errors.Is(err, ErrNoBranch) || strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("err = %v", err)
	}
}

func TestRouteNative(t *testing.T) {
	snaps := []Snapshot{routeSnap("a", "dev", "/a/dev",
		Window{Session: "leaf", WindowID: "@1"}, Window{Session: "work", WindowID: "@2"})}
	got, err := ResolveHost(snaps, "dev", "a", "leaf", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Native == nil || got.Native.WindowID != "@2" {
		t.Fatalf("Native = %+v", got.Native)
	}
}

func TestRouteLeafOnlyWindowIsNotNative(t *testing.T) {
	snaps := []Snapshot{routeSnap("a", "dev", "/a/dev", Window{Session: "leaf", WindowID: "@1"})}
	got, err := ResolveHost(snaps, "dev", "a", "leaf", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Native != nil {
		t.Fatalf("Native = %+v", got.Native)
	}
}

func TestRouteIgnoresErrSnapshot(t *testing.T) {
	bad := routeSnap("a", "dev", "/a/dev")
	bad.Err = errors.New("boom")
	got, err := ResolveHost([]Snapshot{bad, routeSnap("b", "dev", "/b/dev")}, "dev", "c", "leaf", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "b" {
		t.Fatalf("got %+v", got)
	}
}
