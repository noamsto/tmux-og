package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestParseURIList(t *testing.T) {
	cases := []struct {
		name        string
		in          string
		want        []string
		wantSkipped int
	}{
		{"empty", "", nil, 0},
		{"crlf", "file:///a/one.png\r\nfile:///a/two.jpg\r\n", []string{"/a/one.png", "/a/two.jpg"}, 0},
		{"lf", "file:///a/one.png\nfile:///a/two.gif\n", []string{"/a/one.png", "/a/two.gif"}, 0},
		{"comments", "# copied by files\nfile:///a/one.png\n", []string{"/a/one.png"}, 0},
		{"localhost", "file://localhost/a/one.png\n", []string{"/a/one.png"}, 0},
		{"percent-decoded", "file:///a/my%20pic%C3%A9.png\n", []string{"/a/my picé.png"}, 0},
		{"order preserved", "file:///c.png\nfile:///a.webp\nfile:///b.jpeg\n", []string{"/c.png", "/a.webp", "/b.jpeg"}, 0},
		{"uppercase ext", "file:///a/SHOT.PNG\n", []string{"/a/SHOT.PNG"}, 0},
		{"bmp and heic skipped", "file:///a.bmp\nfile:///b.heic\nfile:///c.png\n", []string{"/c.png"}, 2},
		{"non-image file skipped", "file:///a/doc.pdf\nfile:///a/one.png\n", []string{"/a/one.png"}, 1},
		{"link is not a file entry", "https://example.com/a.png\n", nil, 0},
		{"foreign host skipped", "file://other/a.png\n", nil, 1},
		{"link beside files not counted", "https://example.com/\nfile:///a.png\nfile:///b.txt\n", []string{"/a.png"}, 1},
		{"no extension", "file:///a/README\n", nil, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, skipped := parseURIList(c.in)
			if !reflect.DeepEqual(got, c.want) || skipped != c.wantSkipped {
				t.Errorf("parseURIList(%q) = %q, %d; want %q, %d", c.in, got, skipped, c.want, c.wantSkipped)
			}
		})
	}
}

func TestParseOsascriptFileList(t *testing.T) {
	cases := []struct {
		name        string
		in          string
		want        []string
		wantSkipped int
	}{
		{"empty", "", nil, 0},
		{"images in order", "/Users/n/b.png\n/Users/n/a.jpg\n", []string{"/Users/n/b.png", "/Users/n/a.jpg"}, 0},
		{"blank lines dropped", "\n/Users/n/a.png\n\n\n", []string{"/Users/n/a.png"}, 0},
		{"non-image counted", "/Users/n/a.pdf\n/Users/n/b.png\n/Users/n/c.txt\n", []string{"/Users/n/b.png"}, 2},
		{"uppercase ext", "/Users/n/IMG_1.PNG\n", []string{"/Users/n/IMG_1.PNG"}, 0},
		{"heic and bmp counted", "/Users/n/a.heic\n/Users/n/b.bmp\n", nil, 2},
		{"crlf", "/Users/n/a.png\r\n", []string{"/Users/n/a.png"}, 0},
		{"spaces kept", "/Users/n/My Pics/a b.png\n", []string{"/Users/n/My Pics/a b.png"}, 0},
		{"relative path counted", "a.png\n", nil, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, skipped := parseFileList(c.in)
			if !reflect.DeepEqual(got, c.want) || skipped != c.wantSkipped {
				t.Errorf("parseFileList(%q) = %q, %d; want %q, %d", c.in, got, skipped, c.want, c.wantSkipped)
			}
		})
	}
}

var (
	testPNG  = append([]byte("\x89PNG\r\n\x1a\n"), "png-body"...)
	testJPEG = append([]byte("\xff\xd8\xff\xe0"), "jpeg-body"...)
	testBMP  = append([]byte("BM"), make([]byte, 32)...)
)

