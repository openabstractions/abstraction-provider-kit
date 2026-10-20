package residency

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
)

// Section access rights (winnt.h) a lent weights mapping carries: map for
// reading and query, nothing more (KIT-MR5, KIT-MR9).
const (
	sectionQuery   = 0x0001
	sectionMapRead = 0x0004
)

// Device is one adapter's device memory as the lender uses it (KIT-MR9 to
// KIT-MR11). residencyd adapts the kit's go/residency/vulkan Device to it;
// tests use a fake. Every method is safe for concurrent use, and one copy is
// in flight on a device at a time.
type Device interface {
	// MaxAllocationSize is the largest single allocation the device makes.
	MaxAllocationSize() int64
	// Allocate makes one exportable allocation of size bytes whose export
	// carries GENERIC_READ alone (KIT-MR10).
	Allocate(size int64) (Allocation, error)
	// FillRange copies n bytes of src at at into a from its byte off, writes
	// each byte it uploads to sink first when sink is not nil, and answers
	// the sha256 of the bytes.
	FillRange(a Allocation, off, n int64, src io.ReaderAt, at int64, sink io.Writer) ([sha256.Size]byte, error)
	// Upload copies b into a from its byte off. The caller has read and
	// hashed b; one fill's goroutines call it at once.
	Upload(a Allocation, off int64, b []byte) error
	// ReadBack copies n bytes of a from off to w, on the re-check queue.
	ReadBack(a Allocation, off, n int64, w io.Writer) error
	// Close frees the device and every allocation still made on it.
	Close() error
}

// Allocation is one exportable device allocation.
type Allocation interface {
	Size() int64
	// Export answers the allocation's NT handle in this process; it stays
	// the allocation's and closes at Free.
	Export() (uintptr, error)
	Free() error
}

// ErrDeviceGone says a device takes no more copies: it was lost, or a copy's
// fence did not signal in time. A Device wraps it around such a failure; the
// lender gives up every holding on that device and opens it again for the
// next fill (KIT-MR11).
var ErrDeviceGone = errors.New("residency: the device takes no more copies")

// deviceAlloc is one device part: whole tensors at Offset of the role's
// object, in one allocation, and the sha256 of its own bytes.
type deviceAlloc struct {
	DevicePart
	alloc Allocation
	// ready is set, under the fill's queue lock, once alloc is made; the
	// fill reads into it from then on.
	ready  bool
	export uintptr
	digest string
}

