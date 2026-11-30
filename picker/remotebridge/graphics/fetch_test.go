package graphics

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetcherWritesBytesToCacheAndReturnsLocalPath(t *testing.T) {
	dir := privateTempDir(t)
	var gotArgs []string
	f := &SSHFetcher{
		Host: "g6", CtlSock: func() string { return "/run/x.sock" }, CacheDir: dir, MaxBytes: 1 << 20,
		Run: func(ctx context.Context, args ...string) ([]byte, error) {
			gotArgs = args
			return []byte("1700000000 5\nHELLO"), nil
		},
	}
	local, err := f.Localize(context.Background(), "/tmp/a.png")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(local)
	if err != nil || string(b) != "HELLO" {
		t.Fatalf("cached content = %q err=%v", b, err)
	}
	if filepath.Dir(local) != dir {
		t.Fatalf("wrote outside the cache dir: %s", local)
	}
	joined := strings.Join(gotArgs, " ")
	if !strings.Contains(joined, "-S /run/x.sock") || !strings.Contains(joined, "g6") {
		t.Fatalf("did not use the ControlMaster socket: %v", gotArgs)
	}
}

// An o=z upload names a zlib file; the fetcher must cache its bytes untouched,
// whatever newlines or NULs they hold.
func TestFetcherCachesBinaryZlibBodyByteForByte(t *testing.T) {
	z, _ := zlibPayloads(t, 1)
	body := append([]byte("1700000000 "+strconv.Itoa(len(z))+"\n"), z...)
	f := &SSHFetcher{Host: "g6", CacheDir: privateTempDir(t), MaxBytes: 1 << 20,
		Run: func(context.Context, ...string) ([]byte, error) { return body, nil }}
	local, err := f.Localize(context.Background(), "/tmp/a.z")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(local)
	if err != nil || !bytes.Equal(got, z) {
		t.Fatalf("cache file differs from the body: len %d vs %d, err=%v", len(got), len(z), err)
	}
}

// A backslash in a remote-derived path or key is refused before ssh: POSIX
// quoting does not hold under a fish login shell.
func TestFetcherRefusesBackslashWithoutRunningSSH(t *testing.T) {
	var runs int
	reply := "1700000000 5\nHELLO"
	f := &SSHFetcher{Host: "g6", CacheDir: privateTempDir(t), MaxBytes: 1 << 20,
		Run: func(context.Context, ...string) ([]byte, error) {
			runs++
			return []byte(reply), nil
		}}
	if _, err := f.Localize(context.Background(), `x\';echo INJECTED;#`); err == nil || runs != 0 {
		t.Fatalf("path with a backslash: err=%v runs=%d", err, runs)
	}
	if _, err := f.Localize(context.Background(), "/tmp/a.png"); err != nil || runs != 1 {
		t.Fatalf("normal path: err=%v runs=%d", err, runs)
	}
	f.mu.Lock()
	f.keys["/tmp/a.png"] = `1\' 2`
	f.mu.Unlock()
	if _, err := f.Localize(context.Background(), "/tmp/a.png"); err == nil || runs != 1 {
		t.Fatalf("key with a backslash: err=%v runs=%d", err, runs)
	}
}