func TestFileImageExtract(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	big := write("big.png", testPNG)
	if err := os.Truncate(big, pasteMaxBytes+1); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(dir, "dangling.png")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(dir, "dir.png")
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Run("png read", func(t *testing.T) {
		data, ext, err := fileImage(write("a.png", testPNG)).extract()
		if err != nil || ext != "png" || !bytes.Equal(data, testPNG) {
			t.Fatalf("extract = %q, %q, %v", data, ext, err)
		}
	})
	t.Run("uppercase extension still sniffs png", func(t *testing.T) {
		_, ext, err := fileImage(write("SHOT.PNG", testPNG)).extract()
		if err != nil || ext != "png" {
			t.Fatalf("ext = %q, err = %v", ext, err)
		}
	})
	t.Run("sniffed type beats the extension", func(t *testing.T) {
		data, ext, err := fileImage(write("x.png", testJPEG)).extract()
		if err != nil || ext != "jpg" || !bytes.Equal(data, testJPEG) {
			t.Fatalf("extract = %q, %q, %v; want the jpeg bytes with ext jpg", data, ext, err)
		}
	})
	t.Run("static hint is empty", func(t *testing.T) {
		if got := fileImage(write("h.png", testPNG)).ext; got != "" {
			t.Errorf("ext hint = %q, want none", got)
		}
	})
	for name, path := range map[string]string{
		"bmp bytes":       write("b.png", testBMP),
		"directory":       subdir,
		"dangling link":   dangling,
		"text bytes":      write("t.png", []byte("not an image at all")),
		"over the cap":    big,
		"missing":         filepath.Join(dir, "missing.png"),
		"empty file":      write("e.png", nil),
		"gate by sniffed": write("c.gif", testBMP),
	} {
		t.Run("errors: "+name, func(t *testing.T) {
			if data, _, err := fileImage(path).extract(); err == nil {
				t.Fatalf("extract succeeded with %d bytes", len(data))
			}
		})
	}
	t.Run("oversize names the cap", func(t *testing.T) {
		_, _, err := fileImage(big).extract()
		if err == nil || !strings.Contains(err.Error(), "MiB") {
			t.Fatalf("err = %v, want it to name the cap", err)
		}
	})
}

// catBin is resolved at init: PATH is the stub dir alone while a probe runs.
var catBin, _ = exec.LookPath("cat")

// argvRule is one case of an argv-dispatching clipboard stub: the first rule
// whose glob matches the joined argv answers with body, or fails when fail is
// set.
type argvRule struct {
	glob string
	body string
	fail bool
}

// writeArgvStub installs a clipboard tool that answers by argv and logs every
// call's argv, one line each, to the returned path. Bodies live in files, so
// «» and newlines need no shell quoting.
func writeArgvStub(t *testing.T, dir, name string, rules []argvRule) (logPath string) {
	t.Helper()
	logPath = filepath.Join(dir, name+".log")
	cat := catBin
	var sb strings.Builder
	fmt.Fprintf(&sb, "#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\ncase \"$*\" in\n", logPath)
	for i, r := range rules {
		if r.fail {
			fmt.Fprintf(&sb, "%s) echo boom >&2; exit 1;;\n", strings.ReplaceAll(r.glob, " ", `\ `))
			continue
		}
		bodyPath := filepath.Join(dir, fmt.Sprintf("%s.body%d", name, i))
		if err := os.WriteFile(bodyPath, []byte(r.body), 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sb, "%s) %q %q;;\n", strings.ReplaceAll(r.glob, " ", `\ `), cat, bodyPath)
	}
	sb.WriteString("esac\n")
	if err := os.WriteFile(filepath.Join(dir, name), []byte(sb.String()), 0o755); err != nil { //nolint:gosec // test stub must be executable
		t.Fatal(err)
	}
	return logPath
}

