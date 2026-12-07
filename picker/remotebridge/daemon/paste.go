package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/noamsto/tmux-og/controlmode"
	"github.com/noamsto/tmux-og/picker/agentdetect/manifest"
)

// Clipboard image paste (#361). A local ctrl+v reaches an agent as the single
// byte 0x16; the agent then reads the system clipboard ITSELF. In a mirror
// pane that read happens on the remote, where the local image does not exist
// — so the daemon (the only component that is both local and holding the ssh
// ControlMaster) intercepts the byte here: read the local clipboard image,
// pick a fresh remote path, send-keys it into the pane, and ship the image to
// it over the bridge's own socket. Claude Code resolves an existing image path
// in the prompt into an attachment at submit (verified live, see the design
// spec), so the agent receives the image exactly as if the paste had been
// local; whatever could submit the prompt waits until the upload returns.
//
// The TARGETS probe (which decides forward-vs-swallow) is synchronous on
// pumpInput's goroutine; extracting the bytes and uploading them run async so
// a slow link or a wedged clipboard owner never freezes the pane's input, and
// every send to the pane — the path included — stays on the pump goroutine.

const (
	// pasteMaxBytes mirrors the graphics fetcher's gfx-max-bytes default.
	pasteMaxBytes = 8 << 20
	// pasteMaxImages and pasteMaxTotalBytes cap one ctrl+v: past either, the
	// whole paste is refused before any path is typed.
	pasteMaxImages     = 10
	pasteMaxTotalBytes = 32 << 20
	// pasteTimeout bounds the whole upload. It is async, so it can be more
	// generous than the graphics fetcher's 2s without freezing anything, but
	// it stays bounded so a hung socket leaks no goroutine.
	pasteTimeout = 5 * time.Second
	// clipTimeout bounds one clipboard probe/extract: xclip asks the X
	// selection's owner for the data, and a wedged owner would otherwise
	// block the input pump's goroutine. It also bounds the @bridge_proc gate
	// lookup (bridgeProc), the other unbounded fork on that same goroutine.
	clipTimeout = 2 * time.Second
)

// pasteModes are the delivery modes the daemon implements; an agent manifest's
// image_paste must name one of them (TestManifestPasteModesImplemented).
//
//   - "path": the remote path plus a trailing space typed into the prompt. The
//     agent resolves it itself: Claude Code into an attachment at submit, pi,
//     agy and cursor-agent by reading the file with their read tool (all
//     measured live; docs/agents/bridge-graphics-paste.md).
const pasteModePath = "path"

var pasteModes = map[string]bool{pasteModePath: true}

// pasteManifests loads the agent manifests once; a load failure leaves the
// set empty, so ctrl+v forwards untouched everywhere.
var pasteManifests = sync.OnceValue(func() []manifest.Manifest {
	ms, _ := manifest.Load()
	return ms
})

// pasteGate resolves the remote pane's @bridge_proc against the agent
// manifests. agent is the detected agent's manifest id, empty for a non-agent (its byte gets
// forwarded, preserving readline quoted-insert); mode is its image_paste
// delivery, empty when the agent cannot take an image or names a mode the
// daemon does not implement.
//
// A wrapper script that keeps bash foreground and runs the agent as a child
// reports bash here; the daemon's shipper resolves such a pane's @bridge_proc
// to the agent it finds in the remote process tree (#956), so this matches the
// resolved agent, not the raw foreground command.
//
// This is a usability heuristic, not a security boundary: @bridge_proc is
// daemon-sanitized but remote-derived, like every other @bridge_* field, and
// trusted the same way. A hostile remote that stamped @bridge_proc=claude on
// a pane it doesn't actually run claude in would need code execution in the
// foreground of the specific pane the user is already mirroring to exfiltrate
// anything — a stronger foothold than the exfil buys.
func pasteGate(proc string) (agent, mode string) {
	m, ok := manifest.ForCommand(pasteManifests(), proc)
	if !ok {
		return "", ""
	}
	if !pasteModes[m.ImagePaste] {
		return m.ID, ""
	}
	return m.ID, m.ImagePaste
}

// pasteInsert is what goes into the prompt for an image stored at path. The
// trailing space keeps whatever the user types next from merging into the path
// token, which would silently stop the agent recognising it.
func pasteInsert(mode, path string) []byte {
	return append([]byte(path), ' ')
}

// pasteInsertAll is the insert for several images: each path's insert in turn,
// in clipboard order.
func pasteInsertAll(mode string, paths []string) []byte {
	var ins []byte
	for _, p := range paths {
		ins = append(ins, pasteInsert(mode, p)...)
	}
	return ins
}

// pastePathRe validates the remote path newPastePath picks before it is sent
// into the pane or handed to the upload, whose remote store script checks it
// again. The directory name is fresh crypto/rand output rather than a fixed
// shared path, and the store script creates it with mkdir, which fails on an
// existing one, so nothing can be pre-created ahead of a paste.
var pastePathRe = regexp.MustCompile(`^/tmp/og-paste-[A-Za-z0-9]+/img\.(png|jpe?g|gif|webp)$`)

// pasteExtRe gates the extension before it becomes part of the remote path.
var pasteExtRe = regexp.MustCompile(`^(png|jpe?g|gif|webp)$`)

// newPastePath picks the remote path one paste is stored at:
// /tmp/og-paste-<32 hex chars>/img.<ext>. Choosing it locally is what lets
// the path go into the prompt before the upload returns.
func newPastePath(ext string) string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	return "/tmp/og-paste-" + hex.EncodeToString(b[:]) + "/img." + ext
}

// pasteDroppedMsg reports a send to the pane the bridge refused.
const pasteDroppedMsg = "tmux-og: input to the mirror pane was dropped (bridge reconnecting?)"

// bracketedPasteBegin/End are package-level so splitPasteDrops's per-byte
// scan indexes them without allocating.
var (
	bracketedPasteBegin = []byte("\x1b[200~")
	bracketedPasteEnd   = []byte("\x1b[201~")
)

// pasteImageTypeRe gates a clipboard target before it is quoted in a notify:
// the TARGETS listing is whatever the selection owner offers.
var pasteImageTypeRe = regexp.MustCompile(`^image/[A-Za-z0-9.+-]+$`)

// pasteForwardedMsg prefixes every notify for a ctrl+v that reached the
// remote pane untouched although the pane might be an agent.
const pasteForwardedMsg = "tmux-og: ctrl+v forwarded to the remote: "

