package residency

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
)

// fillPiece is one read and one upload of a fill: one span, which the read
// hashes whole. It divides a chunk (ChunkBytes).
const fillPiece = spanBytes

// spanBytes is the length of one span of OA's span record.
const spanBytes = modelfiles.ChunkSize

// fillAllocations uploads every allocation of d from src, the held file,
// reading only the bytes the device parts hold. A model proven
// once is trusted, and its load waits for no proof: each read is uploaded
// as it arrives, and the same bytes are hashed beside it for the part's own
// digest and for the spans they hold. A recorded object's spans are
// compared with its record; the bytes no device part holds, the
// lookup table among them, are not read at load. An unrecorded object's
// whole-object proof is behind: fillAllocations answers it as a function
// that re-reads the object in order at background priority, proves it
// against its digest and records its spans; nil when the object is
// recorded. The chunk digests of the re-check are taken from the span
// digests. records may be nil.
func fillAllocations(ctx context.Context, d *deviceForm, src io.ReaderAt, records *storagefiles.SpanRecords) (chunks [][sha256.Size]byte, behind func(context.Context) error, err error) {
	p := d.part
	n := spanCount(p.Length)
	want, rec, bound := d.spanRecord(records).spans()
	// A recorded object's lanes start and end on span edges; an
	// unrecorded one's on chunk edges, so every chunk that holds a device
	// byte has all its spans read for the re-check's chunk digest.
	align := int64(ChunkBytes)
	if want != nil {
		align = spanBytes
	}
	spans := make([][sha256.Size]byte, n)
	seen, err := fillLanes(ctx, d, src, laneRuns(d.allocs, p.Length, align), spans, want)
	if err != nil {
		return nil, nil, err
	}
	if want != nil && d.mismatched.Load() {
		// A span the fill read differs from the record. The fill went on,
		// and the whole object is hashed from disk before anything is
		// marked: the object, the record or the copy in memory is wrong.
		merged := slices.Clone(want)
		for i, read := range seen {
			if read {
				merged[i] = spans[i]
			}
		}
		return chunkDigests(merged, p.Length), func(ctx context.Context) error {
			return passWhole(ctx, d, src, spans, seen, want, records)
		}, nil
	}
	if want != nil {
		if bound && modelfiles.BindingJournaled(d.binding) {
			return chunkDigests(want, p.Length), nil, nil
		}
		// A record that does not name this file as it is now (one of an
		// earlier release, a model seen for the first time, a file written
		// since), or a binding without a change journal, holds only with
		// the proof behind the load: the spans the fill read were checked
		// against the record as they came, and the proof reads the rest.
		// Only then does the record name this file.
		return chunkDigests(want, p.Length), func(ctx context.Context) error {
			if err := proveUnread(ctx, d, src, want, seen); errors.Is(err, modelfiles.ErrDigest) {
				return passWhole(ctx, d, src, spans, seen, want, records)
			} else if err != nil {
				return err
			}
			if !bound && records != nil {
				if binding := d.rebind(); binding != "" {
					rec.Bindings = []string{binding}
					d.putRecord(ctx, records, rec)
				}
			}
			return nil
		}, nil
	}
	return chunkDigests(spans, p.Length), func(ctx context.Context) error {
		return passWhole(ctx, d, src, spans, seen, nil, records)
	}, nil
}

func spanCount(length int64) int64 { return (length + spanBytes - 1) / spanBytes }

// spanRead is one read of a form's span record, taken once per fill.
type spanRead struct {
	want  [][sha256.Size]byte
	rec   storagefiles.SpanRecord
	bound bool
	// found is set when a record of the digest exists, of these bytes or
	// of others.
	found bool
}

func (s *spanRead) spans() ([][sha256.Size]byte, storagefiles.SpanRecord, bool) {
	return s.want, s.rec, s.bound
}

// spanRecord answers d's span record from records, read on the first call
// of d's fill and kept for the rest of it.
func (d *deviceForm) spanRecord(records *storagefiles.SpanRecords) *spanRead {
	if d.record != nil {
		return d.record
	}
	r := &spanRead{}
	if records != nil {
		var found storagefiles.SpanRecord
		found, r.found = records.Lookup(d.part.Digest)
		r.want, r.rec, r.bound = spansOf(found, r.found, d.part, d.binding)
	}
	d.record = r
	return r
}

