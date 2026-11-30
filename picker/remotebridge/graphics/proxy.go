package graphics

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"time"
)

// fetchTimeout bounds how long one output batch may hold its pane's byte
// stream. A frozen pane is worse than a missing image (spec D4), so a timeout
// drops the batch's unlocalised stores down the same path as any other
// unlocalisable one and the stream resumes. The budget is per BATCH, not per
// sequence: a carousel re-transmit stores the preview plus every filmstrip
// thumbnail in one batch, and a serialized per-sequence budget held the pane
// for N×timeout on a slow link (#556).
const fetchTimeout = 2 * time.Second

// retainMaxIDs caps how many distinct kitty image ids one pane's proxy keeps
// for post-reseed replay. Each id holds only its newest localised store. Set
// high enough for the aeye carousel: one preview id plus one id per visible
// filmstrip thumbnail — an LRU cap any tighter would evict the preview first.
const retainMaxIDs = 32

// maxReplayRetries caps how many consecutive transient replay misses of one
// id may each start a background waiter. It bounds a fetch that keeps landing
// while its file vanishes again before the replay, each landing costing a
// reseed; an ordinary later reveal still re-tries the re-localise.
const maxReplayRetries = 3

// Proxy filters one pane's output stream. It is owned by that pane's output
// sink and called only from the sink's pump goroutine — Filter on every
// output batch, Replay immediately before each FrameSeed, Close on teardown —
// so retain needs no locking. That confinement outlives Close: the pump may
// needs to inspect retain state from outside the pump — a test, typically —
// must wait for the pump to actually exit (outputSink.Wait) rather than
// racing that flush. Filter may block there, bounded by timeout: holding one
// pane's stream at a sequence boundary is what keeps a store ahead of the
// placements that reference it (spec D4).
//
// The capability now follows the viewer (R4), which adds one shared read to
// that confinement: src is an atomic cell other goroutines write, and Filter
// loads it once per call, at the top, before Feed. rel is the pump-local
// cache of that load, and every field derived from the capability — rel
// itself and the scanner's raster hold — is written ONLY there, never from
// outside the pump. A mid-hold flip is safe in both directions: scan.go's
// SetRasterHold doc says the budget "decides when a partial raster is given
// up on, never what happens to it", and holdLimit re-reads it on every Feed,
// so narrowing it under a held partial sixel just makes the existing
// overflow-discard path (already exercised at every value of n) fire sooner
// — it cannot corrupt a sequence in flight.
//
// The replay retry (#1307) is the other exception: a waiter goroutine started
// by Replay finishes a missed re-localise in the background. It shares only
// retry (under retry.mu) and loc with the pump; misses and deferred stay
// pump-confined, and a *retained crosses to the waiter only as a ready-map key.
type Proxy struct {
	sc        *Scanner
	loc       Localizer
	logf      func(format string, args ...any)
	timeout   time.Duration
	retainCap int
	// retain holds the last localised store per image id for replay after a
	// mirror re-seed restores placeholders without the store APC.
	retain map[string]*retained
	order  []string // oldest-to-newest ids; drives Replay order and LRU eviction

	src  *RelaySource // nil for a Proxy built via New; live capability for NewRelay (R4)
	rel  Relay        // pump-local cache of src's last load; synced at the top of Filter
	hold int64        // raster-hold budget applied while rel.Sixel() is true
	// relayOnly is set only by NewRelay when it is handed no Localizer (R7).
	// A full proxy placed on a same-machine transport would change four
	// kitty behaviours no identity Localizer neutralises: t=s would start
	// being dropped though shared memory is genuinely reachable there; t=t
	// would be rewritten to t=f, leaking the sender's own temp file; a bare
	// APC would gain a \ePtmux; wrapper it never had; and Coalesce would
	// discard stores that reach the terminal today. relayOnly mode instead
	// applies the raster policy (below) and nothing else: kitty sequences
	// forward byte-identically from Chunk.Raw and Coalesce does not run.
	relayOnly bool
	// loggedRelayOff latches the "no sixel capability" drop log to once per
	// pane — a viewer repaints at frame rate, so a per-sequence line at
	// multi-MB rates is spam.
	loggedRelayOff bool

	retry retryState
	// misses counts each id's consecutive transient replay misses, bounding
	// how many waiters it may start (maxReplayRetries).
	misses map[string]int
	// deferred holds the ids a replay left out that still await a retry.
	deferred map[string]bool
}

