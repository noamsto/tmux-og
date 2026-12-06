package daemon

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

const placedTestSock = "/tmp/og-into-1|x.sock"

// placedTeardownConfig is a placed Config over recording fakes: the pin
// answers owned unless lost, and the host session holds a local window (@1),
// two of ours (@2, @4), another daemon's mirror (@3) and, once a new-window
// has run, our placeholder (@9).
func placedTeardownConfig(log *callLog, lost bool) Config {
	return placedTeardownConfigV(log, lost, "next-3.9")
}

// isVersionProbe reports whether args is the #{version} query, wherever it sits.
func isVersionProbe(args []string) bool {
	return slices.Contains(args, "#{version}")
}

// placedTeardownConfigV is placedTeardownConfig over a local server of the
// given #{version}.
func placedTeardownConfigV(log *callLog, lost bool, version string) Config {
	placeholder := ""
	return Config{
		LocalSess:     "work",
		LocalTarget:   "$1",
		Placed:        true,
		RemoteHost:    "h",
		RemoteSession: "api",
		SockPath:      placedTestSock,
		local:         testPin,
		LocalTmuxOut: func(args ...string) (string, error) {
			log.add(args)
			switch args[0] {
			case "display-message":
				if isVersionProbe(args) {
					return version + "\n", nil
				}
				if lost {
					return "100|\n", nil
				}
				return ownedAnswer, nil
			case "list-windows":
				return "@1||\n@2|1|" + placedTestSock + "\n@3|1|/tmp/og-into-2.sock\n@4|1|" + placedTestSock + "\n" + placeholder, nil
			case "new-window":
				placeholder = "@9|1|" + placedTestSock + "\n"
				return "@9\n", nil
			}
			return "", nil
		},
		LocalTmux: func(args ...string) error {
			log.add(args)
			return nil
		},
	}
}

func killedWindows(calls [][]string) []string {
	var ids []string
	for _, c := range calls {
		if c[0] == "kill-window" {
			ids = append(ids, c[2])
		}
	}
	return ids
}

func TestKillOwnWindows(t *testing.T) {
	var log callLog
	killOwnWindows(placedTeardownConfig(&log, false))
	if got, want := killedWindows(log.snapshot()), []string{"@2", "@4"}; !slices.Equal(got, want) {
		t.Errorf("killed %v, want only our own %v", got, want)
	}
	if kill := findCall(log.snapshot(), "kill-session"); kill != nil {
		t.Errorf("killOwnWindows ran %v", kill)
	}
}

// A lost pin may mean a restarted local server whose window ids name
// unrelated windows: nothing is listed and nothing killed.
func TestKillOwnWindowsWithALostPinKillsNothing(t *testing.T) {
	var log callLog
	killOwnWindows(placedTeardownConfig(&log, true))
	for _, c := range log.snapshot() {
		if c[0] != "display-message" {
			t.Errorf("killOwnWindows over a lost pin ran %v", c)
		}
	}
}

// The own windows are listed first, then the placeholder is made and stamped
// in one call, before any kill, so a host session holding only our windows
// never empties mid-rebuild. It carries our identity but no @bridge_win, and
// survives the kill of every other own window.
func TestRebuildPlaceholder(t *testing.T) {
	const end = "$1:{end}"
	stamps := []string{
		";", "set-option", "-w", "-t", end, "@bridge_sock", placedTestSock,
		";", "set-option", "-w", "-t", end, "@bridge_host", "h",
		";", "set-option", "-w", "-t", end, "@bridge_session", "api",
		";", "set-option", "-w", "-t", end, placedOption, "1",
		";", "set-option", "-w", "-t", end, "@bridge_scope", "stamp"}
	tests := []struct {
		name, version string
		head          []string
	}{
		{"empty pane", "next-3.9", []string{"new-window", "-E", "-d", "-P", "-F", "#{window_id}", "-a", "-t", end}},
		{"sleep fallback", "3.7c", []string{"new-window", "-d", "-P", "-F", "#{window_id}", "-a", "-t", end, "--", "sleep", "2147483647"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var log callLog
			id, ok := rebuildPlaceholder(placedTeardownConfigV(&log, false, tc.version))
			if !ok || id != "@9" {
				t.Fatalf("rebuildPlaceholder = (%q, %v), want (@9, true)", id, ok)
			}
			calls := log.snapshot()
			want := append(slices.Clone(tc.head), stamps...)
			nw := slices.IndexFunc(calls, func(c []string) bool { return c[0] == "new-window" })
			if nw < 0 || !reflect.DeepEqual(calls[nw], want) {
				t.Fatalf("new-window call = %q, want %q", findCall(calls, "new-window"), want)
			}
			if slices.ContainsFunc(calls[:nw], func(c []string) bool { return c[0] == "kill-window" }) {
				t.Errorf("a window was killed before the placeholder stood: %v", calls)
			}
			if !slices.ContainsFunc(calls[:nw], func(c []string) bool { return c[0] == "list-windows" }) {
				t.Errorf("own windows were not listed before the placeholder was made: %v", calls)
			}
			if got, want := killedWindows(calls), []string{"@2", "@4"}; !slices.Equal(got, want) {
				t.Errorf("killed %v, want the other own windows %v", got, want)
			}
		})
	}
}