func argvCalls(t *testing.T, logPath string) []string {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestProbeClipboardFiles(t *testing.T) {
	probe := func(t *testing.T, stubs map[string][]argvRule) (clipboardProbe, bool, map[string]string, error) {
		t.Helper()
		dir := t.TempDir()
		logs := map[string]string{}
		for name, rules := range stubs {
			logs[name] = writeArgvStub(t, dir, name, rules)
		}
		t.Setenv("PATH", dir)
		p, ok, err := probeClipboardImage()
		return p, ok, logs, err
	}
	xclip := func(targets, uriList string) map[string][]argvRule {
		return map[string][]argvRule{"xclip": {
			{glob: "*TARGETS*", body: targets},
			{glob: "*text/uri-list*", body: uriList},
		}}
	}
	osa := func(listing string, rest ...argvRule) map[string][]argvRule {
		return map[string][]argvRule{"osascript": append([]argvRule{{glob: "*clipboard info", body: listing}}, rest...)}
	}

	t.Run("uri-list only yields every image", func(t *testing.T) {
		p, ok, _, err := probe(t, xclip("text/plain\ntext/uri-list\n",
			"# files\r\nfile:///a/one.png\r\nfile:///a/two.jpg\r\nfile:///a/notes.txt\r\n"))
		if !ok || err != nil || len(p.items) != 2 || p.skipped != 1 {
			t.Fatalf("ok=%v err=%v items=%d skipped=%d, want 2 items and 1 skipped", ok, err, len(p.items), p.skipped)
		}
		if p.items[0].ext != "" || p.expand != nil {
			t.Errorf("file items carry no static hint and no expand: %+v", p)
		}
	})
	t.Run("image MIME beats the uri-list", func(t *testing.T) {
		p, ok, logs, err := probe(t, xclip("text/uri-list\nimage/png\n", "file:///a/one.png\nfile:///a/two.png\n"))
		if !ok || err != nil || len(p.items) != 1 || p.items[0].ext != "png" {
			t.Fatalf("ok=%v err=%v items=%d", ok, err, len(p.items))
		}
		for _, c := range argvCalls(t, logs["xclip"]) {
			if strings.Contains(c, "-t text/uri-list") {
				t.Errorf("the uri-list was read although a MIME target won: %q", c)
			}
		}
	})
	t.Run("uri-list with no image file", func(t *testing.T) {
		_, ok, _, err := probe(t, xclip("text/uri-list\n", "file:///a/doc.pdf\nfile:///a/b.txt\n"))
		if ok || err == nil || err.Error() != "no image among 2 copied file(s)" {
			t.Fatalf("ok=%v err=%v", ok, err)
		}
	})
	t.Run("a copied link is text", func(t *testing.T) {
		_, ok, _, err := probe(t, xclip("text/uri-list\n", "https://example.com/a.png\n"))
		if ok || err != nil {
			t.Fatalf("ok=%v err=%v, want a silent forward", ok, err)
		}
	})
	t.Run("uri-list read failure forwards with a notice", func(t *testing.T) {
		_, ok, _, err := probe(t, map[string][]argvRule{"xclip": {
			{glob: "*TARGETS*", body: "text/uri-list\n"},
			{glob: "*text/uri-list*", fail: true},
		}})
		if ok || err == nil || !strings.HasPrefix(err.Error(), "copied file list unreadable: ") {
			t.Fatalf("ok=%v err=%v, want the unreadable-list notice", ok, err)
		}
	})
	t.Run("empty uri-list stays a silent text forward", func(t *testing.T) {
		_, ok, _, err := probe(t, xclip("text/uri-list\n", ""))
		if ok || err != nil {
			t.Fatalf("ok=%v err=%v", ok, err)
		}
	})
	t.Run("unsupported image target outranks a file-less uri-list verdict", func(t *testing.T) {
		_, ok, _, err := probe(t, xclip("text/uri-list\nimage/tiff\n", "file:///a/doc.pdf\n"))
		if ok || err == nil || !strings.Contains(err.Error(), "image/tiff") {
			t.Fatalf("ok=%v err=%v, want the unsupported-type error", ok, err)
		}
	})

	t.Run("osascript files become items", func(t *testing.T) {
		p, ok, _, err := probe(t, osa("«class furl», 10, «class PNGf», 5",
			argvRule{glob: "*NSURL*", body: "/x/a.png\n/x/b.JPG\n/x/c.pdf\n"}))
		if !ok || err != nil || len(p.items) != 2 || p.skipped != 1 || p.expand != nil {
			t.Fatalf("ok=%v err=%v items=%d skipped=%d expand=%v", ok, err, len(p.items), p.skipped, p.expand != nil)
		}
	})
	t.Run("osascript files without an image never fall through to the icon", func(t *testing.T) {
		p, ok, _, err := probe(t, osa("«class furl», 10, TIFF picture, 9000",
			argvRule{glob: "*NSURL*", body: "/x/a.pdf\n"}))
		if ok || err == nil || err.Error() != "no image among 1 copied file(s)" || len(p.items) != 0 {
			t.Fatalf("ok=%v err=%v items=%d", ok, err, len(p.items))
		}
	})
	t.Run("osascript file script failure never falls to the image class", func(t *testing.T) {
		p, ok, _, err := probe(t, osa("«class furl», 10, «class PNGf», 5",
			argvRule{glob: "*NSURL*", fail: true}))
		if ok || err == nil || !strings.HasPrefix(err.Error(), "copied file list unreadable: ") || len(p.items) != 0 {
			t.Fatalf("ok=%v err=%v items=%d", ok, err, len(p.items))
		}
	})
	t.Run("osascript empty file list is an error", func(t *testing.T) {
		p, ok, _, err := probe(t, osa("«class furl», 10, «class PNGf», 5",
			argvRule{glob: "*NSURL*", body: ""}))
		if ok || err == nil || err.Error() != "copied file list is empty" || len(p.items) != 0 {
			t.Fatalf("ok=%v err=%v items=%d", ok, err, len(p.items))
		}
	})

	t.Run("lone screenshot and text each fork osascript once", func(t *testing.T) {
		for name, listing := range map[string]string{"screenshot": "«class PNGf», 5", "text": "«class utf8», 5"} {
			_, _, logs, _ := probe(t, osa(listing))
			if got := argvCalls(t, logs["osascript"]); len(got) != 1 {
				t.Errorf("%s: osascript calls = %q, want exactly the listing", name, got)
			}
		}
	})
	t.Run("several pasteboard items expand lazily", func(t *testing.T) {
		p, ok, logs, err := probe(t, osa("«class PNGf», 5, TIFF picture, 9",
			argvRule{glob: "*count", body: "2\n"},
			argvRule{glob: "*0", body: base64.StdEncoding.EncodeToString(testPNG)},
			argvRule{glob: "*1", body: base64.StdEncoding.EncodeToString(testJPEG)}))
		if !ok || err != nil || len(p.items) != 1 || p.expand == nil {
			t.Fatalf("ok=%v err=%v items=%d expand=%v", ok, err, len(p.items), p.expand != nil)
		}
		if got := argvCalls(t, logs["osascript"]); len(got) != 1 {
			t.Fatalf("the probe forked osascript %d times, want 1: %q", len(got), got)
		}
		items, err := p.expand()
		if err != nil || len(items) != 2 {
			t.Fatalf("expand = %d items, %v; want 2", len(items), err)
		}
		for i, want := range [][]byte{testPNG, testJPEG} {
			data, ext, err := items[i].extract()
			if err != nil || ext != "png" || !bytes.Equal(data, want) {
				t.Errorf("item %d = %q, %q, %v", i, data, ext, err)
			}
		}
	})
	t.Run("expand with one item or a failing script yields fewer than two", func(t *testing.T) {
		p, _, _, _ := probe(t, osa("«class PNGf», 5", argvRule{glob: "*count", body: "1\n"}))
		if p.expand == nil {
			t.Fatal("no expand")
		}
		if items, err := p.expand(); err != nil || len(items) != 1 {
			t.Errorf("count 1: items=%d err=%v", len(items), err)
		}
		p, _, _, _ = probe(t, osa("«class PNGf», 5", argvRule{glob: "*count", fail: true}))
		if p.expand == nil {
			t.Fatal("no expand")
		}
		if items, err := p.expand(); err == nil || len(items) >= 2 {
			t.Errorf("failing script: items=%d err=%v, want an error", len(items), err)
		}
	})
	t.Run("an oversize item is refused", func(t *testing.T) {
		p, _, _, _ := probe(t, osa("«class PNGf», 5",
			argvRule{glob: "*count", body: "2\n"},
			argvRule{glob: "*0", body: strings.Repeat("A", osascriptItemReadLimit)}))
		if p.expand == nil {
			t.Fatal("no expand")
		}
		items, err := p.expand()
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := items[0].extract(); err == nil || !strings.Contains(err.Error(), "MiB") {
			t.Fatalf("err = %v, want the cap error", err)
		}
	})
}

// multiRig is a progress fixture whose uploads are recorded and gated on
// release, whose paths are distinct per call, and whose probe offers len(bodies)
// images. An upload fails when its payload is in failData.
type multiRig struct {
	*pasteFixture
	log     *statusLog
	release chan struct{}

	mu       sync.Mutex
	uploaded []string // payloads, in upload order
	paths    []string // paths handed out by newPath, in order
	failData map[string]bool
}

func newMultiRig(t *testing.T, probes ...clipboardProbe) *multiRig {
	t.Helper()
	f, log, release := progressFixture(func(context.Context, <-chan struct{}) error { return nil })
	r := &multiRig{pasteFixture: f, log: log, release: release, failData: map[string]bool{}}
	f.notified = make(chan string, 64)
	f.sent = make(chan string, 64)
	f.h.newPath = func(ext string) string {
		r.mu.Lock()
		defer r.mu.Unlock()
		p := fmt.Sprintf("/tmp/og-paste-%032d/img.%s", len(r.paths)+1, ext)
		r.paths = append(r.paths, p)
		return p
	}
	f.h.upload = func(ctx context.Context, _ string, data []byte) error {
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.uploaded = append(r.uploaded, string(data))
		if r.failData[string(data)] {
			return errors.New("boom")
		}
		return nil
	}
	n := 0
	f.h.probeClipboard = func() (clipboardProbe, bool, error) {
		p := probes[min(n, len(probes)-1)]
		n++
		return p, true, nil
	}
	return r
}

// pngProbe offers one static-png image per data string.
func pngProbe(bodies ...string) clipboardProbe {
	var p clipboardProbe
	for _, d := range bodies {
		p.items = append(p.items, clipboardImage{ext: "png", extract: func() ([]byte, string, error) { return []byte(d), "png", nil }})
	}
	return p
}

// finalMsg returns the first status message that is not a spinner frame.
func (r *multiRig) finalMsg(t *testing.T) statusCall {
	t.Helper()
	return awaitStatus(t, r.log, func(c statusCall) bool { return !strings.Contains(c.msg, " · ") })
}

// run plays the pump through one paste: swallow the ctrl+v, settle the ready,
// let the uploads go, settle the final.
func (r *multiRig) run(t *testing.T) {
	t.Helper()
	if got := r.h.handle("%1", []byte("\x16")); len(got) != 0 {
		t.Fatalf("ctrl+v not swallowed: %q", got)
	}
	r.awaitReady(t)
	close(r.release)
	r.finishPaste(t)
}

func insertOf(paths ...string) string {
	var sb strings.Builder
	for _, p := range paths {
		sb.WriteString(p + " ")
	}
	return sb.String()
}

func TestMultiPasteOrder(t *testing.T) {
	r := newMultiRig(t, pngProbe("img1", "img2", "img3"))
	r.run(t)
	if want := []string{"img1", "img2", "img3"}; !reflect.DeepEqual(r.uploaded, want) {
		t.Errorf("uploaded %q, want %q", r.uploaded, want)
	}
	want := []string{sendKeysCmd(insertOf(r.paths...))}
	if got := r.sentLog(); len(r.paths) != 3 || !reflect.DeepEqual(got, want) {
		t.Errorf("sent %q for paths %q, want one send of all three in order", got, r.paths)
	}
	if c := r.finalMsg(t); c.msg != "tmux-og: 3 images pasted" || c.ttl != pasteDoneTTL {
		t.Errorf("final = %+v", c)
	}
}

func TestMultiPastePartialFailure(t *testing.T) {
	t.Run("insert is rewritten without the failed image", func(t *testing.T) {
		r := newMultiRig(t, pngProbe("img1", "img2", "img3"))
		r.failData["img2"] = true
		r.run(t)
		all := insertOf(r.paths...)
		want := []string{
			sendKeysCmd(all),
			sendKeysCmd(strings.Repeat("\x7f", len(all))),
			sendKeysCmd(insertOf(r.paths[0], r.paths[2])),
		}
		if got := r.sentLog(); !reflect.DeepEqual(got, want) {
			t.Errorf("sent %q, want insert, erase, reinsert of 1 and 3", got)
		}
		msg := r.finalMsg(t).msg
		for _, frag := range []string{"2 of 3 images pasted", "image 2 upload failed", "boom"} {
			if !strings.Contains(msg, frag) {
				t.Errorf("message %q lacks %q", msg, frag)
			}
		}
	})
	t.Run("typed text since the insert keeps it in place", func(t *testing.T) {
		r := newMultiRig(t, pngProbe("img1", "img2", "img3"))
		r.failData["img2"] = true
		r.h.handle("%1", []byte("\x16"))
		r.awaitReady(t)
		r.deliver([]byte("x"))
		close(r.release)
		r.finishPaste(t)
		want := []string{sendKeysCmd(insertOf(r.paths...)), sendKeysCmd("x")}
		if got := r.sentLog(); !reflect.DeepEqual(got, want) {
			t.Errorf("sent %q, want the insert left alone after typing", got)
		}
		if msg := r.finalMsg(t).msg; !strings.HasSuffix(msg, "(failed paths left in the prompt)") {
			t.Errorf("message %q", msg)
		}
	})
	t.Run("every image failing erases the whole insert", func(t *testing.T) {
		r := newMultiRig(t, pngProbe("img1", "img2"))
		r.failData["img1"], r.failData["img2"] = true, true
		r.run(t)
		all := insertOf(r.paths...)
		want := []string{sendKeysCmd(all), sendKeysCmd(strings.Repeat("\x7f", len(all)))}
		if got := r.sentLog(); !reflect.DeepEqual(got, want) {
			t.Errorf("sent %q, want insert then erase", got)
		}
	})
	t.Run("a refused erase leaves the insert and says so", func(t *testing.T) {
		r := newMultiRig(t, pngProbe("img1", "img2", "img3"))
		r.failData["img2"] = true
		r.refuseAt = 1
		r.run(t)
		msg := r.finalMsg(t).msg
		if !strings.HasPrefix(msg, pasteDroppedMsg+"; ") || !strings.Contains(msg, "image 2 upload failed") || !strings.HasSuffix(msg, " (paths left in the prompt)") {
			t.Errorf("message %q", msg)
		}
	})
	t.Run("a refused reinsert names the failures", func(t *testing.T) {
		r := newMultiRig(t, pngProbe("img1", "img2", "img3"))
		r.failData["img2"] = true
		r.refuseAt = 2
		r.run(t)
		msg := r.finalMsg(t).msg
		if !strings.HasPrefix(msg, pasteDroppedMsg+"; ") || !strings.Contains(msg, "image 2 upload failed") || !strings.HasSuffix(msg, " (prompt cleared; paste again)") || strings.Contains(msg, "left in the prompt") {
			t.Errorf("message %q", msg)
		}
	})
}

func TestFileImageFIFOIsRefusedPromptly(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "x.png")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := fileImage(fifo).extract()
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(clipTimeout / 2):
		t.Fatal("extract hung on a FIFO")
	}
}