// deviceForm is a role held in device memory (KIT-MR9): the model file held
// against writing with its read-only file-backed section, which the role's
// mapping part lends, and the allocations its device parts lend, with the
// digest of every 64 MiB chunk of the role's object taken at the fill
// (KIT-MR11). It is freed once it is given up and its last loan has ended:
// the allocations, the file and the card lease.
type deviceForm struct {
	// writeRecord writes a proof's span record without making the proof
	// wait for it; nil writes once.
	writeRecord func(*storagefiles.SpanRecords, storagefiles.SpanRecord)
	part        Part
	file        *heldFile
	dev         Device
	allocs      []*deviceAlloc
	chunks      [][sha256.Size]byte
	// times is the fill's own account of where its time went.
	times fillTimes
	// binding is the held file's identity, "" when it could not be read; a
	// span record is trusted only for the file it names.
	binding string
	// buffers, when set, takes the memory for a fill's read buffers: it
	// answers how many of streams buffers of piece bytes it holds, a
	// channel closed when that memory is taken back, and the release.
	// allowed is how many of the fill's streams may take another lane;
	// depth how many buffers each stream keeps, one being read while
	// another is uploaded and hashed.
	buffers func(streams int, piece int64) (int, <-chan struct{}, func())
	allowed atomic.Int64
	depth   atomic.Int64
	// allocate, when set, makes one allocation; the fill calls it for each
	// part in order and reads into each part as soon as its own allocation
	// is made. Without it every allocation is made before the fill.
	allocate func(*deviceAlloc) error
	// promise is the fill of a form lent while it is filled (promise.go),
	// nil for a form filled before its first loan.
	promise *promiseFill
	// proven is set once every byte of the object is proven: at the fill
	// of a recorded object, or when the proof behind the load ends well.
	proven atomic.Bool
	// disproved is set when the proof behind the load found other bytes,
	// before its borrowers are asked to yield.
	disproved atomic.Bool
	// trusted is set when OA's span record holds the file's journaled
	// binding: the file was proven once on this computer, and a loan made
	// before the fill ends reads p when the fill ends with every span
	// matching the record.
	trusted atomic.Bool
	// record is the form's span record, read once per fill (spanRecord).
	record *spanRead
	// mismatched is set when a span the fill read differs from the record;
	// the proof behind the load then hashes the whole object.
	mismatched atomic.Bool
	// unsettled is set when the proof stopped without a verdict: on
	// battery, or for a read error. Its loans read u.
	unsettled atomic.Bool
	// urgent reports whether a loan waits for the form's proof; the proof
	// runs at normal priority while one does. nil is never.
	urgent func() bool
	// logf is the lender's log.
	logf func(format string, args ...any)
	// settled closes once no proof of the form runs or will run: at a fill
	// that proved every byte, when the proof behind the load ends, or when
	// the form is freed.
	settled    chan struct{}
	settleOnce sync.Once
	// lease is the card lease counting the allocations, "" for none; lost
	// closes when the resource service ends it.
	lease   string
	lost    <-chan struct{}
	release func()

	mu     sync.Mutex
	active int
	given  bool
	freed  bool
}