// retryState is the replay retry state a waiter goroutine shares with the
// pump. Its maps stay nil until SetRetryHook: a proxy without a hook starts no
// waiter.
type retryState struct {
	mu      sync.Mutex
	hook    func()
	ctx     context.Context // parent of every waiter; Close cancels it
	cancel  context.CancelFunc
	closed  bool
	waiting map[string]bool // remote paths an outstanding waiter covers
	// ready maps an entry to the local file a waiter fetched for it. Keyed by
	// the entry, not the remote: aeye rewrites frames at a stable path, so a
	// newer store for the same path must never consume an older fetch.
	ready map[*retained]string
}

// waitItem is one missed entry a waiter fetches for.
type waitItem struct {
	remote string
	e      *retained
}

// retained is one replayable store. A file-backed entry keeps the sequence it
// was localised from, so Replay can re-localise it when the cache file it
// names has since vanished.
type retained struct {
	remote  string // remote path the store was localised from; "" when not file-backed (t=d)
	local   string // local path wrapped names; "" when not file-backed
	seq     Seq    // the localised sequence, Keys and Payload owned by this entry
	wrapped []byte
}

func New(loc Localizer, logf func(format string, args ...any)) *Proxy {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Proxy{
		sc:        NewScanner(),
		loc:       loc,
		logf:      logf,
		timeout:   fetchTimeout,
		retainCap: retainMaxIDs,
		retain:    make(map[string]*retained),
		misses:    make(map[string]int),
		deferred:  make(map[string]bool),
	}
}

// SetRetryHook enables the replay retry: when a background waiter fetches a
// store a replay left out, fn is called once for its batch so the owner can
// re-seed (and so re-Replay) the pane. Call it before the pump starts. fn runs
// on a waiter goroutine, so it must be goroutine-safe and non-blocking, and
// the Localizer must be goroutine-safe too (SSHFetcher is).
func (p *Proxy) SetRetryHook(fn func()) {
	p.retry.mu.Lock()
	defer p.retry.mu.Unlock()
	p.retry.hook = fn
	p.retry.ctx, p.retry.cancel = context.WithCancel(context.Background())
	p.retry.waiting = make(map[string]bool)
	p.retry.ready = make(map[*retained]string)
}

// Deferred reports whether some retained id was left out of a replay and
// still awaits its retry. Pump-confined like Replay.
func (p *Proxy) Deferred() bool {
	return len(p.deferred) > 0
}

// NewRelay creates a Proxy with the raster relay policy enabled, wired to src
// — the one cell the local-client watcher and the ctl handler both write as
// the viewer changes (R4). hold is the byte budget for holding a bare partial
// sixel while src reports a sixel-capable viewer (R4), handed to the scanner
// via SetRasterHold; Filter applies and withdraws it live as src's value
// moves, so the scanner keeps its 64 KiB non-relay default whenever nothing
// is watching for sixel.
//
// loc == nil means relay-only mode (R7); see the relayOnly field doc.
func NewRelay(loc Localizer, logf func(format string, args ...any), src *RelaySource, hold int64) *Proxy {
	p := New(loc, logf)
	p.src = src
	p.hold = hold
	p.relayOnly = loc == nil
	return p
}

