package project

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/tmux-og/picker/probekit"
)

func useCache(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	return CacheDir()
}

func sampleCache(host string) HostCache {
	return HostCache{
		Host: host, SavedAt: 1_700_000_000_000, CheckedAt: 1_700_000_005_000, State: "ok",
		Snapshots: []Snapshot{
			{
				Host: host, Key: "github.com/o/r", RepoPath: "/src/r", DefaultBranch: "main",
				Worktrees: []Worktree{{Path: "/src/r", Branch: "main", Head: "abc", Windows: []Window{{Session: "s", WindowID: "@1"}}}},
				Drift:     Drift{Known: true, Behind: 3, Tracked: "abc", RemoteHead: "def"},
			},
			{Host: host, Key: "github.com/o/bad", Err: errors.New("two checkouts")},
		},
	}
}

func TestCacheRoundTrip(t *testing.T) {
	dir := useCache(t)
	want := sampleCache("lab")
	WriteCache("lab", want)

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want 0700", info.Mode().Perm())
	}
	got, ok := ReadCache("lab")
	if !ok {
		t.Fatal("ReadCache: not ok")
	}
	if got.Snapshots[1].Err == nil || got.Snapshots[1].Err.Error() != "two checkouts" {
		t.Fatalf("Err not rebuilt: %v", got.Snapshots[1].Err)
	}
	// errors.New values differ by pointer; compare the rest by message.
	got.Snapshots[1].Err, want.Snapshots[1].Err = nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip:\n got %+v\nwant %+v", got, want)
	}
}