// CtlSock is read fresh inside fetch on every call, never snapshotted at
// construction: a Proxy (and the *SSHFetcher it holds) can be built before a
// transport replacement completes, so a cached value could keep dialling
// through a ControlPath a later replacement already closed (R9). An accessor
// that goes back to returning "" must omit -S exactly like the old
// empty-string field did.
func TestFetcherReadsCtlSockAtCallTimeAndFallsBackWhenEmpty(t *testing.T) {
	dir := privateTempDir(t)
	sock := "/run/first.sock"
	var gotArgs []string
	f := &SSHFetcher{
		Host: "g6", CacheDir: dir, MaxBytes: 1 << 20,
		CtlSock: func() string { return sock },
		Run: func(ctx context.Context, args ...string) ([]byte, error) {
			gotArgs = args
			return []byte("1700000000 5\nHELLO"), nil
		},
	}
	if _, err := f.Localize(context.Background(), "/tmp/a.png"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(gotArgs, " "), "-S /run/first.sock") {
		t.Fatalf("first fetch did not use the initial socket: %v", gotArgs)
	}

	sock = "/run/second.sock"
	if _, err := f.Localize(context.Background(), "/tmp/b.png"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(gotArgs, " "), "-S /run/second.sock") {
		t.Fatalf("second fetch did not follow the replaced socket: %v", gotArgs)
	}

	sock = ""
	if _, err := f.Localize(context.Background(), "/tmp/c.png"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(gotArgs, " "), "-S ") {
		t.Fatalf("an accessor returning \"\" must omit -S, got: %v", gotArgs)
	}
}

// A nil CtlSock (every caller with no ssh transport at all) must behave
// exactly like the old empty-string field: no -S added.
func TestFetcherNilCtlSockOmitsDashS(t *testing.T) {
	dir := privateTempDir(t)
	var gotArgs []string
	f := &SSHFetcher{Host: "g6", CacheDir: dir, MaxBytes: 1 << 20, Run: func(ctx context.Context, args ...string) ([]byte, error) {
		gotArgs = args
		return []byte("1700000000 5\nHELLO"), nil
	}}
	if _, err := f.Localize(context.Background(), "/tmp/a.png"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(gotArgs, " "), "-S ") {
		t.Fatalf("nil CtlSock must behave like the old empty string: %v", gotArgs)
	}
}

// Run's context is the fetch's kill switch: NewSSHFetcher's production Run
// wraps exec.CommandContext, and only the exec itself dying on cancel (not a
// goroutine-plus-select wrapper around it) keeps a hung ssh from running
// forever (spec D4). Since #558 that context is the fetch's own detached,
// bounded one — not the caller's, whose deadline must not kill a transfer
// that is warming the cache for the next repaint.
func TestFetcherThreadsABoundedContextToRun(t *testing.T) {
	dir := privateTempDir(t)
	var gotCtx context.Context
	f := &SSHFetcher{Host: "g6", CacheDir: dir, MaxBytes: 1 << 20, Run: func(ctx context.Context, args ...string) ([]byte, error) {
		gotCtx = ctx
		return []byte("1700000000 5\nHELLO"), nil
	}}
	if _, err := f.Localize(context.Background(), "/tmp/a.png"); err != nil {
		t.Fatal(err)
	}
	if gotCtx == nil {
		t.Fatal("Run was never called")
	}
	deadline, ok := gotCtx.Deadline()
	if !ok {
		t.Fatal("Run's context has no deadline — a hung ssh would run forever")
	}
	if d := time.Until(deadline); d <= 0 || d > bgFetchTimeout {
		t.Fatalf("Run's deadline is %v out, want within bgFetchTimeout", d)
	}
}

