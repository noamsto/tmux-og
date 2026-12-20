package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/tmux-og/picker/clientarea"
	"github.com/noamsto/tmux-og/picker/remotebridge/daemon"
	"github.com/noamsto/tmux-og/picker/remotebridge/graphics"
)

// TestReflowRunShellArgsSurvivesFormatInjection exercises a #(...)-bearing
// local session name through a real tmux run-shell call. run-shell
// format-expands its whole shell-command string before /bin/sh sees it, so
// concatenating shellQuote(reflowBin)+" --force "+shellQuote(localSess) (the
// pre-#368 construction) let tmux's format scanner consume the embedded
// "#(touch marker)" as a job — the recorder script received "zzx", not the
// literal session name. The argv-equality check below is the load-bearing
// assertion: it deterministically fails against that construction. The
// marker-absence check is best-effort only — run-shell's #(...) job spawns
// asynchronously, so it isn't a reliable pre-fix/post-fix discriminator on
// its own.
func TestReflowRunShellArgsSurvivesFormatInjection(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		// OG_REQUIRE_TMUX is set by pickerChecked's checkPhase in flake.nix,
		// which also adds pkgs.tmux to nativeBuildInputs — so under `nix flake
		// check` a missing tmux means that input was pruned, not that this is a
		// dev machine. Fail instead of silently skipping this regression check.
		if os.Getenv("OG_REQUIRE_TMUX") != "" {
			t.Fatal("tmux is required (OG_REQUIRE_TMUX set) but not on PATH — check pickerChecked's nativeBuildInputs in flake.nix")
		}
		t.Skip("tmux is not available")
	}

	dir := t.TempDir()
	marker := filepath.Join(dir, "injected")
	record := filepath.Join(dir, "record")

	// Stands in for tmux-reflow-windows: records the argv it was invoked
	// with so the test can assert the malicious session name arrived intact.
	script := filepath.Join(dir, "record.sh")
	// Rename into place so the existence poll below never reads a half-written argv.
	tmp := record + ".tmp"
	scriptBody := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + shellQuote(tmp) + " && mv " + shellQuote(tmp) + " " + shellQuote(record) + "\n"
	if err := os.WriteFile(script, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}

	maliciousSess := "zz#(touch " + marker + ")x"

	// tmux never unlinks a socket file on exit, so a server started in the
	// ambient TMUX_TMPDIR leaves a dead entry in the user's runtime dir on
	// every run. A private short dir (the path is capped at ~108 bytes) keeps
	// the leftover inside what the cleanup removes.
	tmpdir, err := os.MkdirTemp("", "lz")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpdir) })
	const socket = "s"
	env := append(os.Environ(), "TMUX_TMPDIR="+tmpdir)

	start := exec.Command("tmux", "-L", socket, "-f", "/dev/null", "new-session", "-d", "-s", "t1")
	start.Env = env
	if out, err := start.CombinedOutput(); err != nil {
		t.Fatalf("start tmux: %v: %s", err, out)
	}
	t.Cleanup(func() {
		stop := exec.Command("tmux", "-L", socket, "kill-server")
		stop.Env = env
		_ = stop.Run()
	})

	runShell := exec.Command("tmux", append([]string{"-L", socket}, reflowRunShellArgs(script, maliciousSess)...)...)
	runShell.Env = env
	if out, err := runShell.CombinedOutput(); err != nil {
		t.Fatalf("run-shell: %v: %s", err, out)
	}

	// run-shell's job is asynchronous and this waits on a real tmux server, so
	// the budget is a stall detector, not a race to beat: a parallel `go test
	// ./...` on a loaded builder starves it well past 3s (the recorder then
	// never appears and the failure reads as a broken fix, not a slow one).
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(record); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	got, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("recorder script never ran: %v", err)
	}
	want := "--force\n" + maliciousSess + "\n"
	if string(got) != want {
		t.Fatalf("recorder argv = %q, want %q", got, want)
	}

	// Best-effort: see the doc comment above on why this isn't the
	// discriminating assertion.
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("embedded #(...) job executed — format-layer injection not blocked")
	}
}

// The keepalive options are the whole of #471: without them ssh never notices a
// host that died without closing the connection, so the control stream never
// reaches EOF and the daemon never runs the teardown it already has. Nothing
// else in the suite would fail if they were dropped, hence this test.
func TestSSHControlArgsCarryKeepalives(t *testing.T) {
	args := sshControlArgs("/tmp/ctl.sock", "tp-g6", "/run/user/1000", "xterm-kitty", "truecolor", "iTerm.app",
		"tmux-og", []string{"tmux"})
	joined := strings.Join(args, " ")

	for _, want := range []string{
		"ServerAliveInterval=15",
		"ServerAliveCountMax=4",
		"ControlMaster=auto",
		"ControlPath=/tmp/ctl.sock",
		"ControlPersist=no",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %q", want, joined)
		}
	}

	// The keepalive options must precede the host: ssh stops parsing options at
	// the first non-option argument, so one placed after it would be handed to
	// the remote shell as a command word instead.
	hostAt := slices.Index(args, "tp-g6")
	if hostAt < 0 {
		t.Fatalf("host missing from %q", joined)
	}
	for i, a := range args {
		if strings.HasPrefix(a, "ServerAlive") && i > hostAt {
			t.Errorf("%s sits after the host at %d; ssh would pass it to the remote", a, hostAt)
		}
	}

	// TERM/COLORTERM/TERM_PROGRAM (#543) are part of the remote `env ...`
	// command, so they must sit after the host (an ssh option there would be
	// misparsed as a remote command word) and before the trailing attach args.
	envAt := slices.Index(args, "env")
	if envAt < 0 || envAt < hostAt {
		t.Fatalf("env token missing or before the host in %q", joined)
	}
	attachAt := slices.Index(args, "-C")
	if attachAt < 0 {
		t.Fatalf("-C attach-session missing from %q", joined)
	}
	for _, tc := range []struct{ name, value string }{
		{"TERM", "xterm-kitty"},
		{"COLORTERM", "truecolor"},
		{"TERM_PROGRAM", "iTerm.app"},
	} {
		// Mirrors sshControlArgs' own "NAME="+shellQuote(value) construction.
		want := tc.name + "=" + shellQuote(tc.value)
		at := slices.Index(args, want)
		if at < 0 {
			t.Errorf("missing %q in %q", want, joined)
			continue
		}
		if at < envAt || at > attachAt {
			t.Errorf("%s at %d, want between env (%d) and -C attach-session (%d)", want, at, envAt, attachAt)
		}
	}

	// The session is the attach target and must stay one token even with
	// spaces, and must be pinned exact ("=" prefix) so tmux never resolves it
	// as a unique PREFIX match onto a sibling session (#817).
	if got := args[len(args)-1]; got != shellQuote("=tmux-og") {
		t.Errorf("last arg = %q, want the shell-quoted exact session target", got)
	}
}

