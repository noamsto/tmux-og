package daemon

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Paste progress (#1007). The swallowed ctrl+v gives no sign of the upload
// behind it, so the paste goroutine paints a spinner on the pasting client's
// status line until the upload ends or a failure replaces it. Each frame is a
// display-message with a finite ttl of a few ticks, so a stalled or dead
// daemon leaves a message that expires by itself rather than one stuck on
// screen.

const (
	// pasteTick is the spinner refresh: one local tmux fork per tick, only
	// while a paste runs.
	pasteTick = 250 * time.Millisecond
	// pasteFrameTTLTicks is how many ticks a frame survives unrefreshed.
	pasteFrameTTLTicks = 4
	// pasteFailTTL matches the 5s notifyLocal shows every other message for.
	pasteFailTTL = 5 * time.Second

	pasteDoneMsg = "tmux-og: image pasted"
	pasteDoneTTL = 1500 * time.Millisecond
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// pasteOut routes everything one paste shows to the one client that pasted.
// client is empty when none is attached (or the handler has no status hook),
// in which case messages fall back to notify and there is no progress.
type pasteOut struct {
	h      *pasteHandler
	client string
}

// output resolves the pasting client once, on the paste goroutine.
func (h *pasteHandler) output() pasteOut {
	o := pasteOut{h: h}
	if h.clientFor != nil && h.status != nil {
		o.client = h.clientFor()
	}
	return o
}

func (o pasteOut) say(msg string) { o.sayFor(msg, pasteFailTTL) }

func (o pasteOut) sayFor(msg string, ttl time.Duration) {
	// A failed show (the client detached mid-upload) falls back to the
	// session-wide notify rather than losing the message.
	if o.client == "" || o.h.status(o.client, msg, ttl) != nil {
		o.h.notify(msg)
	}
}

// pasteProgress is the ticker goroutine behind one paste's spinner.
type pasteProgress struct {
	label atomic.Pointer[string]
	done  chan struct{}
	wg    sync.WaitGroup
	once  sync.Once
}

// startProgress paints the first frame at once and refreshes it until stop.
// With no client it returns a progress whose methods are no-ops.
func (o pasteOut) startProgress(label string) *pasteProgress {
	p := &pasteProgress{done: make(chan struct{})}
	p.set(label)
	if o.client == "" {
		return p
	}
	tick := o.h.tick
	if tick <= 0 {
		tick = pasteTick
	}
	start := time.Now()
	p.wg.Go(func() {
		t := time.NewTicker(tick)
		defer t.Stop()
		for frame := 0; ; frame++ {
			_ = o.h.status(o.client, fmt.Sprintf("%s %s · %.1fs", spinnerFrames[frame%len(spinnerFrames)], *p.label.Load(), time.Since(start).Seconds()), pasteFrameTTLTicks*tick)
			select {
			case <-p.done:
				return
			case <-t.C:
			}
		}
	})
	return p
}

func (p *pasteProgress) set(label string) { p.label.Store(&label) }

// stop ends the ticker and waits for it, so no frame can land after the
// message the caller shows next. The wait is bounded by clipTimeout: a wedged
// local tmux must not keep held input waiting behind a frame fork. Safe to
// call more than once.
func (p *pasteProgress) stop() {
	p.once.Do(func() { close(p.done) })
	joined := make(chan struct{})
	go func() { p.wg.Wait(); close(joined) }()
	select {
	case <-joined:
	case <-time.After(clipTimeout):
	}
}

// readingLabel is the progress label while n images are read.
func readingLabel(n int) string {
	if n == 1 {
		return "reading clipboard image"
	}
	return fmt.Sprintf("reading %d clipboard images", n)
}

// uploadLabel is the progress label while image i (0-based) of n uploads.
func uploadLabel(i, n, size int) string {
	if n == 1 {
		return fmt.Sprintf("uploading image (%s)", formatSize(size))
	}
	return fmt.Sprintf("uploading image %d/%d (%s)", i+1, n, formatSize(size))
}

// skippedSuffix names the non-image files a copied file list held, led by sep.
func skippedSuffix(sep string, skipped int) string {
	if skipped == 0 {
		return ""
	}
	return fmt.Sprintf("%sskipped %d unsupported file(s)", sep, skipped)
}

// pasteDoneText is the success message for n pasted images.
func pasteDoneText(n, skipped int) string {
	msg := pasteDoneMsg
	if n > 1 {
		msg = fmt.Sprintf("tmux-og: %d images pasted", n)
	}
	return msg + skippedSuffix(", ", skipped)
}

// imageFailure phrases one image's failure: bare for a lone image, numbered
// otherwise.
func imageFailure(total, i int, reason string) string {
	if total == 1 {
		return reason
	}
	return fmt.Sprintf("image %d %s", i+1, reason)
}

// formatSize renders a byte count for the upload label.
func formatSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KiB", float64(n)/(1<<10))
	}
	return strconv.Itoa(n) + " B"
}

// activeClient names the mirror session's most recently active client — the
// one whose keyboard just sent the ctrl+v — or "" when none can be found.
// The first listed wins a tie. The lookup is bounded like bridgeProc: held
// input waits on the paste goroutine that calls it.
func activeClient(cfg Config) string {
	if cfg.LocalTmuxOut == nil {
		return ""
	}
	type result struct {
		out string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		out, err := cfg.LocalTmuxOut("list-clients", "-t", cfg.target(), "-F", "#{client_activity}|#{client_name}")
		ch <- result{out, err}
	}()
	var out string
	select {
	case r := <-ch:
		if r.err != nil {
			return ""
		}
		out = r.out
	case <-time.After(clipTimeout):
		return ""
	}
	var best string
	var bestAct int64 = -1
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		act, name, ok := strings.Cut(line, "|")
		n, perr := strconv.ParseInt(act, 10, 64)
		if !ok || perr != nil || name == "" {
			continue
		}
		if n > bestAct {
			best, bestAct = name, n
		}
	}
	return best
}