func TestCacheFileIsNotErrorMarshalled(t *testing.T) {
	dir := useCache(t)
	WriteCache("lab", sampleCache("lab"))
	data, err := os.ReadFile(filepath.Join(dir, "lab.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "two checkouts") || strings.Contains(string(data), `"Err"`) {
		t.Errorf("wire form wrong: %s", data)
	}
}

func TestCacheIgnoresSymlinkEntry(t *testing.T) {
	dir := useCache(t)
	WriteCache("lab", sampleCache("lab"))
	real := filepath.Join(dir, "lab.json")
	moved := filepath.Join(t.TempDir(), "real.json")
	if err := os.Rename(real, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, real); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadCache("lab"); ok {
		t.Error("ReadCache trusted a symlink")
	}
	if got := ReadAllCaches(); len(got) != 0 {
		t.Errorf("ReadAllCaches trusted a symlink: %+v", got)
	}
}

func TestCacheIgnoresUntrustedDir(t *testing.T) {
	dir := useCache(t)
	WriteCache("lab", sampleCache("lab"))
	if err := os.Chmod(dir, 0o770); err != nil { //nolint:gosec // G302: the test needs a group-writable dir
		t.Fatal(err)
	}
	if _, ok := ReadCache("lab"); ok {
		t.Error("ReadCache trusted a group-writable dir")
	}
	if got := ReadAllCaches(); len(got) != 0 {
		t.Errorf("ReadAllCaches trusted a group-writable dir: %+v", got)
	}
	WriteCache("other", sampleCache("other"))
	if _, err := os.Lstat(filepath.Join(dir, "other.json")); err == nil {
		t.Error("WriteCache wrote into a group-writable dir")
	}
}

func TestCacheHostMismatchIgnored(t *testing.T) {
	dir := useCache(t)
	WriteCache("other", sampleCache("other"))
	if err := os.Rename(filepath.Join(dir, "other.json"), filepath.Join(dir, "lab.json")); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadCache("lab"); ok {
		t.Error("ReadCache accepted a file holding another host")
	}
	if got := ReadAllCaches(); len(got) != 0 {
		t.Errorf("ReadAllCaches accepted a mismatched file: %+v", got)
	}
}

func TestCacheHostFileNameCollision(t *testing.T) {
	useCache(t)
	WriteCache("a/b", sampleCache("a/b"))
	if _, ok := ReadCache("a_b"); ok {
		t.Error("a_b read the file written for a/b")
	}
	if got, ok := ReadCache("a/b"); !ok || got.Host != "a/b" {
		t.Errorf("a/b read back = %+v, %v", got, ok)
	}
}

func TestCacheStale(t *testing.T) {
	saved := time.UnixMilli(1_700_000_000_000)
	hc := HostCache{SavedAt: saved.UnixMilli()}
	if Stale(hc, saved.Add(probekit.RemoteCacheStaleAfter)) {
		t.Error("stale at the boundary")
	}
	if !Stale(hc, saved.Add(probekit.RemoteCacheStaleAfter+time.Millisecond)) {
		t.Error("fresh past the boundary")
	}
}

func TestCacheUnreachableKeepsRows(t *testing.T) {
	useCache(t)
	prev := sampleCache("lab")
	now := time.UnixMilli(prev.SavedAt).Add(time.Hour)
	hc := MarkUnreachable("lab", prev, "unreachable — timed out", now)
	if hc.SavedAt != prev.SavedAt {
		t.Errorf("SavedAt advanced: %d", hc.SavedAt)
	}
	if hc.CheckedAt != now.UnixMilli() || hc.State != "unreachable — timed out" {
		t.Errorf("CheckedAt/State = %d/%q", hc.CheckedAt, hc.State)
	}
	if !reflect.DeepEqual(hc.Snapshots, prev.Snapshots) {
		t.Error("Snapshots not kept")
	}
	WriteCache("lab", hc)
	got, ok := ReadCache("lab")
	if !ok || len(got.Snapshots) != 2 || got.State == "ok" || got.SavedAt != prev.SavedAt {
		t.Errorf("persisted = %+v, %v", got, ok)
	}
}

func TestCacheUnreachableWithoutPrior(t *testing.T) {
	hc := MarkUnreachable("lab", HostCache{}, "unreachable", time.UnixMilli(5))
	if hc.Host != "lab" || len(hc.Snapshots) != 0 || hc.SavedAt != 0 {
		t.Errorf("got %+v", hc)
	}
}

func TestCacheSanitizesHostileText(t *testing.T) {
	dir := useCache(t)
	hostile := "ev\x1b[31mil\n#(rm|x)"
	want := probekit.SanitizeStatusText(hostile)
	if strings.ContainsAny(want, "\x1b\n") {
		t.Fatalf("sanitizer left controls: %q", want)
	}
	hc := HostCache{Host: "lab", State: "ok", Snapshots: []Snapshot{{
		Host: "lab", Key: "k", RepoPath: hostile, DefaultBranch: hostile,
		Worktrees: []Worktree{{Path: hostile, Branch: hostile, Head: hostile}},
		Drift:     Drift{Tracked: hostile, RemoteHead: hostile},
		Err:       errors.New(hostile),
	}}}
	WriteCache("lab", hc)

	data, err := os.ReadFile(filepath.Join(dir, "lab.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `\u001b`) || strings.Contains(string(data), `\n`) {
		t.Errorf("hostile text reached the file: %s", data)
	}
	check := func(label string, s Snapshot) {
		t.Helper()
		for _, v := range []string{s.RepoPath, s.DefaultBranch, s.Worktrees[0].Path, s.Worktrees[0].Branch, s.Worktrees[0].Head, s.Drift.Tracked, s.Drift.RemoteHead, s.Err.Error()} {
			if v != want {
				t.Errorf("%s: %q, want %q", label, v, want)
			}
		}
	}
	got, ok := ReadCache("lab")
	if !ok {
		t.Fatal("ReadCache: not ok")
	}
	check("write", got.Snapshots[0])

	// A file written by something else is sanitized again on read.
	raw := `{"host":"lab","saved_at":1,"state":"ok\u001b[2J","snapshots":[{"host":"lab","key":"k","repo_path":"/x\u001b[2J","err_text":"a\nb","worktrees":[{"path":"/p","branch":"b\u001b]0;t\u0007r"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "lab.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok = ReadCache("lab")
	if !ok {
		t.Fatal("ReadCache raw: not ok")
	}
	s := got.Snapshots[0]
	if got.State != "ok" || s.RepoPath != "/x" || s.Err == nil || s.Err.Error() != "a b" || s.Worktrees[0].Branch != "br" {
		t.Errorf("read not sanitized: %+v", got)
	}
}

func TestReadAllCachesSkipRules(t *testing.T) {
	dir := useCache(t)
	WriteCache("zeta", sampleCache("zeta"))
	WriteCache("alpha", sampleCache("alpha"))
	WriteCache("a/b", sampleCache("a/b"))

	writeRaw := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	good, err := os.ReadFile(filepath.Join(dir, "alpha.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeRaw(".tmp-123", string(good))
	writeRaw("notes.txt", string(good))
	writeRaw("garbage.json", "{")
	// Name does not match HostFileName(host)+".json" for the host inside.
	writeRaw("wrongname.json", string(good))

	got := ReadAllCaches()
	var hosts []string
	for _, c := range got {
		hosts = append(hosts, c.Host)
	}
	if want := []string{"a/b", "alpha", "zeta"}; !reflect.DeepEqual(hosts, want) {
		t.Errorf("hosts = %v, want %v", hosts, want)
	}
	if len(got) < 2 || len(got[1].Snapshots) < 2 {
		t.Fatalf("got %d caches, want rows to inspect", len(got))
	}
	if got[1].Snapshots[1].Err == nil {
		t.Error("ReadAllCaches did not rebuild Err")
	}
}

func TestCacheNoCacheDirNoop(t *testing.T) {
	// TestMain's XDG_CACHE_HOME is a regular file: nothing can be created.
	WriteCache("lab", sampleCache("lab"))
	if _, ok := ReadCache("lab"); ok {
		t.Error("read from an uncreatable cache dir")
	}
	if got := ReadAllCaches(); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
}