// A fetch that outlives the caller's deadline completes in the background and
// warms the cache: the next call (the sender's self-heal repaint) gets the
// header-only hit instead of paying a second full transfer that would time
// out again (#558).
func TestFetcherTimedOutFetchWarmsTheCache(t *testing.T) {
	dir := privateTempDir(t)
	release := make(chan struct{})
	var runs atomic.Int32
	f := &SSHFetcher{Host: "g6", CacheDir: dir, MaxBytes: 1 << 20, Run: func(ctx context.Context, args ...string) ([]byte, error) {
		runs.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return []byte("1700000000 5\nHELLO"), nil
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := f.Localize(ctx, "/tmp/a.png"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first call err = %v, want the caller's deadline", err)
	}
	// The caller gave up; the fetch is still parked in Run. Let it finish.
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		done := len(f.inflight) == 0
		f.mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	local, err := f.Localize(context.Background(), "/tmp/a.png")
	if err != nil {
		t.Fatalf("second call after background completion: %v", err)
	}
	if b, _ := os.ReadFile(local); string(b) != "HELLO" {
		t.Fatalf("cached content = %q", b)
	}
	if n := runs.Load(); n != 2 {
		t.Fatalf("Run calls = %d, want 2 (transfer, then header-only validation)", n)
	}
}

func TestFetcherSecondCallIsAHitAndTransfersNothing(t *testing.T) {
	dir := privateTempDir(t)
	calls := 0
	f := &SSHFetcher{
		Host: "g6", CacheDir: dir, MaxBytes: 1 << 20,
		Run: func(ctx context.Context, args ...string) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte("1700000000 5\nHELLO"), nil
			}
			// Same mtime+size: the remote script prints the key and exits
			// without cat-ing.
			return []byte("1700000000 5\n"), nil
		},
	}
	first, err := f.Localize(context.Background(), "/tmp/a.png")
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.Localize(context.Background(), "/tmp/a.png")
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("cache miss on an unchanged file: %s vs %s", first, second)
	}
}

func TestFetcherTreatsAChangedMtimeAsANewFile(t *testing.T) {
	dir := privateTempDir(t)
	calls := 0
	f := &SSHFetcher{
		Host: "g6", CacheDir: dir, MaxBytes: 1 << 20,
		Run: func(ctx context.Context, args ...string) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte("1700000000 1\nA"), nil
			}
			return []byte("1700000009 1\nB"), nil
		},
	}
	first, _ := f.Localize(context.Background(), "/tmp/scratch.raw")
	second, _ := f.Localize(context.Background(), "/tmp/scratch.raw")
	if first == second {
		t.Fatal("a rewritten scratch frame must not reuse the old cache entry")
	}
	b, _ := os.ReadFile(second)
	if string(b) != "B" {
		t.Fatalf("second content = %q", b)
	}
}

func TestFetcherRejectsOversizeAndBadReplies(t *testing.T) {
	dir := privateTempDir(t)
	// Over the cap the remote script exits 3 without cat-ing, which surfaces as
	// a non-zero ssh exit.
	over := &SSHFetcher{Host: "g6", CacheDir: dir, MaxBytes: 4, Run: func(context.Context, ...string) ([]byte, error) {
		return nil, errors.New("exit status 3")
	}}
	if _, err := over.Localize(context.Background(), "/tmp/big.raw"); err == nil {
		t.Fatal("oversize fetch must error so the store is dropped")
	}
	bad := &SSHFetcher{Host: "g6", CacheDir: dir, MaxBytes: 1 << 20, Run: func(context.Context, ...string) ([]byte, error) {
		return []byte("garbage"), nil
	}}
	if _, err := bad.Localize(context.Background(), "/tmp/a.png"); err == nil {
		t.Fatal("unparsable reply must error")
	}
}

// The #556 regression net: Localize must not hold the fetcher lock across Run,
// or LocalizeBatch's goroutines would serialize behind the slowest fetch and
// the batch would cost N round-trips again.
func TestFetcherLocalizeRunsConcurrently(t *testing.T) {
	dir := privateTempDir(t)
	started := make(chan string, 2)
	release := make(chan struct{})
	f := &SSHFetcher{Host: "g6", CacheDir: dir, MaxBytes: 1 << 20, Run: func(ctx context.Context, args ...string) ([]byte, error) {
		// The remote path is the third-to-last argument (then key, max-bytes).
		started <- args[len(args)-3]
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return []byte("1700000000 5\nHELLO"), nil
	}}
	var wg sync.WaitGroup
	locals := make([]string, 2)
	errs := make([]error, 2)
	for i, p := range []string{"/tmp/a.png", "/tmp/b.png"} {
		wg.Go(func() {
			locals[i], errs[i] = f.Localize(context.Background(), p)
		})
	}
	// Both fetches must be in flight before either completes.
	seen := map[string]bool{<-started: true, <-started: true}
	close(release)
	wg.Wait()
	if !seen["'/tmp/a.png'"] || !seen["'/tmp/b.png'"] {
		t.Fatalf("fetches serialized or lost: %v", seen)
	}
	for i := range errs {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
	}
	if locals[0] == locals[1] {
		t.Fatalf("distinct paths cached to the same file: %s", locals[0])
	}
}