// TestSSHControlArgsOmitsEmptyColortermAndTermProgram: an empty local value
// (no client, or a terminal that never set it) must not ship a bogus/empty
// env assignment to the remote.
func TestSSHControlArgsOmitsEmptyColortermAndTermProgram(t *testing.T) {
	args := sshControlArgs("/tmp/ctl.sock", "tp-g6", "/run/user/1000", "", "", "", "tmux-og", []string{"tmux"})
	joined := strings.Join(args, " ")
	for _, unwanted := range []string{"TERM=", "COLORTERM=", "TERM_PROGRAM="} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("unexpected %q in %q", unwanted, joined)
		}
	}
}

// TestNewSSHDialCmdReadsDesiredAtDialTime is the regression test for the
// Asserts on the built *exec.Cmd's argv, never on the cell: reading the cell
// alone cannot tell "read every time" from "read once and cached", so an
// assertion there would pass a recipe that captured Desired at build time and
// then carried one termname for the life of the daemon.
func TestNewSSHDialCmdReadsDesiredAtDialTime(t *testing.T) {
	view := &daemon.Viewing{}
	view.Seed("xterm-kitty")

	cmd := newSSHDialCmd("ssh", "tp-g6", "/run/user/1000", "/tmp/ctl-1.sock", "truecolor", "iTerm.app", "tmux-og", []string{"tmux"}, view)
	want := "TERM=" + shellQuote("xterm-kitty")
	if slices.Index(cmd.Args, want) < 0 {
		t.Fatalf("first dial argv %v missing %q", cmd.Args, want)
	}

	view.SetDesired("foot")
	cmd = newSSHDialCmd("ssh", "tp-g6", "/run/user/1000", "/tmp/ctl-2.sock", "truecolor", "iTerm.app", "tmux-og", []string{"tmux"}, view)
	want = "TERM=" + shellQuote("foot")
	if slices.Index(cmd.Args, want) < 0 {
		t.Fatalf("dial after SetDesired argv %v missing %q — still carrying the old termname", cmd.Args, want)
	}
}

// TestLocalCtlCmdEnvCarriesDesiredTermAndInheritsEnvironment covers the
// --test-local / no-ssh branches' equivalent of the ssh branch's argv: TERM
// rides cmd.Env instead, and it must be an append to os.Environ(), never a
// wholesale replacement — a bare assignment would drop PATH/TMUX_TMPDIR/HOME
// and break the offline bats harness these two branches exist to run under.
func TestLocalCtlCmdEnvCarriesDesiredTermAndInheritsEnvironment(t *testing.T) {
	view := &daemon.Viewing{}
	view.Seed("xterm-kitty")

	env := localCtlCmdEnv(view)
	if !slices.Contains(env, "TERM=xterm-kitty") {
		t.Fatalf("env %v missing the seeded TERM", env)
	}
	if !slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "PATH=") }) {
		t.Fatalf("env %v dropped the inherited PATH — cmd.Env must append, not replace", env)
	}

	view.SetDesired("foot")
	env = localCtlCmdEnv(view)
	if !slices.Contains(env, "TERM=foot") {
		t.Fatalf("env %v did not follow SetDesired", env)
	}
}

// TestTestLocalDialArgvHonoursOutageFile covers the offline bats harness's
// outage seam: the marker file's presence, checked fresh per call, decides
// between the real dial argv and the no-output stand-in (#817).
func TestTestLocalDialArgvHonoursOutageFile(t *testing.T) {
	outage := filepath.Join(t.TempDir(), "outage")
	if err := os.WriteFile(outage, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := testLocalDialArgv(outage, "src", "sess"); !slices.Equal(got, []string{"false"}) {
		t.Fatalf("outage file present: got argv %v, want [false]", got)
	}

	missing := filepath.Join(t.TempDir(), "does-not-exist")
	want := []string{"tmux", "-L", "src", "-C", "attach-session", "-t", "=sess"}
	if got := testLocalDialArgv(missing, "src", "sess"); !slices.Equal(got, want) {
		t.Fatalf("outage file absent: got argv %v, want %v", got, want)
	}
	if got := testLocalDialArgv("", "src", "sess"); !slices.Equal(got, want) {
		t.Fatalf("outage file unset: got argv %v, want %v", got, want)
	}
}

// TestNewGraphicsGatesOnRelayOnBothTransportBranches is C7's only guard
// against the trap the plan calls out by name: NewGraphics must build the
// proxy with graphics.NewRelay — never fall back to the relay-off
// graphics.New — on BOTH the ssh branch (ctlSock != "") and the
// --test-local/-ssh "" branch (ctlSock == ""), gated by the same Relay value
// on each. Leaving the ssh branch on plain graphics.New would ship sixel
// relay working only under --test-local, i.e. dead on the only transport a
// real user has, and the bats proof (which runs --test-local exclusively)
// would not catch it. Asserted through Filter's forwarding behaviour, never
// by reaching into the proxy's unexported fields.
func TestNewGraphicsGatesOnRelayOnBothTransportBranches(t *testing.T) {
	const sixel = "\x1bPq#0;2;100;0;0@@@@@@\x1b\\"
	sixelOn := graphics.NewRelayFromClient(true, "bpaste,sixel")
	sixelOff := graphics.NewRelayFromClient(false, "bpaste")

	for _, tc := range []struct {
		name    string
		ctlSock string // "" is the --test-local/-ssh "" branch; non-empty is the ssh branch
	}{
		{"test-local transport (no ctl socket)", ""},
		{"ssh transport (ctl socket set)", "/tmp/does-not-need-to-exist.sock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctlSockFn := func() string { return tc.ctlSock }
			newProxy := newGraphics(tc.ctlSock, ctlSockFn, "host", t.TempDir(), 1<<20, graphics.NewRelaySource(sixelOn), graphics.DefaultRasterHold)
			if got := string(newProxy("").Filter([]byte(sixel))); got != sixel {
				t.Errorf("gate on: Filter(sixel) = %q, want the sixel forwarded", got)
			}

			newProxyOff := newGraphics(tc.ctlSock, ctlSockFn, "host", t.TempDir(), 1<<20, graphics.NewRelaySource(sixelOff), graphics.DefaultRasterHold)
			if got := string(newProxyOff("").Filter([]byte(sixel))); got != "" {
				t.Errorf("gate off: Filter(sixel) = %q, want it dropped", got)
			}
		})
	}
}