// clipboardImage is one image on offer. ext is the static type hint a
// clipboard tool gave (empty for a file item, whose type is sniffed from its
// bytes); the ext extract returns is the one the remote path carries.
type clipboardImage struct {
	ext     string
	extract func() (data []byte, ext string, err error)
}

// clipboardProbe is the result of listing the local clipboard's TARGETS: the
// images on offer and how to fetch each. Built synchronously — TARGETS decides
// forward-vs-swallow, so it has to run on the input pump — but extract is
// called only from the async paste goroutine, so a slow read never blocks it.
type clipboardProbe struct {
	items []clipboardImage
	// skipped counts the non-image entries of a copied file list.
	skipped int
	// expand, when set, lists every image of a multi-item pasteboard. It forks,
	// so only the paste goroutine calls it; an error or fewer than two items
	// leaves items as the paste.
	expand func() ([]clipboardImage, error)
}

// pasteHandler intercepts ctrl+v on agent panes. Every side effect is an
// injected field so tests never touch ssh, tmux, or a clipboard. One handler
// is built per pumpInput (see paster), so its fields are effectively
// per-pane state.
type pasteHandler struct {
	// upload stores data at the remote path and returns once it is there or
	// failed to be.
	upload func(ctx context.Context, path string, data []byte) error
	// newPath picks the remote path for an image of type ext.
	newPath func(ext string) string
	// probeClipboard lists the local clipboard's TARGETS and returns how to
	// extract the best image on offer. ok=false with a nil err means a listing
	// succeeded and offered no image (text), so the byte is forwarded silently;
	// a non-nil err means the probe could not tell, or the image is unusable,
	// and the byte is forwarded with a notify.
	probeClipboard func() (probe clipboardProbe, ok bool, err error)
	// procFor reports the remote pane's resolved command (@bridge_proc: the
	// foreground command, or the agent found in the pane's process tree when the
	// foreground is not itself an agent — #956); an error means the lookup could
	// not say, which is not the same as "not an agent".
	procFor func(remotePane string) (string, error)
	// notify shows a message on the mirror session's client.
	notify func(msg string)
	// sendCtl injects a command and reports whether it was written, so a
	// dropped injection (e.g. mid-reconnect) is a visible failure rather than
	// a silently discarded ssh keystroke.
	sendCtl func(cmds ...string) bool
	// clientFor names the local client that pasted (the mirror session's most
	// recently active one), or "" when none is attached. status shows msg on
	// it for ttl. Either nil leaves a paste without progress, and every message
	// falls back to notify.
	clientFor func() string
	status    func(client, msg string, ttl time.Duration) error
	// tick is the progress refresh period; zero means pasteTick.
	tick time.Duration

	// phase is where the in-flight paste stands. Only the pump goroutine
	// touches it, the fields down to holdAll and the scan state below; the
	// paste goroutine hands its results back through done.
	phase pastePhase
	// paths are the in-flight paste's remote paths, from its ready result.
	paths []string
	// mode is the in-flight paste's delivery mode, from the gate; insertLen is
	// the byte length of what settle typed, so a failure erases exactly that.
	mode      string
	insertLen int
	// inserted: the paths and their spaces went into the prompt whole.
	inserted bool
	// passed: a frame passed through to the pane after the paths went in, so
	// erasing insertLen bytes could eat the user's own edit.
	passed bool
	// insertRefused: the bridge refused the path send.
	insertRefused bool
	// held is one entry per input frame, so a replayed lone Escape stays a lone
	// Escape instead of fusing with the text after it into an Alt chord.
	held [][]byte
	// firstDrop is the index in splitPasteDrops's kept of its first dropped
	// ctrl+v: bytes before it were typed before the gesture and are never held.
	firstDrop int
	// holdAll holds every byte, not only the submitting suffix, for a paste
	// whose triggering frame ended inside a bracketed paste or a partial marker.
	holdAll bool
	// done carries the paste goroutine's results — a ready, then a final — to
	// the pump goroutine, which owns every send to this pane so input and the
	// path keep one order. It buffers both, so the paste goroutine never
	// waits on the pump.
	done chan pasteResult
	// inPaste is the bracketed-paste scan state, carried across frames: a
	// paste spanning more than one 4096-byte pty read must not lose track of
	// being inside ESC[200~...ESC[201~ at the frame boundary.
	inPaste bool
	// matched is how many bytes of the awaited marker (the end marker while
	// inPaste, else the begin marker) ended the previous payload. A marker can
	// itself straddle two payloads: pumpInput flushes an incomplete escape
	// carry on its own once escCarryGrace passes.
	matched int
}

// paster builds the handler for one pumpInput, or nil when the Config cannot
// ship files (tests, --test-local): a nil handler forwards input verbatim.
func (c Config) paster() *pasteHandler {
	// A routing Config's hooks run through routeWhile, which is main-goroutine
	// only; the handler below is used from its own goroutine, so it needs the
	// original, unwrapped hooks (#808).
	if c.plain != nil {
		c = *c.plain
	}
	if c.PasteUpload == nil {
		return nil
	}
	return &pasteHandler{
		done:           make(chan pasteResult, 2),
		upload:         c.PasteUpload,
		newPath:        newPastePath,
		probeClipboard: probeClipboardImage,
		procFor:        func(remotePane string) (string, error) { return bridgeProc(c, remotePane) },
		notify:         func(msg string) { notifyLocal(c, msg) },
		sendCtl:        c.SendCtl,
		clientFor:      func() string { return activeClient(c) },
		status:         func(client, msg string, ttl time.Duration) error { return showOnClient(c, client, msg, ttl) },
	}
}

// pastePhase is where an in-flight paste stands, as the pump goroutine sees it.
type pastePhase uint8

const (
	// pasteIdle: no paste in flight; input is only scanned for ctrl+v.
	pasteIdle pastePhase = iota
	// pasteReading: the bytes are being extracted and the path is not in the
	// prompt yet, so only plain text passes (splitFree): anything that could
	// move the cursor would move the point the path goes in at.
	pasteReading
	// pasteUploading: the path is in the prompt and the upload runs, so only
	// what could submit it, or is not classified as safe, waits (submitHold).
	pasteUploading
)

// pumping reports whether a paste is in flight.
func (h *pasteHandler) pumping() bool { return h.phase != pasteIdle }