// Two concurrent fetches of the SAME path share one ssh round-trip: the
// second waits on the first's outcome rather than double-transferring.
func TestFetcherDedupsConcurrentFetchesOfOnePath(t *testing.T) {
	dir := privateTempDir(t)
	var runs atomic.Int32
	release := make(chan struct{})
	f := &SSHFetcher{Host: "g6", CacheDir: dir, MaxBytes: 1 << 20, Run: func(ctx context.Context, args ...string) ([]byte, error) {
		runs.Add(1)
		<-release
		return []byte("1700000000 5\nHELLO"), nil
	}}
	var wg sync.WaitGroup
	locals := make([]string, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Go(func() {
			locals[i], errs[i] = f.Localize(context.Background(), "/tmp/a.png")
		})
	}
	// Let the first fetch reach Run and the second park on the inflight call.
	for runs.Load() == 0 {
		runtime.Gosched()
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := runs.Load(); n != 1 {
		t.Fatalf("Run called %d times for one path, want 1", n)
	}
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("errs = %v", errs)
	}
	if locals[0] != locals[1] {
		t.Fatalf("waiters got different results: %q vs %q", locals[0], locals[1])
	}
}

func TestFetcherRecoversWhenTheCachedCopyIsGone(t *testing.T) {
	dir := privateTempDir(t)
	var calls atomic.Int32
	f := &SSHFetcher{Host: "g6", CacheDir: dir, MaxBytes: 1 << 20, Run: func(_ context.Context, args ...string) ([]byte, error) {
		calls.Add(1)
		if args[len(args)-2] != "''" {
			return []byte("1700000000 1\n"), nil // header only: "you already have it"
		}
		return []byte("1700000000 1\nA"), nil
	}}
	local, err := f.Localize(context.Background(), "/tmp/a.png")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(local) // pruned, or the daemon restarted
	calls.Store(0)
	local, err = f.Localize(context.Background(), "/tmp/a.png")
	if err != nil {
		t.Fatalf("a lost cache entry must refetch in the same call, got %v", err)
	}
	if b, rerr := os.ReadFile(local); rerr != nil || string(b) != "A" {
		t.Fatalf("refetched content = %q err=%v", b, rerr)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("Run called %d times, want 2 (header-only, then the transfer)", n)
	}
}

// A zero-byte file answers header-only even for an empty key; retrying from
// that branch would recurse forever.
func TestFetcherZeroByteFileDoesNotLoop(t *testing.T) {
	var calls atomic.Int32
	f := &SSHFetcher{Host: "g6", CacheDir: privateTempDir(t), MaxBytes: 1 << 20, Run: func(context.Context, ...string) ([]byte, error) {
		calls.Add(1)
		return []byte("1700000000 0\n"), nil
	}}
	_, err := f.Localize(context.Background(), "/tmp/a.png")
	if err == nil {
		t.Fatal("a zero-byte file must error")
	}
	if errors.Is(err, errUnfetchable) {
		t.Fatalf("a zero-byte file is transient, got %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("Run called %d times, want 1", n)
	}
}

type exitErr struct{ code int }

func (e exitErr) ExitCode() int { return e.code }
func (e exitErr) Error() string { return "exit status " + strconv.Itoa(e.code) }

func TestFetcherClassifiesDefinitiveFailures(t *testing.T) {
	tests := []struct {
		name       string
		out        string
		err        error
		definitive bool
	}{
		{"exit 1 unreadable or gone", "", exitErr{1}, true},
		{"exit 3 over the cap", "", exitErr{3}, true},
		{"exit 255 ssh failure", "", exitErr{255}, false},
		{"signal kill", "", exitErr{-1}, false},
		{"deadline", "", context.DeadlineExceeded, false},
		{"plain error", "", errors.New("boom"), false},
		{"no header line", "garbage", nil, true},
		{"malformed header", "justone\n", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &SSHFetcher{Host: "g6", CacheDir: privateTempDir(t), MaxBytes: 1 << 20, Run: func(context.Context, ...string) ([]byte, error) {
				return []byte(tt.out), tt.err
			}}
			_, err := f.Localize(context.Background(), "/tmp/a.png")
			if err == nil {
				t.Fatal("want an error")
			}
			if got := errors.Is(err, errUnfetchable); got != tt.definitive {
				t.Fatalf("errors.Is(errUnfetchable) = %v, want %v (err=%v)", got, tt.definitive, err)
			}
		})
	}
}