// TestPasteUploadArgs pins the upload's ssh argv: it must ride the control
// connection's ControlMaster (-S), never allocate a tty (-T), and hand the
// store script to sh -c as ONE quoted element — the remote login shell is
// fish, which would otherwise parse (and mangle) it. The destination path
// rides stdin, so argv carries nothing after the script.
func TestPasteUploadArgs(t *testing.T) {
	args := pasteUploadArgs("ssh", "/tmp/ctl.sock", "tp-g6")
	joined := strings.Join(args, " ")

	for _, want := range []string{"-S /tmp/ctl.sock", "-T tp-g6", "-- sh -c"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %q", want, joined)
		}
	}
	// The script must be single-quoted whole, so fish never parses it.
	scriptAt := slices.Index(args, shellQuote(remoteStoreScript))
	if scriptAt < 0 {
		t.Fatalf("store script not shell-quoted as one element in %q", joined)
	}
	if scriptAt != len(args)-1 {
		t.Errorf("argv after script = %q, want nothing (path rides stdin)", args[scriptAt+1:])
	}
	for _, bad := range []string{"'", `\`} {
		if strings.Contains(remoteStoreScript, bad) {
			t.Errorf("store script contains %q; shellQuote only wraps, and fish treats it specially", bad)
		}
	}
	if !strings.Contains(remoteStoreScript, "wc -c") || !strings.Contains(remoteStoreScript, ".part") {
		t.Error("store script must stage into .part and check the declared length before the rename")
	}
	if !strings.Contains(remoteStoreScript, "mkdir") || strings.Contains(remoteStoreScript, "mktemp") {
		t.Error("store script must create its directory with mkdir, not mktemp")
	}
	printfAt := strings.Index(remoteStoreScript, "printf")
	sweepAt := strings.Index(remoteStoreScript, "find ")
	if printfAt < 0 || sweepAt < printfAt {
		t.Errorf("sweep must come after the printf reply (printf at %d, find at %d)", printfAt, sweepAt)
	}
	if !strings.HasSuffix(remoteStoreScript, "&") {
		t.Error("sweep must end as a background job (&)")
	}
}

// runStoreScriptRaw runs script (already rewritten to a temp root) under sh
// with the given stdin, returning stdout and the run's error.
func runStoreScriptRaw(t *testing.T, script string, stdin io.Reader) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.Stdin = stdin
	out, err := cmd.Output()
	return string(out), err
}

// runStoreScript runs script with the header the daemon sends: "<path> <len>\n"
// then data.
func runStoreScript(t *testing.T, script, path string, data []byte) (string, error) {
	t.Helper()
	return runStoreScriptRaw(t, script, pasteStdin(path, data))
}

func permOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return fi.Mode().Perm()
}

func requireAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err == nil {
		t.Errorf("%s exists, want it absent", path)
	}
}

func storeScriptIn(root string) string {
	return strings.ReplaceAll(remoteStoreScript, "/tmp", root)
}

// TestStoreScript runs the real script text against a temp root instead of
// /tmp.
func TestStoreScript(t *testing.T) {
	requireSh(t)
	root := t.TempDir()
	script := storeScriptIn(root)
	data := []byte("\x89PNG\x00\x01bytes\n\x00")

	dir := filepath.Join(root, "og-paste-abcd1234")
	path := filepath.Join(dir, "img.png")

	out, err := runStoreScript(t, script, path, data)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if out != path {
		t.Errorf("stdout = %q, want %q", out, path)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("file = %q, %v; want the uploaded bytes", got, err)
	}
	if perm := permOf(t, path); perm != 0o600 {
		t.Errorf("file mode = %v, want 0600", perm)
	}
	if perm := permOf(t, dir); perm != 0o700 {
		t.Errorf("dir mode = %v, want 0700", perm)
	}
	requireAbsent(t, filepath.Join(dir, ".part"))

	t.Run("existing dir is refused", func(t *testing.T) {
		if _, err := runStoreScript(t, script, path, []byte("other")); err == nil {
			t.Error("second run with the same path succeeded")
		}
		if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
			t.Errorf("file overwritten: %q", got)
		}
	})

	t.Run("symlink dir is refused", func(t *testing.T) {
		target := t.TempDir()
		link := filepath.Join(root, "og-paste-link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := runStoreScript(t, script, filepath.Join(link, "img.png"), data); err == nil {
			t.Error("run through a pre-created symlink succeeded")
		}
		if _, err := os.Stat(filepath.Join(target, "img.png")); err == nil {
			t.Error("bytes were written through the symlink")
		}
	})

	for name, bad := range map[string]string{
		"outside pattern": filepath.Join(root, "evil", "img.png"),
		"dot-dot":         root + "/og-paste-x/../og-paste-y/img.png", // Join would clean the ".." away
		"wrong basename":  filepath.Join(root, "og-paste-zz", "other.png"),
		"nested path":     filepath.Join(root, "og-paste-abcd1234nest", "x", "img.png"),
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			// A nested path's parent exists, so only the shape guard can refuse it.
			if err := os.MkdirAll(filepath.Join(root, "og-paste-abcd1234nest"), 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := runStoreScript(t, script, bad, data); err == nil {
				t.Errorf("path %q accepted", bad)
			}
			requireAbsent(t, bad)
			if _, err := os.Stat(filepath.Join(root, "evil")); err == nil {
				t.Error("evil dir created")
			}
			if _, err := os.Stat(filepath.Join(root, "og-paste-zz")); err == nil {
				t.Error("dir created for a refused basename")
			}
		})
	}

	// A killed ssh makes the remote cat see EOF and exit 0: the declared length
	// is the only thing that tells a truncated upload from a whole one.
	for name, tc := range map[string]struct {
		dir     string
		declare int
		send    []byte
	}{
		"fewer bytes than declared": {"og-paste-short123", len(data) + 10, data},
		"more bytes than declared":  {"og-paste-long1234", len(data) - 3, data},
		"empty body, nonzero count": {"og-paste-empty123", 5, nil},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			d := filepath.Join(root, tc.dir)
			p := filepath.Join(d, "img.png")
			header := fmt.Sprintf("%s %d\n", p, tc.declare)
			out, err := runStoreScriptRaw(t, script, io.MultiReader(strings.NewReader(header), bytes.NewReader(tc.send)))
			if err == nil {
				t.Error("length mismatch accepted")
			}
			if out != "" {
				t.Errorf("stdout = %q, want no path echoed", out)
			}
			requireAbsent(t, p)
			requireAbsent(t, filepath.Join(d, ".part"))
			// The name stays reserved until the janitor sweeps it.
			if perm := permOf(t, d); perm != 0o700 {
				t.Errorf("dir mode = %v, want the 0700 placeholder kept", perm)
			}
			if _, err := runStoreScript(t, script, p, data); err == nil {
				t.Error("retry of the same path after a failed write succeeded")
			}
			requireAbsent(t, p)
		})
	}

	for name, length := range map[string]string{
		"empty length":       "",
		"non-numeric length": "abc",
		"negative length":    "-1",
		"length with suffix": "5x",
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			d := filepath.Join(root, "og-paste-badlen12")
			p := filepath.Join(d, "img.png")
			header := p + " " + length + "\n"
			if _, err := runStoreScriptRaw(t, script, io.MultiReader(strings.NewReader(header), bytes.NewReader(data))); err == nil {
				t.Errorf("header %q accepted", header)
			}
			requireAbsent(t, d)
		})
	}

	t.Run("header without a length is refused", func(t *testing.T) {
		d := filepath.Join(root, "og-paste-nolen123")
		p := filepath.Join(d, "img.png")
		if _, err := runStoreScriptRaw(t, script, strings.NewReader(p+"\n")); err == nil {
			t.Error("header with no length accepted")
		}
		requireAbsent(t, d)
	})

	t.Run("sweeps aged dirs, keeps fresh ones", func(t *testing.T) {
		old := filepath.Join(root, "og-paste-old")
		if err := os.Mkdir(old, 0o700); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(old, past, past); err != nil {
			t.Fatal(err)
		}
		fresh := filepath.Join(root, "og-paste-fresh1234", "img.png")
		if _, err := runStoreScript(t, script, fresh, data); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for {
			if _, err := os.Stat(old); err != nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("aged dir was not swept")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if _, err := os.Stat(fresh); err != nil {
			t.Errorf("fresh upload was swept: %v", err)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("earlier fresh upload was swept: %v", err)
		}
	})
}

// TestStoreScriptReturnsBeforeSweepEnds pins the latency contract: the sweep
// is detached with all three fds redirected, so cmd.Output (which waits for
// stdout to close) returns while a slow sweep is still running.
func TestStoreScriptReturnsBeforeSweepEnds(t *testing.T) {
	requireSh(t)
	root := t.TempDir()
	const sweep = "( find "
	if !strings.Contains(remoteStoreScript, sweep) {
		t.Fatalf("sweep marker %q not in script", sweep)
	}
	slow := strings.Replace(storeScriptIn(root), sweep, "( sleep 2; find ", 1)

	start := time.Now()
	out, err := runStoreScript(t, slow, filepath.Join(root, "og-paste-slow1234", "img.png"), []byte("x"))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if want := filepath.Join(root, "og-paste-slow1234", "img.png"); out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
	if elapsed > time.Second {
		t.Errorf("run took %v with a 2s sweep, want it off the reply path", elapsed)
	}
}

// TestTransportStartAfterStopEndsTheChild makes transport.start's race
// deterministic: a stop that lands before a child is published must still end
// it, or the ssh child outlives the daemon holding the ControlMaster open.
func TestTransportStartAfterStopEndsTheChild(t *testing.T) {
	requireSleep(t)
	tr := &transport{}
	tr.stop() // the handler fires with nothing yet published

	c := startChild(t, tr, exec.Command("sleep", "60"))
	waitEnded(t, c, "a transport started after stop was left running")
}

// TestTransportStopEndsTheCurrentChild is the ordinary path: the handler ends
// whatever is published when the signal arrives.
func TestTransportStopEndsTheCurrentChild(t *testing.T) {
	requireSleep(t)
	tr := &transport{}
	c := startChild(t, tr, exec.Command("sleep", "60"))
	tr.stop()
	waitEnded(t, c, "stop left the current transport running")
}

// TestTransportCurrentPathReturnsTheNewestOpenChild is R7's overlap: two
// masters alive at once, and the accessor every consumer reads through must
// serve the new, connected one — never the one a replacement is retiring.
func TestTransportCurrentPathReturnsTheNewestOpenChild(t *testing.T) {
	requireSleep(t)
	tr := &transport{}
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.sock")
	newPath := filepath.Join(dir, "new.sock")
	startChildAt(t, tr, exec.Command("sleep", "60"), oldPath)
	startChildAt(t, tr, exec.Command("sleep", "60"), newPath)

	if got := tr.currentPath(); got != newPath {
		t.Fatalf("currentPath = %q, want the newer child's path %q", got, newPath)
	}
}

// TestTransportCurrentPathFallsBackAfterAnAbortedDial is R7's abort case: a
// replacement whose identity check fails is closed with the old connection
// never touched. The accessor must fall back to the survivor rather than
// staying on the dead dial — the bug R9 exists to retire, since a consumer
// stuck there passes ssh a -S that no longer exists and multiplexing silently
// stops with no tty to reauthenticate on.
func TestTransportCurrentPathFallsBackAfterAnAbortedDial(t *testing.T) {
	requireSleep(t)
	tr := &transport{}
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.sock")
	newPath := filepath.Join(dir, "new.sock")
	startChildAt(t, tr, exec.Command("sleep", "60"), oldPath)
	aborted := startChildAt(t, tr, exec.Command("sleep", "60"), newPath)

	_ = aborted.Close()
	waitEnded(t, aborted, "the aborted replacement never ended")

	if got := tr.currentPath(); got != oldPath {
		t.Fatalf("currentPath after an aborted replacement = %q, want the surviving path %q", got, oldPath)
	}
}

// TestTransportStopClosesEveryTrackedChild is #487-shaped: with a single
// tracked slot, an aborted replacement left the old child untracked and a
// later SIGTERM signalled only the dead new one, hanging the daemon on
// detach. stop must reach every child the set is currently holding.
func TestTransportStopClosesEveryTrackedChild(t *testing.T) {
	requireSleep(t)
	tr := &transport{}
	a := startChild(t, tr, exec.Command("sleep", "60"))
	b := startChild(t, tr, exec.Command("sleep", "60"))

	tr.stop()

	waitEnded(t, a, "stop left an overlapping child running")
	waitEnded(t, b, "stop left an overlapping child running")
}

// TestTransportStopIsANoOpForAnAlreadyClosedChild covers the other half of
// the set: a child closed individually (the ordinary swap, not a signal) must
// drop out of tracking on its own, and a later stop() must neither panic nor
// double-close it — it should simply have nothing left to do for that child.
func TestTransportStopIsANoOpForAnAlreadyClosedChild(t *testing.T) {
	requireSleep(t)
	tr := &transport{}
	a := startChild(t, tr, exec.Command("sleep", "60"))
	b := startChild(t, tr, exec.Command("sleep", "60"))

	_ = a.Close()
	waitEnded(t, a, "the individually closed child never ended")

	tr.mu.Lock()
	n := len(tr.children)
	tr.mu.Unlock()
	if n != 1 {
		t.Fatalf("tracked children after an individual Close = %d, want 1 (the closed child should have dropped itself)", n)
	}

	tr.stop() // must not panic on the already-closed a, and must still end b
	waitEnded(t, b, "stop left the survivor running after an earlier individual close")
}

// TestChildCloseUnlinksItsSocketPath is R9's other half of R7's cleanup story:
// ControlPersist=no unlinks a ControlPath only on a clean ssh exit, so
// something has to collect the socket of a child ended by SIGKILL. Since
// paths are per-dial now, that collector has to be the child itself, not a
// shared unlink-before-dial.
func TestChildCloseUnlinksItsSocketPath(t *testing.T) {
	requireSleep(t)
	path := filepath.Join(t.TempDir(), "ctl.sock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("seed socket file: %v", err)
	}
	c := startChildAt(t, &transport{}, exec.Command("sleep", "60"), path)

	_ = c.Close()

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("Close left the socket path behind: stat err = %v", err)
	}
}

// TestChildCloseUnblocksParkedReader is the regression net for a Close that
// closed only stdin. ssh reads on until the remote closes its side, so a far
// end that accepts the connection and then answers nothing parks the control
// reader indefinitely — the case the identity deadline exists for.
//
// The helper reproduces that far end honestly: it never reads its stdin, never
// writes its stdout, and ignores SIGTERM. So neither the stdin EOF nor the
// signal can be what frees the reader, and the unblock must not wait out the
// SIGKILL grace either — a reconnect that stalls two seconds per attempt is the
// same wedge in slower clothes.
func TestChildCloseUnblocksParkedReader(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperWedgedChild$")
	cmd.Env = append(os.Environ(), wedgedChildEnv+"=1")
	c := startChild(t, &transport{}, cmd)

	parked := make(chan error, 1)
	go func() {
		_, err := c.Read(make([]byte, 1))
		parked <- err
	}()
	// Without this the test would also pass on a Close that merely raced a Read
	// already on its way back.
	time.Sleep(200 * time.Millisecond)
	select {
	case err := <-parked:
		t.Fatalf("read returned before the close: %v", err)
	default:
	}

	closed := make(chan struct{})
	go func() { _ = c.Close(); _ = c.Close(); close(closed) }() // twice: the drop path and teardown both close
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close blocked")
	}
	select {
	case err := <-parked:
		_ = err // which error a closed child yields is not what this test pins
	case <-time.After(time.Second):
		t.Fatal("Close left the reader parked")
	}
	waitEnded(t, c, "Close never ended the wedged child")
}

// TestHelperWedgedChild is the far end TestChildCloseUnblocksParkedReader dials,
// re-executed from this test binary so the case needs no ssh and no fixture on
// PATH.
func TestHelperWedgedChild(t *testing.T) {
	if os.Getenv(wedgedChildEnv) == "" {
		t.Skip("helper process for TestChildCloseUnblocksParkedReader")
	}
	signal.Ignore(syscall.SIGTERM)
	time.Sleep(time.Minute)
}

const wedgedChildEnv = "OG_TEST_WEDGED_CHILD"

func requireSleep(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep is not available")
	}
}

func requireSh(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"sh", "find", "sleep"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s is not available", bin)
		}
	}
}

func startChild(t *testing.T, tr *transport, cmd *exec.Cmd) *child {
	t.Helper()
	return startChildAt(t, tr, cmd, "")
}

// startChildAt is startChild for a test that cares about the child's
// ControlPath (R9) — the overlap/accessor tests below.
func startChildAt(t *testing.T, tr *transport, cmd *exec.Cmd, path string) *child {
	t.Helper()
	c, err := newChild(cmd, path)
	if err != nil {
		t.Fatalf("newChild: %v", err)
	}
	if err := tr.start(c); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func waitEnded(t *testing.T, c *child, msg string) {
	t.Helper()
	select {
	case <-c.ended:
	case <-time.After(transportKillGrace + 5*time.Second):
		_ = c.cmd.Process.Kill()
		t.Fatal(msg)
	}
}

// TestTransportStartFailureReleasesThePipes pins what reconnect needs from a
// failed dial: the child's stdio pipes are gone by the time start returns an
// error. dial() sits inside reattach's retry loop, so a failure that recurs —
// a missing ssh binary, fork/exec under EAGAIN — would otherwise cost two fds
// per attempt across the whole budget.
//
// os/exec supplies it today, which is why there is no cleanup on that path to
// read. The test guards the invariant rather than the code, so it still fails
// if newChild ever moves onto pipes it owns itself.
func TestTransportStartFailureReleasesThePipes(t *testing.T) {
	c, err := newChild(exec.Command(filepath.Join(t.TempDir(), "no-such-binary")), "")
	if err != nil {
		t.Fatalf("newChild: %v", err)
	}
	tr := &transport{}
	if err := tr.start(c); err == nil {
		t.Fatal("transport.start = nil for a binary that does not exist")
	}
	// A closed pipe is the only observable difference, and it is the one that
	// matters: an fd this process still holds would accept the write.
	if _, err := c.in.Write([]byte("x")); err == nil {
		t.Error("stdin pipe still writable after a failed Start; the fd leaked")
	}
	if _, err := c.out.Read(make([]byte, 1)); err == nil {
		t.Error("stdout pipe still readable after a failed Start; the fd leaked")
	}
}

// fakeTmuxScript writes an executable stand-in for tmux whose body is `body`,
// dispatching on "$*". Returns its path, for use as localTmuxArgv[0].
func fakeTmuxScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// A mirror whose session has no client of its own must resolve the area from a
// client attached elsewhere on the server, never from #{window_width}:
// FitWindowCmd pins the mirror window to the remote's size (window-size
// manual), so that value is this daemon's own last assertion. Feeding it back
// makes the converger read every resize as "no change", and the mirror keeps
// the stale size until watchLocalClient's 30s fallback poll happens to catch a
// client attached (#532).
func TestLocalAreaPrefersAnotherClientOverTheSessionsOwnPin(t *testing.T) {
	tmux := fakeTmuxScript(t, `
case "$1" in
list-clients)
	case "$*" in
	*"-t mirror"*) exit 0 ;;
	*) echo "200 60 off 100" ;;
	esac
	;;