// spansOf answers the span digests OA's record rec, found when ok, holds for p's object,
// the record, and whether it names the file binding names. A record of the
// object's length and span count is OA's own hash of the object, so the
// fill may check the spans it reads against it whatever file it names; a
// file changed while nobody held it reads another binding, and the spans
// the fill does not read are then proven behind the load.
func spansOf(rec storagefiles.SpanRecord, ok bool, p Part, binding string) ([][sha256.Size]byte, storagefiles.SpanRecord, bool) {
	n := spanCount(p.Length)
	if !ok || rec.Length != p.Length || int64(len(rec.Spans)) != n {
		return nil, storagefiles.SpanRecord{}, false
	}
	want := make([][sha256.Size]byte, n)
	for i, s := range rec.Spans {
		b, err := hex.DecodeString(s)
		if err != nil || len(b) != sha256.Size {
			return nil, storagefiles.SpanRecord{}, false
		}
		want[i] = [sha256.Size]byte(b)
	}
	return want, rec, rec.Holds(binding)
}

// fillTimes sums, over every fill stream, the time spent reading, uploading
// and hashing, for the fill's one log line.
type fillTimes struct {
	read, upload, hash atomic.Int64
	streams            int
	// allocs is each allocation's time, in order, made beside the reads.
	allocs []time.Duration
}

func (f *fillTimes) String() string {
	ms := func(v *atomic.Int64) int64 { return time.Duration(v.Load()).Milliseconds() }
	s := fmt.Sprintf("%d streams; summed over them: read %d ms, upload %d ms, hash %d ms", f.streams, ms(&f.read), ms(&f.upload), ms(&f.hash))
	if len(f.allocs) > 0 {
		each := make([]string, len(f.allocs))
		for i, d := range f.allocs {
			each[i] = strconv.FormatInt(d.Milliseconds(), 10)
		}
		s += fmt.Sprintf("; allocations in turn, ms each: %s", strings.Join(each, " "))
	}
	return s
}

// fillLane is one device part's run of the object, widened to align: one
// goroutine reads it in order.
type fillLane struct {
	lo, hi int64
	alloc  *deviceAlloc
	// part is the digest of the allocation's bytes before lo, nil at its
	// start; a lane given back mid-way carries it on.
	part hash.Hash
	// differs is set once the lane read a span other than its record; a
	// lane given back mid-way carries it on.
	differs bool
}

// laneRuns answers each device part's run widened to align's edges, in
// order. A span or chunk two parts share is on both parts' lanes.
func laneRuns(allocs []*deviceAlloc, length, align int64) []fillLane {
	out := make([]fillLane, 0, len(allocs))
	for _, a := range allocs {
		lo := a.Offset / align * align
		hi := min((a.Offset+a.Length+align-1)/align*align, length)
		out = append(out, fillLane{lo: lo, hi: hi, alloc: a})
	}
	return out
}