// handle returns the bytes to forward to the remote pane. A 0x16 outside a
// bracketed paste on an agent pane with an image on the clipboard is
// swallowed and starts the paste on its own goroutine. Typing is not held
// back wholesale while it runs: until the path is in the prompt plain text is
// forwarded at once (it lands before the path), and once it is, cursor and
// edit keys pass too (they act on a buffer that already holds the path).
// What is held — in order, with everything after it — is any byte that could
// submit the prompt before the image exists, or move the insertion point
// before the path goes in. Every other case forwards the payload untouched; a
// forward on a pane that might be an agent notifies why (gate lookup failed,
// probe couldn't tell, unsupported image type), except a text clipboard and a
// non-agent proc, which stay silent as they did before this interception
// existed.
//
// handle and settle run on the pane's pump goroutine only, so they need no
// lock and a returned prefix is sent in order with settle's sends.
func (h *pasteHandler) handle(remotePane string, payload []byte) []byte {
	switch h.phase {
	case pasteReading:
		free, rest := h.splitFree(payload)
		h.hold(rest)
		return free
	case pasteUploading:
		if h.holdAll || len(h.held) > 0 {
			h.hold(payload)
			return nil
		}
		// A passed frame skips splitPasteDrops, and the final's replay
		// resumes the scan from the state the swallow left. That is sound:
		// paste markers, lone ESC, incomplete escapes and ^V are always
		// held, and every sequence submitHold passes ends on a byte that
		// leaves matched at 0, so scanning it would change nothing.
		n := submitHold(payload)
		if n > 0 {
			h.passed = true
		}
		h.hold(payload[n:])
		return payload[:n]
	case pasteIdle:
	}
	kept, drops := h.splitPasteDrops(payload)
	if drops == 0 {
		return payload
	}
	proc, err := h.procFor(remotePane)
	if err != nil {
		// Async: notifyLocal forks the local tmux, which a gate timeout
		// suggests is wedged, and this runs on the input pump.
		go h.notify(pasteForwardedMsg + err.Error())
		return payload
	}
	agent, mode := pasteGate(proc)
	if agent == "" {
		return payload
	}
	probe, ok, err := h.probeClipboard()
	switch {
	case err != nil:
		go h.notify(pasteForwardedMsg + err.Error())
		return payload
	case !ok:
		return payload
	case mode == "":
		go h.notify(pasteForwardedMsg + agent + " has no image paste")
		return payload
	}
	if drops > 1 {
		h.notify(fmt.Sprintf("tmux-og: ignored %d extra clipboard-paste keystroke(s) in one burst", drops-1))
	}
	h.phase = pasteReading
	h.paths, h.mode, h.inserted, h.passed, h.insertRefused = nil, mode, false, false, false
	h.holdAll = h.inPaste || h.matched != 0
	go h.paste(probe)
	free, rest := h.splitFree(kept[h.firstDrop:])
	h.held = nil
	h.hold(rest)
	return append(kept[:h.firstDrop:h.firstDrop], free...)
}

func (h *pasteHandler) hold(b []byte) {
	if len(b) > 0 {
		h.held = append(h.held, b)
	}
}

// pasteResult is one message from a paste goroutine. A ready result names
// the remote paths once the bytes are read, in clipboard order; cancel aborts
// the uploads behind it. A final ends the paste: ok reports that every upload
// landed, okPaths are the ones that did, and msg is what the pump shows,
// empty when the goroutine already said why it failed (or, on success, when a
// plain done message will do).
type pasteResult struct {
	ready   bool
	paths   []string
	cancel  context.CancelFunc
	ok      bool
	okPaths []string
	msg     string
	out     pasteOut
}

// results is the channel pumpInput selects on; nil for a nil handler, which
// blocks forever.
func (h *pasteHandler) results() <-chan pasteResult {
	if h == nil {
		return nil
	}
	return h.done
}

// settle applies one paste result on the pump goroutine and replays the
// input held so far through deliver (which calls handle, so a held ctrl+v or
// bracketed paste is intercepted like any other).
//
// A ready result inserts the paths and moves to the uploading phase, so the
// replay passes what the uploading rule passes. A final ends the paste:
// when an upload failed and the insert went in whole with nothing passed after
// it, the insert is erased — and, if some images landed, retyped for just
// those — synchronously, so it reaches the pane ahead of a replayed Enter.
// Then the outcome is shown, off the pump so held keys never wait on a tmux
// fork, and the held input is replayed.
func (h *pasteHandler) settle(remotePane string, r pasteResult, deliver func([]byte)) {
	held := h.held
	h.held = nil
	if r.ready {
		h.phase = pasteUploading
		h.paths = r.paths
		// The insert fits one send-keys chunk, so it goes in whole or not at
		// all; a refusal is shown by the final, and the upload it would have
		// named is pointless.
		ins := pasteInsertAll(h.mode, r.paths)
		h.insertLen = len(ins)
		h.inserted = h.sendChunks(remotePane, ins)
		if !h.inserted {
			h.insertRefused = true
			r.cancel()
		}
		h.replay(held, deliver)
		return
	}
	h.phase = pasteIdle
	left := h.inserted && h.passed
	partial := len(r.okPaths) > 0
	var eraseRefused, reinsertRefused bool
	if !r.ok && h.inserted && !h.passed {
		switch {
		case !h.sendChunks(remotePane, bytes.Repeat([]byte{0x7f}, h.insertLen)):
			left, eraseRefused = true, true
		case partial && !h.sendChunks(remotePane, pasteInsertAll(h.mode, r.okPaths)):
			reinsertRefused = true
		}
	}
	out := r.out
	switch {
	case h.insertRefused:
		go out.say(pasteDroppedMsg)
	case r.ok && r.msg == "":
		if out.client != "" {
			text := pasteDoneText(len(r.okPaths), 0)
			go func() { _ = h.status(out.client, text, pasteDoneTTL) }()
		}
	case r.ok:
		go out.say(r.msg)
	case partial && eraseRefused:
		suffix := " (paths left in the prompt)"
		if len(h.paths) == 1 {
			suffix = " (path left in the prompt)"
		}
		go out.say(pasteDroppedMsg + "; " + strings.TrimPrefix(r.msg, "tmux-og: ") + suffix)
	case partial && reinsertRefused:
		go out.say(pasteDroppedMsg + "; " + strings.TrimPrefix(r.msg, "tmux-og: ") + " (prompt cleared; paste again)")
	case r.msg != "":
		msg := r.msg
		switch {
		case !left:
		case partial:
			msg += " (failed paths left in the prompt)"
		case len(h.paths) > 1:
			msg += " (paths left in the prompt)"
		default:
			msg += " (path left in the prompt)"
		}
		go out.say(msg)
	}
	h.replay(held, deliver)
}

