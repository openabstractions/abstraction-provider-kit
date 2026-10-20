package residency

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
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
	alloc  Allocation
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
	part   Part
	file   *heldFile
	dev    Device
	allocs []*deviceAlloc
	chunks [][sha256.Size]byte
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
func (l *Lender) fillDevice(model string, p Part, budget int) (*deviceForm, error) {
	if l.opts.OpenDevice == nil || l.opts.TensorStarts == nil {
		return nil, fmt.Errorf("%w: no device is configured", errNoDeviceForm)
	}
	if budget < 1 {
		return nil, fmt.Errorf("%w: the loan has no room for a device part", errNoDeviceForm)
	}
	file, err := openHeldFile(p.Extent)
	if err != nil {
		return nil, err
	}
	d := &deviceForm{part: p, file: file}
	fail := func(err error) (*deviceForm, error) {
		d.free()
		return nil, err
	}
	starts, err := l.opts.TensorStarts(file, p.Length)
	if err != nil {
		return fail(fmt.Errorf("%w: the weights' tensor table: %v", errNoDeviceForm, err))
	}
	dev, err := l.device()
	if err != nil {
		return fail(fmt.Errorf("%w: the device: %v", errNoDeviceForm, err))
	}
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
	// One pass proves the object, takes every chunk's digest and each part's
	// own digest: the bytes between parts from the file, each part's bytes
	// as they are uploaded (KIT-MR11).
	hasher, err := NewChunkHasher(0)
	if err != nil {
		return fail(err)
	}
	for _, dp := range packed {
		a, err := dev.Allocate(dp.Length)
		if err != nil {
			l.deviceFailed(dev, err)
			return fail(fmt.Errorf("%w: an allocation of %d bytes: %v", errNoDeviceForm, dp.Length, err))
		}
		da := &deviceAlloc{DevicePart: dp, alloc: a}
		d.allocs = append(d.allocs, da)
		if err := copyRange(hasher, file, hasher.Offset(), dp.Offset); err != nil {
			return fail(fmt.Errorf("%w: %v", errNoDeviceForm, err))
		}
		sum, err := dev.FillRange(a, 0, dp.Length, file, dp.Offset, hasher)
		if err != nil {
			l.deviceFailed(dev, err)
			return fail(fmt.Errorf("%w: the fill: %v", errNoDeviceForm, err))
		}
		da.digest = "sha256:" + hex.EncodeToString(sum[:])
		if da.export, err = a.Export(); err != nil {
			return fail(fmt.Errorf("%w: the export: %v", errNoDeviceForm, err))
		}
	}
	if err := copyRange(hasher, file, hasher.Offset(), p.Length); err != nil {
		return fail(fmt.Errorf("%w: %v", errNoDeviceForm, err))
	}
	whole, chunks := hasher.Sum()
	if "sha256:"+hex.EncodeToString(whole[:]) != p.Digest {
		return fail(fmt.Errorf("%w: the weights' bytes are not their published digest", errNoDeviceForm))
	}
	d.chunks = chunks
	return d, nil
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

// free frees every allocation, closes the held file and ends the card lease.
func (d *deviceForm) free() {
	for _, a := range d.allocs {
		//unchecked: an allocation a timed-out copy may touch stays until its device closes
		a.alloc.Free()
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
func (d *deviceForm) loanParts(p Process, values *[]uintptr, device bool) ([]loan.Part, error) {
	v, err := p.Duplicate(d.file.Section(), sectionMapRead|sectionQuery)
	if err != nil {
		return nil, fmt.Errorf("the weights section: %w", err)
	}
	*values = append(*values, v)
	file := loan.BackingFile
	parts := []loan.Part{{Role: d.part.Role, Digest: d.part.Digest, Length: d.part.Length, Delivery: loan.DeliveryMapping,
		Backing: &file, Handle: int64(v), Offset: d.part.Extent.Offset, Writable: false}}
	if !device {
		return parts, nil
	}
	vk := loan.DeviceHandleVkNt
	for _, a := range d.allocs {
		v, err := p.DuplicateSame(a.export)
		if err != nil {
			return nil, fmt.Errorf("a device part: %w", err)
		}
		*values = append(*values, v)
		parts = append(parts, loan.Part{Role: d.part.Role, Digest: a.digest, Length: a.Length, Delivery: loan.DeliveryDevice,
			Device: &vk, Handle: int64(v), Offset: a.Offset, Writable: false})
	}
	return parts, nil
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
// where a chunk spans two, and the rest from the held file (KIT-MR11).
func (d *deviceForm) chunkSum(lo, hi int64) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	h := sha256.New()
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
	h.Sum(sum[:0])
	return sum, nil
}

// check reads back every chunk that holds device bytes and answers the
// chunks whose digest differs from the fill's.
func (d *deviceForm) check() (bad []int, err error) {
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