// fillDevice gives the role p a device form, or answers why it gets none
// (errNoDeviceForm wrapped) and leaves nothing held. budget is the device
// parts a loan of the model may carry beside its other parts.
func (l *Lender) fillDevice(ctx context.Context, model string, p Part, budget int, early bool) (*deviceForm, error) {
	if l.opts.OpenDevice == nil || l.opts.TensorStarts == nil {
		return nil, fmt.Errorf("%w: no device is configured", errNoDeviceForm)
	}
	if budget < 1 {
		return nil, fmt.Errorf("%w: the loan has no room for a device part", errNoDeviceForm)
	}
	began := time.Now()
	file, err := openHeldFile(p.Extent)
	if err != nil {
		return nil, err
	}
	d := &deviceForm{part: p, file: file, logf: l.logf, settled: make(chan struct{}), writeRecord: l.writeRecord}
	d.urgent = func() bool { return l.awaited(d) }
	var journal error
	if d.binding, journal, err = file.binding(); err != nil {
		l.logf("residency: %s's file identity could not be read, so it is proven behind every load: %v", model, err)
	} else if journal != nil && l.journalLogged.CompareAndSwap(false, true) {
		// Once per lender: a volume without a journal answers the same for
		// every file.
		l.logf("residency: %s's file holds no change number, so its record is proven behind every load: %v", model, journal)
	}
	fail := func(err error) (*deviceForm, error) {
		d.free()
		return nil, err
	}
	starts, err := l.opts.TensorStarts(file, p.Length)
	if err != nil {
		return fail(fmt.Errorf("%w: the weights' tensor table: %v", errNoDeviceForm, err))
	}
	tabled := time.Now()
	dev, err := l.device()
	if err != nil {
		return fail(fmt.Errorf("%w: the device: %v", errNoDeviceForm, err))
	}
	opened := time.Now()
	d.dev = dev
	packed, err := PackTensors(starts, p.Length, dev.MaxAllocationSize())
	if err != nil {
		return fail(fmt.Errorf("%w: %v", errNoDeviceForm, err))
	}
	if len(packed) > budget {
		packed = packed[:budget]
	}
	if len(packed) == 0 {
		return fail(fmt.Errorf("%w: no tensor fits one allocation", errNoDeviceForm))
	}
	var total int64
	for _, dp := range packed {
		total += dp.Length
	}
	if l.opts.Hold != nil && l.opts.Card != "" {
		held, err := l.opts.Hold(l.ctx, l.opts.Card, total, holdingLabel(model))
		if err != nil {
			return fail(fmt.Errorf("%w: %s: %v", errNoDeviceForm, l.opts.Card, err))
		}
		d.lease, d.lost, d.release = held.Lease, held.Lost, held.Release
	}
	for _, dp := range packed {
		d.allocs = append(d.allocs, &deviceAlloc{DevicePart: dp})
	}
	// The allocations are made one after another as the fill runs, and
	// each part's reads begin once its own allocation is made.
	d.allocate = func(a *deviceAlloc) error {
		made, err := dev.Allocate(a.Length)
		if err != nil {
			l.deviceFailed(dev, err)
			return fmt.Errorf("%w: an allocation of %d bytes: %v", errNoDeviceForm, a.Length, err)
		}
		a.alloc = made
		if d.promise != nil {
			// A form lent while it is filled lends each allocation as
			// soon as it is made.
			if a.export, err = made.Export(); err != nil {
				return fmt.Errorf("%w: the export: %v", errNoDeviceForm, err)
			}
			d.promise.madeOne()
		}
		return nil
	}
	// The fill uploads each part as it reads it and takes the part's own
	// digest and the chunk digests from the same bytes; an
	// unrecorded object is proven behind the load.
	d.buffers = func(streams int, piece int64) (int, <-chan struct{}, func()) {
		return l.fillBuffers(ctx, model, streams, piece)
	}
	leased := time.Now()
	if _, _, bound := d.spanRecord(l.opts.Records).spans(); bound && modelfiles.BindingJournaled(d.binding) {
		d.trusted.Store(true)
	}
	// A load that is not lent while it fills says why, once per fill.
	switch why := l.notEarly(d); {
	case !early:
		l.logf("residency: %s is lent once its fill ends: the engine takes no promise parts", model)
	case why != "":
		l.logf("residency: %s is lent once its fill ends: %s", model, why)
	default:
		d.promise = newPromiseFill(len(d.allocs))
		return l.fillEarly(ctx, model, d, l.fillLogged(model, d, began, tabled, opened, leased))
	}
	chunks, behind, err := fillAllocations(ctx, d, d.file, l.opts.Records)
	filled := time.Now()
	// The fill's read buffers go back to the system beside the loan, so
	// nothing of them stays with the holding.
	go debug.FreeOSMemory()
	ms := func(a, b time.Time) int64 { return b.Sub(a).Milliseconds() }
	defer func() {
		l.logf("residency: the device form of %s: file and tensor table %d ms, device %d ms, card lease %d ms, allocation and fill %d ms (%s), export %d ms",
			model, ms(began, tabled), ms(tabled, opened), ms(opened, leased), ms(leased, filled), &d.times, ms(filled, time.Now()))
	}()
	if errors.Is(err, errNoDeviceForm) {
		return fail(err)
	}
	if err != nil {
		l.deviceFailed(dev, err)
		return fail(fmt.Errorf("%w: the fill: %v", errNoDeviceForm, err))
	}
	for _, da := range d.allocs {
		if da.export != 0 {
			continue
		}
		if da.export, err = da.alloc.Export(); err != nil {
			return fail(fmt.Errorf("%w: the export: %v", errNoDeviceForm, err))
		}
	}
	d.chunks = chunks
	d.proven.Store(behind == nil)
	if behind != nil {
		l.behind.Go(func() { l.proveBehind(model, d, behind) })
	} else {
		d.settle()
	}
	return d, nil
}