func TestMultiPasteReadFailureKeepsTheRest(t *testing.T) {
	p := pngProbe("img1", "img2", "img3")
	p.items[1].extract = func() ([]byte, string, error) { return nil, "", errors.New("gone") }
	r := newMultiRig(t, p)
	r.run(t)
	if want := []string{"img1", "img3"}; !reflect.DeepEqual(r.uploaded, want) {
		t.Errorf("uploaded %q, want %q", r.uploaded, want)
	}
	if got, want := r.sentLog(), []string{sendKeysCmd(insertOf(r.paths...))}; !reflect.DeepEqual(got, want) || len(r.paths) != 2 {
		t.Errorf("sent %q for paths %q", got, r.paths)
	}
	msg := r.finalMsg(t).msg
	for _, frag := range []string{"2 of 3 images pasted", "image 2 read failed", "gone"} {
		if !strings.Contains(msg, frag) {
			t.Errorf("message %q lacks %q", msg, frag)
		}
	}
}

func TestMultiPasteCapRefused(t *testing.T) {
	cases := []struct {
		name  string
		probe func() clipboardProbe
		frag  string
	}{
		{"too many images", func() clipboardProbe {
			return pngProbe(slicesRepeat("i", pasteMaxImages+1)...)
		}, "10"},
		{"total bytes", func() clipboardProbe {
			big := strings.Repeat("x", 7<<20)
			return pngProbe(big, big, big, big, big)
		}, "32 MiB"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newMultiRig(t, c.probe())
			if got := r.h.handle("%1", []byte("\x16")); len(got) != 0 {
				t.Fatalf("not swallowed: %q", got)
			}
			msg := r.finalMsg(t).msg
			if !strings.Contains(msg, c.frag) {
				t.Errorf("message %q, want a refusal naming %q", msg, c.frag)
			}
			r.finishPaste(t)
			if got := r.sentLog(); len(got) != 0 {
				t.Errorf("sent %q, want nothing", got)
			}
			if len(r.paths) != 0 {
				t.Errorf("paths picked before the refusal: %q", r.paths)
			}
		})
	}
}