func TestRebuildPlaceholderWithALostPinMakesNothing(t *testing.T) {
	var log callLog
	if id, ok := rebuildPlaceholder(placedTeardownConfig(&log, true)); ok || id != "" {
		t.Errorf("rebuildPlaceholder over a lost pin = (%q, %v), want (\"\", false)", id, ok)
	}
	for _, c := range log.snapshot() {
		if c[0] != "display-message" {
			t.Errorf("rebuildPlaceholder over a lost pin ran %v", c)
		}
	}
}

// A listing that fails makes no placeholder: a window added then could never be
// told from the ones to kill.
func TestRebuildPlaceholderWithAFailedListingMakesNothing(t *testing.T) {
	var log callLog
	cfg := placedTeardownConfig(&log, false)
	answer := cfg.LocalTmuxOut
	cfg.LocalTmuxOut = func(args ...string) (string, error) {
		if args[0] == "list-windows" {
			log.add(args)
			return "", errors.New("no server")
		}
		return answer(args...)
	}
	if id, ok := rebuildPlaceholder(cfg); ok || id != "" {
		t.Errorf("rebuildPlaceholder over a failed listing = (%q, %v), want (\"\", false)", id, ok)
	}
	for _, c := range log.snapshot() {
		if c[0] == "new-window" || c[0] == "kill-window" {
			t.Errorf("rebuildPlaceholder over a failed listing ran %v", c)
		}
	}
}

// A placed startup sweeps the own windows a SIGKILLed predecessor left under
// the same socket, keeping every window the registry mirrors into and touching
// nothing that is not ours.
func TestSweepStrayOwnWindows(t *testing.T) {
	var log callLog
	cfg := placedTeardownConfig(&log, false)
	reflowed := 0
	cfg.Reflow = func() { reflowed++ }
	reg := newRegistry()
	reg.add("@1", "@2")
	sweepStrayOwnWindows(cfg, reg)
	if got, want := killedWindows(log.snapshot()), []string{"@4"}; !slices.Equal(got, want) {
		t.Errorf("swept %v, want only the stray own window %v", got, want)
	}
	if reflowed != 1 {
		t.Errorf("reflowed %d times after a sweep, want 1", reflowed)
	}
}

func TestSweepStrayOwnWindowsKeepsAllMirrored(t *testing.T) {
	var log callLog
	cfg := placedTeardownConfig(&log, false)
	reflowed := 0
	cfg.Reflow = func() { reflowed++ }
	reg := newRegistry()
	reg.add("@1", "@2")
	reg.add("@5", "@4")
	sweepStrayOwnWindows(cfg, reg)
	if got := killedWindows(log.snapshot()); len(got) != 0 {
		t.Errorf("swept %v with every own window mirrored", got)
	}
	if reflowed != 0 {
		t.Errorf("reflowed %d times with nothing swept", reflowed)
	}
}

func TestSweepStrayOwnWindowsWithALostPinKillsNothing(t *testing.T) {
	var log callLog
	sweepStrayOwnWindows(placedTeardownConfig(&log, true), newRegistry())
	for _, c := range log.snapshot() {
		if c[0] != "display-message" {
			t.Errorf("sweepStrayOwnWindows over a lost pin ran %v", c)
		}
	}
}

// A dedicated session's windows all resolve the session-scoped @bridge_sock,
// so a sweep there would read every window as its own: it never runs.
func TestSweepStrayOwnWindowsSkipsADedicatedMirror(t *testing.T) {
	var log callLog
	cfg := placedTeardownConfig(&log, false)
	cfg.Placed = false
	sweepStrayOwnWindows(cfg, newRegistry())
	if calls := log.snapshot(); len(calls) != 0 {
		t.Errorf("sweepStrayOwnWindows on a dedicated mirror ran %v", calls)
	}
}