// fillLanes reads the lanes on one goroutine per lane, at most one per
// processor and as many as the memory for their buffers allows
// (deviceForm.buffers); a memory lease that is lost leaves one. spans gets
// each span digest a lane takes, and seen marks them; a span read on two
// lanes must read the same on both. With want, a span digest other than
// want's sets d.mismatched and the fill goes on: the proof behind the load
// decides what is wrong.
func fillLanes(ctx context.Context, d *deviceForm, src io.ReaderAt, lanes []fillLane, spans, want [][sha256.Size]byte) ([]bool, error) {
	var mu sync.Mutex
	seen := make([]bool, len(spans))
	put := func(i int64, sum [sha256.Size]byte) (bool, error) {
		differs := want != nil && sum != want[i]
		if differs {
			d.mismatched.Store(true)
		}
		mu.Lock()
		defer mu.Unlock()
		if seen[i] && spans[i] != sum {
			return differs, fmt.Errorf("%w: span %d of the weights read differently on two lanes", modelfiles.ErrDigest, i)
		}
		seen[i], spans[i] = true, sum
		return differs, nil
	}
	// The lanes no stream holds: those not begun, then the rests of lanes
	// a stream gave back when its buffer's memory was taken back. busy
	// counts the lanes streams hold; a rest comes back only from one.
	var next int
	var rests []fillLane
	busy := 0
	var stop atomic.Bool
	var queue sync.Mutex
	turn := sync.NewCond(&queue)
	wake := func() {
		queue.Lock()
		turn.Broadcast()
		queue.Unlock()
	}
	stopped := context.AfterFunc(ctx, func() {
		stop.Store(true)
		wake()
	})
	defer stopped()
	// Each stream asks for two buffers: one being read while the other is
	// uploaded and hashed, so the disk keeps a read of every stream in
	// flight. Memory for fewer gives one buffer to each stream first, as a
	// fill had before, then fewer streams.
	streams := min(runtime.GOMAXPROCS(0), len(lanes))
	pieces := 2 * streams
	var lost <-chan struct{}
	if d.buffers != nil {
		var release func()
		pieces, lost, release = d.buffers(pieces, fillPiece)
		defer release()
	}
	streams = max(1, min(streams, pieces))
	d.allowed.Store(int64(streams))
	d.depth.Store(int64(max(1, pieces/streams)))
	if lost != nil {
		select {
		case <-lost:
			// A lease lost already leaves one stream of one buffer from
			// the start.
			d.allowed.Store(1)
			d.depth.Store(1)
		default:
			shrunk := make(chan struct{})
			defer close(shrunk)
			go func() {
				select {
				case <-lost:
					d.allowed.Store(1)
					d.depth.Store(1)
					wake()
				case <-shrunk:
				}
			}()
		}
	}
	d.times.streams = streams
	// The allocations are made in order beside the reads; a lane is taken
	// once its part's allocation is made.
	var allocErr error
	allocated := make(chan struct{})
	if d.allocate == nil {
		for _, a := range d.allocs {
			a.ready = true
		}
		close(allocated)
	} else {
		go func() {
			defer close(allocated)
			for _, a := range d.allocs {
				if stop.Load() {
					return
				}
				began := time.Now()
				err := d.allocate(a)
				d.times.allocs = append(d.times.allocs, time.Since(began))
				queue.Lock()
				if err != nil {
					allocErr = err
					stop.Store(true)
				}
				a.ready = err == nil
				turn.Broadcast()
				queue.Unlock()
				if err != nil {
					return
				}
			}
		}()
	}
	take := func(w int) (fillLane, bool) {
		queue.Lock()
		defer queue.Unlock()
		for {
			if stop.Load() || int64(w) >= d.allowed.Load() {
				return fillLane{}, false
			}
			if n := len(rests); n > 0 {
				r := rests[n-1]
				rests, busy = rests[:n-1], busy+1
				return r, true
			}
			if next < len(lanes) {
				// A lane is taken before its allocation is made: its first
				// reads need no device memory; its uploads wait (allocated).
				next, busy = next+1, busy+1
				return lanes[next-1], true
			}
			if busy == 0 {
				return fillLane{}, false
			}
			// A stream still holds a lane and may give its rest back.
			turn.Wait()
		}
	}
	done := func(rest *fillLane) {
		queue.Lock()
		busy--
		if rest != nil {
			rests = append(rests, *rest)
		}
		turn.Broadcast()
		queue.Unlock()
	}
	// allocated waits until a's allocation is made; false once the fill
	// stops first.
	allocatedFor := func(a *deviceAlloc) bool {
		queue.Lock()
		defer queue.Unlock()
		for !a.ready {
			if stop.Load() {
				return false
			}
			turn.Wait()
		}
		return true
	}
	errs := make([]error, streams)
	var wg sync.WaitGroup
	for w := range streams {
		wg.Go(func() {
			// A stream past the allowed count gives its lane's rest back
			// after the piece it uploads, and its buffers with it.
			keep := func() bool { return int64(w) < d.allowed.Load() }
			ring := &pieceRing{depth: &d.depth}
			for {
				r, ok := take(w)
				if !ok {
					return
				}
				rest, err := fillLaneOf(d, src, r, ring, put, &stop, keep, allocatedFor)
				if err != nil {
					errs[w] = err
					stop.Store(true)
				}
				done(rest)
				if err != nil {
					return
				}
			}
		})
	}
	wg.Wait()
	<-allocated
	if allocErr != nil {
		// The allocation's own error says why; the reads it stopped add
		// nothing.
		return seen, allocErr
	}
	if err := ctx.Err(); err != nil {
		errs = append(errs, err)
	}
	return seen, errors.Join(errs...)
}