display-message) echo "138 40" ;;
esac
`)
	w, h := localArea([]string{tmux}, "mirror", "")
	if w != 200 || h != 60 {
		t.Errorf("localArea = %dx%d, want 200x60 — the attached client, not the 138x40 pin", w, h)
	}
}

// The visible width is client_width minus the side-status columns; a missing
// fifth field (an older format) is no sidebar, and a sidebar as wide as the
// client is not drawn (tmux drops it), so the client keeps its full width.
func TestReadClientsSubtractsTheSidebarWidth(t *testing.T) {
	for _, tc := range []struct {
		name, row string
		w, h      int
	}{
		{"sidebar 36", "200 60 off 100 36", 164, 60},
		{"sidebar 0", "200 60 off 100 0", 200, 60},
		{"sidebar with status line", "200 60 on 100 36", 164, 59},
		{"old four-field row", "200 60 off 100", 200, 60},
		{"sidebar as wide as the client", "200 60 off 100 200", 200, 60},
		{"sidebar wider than the client", "200 60 off 100 250", 200, 60},
		{"sidebar one column narrower", "200 60 off 100 199", 1, 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmux := fakeTmuxScript(t, "case \"$1\" in\nlist-clients) echo '"+tc.row+"' ;;\nesac\n")
			w, h := clientArea([]string{tmux}, "mirror")
			if w != tc.w || h != tc.h {
				t.Errorf("clientArea(%q) = %dx%d, want %dx%d", tc.row, w, h, tc.w, tc.h)
			}
		})
	}
}

// The mirror's remote size is derived from the live side-status width on every
// read, so a width the user changes from the keyboard needs no daemon-side
// state: the next read after the geometry signal sees the new visible area.
func TestClientAreaFollowsASidebarWidthChange(t *testing.T) {
	tmux := fakeTmuxScript(t, "case \"$1\" in\nlist-clients) echo \"200 60 off 100 $(cat \"$0.width\")\" ;;\nesac\n")
	for _, tc := range []struct {
		width string
		w     int
	}{
		{"36", 164},
		{"31", 169},
		{"41", 159},
	} {
		if err := os.WriteFile(tmux+".width", []byte(tc.width), 0o600); err != nil {
			t.Fatal(err)
		}
		if w, _ := clientArea([]string{tmux}, "mirror"); w != tc.w {
			t.Errorf("clientArea with side-status-width %s = %d, want %d", tc.width, w, tc.w)
		}
	}
}

func TestReadClientsFormatCarriesSidebarWidthLast(t *testing.T) {
	tmux := fakeTmuxScript(t, "printf '%s\\n' \"$*\" > \"$0.argv\"\n")
	readClients([]string{tmux}, "")
	b, err := os.ReadFile(tmux + ".argv")
	if err != nil {
		t.Fatal(err)
	}
	const want = "#{client_width} #{client_height} #{status} #{client_activity} " + clientarea.SidebarWidthFormat
	if got := strings.TrimSpace(string(b)); got != "list-clients -f #{!=:#{client_control_mode},1} -F "+want {
		t.Errorf("argv = %q, want control clients filtered and the sidebar width as the last field", got)
	}
}

// With nothing attached anywhere the pin is the best answer available, and
// asserting it is a no-op. Falling through to the 80x24 default instead would
// actively shrink a remote nobody is watching.
func TestLocalAreaFallsBackToThePinOnlyWhenNoClientExists(t *testing.T) {
	tmux := fakeTmuxScript(t, `