// Filter returns the bytes to forward to the renderer. An incomplete trailing
// sequence is held until the next call.
func (p *Proxy) Filter(data []byte) []byte {
	// Load the live capability before Feed sees any bytes (R4/R11): a viewer
	// switch must gate the very batch it lands in, not the next one. Only a
	// change to Sixel() touches the scanner — narrowing or widening the hold
	// on every call this cheaply would be pointless work on the hot path, and
	// scan.go's holdLimit re-reads rasterHold on every Feed regardless of when
	// it last changed.
	cur := p.src.Load()
	if cur.Sixel() != p.rel.Sixel() {
		if cur.Sixel() {
			p.sc.SetRasterHold(int(p.hold))
		} else {
			p.sc.SetRasterHold(0) // restores the scanner's non-relay default (maxPartial)
		}
	}
	p.rel = cur

	beforeMalformed := p.sc.Malformed
	beforeInline := p.sc.InlineImage
	chunks := p.sc.Feed(data)
	if !p.relayOnly {
		// Relay-only mode never coalesces (R7): a same-machine transport
		// reaches the terminal directly, so dropping a frame Coalesce judges
		// superseded would discard a store that arrives today.
		chunks = Coalesce(chunks)
	}
	if n := p.sc.Malformed - beforeMalformed; n > 0 {
		// Never reaches the per-sequence log below, because a scanner drop
		// yields no chunk at all: this is the scanner refusing to forward a
		// kitty sequence it could not decode whole. No legitimate sender emits
		// one, so it is worth a line.
		p.logf("graphics: dropped %d undecodable kitty sequence(s)", n)
	}
	if n := p.sc.InlineImage - beforeInline; n > 0 {
		// Same reasoning as Malformed above: an OSC 1337 File= drop (R3)
		// yields no chunk either, so this is the only place it can be seen.
		p.logf("graphics: dropped %d inline image sequence(s) (OSC 1337 File=)", n)
	}

	var outcomes map[string]fetchOutcome
	if !p.relayOnly {
		// One deadline for the whole batch's fetches. D4's guarantee is
		// unchanged — a store still never trails the placements referencing
		// it — but the batch as a whole is what the timeout bounds, and the
		// fetches run concurrently when the localizer supports it.
		ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
		outcomes = p.localizePaths(ctx, chunkPaths(chunks))
		cancel()
	}
	var out []byte
	for _, c := range chunks {
		switch {
		case c.Raster != nil:
			// A sixel is cursor-positioned, so it is forwarded bare or
			// dropped — never EncodeWrapped, never retained for Replay: a
			// replay after a reseed would paint it at the wrong place.
			if p.rel.Sixel() {
				out = append(out, c.Raster...)
			} else if !p.loggedRelayOff {
				p.loggedRelayOff = true
				p.logf("graphics: dropping sixel(s) — client_termfeatures=%q has no sixel terminal-feature", p.rel.raw)
			}
			continue
		case c.Seq == nil:
			out = append(out, c.Literal...)
			continue
		case p.relayOnly:
			// Relay-only (R7): forward a kitty sequence byte-identically
			// from its verbatim input bytes — bare or \ePtmux;-wrapped, as
			// received. No Rewrite/EncodeWrapped/retain, so t=s and t=t
			// cross unchanged instead of being dropped or rewritten. The one
			// exception to "byte-identical": an APC the scanner classified
			// dropMalformed is consumed upstream and never reaches here as a
			// chunk at all, so relay-only mode does not forward it either —
			// that is the #319-class protection, not a gap in this guarantee.
			out = append(out, c.Raw...)
			continue
		}
		var usedRemote, usedLocal string
		q, drop, err := rewrite(c.Seq, func(remote string) (string, error) {
			oc, ok := outcomes[remote]
			if !ok {
				// By construction unreachable: chunkPaths collects every
				// decodable t=f/t=t path in the batch, and rewrite only calls
				// this for those.
				return "", fmt.Errorf("graphics: no batch outcome for %s", remote)
			}
			usedRemote, usedLocal = remote, oc.local
			return oc.local, oc.err
		})
		if drop || q == nil {
			if err != nil {
				p.logf("graphics: dropped i=%s: %v", c.Seq.Get("i"), err)
			} else {
				p.logf("graphics: dropped i=%s (t=%s cannot cross hosts)", c.Seq.Get("i"), c.Seq.Get("t"))
			}
			continue
		}
		if q.Get("a") == "d" {
			if id := q.Get("i"); id != "" {
				p.evict(id)
			} else {
				switch q.Get("d") {
				case "A", "a":
					// Bulk delete: clear every retained id so a later re-seed
					// cannot resurrect images the sender already killed.
					p.retain = make(map[string]*retained)
					p.order = nil
					clear(p.misses)
					clear(p.deferred)
				}
			}
		}
		wrapped := q.EncodeWrapped()
		if isStore(q) {
			if q.Get("m") == "1" {
				// Replay would re-emit the head without its continuation
				// chunks, leaving the terminal's chain open to swallow the
				// next store. The upload also replaces whatever was retained.
				p.evict(q.Get("i"))
				out = append(out, wrapped...)
				continue
			}
			p.retainStore(q.Get("i"), usedRemote, usedLocal, q, wrapped)
		}
		out = append(out, wrapped...)
	}
	return out
}