// replay delivers released input frame by frame through deliver. It stops
// when a frame changes whether a paste is in flight (it started another one)
// or leaves something held (the uploading rule held it), and holds the
// frames after it behind that, keeping their order and boundaries.
func (h *pasteHandler) replay(held [][]byte, deliver func([]byte)) {
	pumping := h.pumping()
	for i, b := range held {
		deliver(b)
		if h.pumping() != pumping || len(h.held) > 0 {
			h.held = append(h.held, held[i+1:]...)
			return
		}
	}
}

// splitFree splits payload at the first byte that is not plain text. Plain
// text is printable ASCII and UTF-8: it can neither submit nor move the
// cursor. Backspace, tab, Enter, escape sequences (arrows, home/end, paste
// markers) and every other control byte start the held suffix, so the path is
// always appended where the text typed so far ends. Once anything is held,
// everything after it is held too, to keep typing in order.
func (h *pasteHandler) splitFree(payload []byte) (free, held []byte) {
	if h.holdAll || len(h.held) > 0 {
		return nil, payload
	}
	for i, c := range payload {
		if c < 0x20 || c == 0x7f {
			return payload[:i], payload[i:]
		}
	}
	return payload, nil
}

// paste reads and uploads the clipboard's images. It runs off the pump
// goroutine, so a slow link never freezes the pane's input. A failure before
// the paths are picked is said here and ends with a final carrying no message;
// otherwise it posts a ready result with the paths, uploads them one after the
// other, and posts the final, whose message the pump shows. A final always
// reaches done, so held input never waits past the uploads' own bounds. Every
// failure is visible: the byte was already swallowed, so nothing reaching for
// the remote's (empty) clipboard runs in its place and lies about what
// happened. An image that cannot be read or uploaded does not sink the others;
// only a cap does.
func (h *pasteHandler) paste(probe clipboardProbe) {
	items := probe.items
	// Claude Code's path-inlining regex excludes bmp, and no converter is
	// guaranteed on either host — report rather than ship a dead path. (pi's
	// read tool would take a bmp; every agent shares one policy.)
	if len(items) == 1 && probe.expand == nil && items[0].ext != "" && !pasteExtRe.MatchString(items[0].ext) {
		out := h.output()
		out.say("tmux-og: clipboard image format not pasteable (." + items[0].ext + "; copy as png)")
		h.done <- pasteResult{out: out}
		return
	}
	// The client lookup and the first read (the expansion of a multi-item
	// pasteboard, then its first image) are both local forks; run them side by
	// side. The first progress frame needs the client, not the bytes.
	type read struct {
		data []byte
		ext  string
		err  error
	}
	type first struct {
		items []clipboardImage
		read  read
	}
	got := make(chan first, 1)
	go func() {
		its := items
		var r read
		needRead := true
		if probe.expand != nil {
			// The one-item read runs beside the expansion, so a lone
			// screenshot pays max(expand, read), not their sum; an expansion
			// to two or more images discards it.
			single := make(chan read, 1)
			go func() {
				var sr read
				sr.data, sr.ext, sr.err = items[0].extract()
				single <- sr
			}()
			if expanded, err := probe.expand(); err == nil && len(expanded) >= 2 {
				its = expanded
			}
			r = <-single
			needRead = len(its) > 1
		}
		if needRead && len(its) <= pasteMaxImages {
			r = read{}
			r.data, r.ext, r.err = its[0].extract()
		}
		got <- first{its, r}
	}()
	out := h.output()
	prog := out.startProgress(readingLabel(len(items)))
	x := <-got
	items = x.items
	fail := func(msg string) {
		prog.stop()
		out.say(msg)
		h.done <- pasteResult{out: out}
	}
	if len(items) > pasteMaxImages {
		fail(fmt.Sprintf("tmux-og: too many clipboard images (cap %d)", pasteMaxImages))
		return
	}
	prog.set(readingLabel(len(items)))

	type kept struct {
		n    int // 1-based position on the clipboard
		data []byte
		ext  string
	}
	var good []kept
	var failures []string
	total := 0
	for i, it := range items {
		r := x.read
		if i > 0 {
			r.data, r.ext, r.err = it.extract()
		}
		var reason string
		switch {
		case r.err != nil:
			reason = "read failed: " + r.err.Error()
		case int64(len(r.data)) > pasteMaxBytes:
			reason = fmt.Sprintf("too large (cap %d MiB)", pasteMaxBytes>>20)
		case !pasteExtRe.MatchString(r.ext):
			reason = "format not pasteable (." + r.ext + "; copy as png)"
		}
		if reason != "" {
			failures = append(failures, imageFailure(len(items), i, reason))
			continue
		}
		if total += len(r.data); total > pasteMaxTotalBytes {
			fail(fmt.Sprintf("tmux-og: clipboard images too large (cap %d MiB in total)", pasteMaxTotalBytes>>20))
			return
		}
		good = append(good, kept{i + 1, r.data, r.ext})
	}
	if len(good) == 0 {
		msg := "tmux-og: clipboard image"
		if len(failures) > 0 {
			msg += " " + failures[0]
		}
		if len(items) > 1 {
			msg = "tmux-og: no clipboard image read; " + strings.Join(failures, "; ")
		}
		fail(msg + skippedSuffix("; ", probe.skipped))
		return
	}
	paths := make([]string, len(good))
	for i, g := range good {
		paths[i] = h.newPath(g.ext)
		if !pastePathRe.MatchString(paths[i]) {
			fail("tmux-og: refusing an unexpected paste path")
			return
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.done <- pasteResult{ready: true, paths: paths, cancel: cancel, out: out}
	var okPaths []string
	var lastErr error
	for i, g := range good {
		prog.set(uploadLabel(i, len(good), len(g.data)))
		if err := ctx.Err(); err != nil {
			lastErr = err
			failures = append(failures, imageFailure(len(items), g.n-1, "upload failed: "+err.Error()))
			continue
		}
		uctx, ucancel := context.WithTimeout(ctx, pasteTimeout)
		err := h.upload(uctx, paths[i], g.data)
		ucancel()
		if err != nil {
			lastErr = err
			failures = append(failures, imageFailure(len(items), g.n-1, "upload failed: "+err.Error()))
			continue
		}
		okPaths = append(okPaths, paths[i])
	}
	prog.stop()
	r := pasteResult{ok: len(okPaths) == len(good), okPaths: okPaths, out: out}
	switch {
	case len(items) == 1 && lastErr != nil:
		r.msg = "tmux-og: image upload to remote failed: " + lastErr.Error() + skippedSuffix("; ", probe.skipped)
	case len(failures) > 0 && len(okPaths) == 0:
		r.msg = "tmux-og: no images pasted; " + strings.Join(failures, "; ") + skippedSuffix("; ", probe.skipped)
	case len(failures) > 0:
		r.msg = fmt.Sprintf("tmux-og: %d of %d images pasted; %s%s", len(okPaths), len(items), strings.Join(failures, "; "), skippedSuffix("; ", probe.skipped))
	case probe.skipped > 0:
		r.msg = pasteDoneText(len(okPaths), probe.skipped)
	}
	h.done <- r
}

// sendChunks hex-send-keys payload to remotePane, sidestepping every quoting
// layer between here and the pane. A refused chunk (the bridge reconnecting,
// or the remote pane having closed) abandons the rest of payload, since the
// pane's input is already out of order at that point. It reports whether
// every chunk was written; the caller shows a refusal.
func (h *pasteHandler) sendChunks(remotePane string, payload []byte) bool {
	for _, args := range controlmode.SendKeysArgs(remotePane, payload, controlmode.InputChunkBytes) {
		if !h.sendCtl(strings.Join(args, " ")) {
			return false
		}
	}
	return true
}

// splitPasteDrops copies payload without its ctrl+v bytes (0x16), counting
// the drops. A 0x16 inside a bracketed paste (ESC[200~ … ESC[201~) is pasted
// content, not the gesture, and is kept. h.inPaste and h.matched carry the
// scan across calls, so a paste or a marker split over several payloads is
// tracked exactly. Bytes are never held back: a partial marker is forwarded
// as it arrives and only its progress is remembered.
func (h *pasteHandler) splitPasteDrops(payload []byte) (kept []byte, drops int) {
	kept = make([]byte, 0, len(payload))
	h.firstDrop = -1
	for _, c := range payload {
		marker := bracketedPasteBegin
		if h.inPaste {
			marker = bracketedPasteEnd
		}
		switch c {
		case marker[h.matched]:
			h.matched++
			if h.matched == len(marker) {
				h.inPaste = !h.inPaste
				h.matched = 0
			}
		case 0x1b:
			// ESC occurs only at index 0 of either marker, so a mismatching ESC
			// restarts the match there.
			h.matched = 1
		default:
			h.matched = 0
		}
		if c == 0x16 && !h.inPaste {
			if drops == 0 {
				h.firstDrop = len(kept)
			}
			drops++
			continue
		}
		kept = append(kept, c)
	}
	return kept, drops
}

// imageTarget picks the best image MIME target offered by a clipboard and
// maps it to the file extension the remote temp file will carry. Preference
// order matches what an agent can inline (png first); bmp is last because it
// is reported unsupported rather than shipped.
func imageTarget(targets []string) (target, ext string) {
	pref := []struct{ mime, ext string }{
		{"image/png", "png"},
		{"image/jpeg", "jpg"},
		{"image/jpg", "jpg"},
		{"image/webp", "webp"},
		{"image/gif", "gif"},
		{"image/bmp", "bmp"},
	}
	offered := map[string]bool{}
	for _, t := range targets {
		offered[strings.TrimSpace(t)] = true
	}
	for _, p := range pref {
		if offered[p.mime] {
			return p.mime, p.ext
		}
	}
	return "", ""
}

// clipboardTool is one clipboard backend probeClipboardImage tries, in CC's
// own preference order (xclip, wl-paste, then macOS's osascript). pick maps the
// tool's raw listing to an image target; decode, when set, turns the extract's
// stdout into image bytes (osascript prints a hex literal, not raw bytes) and
// readLimit bounds that stdout.
type clipboardTool struct {
	name       string
	listArgs   []string
	extractArg func(target string) []string
	pick       func(listing string) (target, ext string)
	decode     func(out []byte) ([]byte, error)
	readLimit  int64
	// files reads the image files a listing says were copied. Nil for a tool
	// with no file source. filesFirst puts that source ahead of the image
	// targets (macOS: Finder attaches the file's icon as TIFF).
	files      func(tool clipboardTool, listing string) (paths []string, skipped int, err error)
	filesFirst bool
	// expand lists every image of a multi-item pasteboard; nil when the tool has
	// no such source.
	expand func() ([]clipboardImage, error)
}

func pickMIMETarget(listing string) (target, ext string) {
	return imageTarget(strings.Split(listing, "\n"))
}

// osascriptImageClasses are the image types `clipboard info` lists, as it
// prints them: only PNG as a raw class code, the rest by terminology name.
// Extraction coerces every one to PNG, so ext is always png.
var osascriptImageClasses = []string{"«class PNGf»", "TIFF picture", "JPEG picture", "GIF picture"}

func pickOsascriptTarget(listing string) (target, ext string) {
	for _, class := range osascriptImageClasses {
		if strings.Contains(listing, class) {
			return "«class PNGf»", "png"
		}
	}
	return "", ""
}

const (
	osascriptDataPrefix = "«data PNGf"
	osascriptDataSuffix = "»"
	// osascriptReadLimit bounds the hex literal: two chars per byte plus the
	// wrapper and a trailing newline, one byte past so oversize is detectable.
	osascriptReadLimit = 2*pasteMaxBytes + 64 + 1
)

// decodeOsascriptPNG unwraps `«data PNGf<hex>»`, the form osascript prints for
// a clipboard coerced to PNG.
func decodeOsascriptPNG(out []byte) ([]byte, error) {
	if int64(len(out)) >= osascriptReadLimit {
		return nil, fmt.Errorf("image exceeds the %d MiB cap", pasteMaxBytes>>20)
	}
	body, ok := strings.CutPrefix(strings.TrimSpace(string(out)), osascriptDataPrefix)
	if !ok {
		return nil, errors.New("unexpected osascript output")
	}
	body, ok = strings.CutSuffix(body, osascriptDataSuffix)
	if !ok {
		return nil, errors.New("unexpected osascript output")
	}
	return hex.DecodeString(body)
}

var clipboardTools = []clipboardTool{
	{name: "xclip",
		listArgs:   []string{"-selection", "clipboard", "-t", "TARGETS", "-o"},
		extractArg: func(t string) []string { return []string{"-selection", "clipboard", "-t", t, "-o"} },
		pick:       pickMIMETarget, readLimit: pasteMaxBytes + 1, files: uriListFiles},
	{name: "wl-paste",
		listArgs:   []string{"-l"},
		extractArg: func(t string) []string { return []string{"--type", t} },
		pick:       pickMIMETarget, readLimit: pasteMaxBytes + 1, files: uriListFiles},
	{name: "osascript",
		listArgs:   []string{"-e", "clipboard info"},
		extractArg: func(t string) []string { return []string{"-e", "the clipboard as " + t} },
		pick:       pickOsascriptTarget, decode: decodeOsascriptPNG, readLimit: osascriptReadLimit,
		files: osascriptFiles, filesFirst: true, expand: osascriptItems},
}

// probeClipboardImage lists the local clipboard's TARGETS with the same tools
// Claude Code itself uses and picks the tool+target that offers an image. The
// result is ok=true for a pasteable image; ok=false with a nil err when a
// listing succeeded and offered none (text), which the caller forwards
// silently; and an err when no listing could say (no tool, or every listing
// failed) or the only image on offer is a type that cannot be pasted. It does
// not read the image bytes: that happens in probe.extract, called only from
// the async paste goroutine, so a wedged clipboard owner costs this
// synchronous call at most clipTimeout per tool rather than blocking on the
// extract too.
func probeClipboardImage() (probe clipboardProbe, ok bool, err error) {
	var failures []string
	var listed bool
	var unsupported string
	for _, tool := range clipboardTools {
		if _, lookErr := exec.LookPath(tool.name); lookErr != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), clipTimeout)
		out, listErr := exec.CommandContext(ctx, tool.name, tool.listArgs...).Output() //nolint:gosec // tool.name is from the fixed clipboardTools table; target comes from the clipboard's own target list, passed as argv
		timedOut := ctx.Err() != nil
		cancel()
		if listErr != nil {
			failures = append(failures, listFailure(tool.name, listErr, timedOut))
			continue
		}
		listed = true
		listing := string(out)
		if tool.filesFirst {
			if probe, found, filesErr := probeFiles(tool, listing, true); found {
				return probe, filesErr == nil, filesErr
			}
		}
		if target, ext := tool.pick(listing); target != "" {
			probe := clipboardProbe{items: []clipboardImage{{ext: ext, extract: extractClipboardImage(tool, target, ext)}}}
			if !strings.Contains(listing, osascriptFileClass) {
				probe.expand = tool.expand
			}
			return probe, true, nil
		}
		unsupportedHere := unsupportedImageTarget(strings.Split(listing, "\n"))
		if unsupported == "" {
			unsupported = unsupportedHere
		}
		if !tool.filesFirst {
			if probe, found, filesErr := probeFiles(tool, listing, unsupportedHere == ""); found {
				return probe, filesErr == nil, filesErr
			}
		}
	}
	switch {
	case unsupported != "":
		return clipboardProbe{}, false, fmt.Errorf("clipboard image type %s is not pasteable (copy as png)", unsupported)
	case listed:
		return clipboardProbe{}, false, nil
	case len(failures) > 0:
		return clipboardProbe{}, false, errors.New(strings.Join(failures, "; "))
	default:
		return clipboardProbe{}, false, errors.New("no clipboard tool (xclip, wl-paste or osascript) on PATH")
	}
}