case "$1" in
list-clients) exit 0 ;;
display-message) echo "138 40" ;;
esac
`)
	w, h := localArea([]string{tmux}, "mirror", "")
	if w != 138 || h != 40 {
		t.Errorf("localArea = %dx%d, want 138x40 — the pin, not the 80x24 default", w, h)
	}
}

// The whole-server fallback measures clients attached to sessions this mirror
// has nothing to do with, so the smallest of them is the wrong answer: a second
// terminal left open at 63 columns capped a mirror the user was about to open
// at 197, and every window of the remote session with it. The client that last
// saw activity is the terminal the user is actually sitting at.
func TestLocalAreaPicksTheMostRecentlyActiveClientNotTheSmallest(t *testing.T) {
	tmux := fakeTmuxScript(t, `
case "$1" in
list-clients)
	case "$*" in
	*"-t mirror"*) exit 0 ;;
	*) printf '63 65 2 100\n197 65 2 200\n' ;;
	esac
	;;
display-message) echo "138 40" ;;
esac
`)
	w, h := localArea([]string{tmux}, "mirror", "")
	if w != 197 || h != 63 {
		t.Errorf("localArea = %dx%d, want 197x63 — the client last active, not the narrow one", w, h)
	}
}

// client_activity has one-second resolution, so two clients tie routinely. The
// larger wins that tie: the whole point of the fallback is not to let an idle
// narrow terminal decide, and taking the smaller would reinstate it.
func TestLocalAreaBreaksAnActivityTieTowardTheLargerClient(t *testing.T) {
	tmux := fakeTmuxScript(t, `