// proveBehind runs an object's proof behind its load and gives its loans
// the outcome. Bytes on disk that are not the object's digest give up the
// holding and mark the file damaged; a copy in memory that differs from a
// good file gives up the holding alone; a proof that stops without a
// verdict, on battery or for a read error, releases the loans unproven and
// the holding keeps serving. The loans of a proven form read p.
func (l *Lender) proveBehind(model string, d *deviceForm, prove func(context.Context) error) {
	// The loans read their release byte after the test hook hears the end.
	defer l.releaseLoans()
	defer d.settle()
	if l.beforeProof != nil {
		l.beforeProof(model)
	}
	var err error
	// The lanes that read a span other than their record get their ready
	// byte only when the whole object proved its digest: the record was
	// wrong. Every other end closes their ready pipes with no byte.
	defer func() { d.settleHeld(err == nil) }()
	// A form whose fill already met a span other than its record is
	// judged on battery too, in background mode.
	if battery, berr := l.onBattery(); berr == nil && battery && !d.mismatched.Load() {
		err = errOnBattery
	} else {
		err = prove(l.ctx)
	}
	if l.proved != nil {
		defer l.proved(model, err)
	}
	switch {
	case err == nil:
		d.proven.Store(true)
		l.logf("residency: %s's weights are proven and recorded", model)
	case errors.Is(err, modelfiles.ErrDigest):
		l.disprove(model, d, err)
		return
	case errors.Is(err, errHoldingDiffers):
		l.holdingDiffers(model, d, err)
		return
	case errors.Is(err, errOnBattery):
		d.unsettled.Store(true)
		l.logf("residency: the proof of %s waits for mains power; its answers end unproven, and the next fill proves it", model)
	case errors.Is(err, errProofRead):
		d.unsettled.Store(true)
		l.logf("residency: the proof of %s (%s) stopped: %v; its answers end unproven, the holding keeps serving, and the next load proves it", model, d.part.Extent.Path, err)
	default:
		d.unsettled.Store(true)
		l.logf("residency: the proof of %s behind its load stopped: %v", model, err)
	}
}

// errOnBattery is a proof deferred because the machine runs from its
// battery.
var errOnBattery = errors.New("residency: the machine runs from its battery")

// onBattery reads the power source; no reading is mains.
func (l *Lender) onBattery() (bool, error) {
	if l.opts.OnBattery == nil {
		return false, nil
	}
	return l.opts.OnBattery()
}

// holdingDiffers gives up the holding whose copy in memory differs from its
// file, which matched its digest: its loans end as damaged, and the next
// load fills again from the file. The file is not marked, and nothing is
// fetched.
func (l *Lender) holdingDiffers(model string, d *deviceForm, err error) {
	d.disproved.Store(true)
	h := l.placedWith(model, d)
	l.logf("residency: %s's copy in memory is damaged and leaves memory; its file is good: %v", model, err)
	if h != nil {
		l.evict(h, "its copy in memory is damaged")
	}
	l.yieldDamaged(model, d.lease)
	l.endDamaged(d)
}

// disprove gives up the holding whose form d holds bytes other than its
// digest, ends its loans as damaged and marks its file.
func (l *Lender) disprove(model string, d *deviceForm, err error) {
	// The mark comes before the holding is looked up: a placement that has
	// not ended yet sees it and gives the holding up itself.
	d.disproved.Store(true)
	h := l.placedWith(model, d)
	// The mark comes first: a borrow that retries while this holding
	// is given up begins no new fill from the file.
	l.noteDamaged(d.part.Extent.Path, d.binding)
	l.logf("residency: %s is damaged and leaves memory: %v", model, err)
	if l.opts.Disproved != nil {
		l.opts.Disproved(model, d.part)
	}
	if h != nil {
		l.evict(h, "its weights are damaged")
	}
	l.yieldDamaged(model, d.lease)
	l.endDamaged(d)
	// Every other holding of the same file, under any model id, goes
	// too, and none fills from it until it is replaced.
	l.markDamaged(d.part.Extent.Path, d.binding, "its file is damaged")
}