// ssh space-joins the post-host argv into ONE string that the remote login
// shell re-parses — that second parse is what shQuote has to survive, not the
// first. This drives an outer `sh -c` over the joined argv (standing in for
// the remote login shell) around an inner `sh -c "$1"` echo, exactly as
// Localize's argv shape does, so a break in either parse shows up here rather
// than only against a live remote.
func TestShQuoteSurvivesSSHsDoubleParse(t *testing.T) {
	weird := `/tmp/a "quoted" it's got spaces.png`
	args := []string{"sh", "-c", shQuote(`printf '%s' "$1"`), "_", shQuote(weird)}
	out, err := exec.Command("sh", "-c", strings.Join(args, " ")).Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != weird {
		t.Fatalf("round-trip = %q, want %q", out, weird)
	}
}

func TestPrepareCacheDir(t *testing.T) {
	mk := func(t *testing.T, mode os.FileMode) string {
		d := filepath.Join(t.TempDir(), "c")
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, mode); err != nil {
			t.Fatal(err)
		}
		return d
	}
	cases := []struct {
		name  string
		setup func(t *testing.T) string
		uid   func() int
		ok    bool
	}{
		{"missing dir is created", func(t *testing.T) string { return filepath.Join(t.TempDir(), "new", "c") }, nil, true},
		{"private dir", func(t *testing.T) string { return mk(t, 0o700) }, nil, true},
		{"world-writable", func(t *testing.T) string { return mk(t, 0o777) }, nil, false},
		{"group-readable", func(t *testing.T) string { return mk(t, 0o750) }, nil, false},
		{"foreign owner", func(t *testing.T) string { return mk(t, 0o700) }, func() int { return os.Getuid() + 1 }, false},
		{"symlink to a real dir", func(t *testing.T) string {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(t.TempDir(), link); err != nil {
				t.Fatal(err)
			}
			return link
		}, nil, false},
		{"regular file", func(t *testing.T) string {
			p := filepath.Join(t.TempDir(), "f")
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := c.setup(t)
			if c.uid != nil {
				old := cacheDirUID
				cacheDirUID = c.uid
				t.Cleanup(func() { cacheDirUID = old })
			}
			err := PrepareCacheDir(dir)
			if (err == nil) != c.ok {
				t.Fatalf("err=%v, want ok=%v", err, c.ok)
			}
			if c.name == "missing dir is created" {
				if info, serr := os.Stat(dir); serr != nil || info.Mode().Perm() != 0o700 {
					t.Fatalf("created dir: %v %v", info, serr)
				}
			}
		})
	}
}

func TestFetcherRefusedCacheDirNeverRunsSSH(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "c")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	var runs int
	f := &SSHFetcher{Host: "g6", CacheDir: dir, MaxBytes: 1 << 20,
		Run: func(context.Context, ...string) ([]byte, error) {
			runs++
			return []byte("1700000000 5\nHELLO"), nil
		}}
	if _, err := f.Localize(context.Background(), "/tmp/a.png"); err == nil || runs != 0 {
		t.Fatalf("err=%v runs=%d", err, runs)
	}
}