// fetchOutcome is one path's result in a batch fetch.
type fetchOutcome struct {
	local string
	err   error
}

// chunkPaths returns every distinct t=f/t=t payload path in the batch.
// Sequences whose payload is not base64 are skipped here; rewrite's own policy
// drops them, which is also what keeps the outcome map complete for every path
// the rewrite loop can ask about.
func chunkPaths(chunks []Chunk) []string {
	var paths []string
	seen := map[string]struct{}{}
	for _, c := range chunks {
		q := c.Seq
		if q == nil {
			continue
		}
		if t := q.Get("t"); t != "f" && t != "t" {
			continue
		}
		remote, err := base64.StdEncoding.DecodeString(string(q.Payload))
		if err != nil {
			continue
		}
		if _, dup := seen[string(remote)]; !dup {
			seen[string(remote)] = struct{}{}
			paths = append(paths, string(remote))
		}
	}
	return paths
}

// localizePaths localises every path in one go — concurrently when the
// localizer implements BatchLocalizer (the production SSHFetcher does),
// sequentially under the same shared deadline otherwise.
func (p *Proxy) localizePaths(ctx context.Context, paths []string) map[string]fetchOutcome {
	if len(paths) == 0 {
		return nil
	}
	outcomes := make(map[string]fetchOutcome, len(paths))
	if bl, ok := p.loc.(BatchLocalizer); ok {
		locals, errs := bl.LocalizeBatch(ctx, paths)
		for i, path := range paths {
			outcomes[path] = fetchOutcome{locals[i], errs[i]}
		}
		return outcomes
	}
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			outcomes[path] = fetchOutcome{err: err}
			continue
		}
		local, err := p.loc.Localize(ctx, path)
		outcomes[path] = fetchOutcome{local, err}
	}
	return outcomes
}

// Replay returns the retained localised stores in oldest-to-newest id order,
// ready to write immediately before a FrameSeed. It must precede the seed: a
// placeholder (U=1 virtual) store only resolves its image once the cell
// carrying it is painted, so the store needs to already be in the terminal's
// cache when the seed repaints. A store whose local cache file vanished while
// the pane was hidden is re-localised first, so Replay may block for at most
// p.timeout, like Filter, and only in that case. A store the remote can no
// longer serve is evicted; a transient failure keeps it for the next replay
// and omits it from this one. With a retry hook set, that miss also starts a
// background waiter whose success calls the hook, so the owner can replay
// again without waiting for another reveal.
func (p *Proxy) Replay() []byte {
	skip := p.relocaliseVanished()
	var out []byte
	for _, id := range p.order {
		if e, ok := p.retain[id]; ok && !skip[id] {
			out = append(out, e.wrapped...)
		}
	}
	return out
}