// copyRange writes the object's bytes from..to, read from r, to w.
func copyRange(w io.Writer, r io.ReaderAt, from, to int64) error {
	if from >= to {
		return nil
	}
	buf := make([]byte, min(to-from, 8<<20))
	for from < to {
		n := min(int64(len(buf)), to-from)
		if _, err := r.ReadAt(buf[:n], from); err != nil {
			return fmt.Errorf("residency: reading %d bytes at %d: %w", n, from, err)
		}
		if _, err := w.Write(buf[:n]); err != nil {
			return err
		}
		from += n
	}
	return nil
}

// lent opens one loan of d; false once d is given up.
func (d *deviceForm) lent() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.given {
		return false
	}
	d.active++
	return true
}

// loanEnded ends one loan of d, and frees d when it was its last after d was
// given up.
func (d *deviceForm) loanEnded() {
	d.mu.Lock()
	d.active--
	run := d.given && d.active == 0 && !d.freed
	d.freed = d.freed || run
	d.mu.Unlock()
	if run {
		d.free()
	}
}

// give gives d up: it lends nothing more and is freed now, or when its last
// loan ends. A borrower's import outlives neither its handle nor the device.
func (d *deviceForm) give() {
	d.mu.Lock()
	d.given = true
	run := d.active == 0 && !d.freed
	d.freed = d.freed || run
	d.mu.Unlock()
	if run {
		d.free()
	}
}

// settle closes d.settled once; a form made without it has nothing to tell.
func (d *deviceForm) settle() {
	if d.settled != nil {
		d.settleOnce.Do(func() { close(d.settled) })
	}
}

// free frees every allocation, closes the held file and ends the card lease.
func (d *deviceForm) free() {
	defer d.settle()
	d.stopFill()
	// A form released while its held lanes wait closes their ready pipes.
	d.settleHeld(false)
	for _, a := range d.allocs {
		if a.alloc != nil {
			//unchecked: an allocation a timed-out copy may touch stays until its device closes
			a.alloc.Free()
		}
	}
	if d.file != nil {
		d.file.Close()
	}
	if d.release != nil {
		d.release()
	}
}

// loanParts duplicates d into the borrowing process: the role's mapping
// part, the file-backed section with SECTION_MAP_READ and SECTION_QUERY,
// then one device part per allocation, its export placed with
// DUPLICATE_SAME_ACCESS and so read only (KIT-MR9, KIT-MR10); without
// device, the mapping part alone. Every value placed is appended to values,
// so a failed borrow revokes it.
func (d *deviceForm) loanParts(p Process, values *[]uintptr, device, promise bool) ([]loan.Part, map[int]int64, error) {
	v, err := p.Duplicate(d.file.Section(), sectionMapRead|sectionQuery)
	if err != nil {
		return nil, nil, fmt.Errorf("the weights section: %w", err)
	}
	*values = append(*values, v)
	file := loan.BackingFile
	parts := []loan.Part{{Role: d.part.Role, Digest: d.part.Digest, Length: d.part.Length, Delivery: loan.DeliveryMapping,
		Backing: &file, Handle: int64(v), Offset: d.part.Extent.Offset, Writable: false}}
	if !device {
		return parts, nil, nil
	}
	vk := loan.DeviceHandleVkNt
	var ready map[int]int64
	for _, a := range d.allocs {
		if promise && d.promise != nil {
			part, r, ok, err := d.promisePart(p, values, a, &vk)
			if err != nil {
				return nil, nil, err
			}
			if ok {
				if ready == nil {
					ready = map[int]int64{}
				}
				ready[len(parts)] = r
				parts = append(parts, part)
				continue
			}
		}
		v, err := p.DuplicateSame(a.export)
		if err != nil {
			return nil, nil, fmt.Errorf("a device part: %w", err)
		}
		*values = append(*values, v)
		parts = append(parts, loan.Part{Role: d.part.Role, Digest: a.digest, Length: a.Length, Delivery: loan.DeliveryDevice,
			Device: &vk, Handle: int64(v), Offset: a.Offset, Writable: false})
	}
	return parts, ready, nil
}