// pieceRing is one stream's read buffers, kept across its lanes: as many
// as depth allows, made as they are first needed.
type pieceRing struct {
	depth *atomic.Int64
	bufs  [][]byte
}

// take answers a buffer for a read: a kept one, or a new one while the
// ring holds fewer than depth.
func (g *pieceRing) take(made int) ([]byte, bool) {
	if n := len(g.bufs); n > 0 {
		b := g.bufs[n-1]
		g.bufs = g.bufs[:n-1]
		return b, true
	}
	if int64(made) < max(1, g.depth.Load()) {
		return make([]byte, fillPiece), true
	}
	return nil, false
}

// readPieceResult is one piece a lane's reader read.
type readPieceResult struct {
	lo, hi int64
	b      []byte
	err    error
}

// fillLaneOf reads r in fillPiece reads. A reader reads ahead into the
// ring's buffers while each read before it is uploaded, then hashed into
// the part's own digest and the digests of the spans it holds, in the
// lane's order. Reads need no device memory, so they begin before the
// lane's allocation is made; the first upload waits for it (allocated).
// When keep answers false after an upload, the rest of the lane is
// answered, its part digest carried with it, for another stream to go on
// with; a read ahead of it is dropped. No buffer is used again before the
// read into it has ended.
func fillLaneOf(d *deviceForm, src io.ReaderAt, r fillLane, ring *pieceRing, put func(int64, [sha256.Size]byte) (bool, error), stop *atomic.Bool, keep func() bool, allocated func(*deviceAlloc) bool) (*fillLane, error) {
	a := r.alloc
	part := r.part
	differs := r.differs
	if part == nil {
		part = sha256.New()
	}
	// free carries buffers back to the reader; done carries read pieces
	// to this goroutine. Each holds every buffer the ring may make, so no
	// send waits.
	limit := int(max(1, ring.depth.Load()))
	free := make(chan []byte, limit)
	done := make(chan readPieceResult, limit)
	quit := make(chan struct{})
	// made counts the buffers the reader took from the ring for this lane;
	// retired those the uploads kept back after the ring's depth fell.
	var made atomic.Int64
	retired := int64(0)
	var reader sync.WaitGroup
	reader.Go(func() {
		defer close(done)
		for lo := r.lo; lo < r.hi; {
			var b []byte
			ok := false
			if n := made.Load(); n < int64(limit) {
				if b, ok = ring.take(int(n)); ok {
					made.Add(1)
				}
			}
			if !ok {
				select {
				case b = <-free:
				case <-quit:
					return
				}
			}
			if stop.Load() {
				ring.bufs = append(ring.bufs, b)
				return
			}
			hi := min(lo+fillPiece, r.hi)
			began := time.Now()
			err := readPiece(src, b[:hi-lo], lo)
			d.times.read.Add(int64(time.Since(began)))
			if err != nil {
				err = fmt.Errorf("residency: reading %d bytes at %d: %w", hi-lo, lo, err)
			}
			done <- readPieceResult{lo: lo, hi: hi, b: b, err: err}
			if err != nil {
				return
			}
			lo = hi
		}
	})
	// The reader ends before any of its buffers goes back to the ring.
	held := [][]byte{}
	defer func() {
		close(quit)
		reader.Wait()
		for p := range done {
			held = append(held, p.b)
		}
		for {
			select {
			case b := <-free:
				held = append(held, b)
				continue
			default:
			}
			break
		}
		// A ring kept past a lost lease keeps no more than depth.
		for _, b := range held {
			if int64(len(ring.bufs)) < max(1, ring.depth.Load()) {
				ring.bufs = append(ring.bufs, b)
			}
		}
	}()
	waited := false
	for p := range done {
		if p.err != nil {
			held = append(held, p.b)
			return nil, p.err
		}
		if stop.Load() {
			held = append(held, p.b)
			return nil, nil
		}
		b := p.b[:p.hi-p.lo]
		s, e := max(a.Offset, p.lo), min(a.Offset+a.Length, p.hi)
		uploaded := time.Now()
		if s < e {
			if !waited {
				if !allocated(a) {
					held = append(held, p.b)
					return nil, nil
				}
				waited = true
			}
			began := time.Now()
			if err := d.dev.Upload(a.alloc, s-a.Offset, b[s-p.lo:e-p.lo]); err != nil {
				held = append(held, p.b)
				return nil, err
			}
			uploaded = time.Now()
			d.times.upload.Add(int64(uploaded.Sub(began)))
			part.Write(b[s-p.lo : e-p.lo])
		}
		for at := p.lo; at < p.hi; at += spanBytes {
			other, err := put(at/spanBytes, sha256.Sum256(b[at-p.lo:min(at+spanBytes, p.hi)-p.lo]))
			differs = differs || other
			if err != nil {
				held = append(held, p.b)
				return nil, err
			}
		}
		d.times.hash.Add(int64(time.Since(uploaded)))
		// keep is asked before the buffer goes back to the reader: a stream
		// that gives its lane up starts no read past it.
		if p.hi < r.hi && !keep() {
			held = append(held, p.b)
			return &fillLane{lo: p.hi, hi: r.hi, alloc: a, part: part, differs: differs}, nil
		}
		// A lease lost during the lane leaves the stream that goes on with
		// it one buffer: a buffer past the ring's depth goes back to no read.
		if made.Load()-retired > max(1, ring.depth.Load()) {
			retired++
			held = append(held, p.b)
			continue
		}
		free <- p.b
	}
	if !waited && !allocated(a) {
		return nil, nil
	}
	a.digest = "sha256:" + hex.EncodeToString(part.Sum(nil))
	if differs {
		// A lane that read a span other than its record is neither filled
		// nor ready: its ready pipes wait for the proof behind the load.
		d.laneHeld(a)
		return nil, nil
	}
	d.laneFilled(a)
	return nil, nil
}