// relocaliseVanished refetches every retained file-backed store whose local
// file is gone and returns the ids to leave out of this replay. A file a
// waiter already fetched for the entry is used without a round-trip, and a
// path an outstanding waiter covers is left out without fetching or counting
// a miss: that waiter's hook brings the next replay.
func (p *Proxy) relocaliseVanished() map[string]bool {
	if p.loc == nil {
		return nil
	}
	p.retry.mu.Lock()
	if len(p.retry.ready) > 0 {
		live := make(map[*retained]bool, len(p.retain))
		for _, e := range p.retain {
			live[e] = true
		}
		maps.DeleteFunc(p.retry.ready, func(e *retained, _ string) bool { return !live[e] })
	}
	ready := maps.Clone(p.retry.ready)
	waiting := maps.Clone(p.retry.waiting)
	p.retry.mu.Unlock()

	skip := map[string]bool{}
	var consumed []*retained // entries whose ready key this replay settles
	var missing []string
	for _, id := range p.order {
		e, ok := p.retain[id]
		if !ok || e.local == "" {
			continue
		}
		if _, err := os.Stat(e.local); err == nil {
			// A fetch that rewrote the same cache path (unchanged remote file)
			// lands here too, so this settles the retry as a success.
			p.settled(id)
			if _, ok := ready[e]; ok {
				consumed = append(consumed, e)
			}
			continue
		}
		if local, ok := ready[e]; ok {
			consumed = append(consumed, e)
			if _, err := os.Stat(local); err == nil {
				p.relocalised(id, e, local)
				continue
			}
		}
		if waiting[e.remote] {
			skip[id] = true
			p.deferred[id] = true
			continue
		}
		if !slices.Contains(missing, e.remote) {
			missing = append(missing, e.remote)
		}
	}
	var outcomes map[string]fetchOutcome
	if len(missing) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
		outcomes = p.localizePaths(ctx, missing)
		cancel()
	}

	var batch []waitItem
	for _, id := range slices.Clone(p.order) {
		e, ok := p.retain[id]
		if !ok || e.local == "" || skip[id] {
			continue
		}
		if _, err := os.Stat(e.local); err == nil {
			p.settled(id)
			if _, ok := ready[e]; ok {
				consumed = append(consumed, e)
			}
			continue
		}
		oc, ok := outcomes[e.remote]
		switch {
		case !ok:
			// Vanished after the first pass: not fetched this time, so a
			// waiter or the next replay picks it up rather than a zero
			// outcome blanking its path.
		case oc.err == nil:
			consumed = append(consumed, e)
			p.relocalised(id, e, oc.local)
			continue
		case errors.Is(oc.err, errUnfetchable):
			p.evict(id)
			p.logf("graphics: replay dropped i=%s: %v", id, oc.err)
			continue
		default:
			p.logf("graphics: replay deferred i=%s: %v", id, oc.err)
		}
		skip[id] = true
		p.misses[id]++
		if p.misses[id] > maxReplayRetries {
			delete(p.deferred, id)
			p.logf("graphics: replay retries exhausted i=%s", id)
			continue
		}
		batch = append(batch, waitItem{e.remote, e})
		p.deferred[id] = true
	}
	if len(consumed) > 0 {
		p.retry.mu.Lock()
		for _, e := range consumed {
			delete(p.retry.ready, e)
		}
		p.retry.mu.Unlock()
	}
	if len(batch) > 0 {
		p.startWaiter(batch)
	}
	return skip
}

// relocalised points entry e (id) at its fresh local file.
func (p *Proxy) relocalised(id string, e *retained, local string) {
	cp := e.seq
	cp.Payload = []byte(base64.StdEncoding.EncodeToString([]byte(local)))
	e.local, e.seq, e.wrapped = local, cp, cp.EncodeWrapped()
	p.settled(id)
}