// imagePathExt reports whether name carries an extension a paste can ship,
// the gate before a copied file is touched.
func imagePathExt(name string) bool {
	return pasteExtRe.MatchString(strings.ToLower(strings.TrimPrefix(path.Ext(name), ".")))
}

// parseURIList reads a text/uri-list clipboard (CRLF or LF, # comments) into
// the local paths of its image files, in order. skipped counts file:// entries
// that are not usable images; a link or other scheme is text, not a file, and
// counts for nothing.
func parseURIList(list string) (paths []string, skipped int) {
	for line := range strings.SplitSeq(list, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		u, err := url.Parse(line)
		if err != nil || u.Scheme != "file" {
			continue
		}
		if (u.Host != "" && u.Host != "localhost") || !imagePathExt(u.Path) {
			skipped++
			continue
		}
		paths = append(paths, u.Path)
	}
	return paths, skipped
}

// parseFileList reads the one-POSIX-path-per-line output of the macOS
// pasteboard script into image paths, in order; skipped counts the other lines.
func parseFileList(out string) (paths []string, skipped int) {
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "/") || !imagePathExt(line) {
			skipped++
			continue
		}
		paths = append(paths, line)
	}
	return paths, skipped
}

// sniffedImageExt maps http.DetectContentType's image types to the extension
// the remote path carries.
var sniffedImageExt = map[string]string{
	"image/png":  "png",
	"image/jpeg": "jpg",
	"image/gif":  "gif",
	"image/webp": "webp",
}