func TestFetcherReplacesAPlantedSymlinkWithoutFollowingIt(t *testing.T) {
	dir := privateTempDir(t)
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("KEEP"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, cacheName("/tmp/a.png\x001700000000 5"))); err != nil {
		t.Fatal(err)
	}
	f := &SSHFetcher{Host: "g6", CacheDir: dir, MaxBytes: 1 << 20,
		Run: func(context.Context, ...string) ([]byte, error) {
			return []byte("1700000000 5\nHELLO"), nil
		}}
	local, err := f.Localize(context.Background(), "/tmp/a.png")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "KEEP" {
		t.Fatalf("symlink target overwritten: %q", b)
	}
	info, err := os.Lstat(local)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("local not a regular file: %v %v", info, err)
	}
	if b, _ := os.ReadFile(local); string(b) != "HELLO" {
		t.Fatalf("local content = %q", b)
	}
}

func TestFetcherRejectsBodyOverMaxBytesFromRun(t *testing.T) {
	f := &SSHFetcher{Host: "g6", CacheDir: privateTempDir(t), MaxBytes: 4,
		Run: func(context.Context, ...string) ([]byte, error) {
			return []byte("1700000000 5\nHELLO"), nil
		}}
	if _, err := f.Localize(context.Background(), "/tmp/a.png"); !errors.Is(err, errUnfetchable) {
		t.Fatalf("err=%v, want errUnfetchable", err)
	}
}

type endlessReader struct{ read int64 }

func (r *endlessReader) Read(p []byte) (int, error) {
	r.read += int64(len(p))
	return len(p), nil
}

func TestReadCappedNeverReadsPastLimitPlusOne(t *testing.T) {
	r := &endlessReader{}
	if _, err := readCapped(r, 1000); !errors.Is(err, errTooLarge) {
		t.Fatalf("err=%v, want errTooLarge", err)
	}
	if r.read > 1001 {
		t.Fatalf("read %d bytes, want <= 1001", r.read)
	}
	if b, err := readCapped(strings.NewReader("abc"), 3); err != nil || string(b) != "abc" {
		t.Fatalf("at-limit read = %q, %v", b, err)
	}
}

// privateTempDir is a 0700 dir: t.TempDir's subdirectories follow the umask,
// and PrepareCacheDir refuses a cache dir open to group or others.
func privateTempDir(t *testing.T) string {
	d := t.TempDir()
	if err := os.Chmod(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

// fakeSSH puts an executable `ssh` running script ahead of the real one on PATH.
func fakeSSH(t *testing.T, script string) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil { //nolint:gosec // test stub must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestSSHFetcherRun(t *testing.T) {
	const header = "1700000000 9999\n"
	run := func(t *testing.T, script string) (context.Context, []byte, error) {
		fakeSSH(t, script)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		t.Cleanup(cancel)
		out, err := NewSSHFetcher("h", nil, privateTempDir(t), 1024).Run(ctx, "x")
		return ctx, out, err
	}

	t.Run("overflow kills ssh", func(t *testing.T) {
		ctx, _, err := run(t, "printf '"+header+"'; exec yes")
		if !errors.Is(err, errTooLarge) || ctx.Err() != nil {
			t.Fatalf("err = %v, ctx = %v; want errTooLarge before the deadline", err, ctx.Err())
		}
	})
	t.Run("exactly the cap", func(t *testing.T) {
		_, out, err := run(t, "printf '"+header+"'; head -c 1024 /dev/zero")
		if err != nil || len(out) != len(header)+1024 {
			t.Fatalf("len = %d, err = %v", len(out), err)
		}
	})
	t.Run("exit code survives", func(t *testing.T) {
		_, _, err := run(t, "exit 3")
		var ec interface{ ExitCode() int }
		if !errors.As(err, &ec) || ec.ExitCode() != 3 {
			t.Fatalf("err = %v, want exit code 3", err)
		}
	})
}