// settled ends id's replay retry: its store replays from a present file.
func (p *Proxy) settled(id string) {
	delete(p.misses, id)
	delete(p.deferred, id)
}

// startWaiter fetches one replay's missed batch in the background and calls
// the retry hook once if any of it lands. Going through localizePaths joins a
// still-in-flight detached fetch instead of starting a second ssh for it. The
// goroutine touches only retry (under its lock) and loc, never pump state.
func (p *Proxy) startWaiter(batch []waitItem) {
	p.retry.mu.Lock()
	if p.retry.hook == nil || p.retry.closed {
		p.retry.mu.Unlock()
		return
	}
	var items []waitItem
	var remotes []string
	for _, it := range batch {
		ours := slices.Contains(remotes, it.remote)
		if !ours && p.retry.waiting[it.remote] {
			continue
		}
		items = append(items, it)
		if !ours {
			remotes = append(remotes, it.remote)
			p.retry.waiting[it.remote] = true
		}
	}
	ctx := p.retry.ctx
	p.retry.mu.Unlock()
	if len(items) == 0 {
		return
	}
	go func() {
		wctx, cancel := context.WithTimeout(ctx, bgFetchTimeout)
		outcomes := p.localizePaths(wctx, remotes)
		cancel()
		p.retry.mu.Lock()
		if p.retry.closed {
			p.retry.mu.Unlock()
			return
		}
		for _, r := range remotes {
			delete(p.retry.waiting, r)
		}
		landed := 0
		for _, it := range items {
			if oc, ok := outcomes[it.remote]; ok && oc.err == nil {
				p.retry.ready[it.e] = oc.local
				landed++
			}
		}
		hook := p.retry.hook
		p.retry.mu.Unlock()
		if landed > 0 {
			hook()
		}
	}()
}

// Retained reports whether any store is currently retained for replay.
// Pump-confined like Replay.
func (p *Proxy) Retained() bool {
	return len(p.order) > 0
}

func (p *Proxy) retainStore(id, remote, local string, q *Seq, wrapped []byte) {
	if id == "" {
		return
	}
	if _, ok := p.retain[id]; ok {
		p.removeFromOrder(id)
	} else if len(p.order) >= p.retainCap {
		p.evict(p.order[0])
	}
	seq := *q
	seq.Keys = slices.Clone(q.Keys)
	seq.Payload = slices.Clone(q.Payload)
	p.retain[id] = &retained{remote: remote, local: local, seq: seq, wrapped: slices.Clone(wrapped)}
	p.order = append(p.order, id)
	// The old entry's ready file, if any, is pruned at the next Replay.
	delete(p.misses, id)
	delete(p.deferred, id)
}

func (p *Proxy) evict(id string) {
	if id == "" {
		return
	}
	delete(p.retain, id)
	p.removeFromOrder(id)
	delete(p.misses, id)
	delete(p.deferred, id)
}

func (p *Proxy) removeFromOrder(id string) {
	for i, v := range p.order {
		if v == id {
			p.order = append(p.order[:i], p.order[i+1:]...)
			return
		}
	}
}

// Close flushes any held partial sequence so it isn't swallowed when the pane
// goes away, drops retained replay state with the pane, and stops every
// outstanding waiter. The closed flag, checked by a waiter under the same
// lock, keeps a success racing the cancel from refilling ready. A hook the
// waiter already took may still fire once after Close, so the owner must
// tolerate that (the daemon's sink does: a closed sink is never claimable).
func (p *Proxy) Close() []byte {
	var out []byte
	for _, c := range p.sc.Flush() {
		out = append(out, c.Literal...)
	}
	p.retain = make(map[string]*retained)
	p.order = nil
	clear(p.misses)
	clear(p.deferred)
	p.retry.mu.Lock()
	p.retry.closed = true
	if p.retry.cancel != nil {
		p.retry.cancel()
	}
	p.retry.ready = nil
	p.retry.waiting = nil
	p.retry.mu.Unlock()
	return out
}