// fileImage is a copied image file, read locally in the async paste goroutine.
// The extension only gates which files are touched; the bytes decide the type,
// so a JPEG named x.png ships as jpg and a bmp named x.png is refused.
func fileImage(file string) clipboardImage {
	return clipboardImage{extract: func() ([]byte, string, error) {
		type result struct {
			data []byte
			ext  string
			err  error
		}
		ch := make(chan result, 1)
		go func() {
			data, ext, err := readImageFile(file)
			ch <- result{data, ext, err}
		}()
		select {
		case r := <-ch:
			return r.data, r.ext, r.err
		case <-time.After(clipTimeout):
			return nil, "", fmt.Errorf("%s: read timed out after %s", path.Base(file), clipTimeout)
		}
	}}
}

// readImageFile stats the path first so a device node is not opened, then
// opens non-blocking so a FIFO swapped in after that stat cannot park the open.
// A node swapped in after the stat is still opened, but the fstat on the
// descriptor refuses it before anything is read.
func readImageFile(file string) ([]byte, string, error) {
	if pre, err := os.Stat(file); err != nil {
		return nil, "", err
	} else if !pre.Mode().IsRegular() {
		return nil, "", fmt.Errorf("%s is not a regular file", path.Base(file))
	}
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // a clipboard-named path, gated by image extension, regular-file check and content sniff
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("%s is not a regular file", path.Base(file))
	}
	if info.Size() > pasteMaxBytes {
		return nil, "", fmt.Errorf("%s exceeds the %d MiB cap", path.Base(file), pasteMaxBytes>>20)
	}
	data, err := io.ReadAll(io.LimitReader(f, pasteMaxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > pasteMaxBytes {
		return nil, "", fmt.Errorf("%s exceeds the %d MiB cap", path.Base(file), pasteMaxBytes>>20)
	}
	ext, ok := sniffedImageExt[http.DetectContentType(data)]
	if !ok {
		return nil, "", fmt.Errorf("%s is not a png, jpeg, gif or webp image", path.Base(file))
	}
	return data, ext, nil
}

// probeFiles turns a tool's copied files into a probe. found is false when the
// listing names no files, so the caller carries on with the image targets. A
// failed read, a macOS file class that lists nothing, and a file list with no
// usable image are errors carrying the forward notice, unless refuseEmpty is
// false (an unsupported image target is on offer and speaks for itself).
func probeFiles(tool clipboardTool, listing string, refuseEmpty bool) (probe clipboardProbe, found bool, err error) {
	if tool.files == nil {
		return clipboardProbe{}, false, nil
	}
	paths, skipped, readErr := tool.files(tool, listing)
	if readErr != nil {
		return clipboardProbe{}, true, fmt.Errorf("copied file list unreadable: %w", readErr)
	}
	if len(paths)+skipped == 0 {
		if tool.filesFirst && strings.Contains(listing, osascriptFileClass) {
			return clipboardProbe{}, true, errors.New("copied file list is empty")
		}
		return clipboardProbe{}, false, nil
	}
	if len(paths) == 0 {
		if !refuseEmpty {
			return clipboardProbe{}, false, nil
		}
		return clipboardProbe{}, true, fmt.Errorf("no image among %d copied file(s)", skipped)
	}
	probe.skipped = skipped
	for _, p := range paths {
		probe.items = append(probe.items, fileImage(p))
	}
	return probe, true, nil
}

// pasteListLimit bounds a copied-file list read synchronously on the pump.
const pasteListLimit = 64 << 10

// runClip runs one clipboard tool under clipTimeout, reading at most limit
// bytes of stdout.
func runClip(name string, args []string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), clipTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // name is a fixed clipboard tool; args are built here from constants and an integer index
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(pipe, limit))
	if waitErr := cmd.Wait(); waitErr != nil {
		return nil, fmt.Errorf("%s: %w", name, waitErr)
	}
	return data, readErr
}