func TestMultiPasteSkippedNotice(t *testing.T) {
	p := pngProbe("img1", "img2")
	p.skipped = 2
	r := newMultiRig(t, p)
	r.run(t)
	c := r.finalMsg(t)
	if c.msg != "tmux-og: 2 images pasted, skipped 2 unsupported file(s)" || c.ttl != pasteFailTTL {
		t.Errorf("final = %+v", c)
	}
}

func TestMultiPasteExpand(t *testing.T) {
	t.Run("two pasteboard items", func(t *testing.T) {
		p := pngProbe("lone")
		p.expand = func() ([]clipboardImage, error) { return pngProbe("img1", "img2").items, nil }
		r := newMultiRig(t, p)
		r.run(t)
		if want := []string{"img1", "img2"}; !reflect.DeepEqual(r.uploaded, want) {
			t.Errorf("uploaded %q, want %q", r.uploaded, want)
		}
		if got, want := r.sentLog(), []string{sendKeysCmd(insertOf(r.paths...))}; !reflect.DeepEqual(got, want) || len(r.paths) != 2 {
			t.Errorf("sent %q for paths %q", got, r.paths)
		}
	})
	for name, expand := range map[string]func() ([]clipboardImage, error){
		"error":    func() ([]clipboardImage, error) { return nil, errors.New("jxa died") },
		"one item": func() ([]clipboardImage, error) { return pngProbe("other").items, nil },
	} {
		t.Run("falls back on "+name, func(t *testing.T) {
			p := pngProbe("lone")
			p.expand = expand
			r := newMultiRig(t, p)
			r.run(t)
			if want := []string{"lone"}; !reflect.DeepEqual(r.uploaded, want) {
				t.Errorf("uploaded %q, want %q", r.uploaded, want)
			}
		})
	}
}

