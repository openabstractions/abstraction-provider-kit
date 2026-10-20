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
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	storagepack "github.com/openabstractions/abstraction-storage/go/modelpack"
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
func fillAllocations(ctx context.Context, d *deviceForm, src io.ReaderAt, records *modelfiles.SpanRecords) (chunks [][sha256.Size]byte, behind func(context.Context) error, err error) {
	// The fill's read buffers go back to the system when it ends, so
	// nothing of them stays with the holding.
	defer debug.FreeOSMemory()
	p := d.part
	n := spanCount(p.Length)
	want, _ := recordFor(records, p, d.binding)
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
	if want != nil {
		if modelfiles.BindingJournaled(d.binding) {
			return chunkDigests(want, p.Length), nil, nil
		}
		// A binding without a change journal can read the same after a
		// write, so the record holds only with the proof behind the load:
		// the spans the fill read were checked against it as they came,
		// and the proof reads the rest.
		return chunkDigests(want, p.Length), func(ctx context.Context) error {
			return proveUnread(ctx, src, p, want, seen)
		}, nil
	}
	return chunkDigests(spans, p.Length), func(ctx context.Context) error {
		return proveBehind(ctx, src, p, spans, seen, records, d.rebind)
	}, nil
}

func spanCount(length int64) int64 { return (length + spanBytes - 1) / spanBytes }