// uriListFiles reads the text/uri-list a Linux file manager copied, when the
// listing offers one.
func uriListFiles(tool clipboardTool, listing string) (paths []string, skipped int, err error) {
	if !slices.ContainsFunc(strings.Split(listing, "\n"), func(t string) bool { return strings.TrimSpace(t) == "text/uri-list" }) {
		return nil, 0, nil
	}
	out, err := runClip(tool.name, tool.extractArg("text/uri-list"), pasteListLimit)
	if err != nil {
		return nil, 0, err
	}
	paths, skipped = parseURIList(string(out))
	return paths, skipped, nil
}

// osascriptFileClass is how `clipboard info` lists copied files.
const osascriptFileClass = "«class furl»"

// osascriptFileScript prints one POSIX path per copied file URL. File URLs
// only, so a copied web link is not a file.
const osascriptFileScript = `ObjC.import('AppKit');
function run() {
	const opts = $.NSDictionary.dictionaryWithObjectForKey($(true), $.NSPasteboardURLReadingFileURLsOnlyKey);
	const urls = $.NSPasteboard.generalPasteboard.readObjectsForClassesOptions($.NSArray.arrayWithObject($.NSURL), opts);
	const out = [];
	if (urls) {
		for (let i = 0; i < urls.count; i++) {
			out.push(ObjC.unwrap(urls.objectAtIndex(i).path));
		}
	}
	return out.join('\n');
}`

func osascriptFiles(tool clipboardTool, listing string) (paths []string, skipped int, err error) {
	if !strings.Contains(listing, osascriptFileClass) {
		return nil, 0, nil
	}
	out, err := runClip(tool.name, []string{"-l", "JavaScript", "-e", osascriptFileScript}, pasteListLimit)
	if err != nil {
		return nil, 0, err
	}
	paths, skipped = parseFileList(string(out))
	return paths, skipped, nil
}

// osascriptItemScript works on the pasteboard's items, each of which can carry
// one image: argv "count" prints how many do, an index prints that item as
// base64 PNG (TIFF and JPEG are converted).
const osascriptItemScript = `ObjC.import('AppKit');
function run(argv) {
	const kinds = ['public.png', 'public.tiff', 'public.jpeg'];
	const items = $.NSPasteboard.generalPasteboard.pasteboardItems;
	const usable = [];
	for (let i = 0; i < items.count; i++) {
		const item = items.objectAtIndex(i);
		const have = ObjC.deepUnwrap(item.types);
		const kind = kinds.find(k => have.includes(k));
		if (kind) usable.push([item, kind]);
	}
	if (argv[0] === 'count') return String(usable.length);
	const [item, kind] = usable[Number(argv[0])];
	let data = item.dataForType($(kind));
	if (kind !== 'public.png') {
		const rep = $.NSBitmapImageRep.imageRepWithData(data);
		data = rep.representationUsingTypeProperties($.NSBitmapImageFileTypePNG, $.NSDictionary.dictionary);
	}
	return ObjC.unwrap(data.base64EncodedStringWithOptions(0));
}`

// osascriptItemReadLimit bounds the base64 of one item: 4 chars per 3 bytes,
// one byte past so an oversize item is detectable.
const osascriptItemReadLimit = (pasteMaxBytes+2)/3*4 + 1 + 1

func osascriptItemArgs(arg string) []string {
	return []string{"-l", "JavaScript", "-e", osascriptItemScript, arg}
}

// osascriptItems lists every image item on the pasteboard, one extract each.
func osascriptItems() ([]clipboardImage, error) {
	out, err := runClip("osascript", osascriptItemArgs("count"), 32)
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return nil, fmt.Errorf("osascript item count: %w", err)
	}
	items := make([]clipboardImage, n)
	for i := range items {
		items[i] = clipboardImage{ext: "png", extract: osascriptItemExtract(i)}
	}
	return items, nil
}