case "$1" in
list-clients)
	case "$*" in
	*"-t mirror"*) exit 0 ;;
	*) printf '63 65 2 200\n197 65 2 200\n' ;;
	esac
	;;
display-message) echo "138 40" ;;
esac
`)
	w, h := localArea([]string{tmux}, "mirror", "")
	if w != 197 || h != 63 {
		t.Errorf("localArea = %dx%d, want 197x63 — the larger client on an activity tie", w, h)
	}
}

// The session's OWN clients keep the opposite rule: every one of them is
// displaying this mirror, so its windows have to fit the smallest.
func TestLocalAreaTakesTheSmallestOfTheSessionsOwnClients(t *testing.T) {
	tmux := fakeTmuxScript(t, `
case "$1" in
list-clients) printf '197 65 2 300\n63 65 2 100\n' ;;
display-message) echo "138 40" ;;
esac
`)
	w, h := localArea([]string{tmux}, "mirror", "")
	if w != 63 || h != 63 {
		t.Errorf("localArea = %dx%d, want 63x63 — the smallest client showing this session", w, h)
	}
}

// A placed host session's current window may be a local one or another
// daemon's mirror, so the detached fallback reads the first window stamped
// with this daemon's socket instead of the session's current window.
func TestLocalAreaPlacedFallsBackToTheFirstOwnWindow(t *testing.T) {
	tmux := fakeTmuxScript(t, `