// recordFor answers the span digests OA's record holds for p's object, when
// the record is trusted for the file binding names: a file changed while
// nobody held it reads another binding and is proven again. records may be
// nil.
func recordFor(records *modelfiles.SpanRecords, p Part, binding string) ([][sha256.Size]byte, bool) {
	if records == nil {
		return nil, false
	}
	n := spanCount(p.Length)
	rec, ok := records.Lookup(p.Digest)
	if !ok || rec.Length != p.Length || int64(len(rec.Spans)) != n || !rec.Holds(binding) {
		return nil, false
	}
	want := make([][sha256.Size]byte, n)
	for i, s := range rec.Spans {
		b, err := hex.DecodeString(s)
		if err != nil || len(b) != sha256.Size {
			return nil, false
		}
		want[i] = [sha256.Size]byte(b)
	}
	return want, true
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
// lanes must read the same on both, and with want every span digest must
// equal want's.
func fillLanes(ctx context.Context, d *deviceForm, src io.ReaderAt, lanes []fillLane, spans, want [][sha256.Size]byte) ([]bool, error) {
	var mu sync.Mutex
	seen := make([]bool, len(spans))
	put := func(i int64, sum [sha256.Size]byte) error {
		if want != nil && sum != want[i] {
			return fmt.Errorf("%w: span %d of the weights differs from OA's record", modelfiles.ErrDigest, i)
		}
		mu.Lock()
		defer mu.Unlock()
		if seen[i] && spans[i] != sum {
			return fmt.Errorf("%w: span %d of the weights read differently on two lanes", modelfiles.ErrDigest, i)
		}
		seen[i], spans[i] = true, sum
		return nil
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
	streams := min(runtime.GOMAXPROCS(0), len(lanes))
	d.allowed.Store(int64(streams))
	if d.buffers != nil {
		var lost <-chan struct{}
		var release func()
		streams, lost, release = d.buffers(streams, fillPiece)
		defer release()
		d.allowed.Store(int64(streams))
		if lost != nil {
			select {
			case <-lost:
				// A lease lost already leaves one stream from the start.
				d.allowed.Store(1)
			default:
				shrunk := make(chan struct{})
				defer close(shrunk)
				go func() {
					select {
					case <-lost:
						d.allowed.Store(1)
						wake()
					case <-shrunk:
					}
				}()
			}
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
				if !lanes[next].alloc.ready {
					turn.Wait()
					continue
				}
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
	errs := make([]error, streams)
	var wg sync.WaitGroup
	for w := range streams {
		wg.Go(func() {
			// A stream past the allowed count gives its lane's rest back
			// after the piece it reads, and its buffer with it.
			keep := func() bool { return int64(w) < d.allowed.Load() }
			buf := make([]byte, fillPiece)
			for {
				r, ok := take(w)
				if !ok {
					return
				}
				rest, err := fillLaneOf(d, src, r, buf, put, &stop, keep)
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

// fillLaneOf reads r in fillPiece reads into buf. Each read's part bytes
// are uploaded first, then the same bytes are hashed into the part's own
// digest and the digests of the spans the read holds. When keep answers
// false after a read, the rest of the lane is answered, its part digest
// carried with it, for another stream to go on with.
func fillLaneOf(d *deviceForm, src io.ReaderAt, r fillLane, buf []byte, put func(int64, [sha256.Size]byte) error, stop *atomic.Bool, keep func() bool) (*fillLane, error) {
	a := r.alloc
	part := r.part
	if part == nil {
		part = sha256.New()
	}
	for lo := r.lo; lo < r.hi; {
		if stop.Load() {
			return nil, nil
		}
		hi := min(lo+fillPiece, r.hi)
		b := buf[:hi-lo]
		began := time.Now()
		if err := readPiece(src, b, lo); err != nil {
			return nil, fmt.Errorf("residency: reading %d bytes at %d: %w", len(b), lo, err)
		}
		read := time.Now()
		d.times.read.Add(int64(read.Sub(began)))
		s, e := max(a.Offset, lo), min(a.Offset+a.Length, hi)
		if s < e {
			if err := d.dev.Upload(a.alloc, s-a.Offset, b[s-lo:e-lo]); err != nil {
				return nil, err
			}
		}
		uploaded := time.Now()
		d.times.upload.Add(int64(uploaded.Sub(read)))
		if s < e {
			part.Write(b[s-lo : e-lo])
		}
		for at := lo; at < hi; at += spanBytes {
			if err := put(at/spanBytes, sha256.Sum256(b[at-lo:min(at+spanBytes, hi)-lo])); err != nil {
				return nil, err
			}
		}
		d.times.hash.Add(int64(time.Since(uploaded)))
		lo = hi
		if lo < r.hi && !keep() {
			return &fillLane{lo: lo, hi: r.hi, alloc: a, part: part}, nil
		}
	}
	a.digest = "sha256:" + hex.EncodeToString(part.Sum(nil))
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

// proveBehind reads the whole object in order on a background-priority
// thread, proves it against its digest and records its spans. Each span the
// fill read (seen) must read the same again, so the bytes uploaded are the
// bytes proven. A mismatch is ErrDigest.
func proveBehind(ctx context.Context, src io.ReaderAt, p Part, filled [][sha256.Size]byte, seen []bool, records *modelfiles.SpanRecords, bind func() string) error {
	defer storagepack.BackgroundThread()()
	defer debug.FreeOSMemory()
	whole := sha256.New()
	spans := make([]string, 0, spanCount(p.Length))
	buf := make([]byte, spanBytes)
	for lo := int64(0); lo < p.Length; lo += spanBytes {
		if err := ctx.Err(); err != nil {
			return err
		}
		b := buf[:min(spanBytes, p.Length-lo)]
		if _, err := src.ReadAt(b, lo); err != nil {
			return fmt.Errorf("residency: reading %d bytes at %d: %w", len(b), lo, err)
		}
		whole.Write(b)
		sum := sha256.Sum256(b)
		if i := lo / spanBytes; seen[i] && sum != filled[i] {
			return fmt.Errorf("%w: span %d of the weights read differently for the fill and its proof", modelfiles.ErrDigest, i)
		}
		spans = append(spans, hex.EncodeToString(sum[:]))
	}
	if "sha256:"+hex.EncodeToString(whole.Sum(nil)) != p.Digest {
		return fmt.Errorf("%w: the weights' bytes are not their published digest", modelfiles.ErrDigest)
	}
	if records != nil {
		//unchecked: the record only spares a later fill its proof behind the load
		rec := modelfiles.SpanRecord{Digest: p.Digest, Length: p.Length, Spans: spans}
		if binding := bind(); binding != "" {
			rec.Bindings = []string{binding}
		}
		records.Put(rec)
	}
	return nil
}

// proveUnread proves a recorded object's spans the fill did not read
// against the record, in order on a background-priority thread. With the
// spans the fill checked as it read them, every byte is the record's, and
// the record was proven against the object's digest when it was made.
func proveUnread(ctx context.Context, src io.ReaderAt, p Part, want [][sha256.Size]byte, seen []bool) error {
	defer storagepack.BackgroundThread()()
	defer debug.FreeOSMemory()
	buf := make([]byte, spanBytes)
	for i, read := range seen {
		if read {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		lo := int64(i) * spanBytes
		b := buf[:min(spanBytes, p.Length-lo)]
		if _, err := src.ReadAt(b, lo); err != nil {
			return fmt.Errorf("residency: reading %d bytes at %d: %w", len(b), lo, err)
		}
		if sha256.Sum256(b) != want[i] {
			return fmt.Errorf("%w: span %d of the weights differs from OA's record", modelfiles.ErrDigest, i)
		}
	}
	return nil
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