// chunkRange is chunk i's bytes in the role's coordinates.
func (d *deviceForm) chunkRange(i int) (lo, hi int64) {
	lo = int64(i) * ChunkBytes
	return lo, min(lo+ChunkBytes, d.part.Length)
}

// onDevice reports whether bytes lo..hi hold any device byte.
func (d *deviceForm) onDevice(lo, hi int64) bool {
	for _, a := range d.allocs {
		if a.Offset < hi && lo < a.Offset+a.Length {
			return true
		}
	}
	return false
}

// chunkSum hashes bytes lo..hi of the role's object as they are now: the
// bytes in device parts read back from the device, from both allocations
// where a chunk spans two, and the rest from the held file. The
// digest is spanTree's, as the fill takes it.
func (d *deviceForm) chunkSum(lo, hi int64) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	h := newSpanTree()
	at := lo
	for _, a := range d.allocs {
		s, e := max(a.Offset, lo), min(a.Offset+a.Length, hi)
		if s >= e {
			continue
		}
		if err := copyRange(h, d.file, at, s); err != nil {
			return sum, err
		}
		if err := d.dev.ReadBack(a.alloc, s-a.Offset, e-s, h); err != nil {
			return sum, err
		}
		at = e
	}
	if err := copyRange(h, d.file, at, hi); err != nil {
		return sum, err
	}
	return h.Sum(), nil
}

// check reads back every chunk that holds device bytes and answers the
// chunks whose digest differs from the fill's.
func (d *deviceForm) check() (bad []int, err error) {
	if err := d.waitFilled(); err != nil {
		return nil, err
	}
	for i := range d.chunks {
		lo, hi := d.chunkRange(i)
		if !d.onDevice(lo, hi) {
			continue
		}
		sum, err := d.chunkSum(lo, hi)
		if err != nil {
			return nil, err
		}
		if sum != d.chunks[i] {
			bad = append(bad, i)
		}
	}
	return bad, nil
}

// refill uploads chunk i's device bytes again from the held file and proves
// the chunk by reading it back.
func (d *deviceForm) refill(i int) error {
	lo, hi := d.chunkRange(i)
	for _, a := range d.allocs {
		s, e := max(a.Offset, lo), min(a.Offset+a.Length, hi)
		if s >= e {
			continue
		}
		if _, err := d.dev.FillRange(a.alloc, s-a.Offset, e-s, d.file, s, nil); err != nil {
			return err
		}
	}
	sum, err := d.chunkSum(lo, hi)
	if err != nil {
		return err
	}
	if sum != d.chunks[i] {
		return fmt.Errorf("%w: chunk %d differs after its refill", modelfiles.ErrDamaged, i)
	}
	return nil
}

// fillBuffers holds memory for a fill's read buffers in the lender's memory
// resource: streams buffers of piece bytes, or half as many while the
// resource refuses, down to one. One buffer is read into without a lease
// when even that is refused, and the line says so.
func (l *Lender) fillBuffers(ctx context.Context, model string, streams int, piece int64) (int, <-chan struct{}, func()) {
	if l.opts.Hold == nil || l.opts.Memory == "" {
		return streams, nil, func() {}
	}
	var err error
	for n := streams; n >= 1; n /= 2 {
		var held HoldingLease
		if held, err = l.opts.Hold(ctx, l.opts.Memory, int64(n)*piece, holdingLabel(model)); err == nil {
			return n, held.Lost, held.Release
		}
	}
	l.logf("residency: %s fills on one stream; memory for its read buffers was refused: %v", model, err)
	return 1, nil, func() {}
}

// rebind reads the held file's binding again for the record a proof
// writes. The file is held against writing, so its bytes are the ones
// proven; a change journal may still have moved on since the hold began,
// as when a scanner closes the file a download just wrote.
func (d *deviceForm) rebind() string {
	if d.file == nil {
		return d.binding
	}
	if b, _, err := d.file.binding(); err == nil {
		return b
	}
	return d.binding
}