case "$1" in
list-clients) exit 0 ;;
display-message) echo "138 40" ;;
list-windows)
	case "$*" in
	*'-a -F #{window_width} #{window_height} #{window_manual_width} #{window_manual_height}|#{@bridge_sock}'*) printf '200 50|/other\n120 30|\n100 40|/s|1\n90 20|/s|1\n' ;;
	esac
	;;
esac
`)
	if w, h := localArea([]string{tmux}, "$4", "/s|1"); w != 100 || h != 40 {
		t.Errorf("placed localArea = %dx%d, want 100x40 — the first own window, not the session's 138x40", w, h)
	}
	if w, h := localArea([]string{tmux}, "$4", ""); w != 138 || h != 40 {
		t.Errorf("dedicated localArea = %dx%d, want the session's 138x40", w, h)
	}
}

func TestOwnWinSize(t *testing.T) {
	for _, tc := range []struct {
		name, out string
		w, h      int
	}{
		{"first own row wins", "200 50|/other\n100 40|/s|1\n90 20|/s|1\n", 100, 40},
		{"manual pin over a clamped size", "60 18 100 40|/s|1\n", 100, 40},
		{"three fields", "60 18 100|/s|1\n", 0, 0},
		{"no own row", "200 50|/other\n120 30|\n", 0, 0},
		{"malformed own row", "abc|/s|1\n", 0, 0},
		{"no output", "", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w, h := ownWinSize(tc.out, "/s|1"); w != tc.w || h != tc.h {
				t.Errorf("ownWinSize = %dx%d, want %dx%d", w, h, tc.w, tc.h)
			}
		})
	}
}

// Remote pane ids collide across daemons sharing a host session: another
// daemon's %3 must not re-key this one's agent state.
func TestOwnPaneMap(t *testing.T) {
	out := "%3|%40|/other\n%3|%41|/s|1\n%4|%42|/s|1\n|%43|/s|1\n%5|%44|\n"
	want := map[string]string{"%3": "%41", "%4": "%42"}
	if got := ownPaneMap(out, "/s|1"); !maps.Equal(got, want) {
		t.Errorf("ownPaneMap = %v, want %v", got, want)
	}
}

// A placed daemon's own windows may all have left the hub, so the detached
// fallback lists every window of the server.
func TestSessionWinSizePlacedListsEveryWindow(t *testing.T) {
	tmux := fakeTmuxScript(t, `
case "$*" in
'list-windows -a -F #{window_width} #{window_height} #{window_manual_width} #{window_manual_height}|#{@bridge_sock}') printf '10 11|/other\n120 40|/s\n' ;;
esac
`)
	if w, h := sessionWinSize([]string{tmux}, "$4", "/s"); w != 120 || h != 40 {
		t.Errorf("sessionWinSize = %dx%d, want 120x40", w, h)
	}
}

// Another bridge's per-window cap clamps a window-size manual mirror below its
// pin (#1491); the detached fallback asserts the pin, or the clamp would reach
// the remote and ratchet it down. A window that is not manual has empty pin
// fields and keeps its own dims.
func TestSessionWinSizeReadsTheManualPin(t *testing.T) {
	tmux := fakeTmuxScript(t, `
case "$*" in
'list-windows -a -F #{window_width} #{window_height} #{window_manual_width} #{window_manual_height}|#{@bridge_sock}') printf '60 18 100 40|/s\n' ;;
'display-message -p -t mirror -F #{window_width} #{window_height} #{window_manual_width} #{window_manual_height}') echo '60 18 100 40' ;;
'display-message -p -t plain -F #{window_width} #{window_height} #{window_manual_width} #{window_manual_height}') echo '138 40  ' ;;
esac
`)
	for _, tc := range []struct {
		name, target, sock string
		w, h               int
	}{
		{"placed mirror", "$4", "/s", 100, 40},
		{"dedicated mirror", "mirror", "", 100, 40},
		{"dedicated non-manual window", "plain", "", 138, 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w, h := sessionWinSize([]string{tmux}, tc.target, tc.sock); w != tc.w || h != tc.h {
				t.Errorf("sessionWinSize = %dx%d, want %dx%d", w, h, tc.w, tc.h)
			}
		})
	}
}

func TestLocalPaneMapAsksForTheSock(t *testing.T) {
	tmux := fakeTmuxScript(t, `
case "$*" in
'list-panes -s -t $4 -F #{@bridge_pane}|#{pane_id}|#{@bridge_sock}') printf '%%3|%%40|/other\n%%3|%%41|/s\n' ;;
esac
`)
	if got, want := localPaneMap([]string{tmux}, "$4", "/s", false), map[string]string{"%3": "%41"}; !maps.Equal(got, want) {
		t.Errorf("localPaneMap = %v, want %v", got, want)
	}
}

// A placed daemon's windows can sit in any session, so it lists every pane of
// the server and keeps only its own rows.
func TestLocalPaneMapPlacedListsEverySession(t *testing.T) {
	tmux := fakeTmuxScript(t, `