func TestTwoBackToBackMultiPastes(t *testing.T) {
	r := newMultiRig(t, pngProbe("a1", "a2"), pngProbe("b1", "b2"))
	r.h.handle("%1", []byte("\x16"))
	r.awaitReady(t)
	if got := r.h.handle("%1", []byte("\x16")); len(got) != 0 {
		t.Fatalf("second ctrl+v was not held: %q", got)
	}
	close(r.release)
	r.finishPaste(t)
	r.finishPaste(t)
	if want := []string{"a1", "a2", "b1", "b2"}; !reflect.DeepEqual(r.uploaded, want) {
		t.Errorf("uploaded %q, want %q", r.uploaded, want)
	}
	want := []string{sendKeysCmd(insertOf(r.paths[0], r.paths[1])), sendKeysCmd(insertOf(r.paths[2], r.paths[3]))}
	if got := r.sentLog(); len(r.paths) != 4 || !reflect.DeepEqual(got, want) {
		t.Errorf("sent %q for paths %q, want the second paste's insert after the first's", got, r.paths)
	}
}

func TestSingleImageUnchanged(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		reading := make(chan struct{})
		p := pngProbe("png-bytes")
		p.items[0].extract = func() ([]byte, string, error) {
			<-reading
			return []byte("png-bytes"), "png", nil
		}
		r := newMultiRig(t, p)
		r.h.newPath = func(string) string { return f0path }
		r.h.handle("%1", []byte("\x16"))
		awaitStatus(t, r.log, func(c statusCall) bool { return strings.Contains(c.msg, "reading clipboard image ") })
		close(reading)
		r.awaitReady(t)
		awaitStatus(t, r.log, func(c statusCall) bool { return strings.Contains(c.msg, "uploading image (9 B)") })
		close(r.release)
		r.finishPaste(t)
		if got, want := r.sentLog(), []string{sendKeysCmd(f0path + " ")}; !reflect.DeepEqual(got, want) {
			t.Errorf("sent %q, want %q", got, want)
		}
		if c := r.finalMsg(t); c.msg != pasteDoneMsg || c.ttl != pasteDoneTTL {
			t.Errorf("final = %+v", c)
		}
	})
	t.Run("upload failure", func(t *testing.T) {
		r := newMultiRig(t, pngProbe("png-bytes"))
		r.h.newPath = func(string) string { return f0path }
		r.failData["png-bytes"] = true
		r.run(t)
		want := []string{sendKeysCmd(f0path + " "), sendKeysCmd(strings.Repeat("\x7f", len(f0path)+1))}
		if got := r.sentLog(); !reflect.DeepEqual(got, want) {
			t.Errorf("sent %q, want insert then erase", got)
		}
		if msg := r.finalMsg(t).msg; msg != "tmux-og: image upload to remote failed: boom" {
			t.Errorf("message %q", msg)
		}
	})
	t.Run("failure after typing leaves the path", func(t *testing.T) {
		r := newMultiRig(t, pngProbe("png-bytes"))
		r.h.newPath = func(string) string { return f0path }
		r.failData["png-bytes"] = true
		r.h.handle("%1", []byte("\x16"))
		r.awaitReady(t)
		r.deliver([]byte("x"))
		close(r.release)
		r.finishPaste(t)
		if got, want := r.sentLog(), []string{sendKeysCmd(f0path + " "), sendKeysCmd("x")}; !reflect.DeepEqual(got, want) {
			t.Errorf("sent %q, want %q", got, want)
		}
		if msg := r.finalMsg(t).msg; msg != "tmux-og: image upload to remote failed: boom (path left in the prompt)" {
			t.Errorf("message %q", msg)
		}
	})
}

func slicesRepeat(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}