// pieceReader reads a fill's piece in one copy into p. The held file reads
// it through a view of its section (heldFile.readPiece).
type pieceReader interface {
	readPiece(p []byte, off int64) error
}

// readPiece fills b with src's bytes at off: through src's own piece read
// when it has one, else ReadAt.
func readPiece(src io.ReaderAt, b []byte, off int64) error {
	if r, ok := src.(pieceReader); ok {
		return r.readPiece(b, off)
	}
	_, err := src.ReadAt(b, off)
	return err
}

// errHoldingDiffers is a proof whose object read from disk is its digest
// while the bytes the fill uploaded differ from it: the copy in memory is
// damaged, and the file is good.
var errHoldingDiffers = errors.New("residency: the copy in memory differs from its file")

// passWhole hashes the whole object from disk against its digest, and each
// span beside it, on the fill's parallel streams. Its outcome:
//   - the object is not its digest: ErrDigest, the object is damaged;
//   - a span the fill read (seen) differs from the same span on disk:
//     errHoldingDiffers, the copy in memory is damaged;
//   - a span differs from want, the record: the record is wrong, and it is
//     written again from this pass;
//   - otherwise every byte is proven, and the record names the file.
//
// The record written is bound to the binding read from the held handle.
// A read error answers errProofRead.
func passWhole(ctx context.Context, d *deviceForm, src io.ReaderAt, filled [][sha256.Size]byte, seen []bool, want [][sha256.Size]byte, records *storagefiles.SpanRecords) error {
	p := d.part
	n := spanCount(p.Length)
	idx := make([]int64, n)
	for i := range idx {
		idx[i] = int64(i)
	}
	disk := make([][sha256.Size]byte, n)
	whole := sha256.New()
	err := readSpans(ctx, src, p.Length, idx, d.urgent, func(i int64, _ []byte, sum [sha256.Size]byte) error {
		disk[i] = sum
		return nil
	}, func(b []byte) { whole.Write(b) })
	if err != nil {
		return err
	}
	if "sha256:"+hex.EncodeToString(whole.Sum(nil)) != p.Digest {
		return fmt.Errorf("%w: the weights' bytes on disk are not their published digest", modelfiles.ErrDigest)
	}
	for i, read := range seen {
		if read && filled[i] != disk[i] {
			return fmt.Errorf("%w: span %d read for the fill differs from the file", errHoldingDiffers, i)
		}
	}
	wrong := -1
	for i := range want {
		if want[i] != disk[i] {
			wrong = i
			break
		}
	}
	if records != nil {
		spans := make([]string, n)
		for i, s := range disk {
			spans[i] = hex.EncodeToString(s[:])
		}
		rec := storagefiles.SpanRecord{Digest: p.Digest, Length: p.Length, Spans: spans}
		if binding := d.rebind(); binding != "" {
			rec.Bindings = []string{binding}
		}
		d.putRecord(ctx, records, rec)
	}
	if wrong >= 0 && d.logf != nil {
		d.logf("residency: the span record of %s was wrong at span %d; the file matches its digest, and the record is written again", p.Digest, wrong)
	}
	return nil
}