case "$*" in
'list-panes -a -F #{@bridge_pane}|#{pane_id}|#{@bridge_sock}') printf '%%3|%%40|/other\n%%3|%%41|/s\n' ;;
esac
`)
	if got, want := localPaneMap([]string{tmux}, "$4", "/s", true), map[string]string{"%3": "%41"}; !maps.Equal(got, want) {
		t.Errorf("localPaneMap = %v, want %v", got, want)
	}
}

// A placed host session is the user's to rename, so reflow resolves its name
// per call; a dedicated mirror's name is fixed and needs no read.
func TestReflowSession(t *testing.T) {
	var asked []string
	out := func(args ...string) (string, error) {
		asked = args
		return "work\n", nil
	}
	if name, ok := reflowSession(out, "mirror", false); !ok || name != "mirror" || asked != nil {
		t.Errorf("dedicated = (%q, %v) after asking %q, want (mirror, true) and no read", name, ok, asked)
	}
	if name, ok := reflowSession(out, "$4", true); !ok || name != "work" {
		t.Errorf("placed = (%q, %v), want (work, true)", name, ok)
	}
	if want := []string{"display-message", "-p", "-t", "$4", "#{session_name}"}; !slices.Equal(asked, want) {
		t.Errorf("placed asked %q, want %q", asked, want)
	}
	gone := func(...string) (string, error) { return "", errors.New("no session") }
	if name, ok := reflowSession(gone, "$4", true); ok {
		t.Errorf("placed over a failed read = (%q, true), want no reflow", name)
	}
}

// TestSeedViewPrefersTheResolvedIdentityOverTheFlags is acceptance 2's "never
// nacked" property (R1/R3): when the mirror session already has a resolvable
// client, its identity wins over the launcher's -term/-termfeatures flags,
// which sample only the invoking client.
func TestSeedViewPrefersTheResolvedIdentityOverTheFlags(t *testing.T) {
	resolve := func() (daemon.ViewIdentity, bool) {
		return daemon.ViewIdentity{Term: "foot", Relay: graphics.NewRelayFromClient(true, "sixel"), Cell: "15x28"}, true
	}
	view := seedView(resolve, "xterm-256color", "", "0", "9x9")

	if got := view.Desired(); got != "foot" {
		t.Errorf("Desired() = %q, want the resolved foot, not the flag seed", got)
	}
	if got := view.Advertised(); got != "foot" {
		t.Errorf("Advertised() = %q, want foot — the very first dial will carry it", got)
	}
	if !view.Relay.Load().Sixel() {
		t.Error("Relay was not seeded from the resolved capability")
	}
	if got := view.Cell(); got != "15x28" {
		t.Errorf("Cell() = %q, want the resolved 15x28, not the flag seed", got)
	}
}

// TestSeedViewFallsBackToFlagsWhenUnresolvable is R3's other half: the
// startup instant before the launcher has switched a client onto the mirror
// session yet, where the flags are all there is.
func TestSeedViewFallsBackToFlagsWhenUnresolvable(t *testing.T) {
	resolve := func() (daemon.ViewIdentity, bool) { return daemon.ViewIdentity{}, false }
	view := seedView(resolve, "xterm-256color", "bpaste,sixel", "1", "15x28")

	if got := view.Desired(); got != "xterm-256color" {
		t.Errorf("Desired() = %q, want the flag seed xterm-256color", got)
	}
	if got := view.Advertised(); got != "xterm-256color" {
		t.Errorf("Advertised() = %q, want xterm-256color", got)
	}
	if !view.Relay.Load().Sixel() {
		t.Error("Relay was not seeded from the -sixel flag")
	}
	if got := view.Cell(); got != "15x28" {
		t.Errorf("Cell() = %q, want the flag seed 15x28", got)
	}
}

// An unknown cell size from the flags stays unknown: seedView takes whatever
// daemon.CellPx made of them, so invalid or zero flags arrive as "".
func TestSeedViewInvalidCellFlagsSeedNothing(t *testing.T) {
	resolve := func() (daemon.ViewIdentity, bool) { return daemon.ViewIdentity{}, false }
	view := seedView(resolve, "xterm-256color", "", "0", daemon.CellPx("0", "0"))

	if got := view.Cell(); got != "" {
		t.Errorf("Cell() = %q, want empty", got)
	}
}

// A resolved identity with no agreed size wins over the flags too: the flags
// sample only the invoking client, which the resolver has just disagreed with.
func TestSeedViewResolvedUnknownCellBeatsFlags(t *testing.T) {
	resolve := func() (daemon.ViewIdentity, bool) { return daemon.ViewIdentity{Term: "foot"}, true }
	view := seedView(resolve, "xterm-256color", "", "0", "15x28")

	if got := view.Cell(); got != "" {
		t.Errorf("Cell() = %q, want empty — the resolved identity wins", got)
	}
}

// --into names the host session by its "$N" id and nothing else: a name would
// resolve by prefix, and the value reaches tmux -t targets as is.
func TestValidInto(t *testing.T) {
	for in, want := range map[string]bool{
		"$0":       true,
		"$42":      true,
		"":         false,
		"$":        false,
		"4":        false,
		"work":     false,
		"$4 ":      false,
		"$4\n":     false,
		"$-1":      false,
		"=$4":      false,
		"$4:{end}": false,
	} {
		if got := validInto(in); got != want {
			t.Errorf("validInto(%q) = %v, want %v", in, got, want)
		}
	}
}

// A placed window's host is rendered on its tab and read from '|'-split rows,
// so with --into the host must be a plain ssh destination: no format or
// delimiter bytes, no leading '-' an argv would read as a flag.
func TestValidPlacedHost(t *testing.T) {
	for in, want := range map[string]bool{
		"lab":             true,
		"user@lab.local":  true,
		"lab-2_x.example": true,
		"10.0.0.1":        true,
		"":                false,
		"-x":              false,
		"bad|host":        false,
		"#{pid}":          false,
		"lab host":        false,
		"lab\n":           false,
		".lab":            false,
		"lab:22":          false,
	} {
		if got := validPlacedHost(in); got != want {
			t.Errorf("validPlacedHost(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestDefaultGfxCache(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	if got, want := defaultGfxCache(), filepath.Join(xdg, "og-gfx"); got != want {
		t.Errorf("XDG_RUNTIME_DIR set: got %q, want %q", got, want)
	}

	t.Setenv("XDG_RUNTIME_DIR", "")
	want := filepath.Join(os.TempDir(), fmt.Sprintf("og-gfx-%d", os.Getuid()))
	if got := defaultGfxCache(); got != want {
		t.Errorf("XDG_RUNTIME_DIR empty: got %q, want %q", got, want)
	}
}