func osascriptItemExtract(i int) func() ([]byte, string, error) {
	return func() ([]byte, string, error) {
		out, err := runClip("osascript", osascriptItemArgs(strconv.Itoa(i)), osascriptItemReadLimit)
		if err != nil {
			return nil, "", fmt.Errorf("osascript extract item %d: %w", i+1, err)
		}
		if int64(len(out)) >= osascriptItemReadLimit {
			return nil, "", fmt.Errorf("image exceeds the %d MiB cap", pasteMaxBytes>>20)
		}
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
		if err != nil {
			return nil, "", fmt.Errorf("osascript extract item %d: %w", i+1, err)
		}
		return data, "png", nil
	}
}

// listFailure describes one failed TARGETS listing for the notify: the tool's
// own first stderr line when it printed one, since that is the actionable part
// ("Nothing is copied", "Can't open display").
func listFailure(name string, err error, timedOut bool) string {
	if timedOut {
		return fmt.Sprintf("%s timed out after %s", name, clipTimeout)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return name + ": " + err.Error()
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(exitErr.Stderr)), "\n")
	if line = strings.TrimSpace(line); line == "" {
		return name + ": " + err.Error()
	}
	return name + ": " + line
}

// unsupportedImageTarget returns the first image/* target a clipboard offers,
// or "" when none passes pasteImageTypeRe. imageTarget has already found no
// pasteable one by the time this is asked.
func unsupportedImageTarget(targets []string) string {
	for _, t := range targets {
		if t = strings.TrimSpace(t); strings.HasPrefix(t, "image/") && pasteImageTypeRe.MatchString(t) {
			return t
		}
	}
	return ""
}

// extractClipboardImage builds the bounded, async-only read of one clipboard
// target: a LimitReader one byte past the tool's cap so an oversize clipboard
// is caught without ever buffering it whole (exec.Cmd.Output's unbounded
// bytes.Buffer was the finding-4 gap), and its own clipTimeout so a wedged
// selection owner cannot hang the goroutine indefinitely.
func extractClipboardImage(tool clipboardTool, target, ext string) func() ([]byte, string, error) {
	return func() ([]byte, string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), clipTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, tool.name, tool.extractArg(target)...) //nolint:gosec // tool.name is from the fixed clipboardTools table; target was chosen by imageTarget from a fixed set
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			return nil, "", err
		}
		if err := cmd.Start(); err != nil {
			return nil, "", err
		}
		data, readErr := io.ReadAll(io.LimitReader(pipe, tool.readLimit))
		waitErr := cmd.Wait()
		if readErr != nil {
			return nil, "", fmt.Errorf("%s extract %s: %w", tool.name, target, readErr)
		}
		if waitErr != nil {
			return nil, "", fmt.Errorf("%s extract %s: %w", tool.name, target, waitErr)
		}
		if tool.decode != nil {
			if data, err = tool.decode(data); err != nil {
				return nil, "", fmt.Errorf("%s extract %s: %w", tool.name, target, err)
			}
		}
		return data, ext, nil
	}
}

// bridgeProc reads the mirror pane's @bridge_proc — the REMOTE pane's agent
// command, resolved from its process tree when a wrapper script keeps a shell
// in the foreground (#956), else the foreground command itself. The remote
// stamps it via the agent shipper because the local pane only ever runs a
// renderer. One fork per ctrl+v: the gesture is rare, so
// freshness beats caching. clipTimeout bounds the input pump's WAIT for this
// call, not the underlying LocalTmuxOut exec itself (its signature carries no
// context, so a genuinely wedged local tmux server leaks the goroutine and its
// child process rather than being killed) — still strictly better than
// blocking the pump indefinitely, which is what ran here before.
// Every case that cannot yield a proc is an error, so the caller can tell "not
// an agent" apart from "could not look".
func bridgeProc(cfg Config, remotePane string) (string, error) {
	type result struct {
		out string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		out, err := cfg.LocalTmuxOut("list-panes", "-s", "-t", cfg.target(), "-F", "#{@bridge_pane}|#{@bridge_proc}|#{@bridge_sock}")
		ch <- result{out, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return "", fmt.Errorf("mirror pane lookup failed: %w", r.err)
		}
		for line := range strings.SplitSeq(strings.TrimSpace(r.out), "\n") {
			// Remote pane ids collide across daemons sharing a host session,
			// so only this daemon's windows answer. The sock goes last: a
			// socket path may hold '|'.
			f := strings.SplitN(line, "|", 3)
			if len(f) != 3 || f[0] != remotePane || f[2] != cfg.SockPath {
				continue
			}
			proc := f[1]
			if proc == "" {
				return "", fmt.Errorf("mirror pane %s has no @bridge_proc yet", remotePane)
			}
			return proc, nil
		}
		return "", fmt.Errorf("mirror pane %s not found", remotePane)
	case <-time.After(clipTimeout):
		return "", fmt.Errorf("mirror pane lookup timed out after %s", clipTimeout)
	}
}

// notifyLocal shows msg on the client viewing the mirror session and reports
// whether one was found to show it on. A detached session has no client to
// show it on, and the paste's async context has no better channel — the
// message is best-effort by construction. msg is escaped and passed after --
// per this repo's display-message convention (scripts/og-notify.sh): the
// argument is format-expanded and strftime-run, and a leading "-" would
// otherwise be read as a flag.
func notifyLocal(cfg Config, msg string) bool {
	if cfg.LocalTmuxOut == nil || cfg.LocalTmux == nil {
		return false
	}
	out, err := cfg.LocalTmuxOut("list-clients", "-t", cfg.target(), "-F", "#{client_name}")
	if err != nil {
		return false
	}
	client, _, _ := strings.Cut(string(out), "\n")
	if client == "" {
		return false
	}
	_ = showOnClient(cfg, client, msg, 5*time.Second)
	return true
}

// showOnClient displays msg on one named client for ttl. The message is
// escaped and passed after -- per this repo's display-message convention.
func showOnClient(cfg Config, client, msg string, ttl time.Duration) error {
	esc := strings.NewReplacer("#", "##", "%", "%%").Replace(msg)
	return cfg.LocalTmux("display-message", "-c", client, "-d", strconv.FormatInt(ttl.Milliseconds(), 10), "--", esc)
}