// proveUnread proves a recorded object's spans the fill did not read
// against the record, on the fill's parallel streams. With the spans the
// fill checked as it read them, every byte is the record's, and the record
// was proven against the object's digest when it was made. A span other
// than the record's is ErrDigest; the caller then hashes the whole object.
func proveUnread(ctx context.Context, d *deviceForm, src io.ReaderAt, want [][sha256.Size]byte, seen []bool) error {
	var idx []int64
	for i, read := range seen {
		if !read {
			idx = append(idx, int64(i))
		}
	}
	return readSpans(ctx, src, d.part.Length, idx, d.urgent, func(i int64, _ []byte, sum [sha256.Size]byte) error {
		if sum != want[i] {
			return fmt.Errorf("%w: span %d of the weights differs from OA's record", modelfiles.ErrDigest, i)
		}
		return nil
	}, nil)
}

// chunkDigests answers each ChunkBytes chunk's digest: the SHA-256 of its
// spans' digests in order, as spanTree takes it from the chunk's bytes.
func chunkDigests(spans [][sha256.Size]byte, length int64) [][sha256.Size]byte {
	per := int(ChunkBytes / spanBytes)
	out := make([][sha256.Size]byte, (length+ChunkBytes-1)/ChunkBytes)
	for i := range out {
		h := sha256.New()
		for _, s := range spans[i*per : min((i+1)*per, len(spans))] {
			h.Write(s[:])
		}
		h.Sum(out[i][:0])
	}
	return out
}

// spanTree takes a chunk's digest from its bytes written in order from the
// chunk's start: the SHA-256 of each span's SHA-256.
type spanTree struct {
	span hash.Hash
	n    int64
	sums []byte
}

func newSpanTree() *spanTree { return &spanTree{span: sha256.New()} }

func (t *spanTree) Write(b []byte) (int, error) {
	written := len(b)
	for len(b) > 0 {
		k := min(int64(len(b)), spanBytes-t.n)
		t.span.Write(b[:k])
		t.n += k
		b = b[k:]
		if t.n == spanBytes {
			t.sums = t.span.Sum(t.sums)
			t.span.Reset()
			t.n = 0
		}
	}
	return written, nil
}

func (t *spanTree) Sum() [sha256.Size]byte {
	if t.n > 0 {
		t.sums = t.span.Sum(t.sums)
	}
	return sha256.Sum256(t.sums)
}

// putRecord writes a proof's span record: through the lender, which never
// makes the proof wait for it, or with one attempt. The record only spares
// a later fill its proof behind the load.
func (d *deviceForm) putRecord(ctx context.Context, records *storagefiles.SpanRecords, rec storagefiles.SpanRecord) {
	if d.writeRecord != nil {
		d.writeRecord(records, rec)
		return
	}
	//unchecked: the record only spares a later fill its proof behind the load
	records.Put(context.WithoutCancel(ctx), rec)
}