// A placed run that ends tears down its own windows and never the host
// session. The script ends at EOF after the remote reads, so the first
// window's setup fails and the run takes the plain teardown ending.
func TestPlacedRunMirrorTeardownKillsOnlyOwnWindows(t *testing.T) {
	// t.TempDir is too long a path for a unix socket on macOS.
	dir, err := os.MkdirTemp("", "ogp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	var log callLog
	cfg := placedTeardownConfig(&log, false)
	cfg.SockPath = filepath.Join(dir, "sock")
	cfg.View = &Viewing{}
	cfg.LocalArea = func() (int, int) { return 0, 0 }
	listing := "@1||\n@7|1|" + cfg.SockPath + "\n@3|1|/tmp/og-into-2.sock\n"
	cfg.LocalTmuxOut = func(args ...string) (string, error) {
		log.add(args)
		switch args[0] {
		case "display-message":
			return ownedAnswer, nil
		case "list-windows":
			return listing, nil
		case "new-window":
			return "@7\n", nil
		}
		return "", nil
	}
	script := identityMatch +
		"%begin 1 2 1\n@1 1 1 main\n%end 1 2 1\n" +
		"%begin 1 3 1\nyes\n%end 1 3 1\n" +
		"%begin 1 4 1\n/remote/api\n%end 1 4 1\n"
	conn := newEOFScriptConn(withBarriers(script))
	cfg.Dial = func() (io.ReadWriteCloser, error) { return conn, nil }

	if err := runMirror(cfg); !errors.As(err, new(tornDown)) {
		t.Fatalf("runMirror over a script ending at EOF = %v, want a torn-down error", err)
	}
	calls := log.snapshot()
	if kill := findCall(calls, "kill-session"); kill != nil {
		t.Errorf("placed teardown ran %v", kill)
	}
	if got, want := killedWindows(calls), []string{"@7"}; !slices.Equal(got, want) {
		t.Errorf("placed teardown killed %v, want only our own %v", got, want)
	}
}

// After the hub is gone the pin cannot answer, so only windows that are in
// the registry, stamped with this daemon's sock, and listed by the same server
// pid are killed, each once; a replaced server, a lost pin pid, a failed
// listing or a dedicated mirror kill nothing.
func TestKillVanishedHubWindows(t *testing.T) {
	const format = "#{pid}|#{window_id}|#{@bridge_sock}"
	tests := []struct {
		name       string
		placed     bool
		serverPID  string
		rows       string
		err        error
		wantKilled []string
		wantList   bool
	}{
		{
			name: "own registry windows only, each once", placed: true, serverPID: "100", wantList: true,
			rows:       "100|@2|/s\n100|@3|/s\n100|@3|/s\n100|@4|/s\n100|@5|/other\n",
			wantKilled: []string{"@2", "@3"},
		},
		{"a replaced server kills nothing", true, "100", "200|@2|/s\n200|@3|/s\n", nil, nil, true},
		{"a lost pin lists nothing", true, "", "100|@2|/s\n", nil, nil, false},
		{"a failed listing kills nothing", true, "100", "100|@2|/s\n", errors.New("no server"), nil, true},
		{"a dedicated mirror makes no call", false, "100", "100|@2|/s\n", nil, nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var log callLog
			cfg := Config{
				LocalSess:   "work",
				LocalTarget: "$4",
				Placed:      tc.placed,
				SockPath:    "/s",
				local:       localPin{serverPID: tc.serverPID, id: "$4"},
				LocalTmuxOut: func(args ...string) (string, error) {
					log.add(args)
					return tc.rows, tc.err
				},
				LocalTmux: func(args ...string) error {
					log.add(args)
					return nil
				},
			}
			reg := newRegistry()
			reg.add("%r1", "@2")
			reg.add("%r2", "@3")

			killVanishedHubWindows(cfg, reg)

			calls := log.snapshot()
			var kills [][]string
			for _, c := range calls {
				if c[0] == "kill-window" {
					kills = append(kills, c)
				}
			}
			if len(kills) != len(tc.wantKilled) {
				t.Fatalf("calls = %v, want kills of %v", calls, tc.wantKilled)
			}
			for i, w := range tc.wantKilled {
				if want := []string{"kill-window", "-t", w}; !reflect.DeepEqual(kills[i], want) {
					t.Errorf("kill %d = %v, want %v", i, kills[i], want)
				}
			}
			listed := tc.wantList
			wantCalls := len(tc.wantKilled)
			if listed {
				wantCalls++
				if len(calls) == 0 {
					t.Fatal("no listing was asked")
				}
				if want := []string{"list-windows", "-a", "-F", format}; !reflect.DeepEqual(calls[0], want) {
					t.Errorf("listing = %v, want %v", calls[0], want)
				}
			}
			if len(calls) != wantCalls {
				t.Errorf("calls = %v, want %d", calls, wantCalls)
			}
		})
	}
}
