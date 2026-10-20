//go:build windows

package residency

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	res "github.com/openabstractions/abstraction-resource/go/client"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
	"golang.org/x/sys/windows"
)

// fakeDevice is device memory in this process's heap. Each allocation's
// export is an event handle, so a borrower's duplicate is a real handle.
type fakeDevice struct {
	max int64

	mu     sync.Mutex
	allocs []*fakeAllocation
	gone   bool
	closed bool
	reads  int
}

type fakeAllocation struct {
	d     *fakeDevice
	bytes []byte
	h     windows.Handle
	freed bool
}

func (d *fakeDevice) MaxAllocationSize() int64 { return d.max }

func (d *fakeDevice) Allocate(size int64) (Allocation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gone {
		return nil, fmt.Errorf("%w: lost", ErrDeviceGone)
	}
	h, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return nil, err
	}
	a := &fakeAllocation{d: d, bytes: make([]byte, size), h: h}
	d.allocs = append(d.allocs, a)
	return a, nil
}

func (d *fakeDevice) Upload(a Allocation, off int64, b []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gone {
		return fmt.Errorf("%w: lost", ErrDeviceGone)
	}
	copy(a.(*fakeAllocation).bytes[off:off+int64(len(b))], b)
	return nil
}

func (d *fakeDevice) FillRange(a Allocation, off, n int64, src io.ReaderAt, at int64, sink io.Writer) ([sha256.Size]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var sum [sha256.Size]byte
	if d.gone {
		return sum, fmt.Errorf("%w: lost", ErrDeviceGone)
	}
	fa := a.(*fakeAllocation)
	b := fa.bytes[off : off+n]
	if _, err := src.ReadAt(b, at); err != nil {
		return sum, err
	}
	if sink != nil {
		sink.Write(b)
	}
	return sha256.Sum256(b), nil
}

func (d *fakeDevice) ReadBack(a Allocation, off, n int64, w io.Writer) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gone {
		return fmt.Errorf("%w: lost", ErrDeviceGone)
	}
	d.reads++
	_, err := w.Write(a.(*fakeAllocation).bytes[off : off+n])
	return err
}

func (d *fakeDevice) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	for _, a := range d.allocs {
		a.free()
	}
	return nil
}

func (a *fakeAllocation) Size() int64              { return int64(len(a.bytes)) }
func (a *fakeAllocation) Export() (uintptr, error) { return uintptr(a.h), nil }
func (a *fakeAllocation) Free() error {
	a.d.mu.Lock()
	defer a.d.mu.Unlock()
	a.free()
	return nil
}
func (a *fakeAllocation) free() {
	if !a.freed {
		a.freed = true
		windows.CloseHandle(a.h)
	}
}

func (d *fakeDevice) live() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, a := range d.allocs {
		if !a.freed {
			n++
		}
	}
	return n
}

// fakeGroups is the resource service's lease groups: holders maps a lease
// to the program that holds it, and AddBorrower refuses a borrower_program
// other than that holder as the service does (RES-L11). err, when set,
// fails every call, as a runtime without the group methods does.
type fakeGroups struct {
	mu      sync.Mutex
	holders map[string]string
	calls   []string
	err     error
}

func (g *fakeGroups) record(call string) (res.GroupChangeResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, call)
	if g.err != nil {
		return res.GroupChangeResult{}, g.err
	}
	return res.GroupChangeResult{Outcome: res.GroupChangeOutcomeApplied, Borrowers: 1}, nil
}

func (g *fakeGroups) AddBorrower(_ context.Context, holding, lease, program string) (res.GroupChangeResult, error) {
	g.mu.Lock()
	holder := g.holders[lease]
	g.mu.Unlock()
	if holder != program {
		g.mu.Lock()
		g.calls = append(g.calls, "refused "+holding+" "+lease+" "+program)
		g.mu.Unlock()
		return res.GroupChangeResult{Outcome: res.GroupChangeOutcomeNotPermitted}, nil
	}
	return g.record("add " + holding + " " + lease)
}

func (g *fakeGroups) RemoveBorrower(_ context.Context, holding, lease string) (res.GroupChangeResult, error) {
	return g.record("remove " + holding + " " + lease)
}

func (g *fakeGroups) YieldBorrowers(_ context.Context, holding, reason string) (res.GroupChangeResult, error) {
	return g.record("yield " + holding + " " + reason)
}

func (g *fakeGroups) seen() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

// waitCalls waits until the group calls include every one of want.
func (g *fakeGroups) waitCalls(t *testing.T, want ...string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		seen := g.seen()
		missing := false
		for _, w := range want {
			if !slices.Contains(seen, w) {
				missing = true
			}
		}
		if !missing {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("group calls %q, want %q among them", seen, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

const testCard = "card:0"

// deviceModel is a model whose weights are a random file of 100 MiB: a
// 1 MiB header, tensors of 10 MiB, and one of 45 MiB, longer than the fake
// device's 40 MiB allocations, which stays in the mapping alone. The 64 MiB
// chunk 0 spans two allocations and the header.
type deviceModel struct {
	model     string
	weights   Part
	projector Part
	starts    []int64
}

func newDeviceModel(t *testing.T) deviceModel {
	t.Helper()
	dir := t.TempDir()
	const mib = 1 << 20
	weights := writeModel(t, dir, "weights", 100*mib)
	projector := writeModel(t, dir, "projector", 1*mib)
	var starts []int64
	for at := int64(mib); at < 51*mib; at += 10 * mib {
		starts = append(starts, at)
	}
	starts = append(starts, 51*mib, 96*mib)
	return deviceModel{model: digestOf([]byte("device manifest")), weights: weights, projector: projector, starts: starts}
}

type deviceRig struct {
	l       *Lender
	dev     *fakeDevice
	opened  int
	held    *countedHold
	groups  *fakeGroups
	proc    *selfProcess
	caller  Caller
	m       deviceModel
	devices []*fakeDevice
}

func newDeviceRig(t *testing.T) *deviceRig {
	t.Helper()
	return newDeviceRigWith(t, newDeviceModel(t), nil)
}

// newDeviceRigWith is newDeviceRig on model m, with options changed by
// change when it is not nil.
func newDeviceRigWith(t *testing.T, m deviceModel, change func(*Options)) *deviceRig {
	t.Helper()
	r := &deviceRig{held: &countedHold{}, proc: &selfProcess{}, m: m}
	r.caller = Caller{Program: `C:\oa\modelhostd.exe`, Process: r.proc}
	r.groups = &fakeGroups{holders: map[string]string{"engine-lease": r.caller.Program, "other-lease": `C:\oa\pytorchd.exe`}}
	// A loan's lease watch may log after the test ends, when its lease
	// closes at cleanup; the test's log takes nothing from then on.
	var logMu sync.Mutex
	ended := false
	logf := func(format string, args ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		if !ended {
			t.Logf(format, args...)
		}
	}
	o := Options{
		Resolver: staticModels{r.m.model: {r.m.weights, r.m.projector}}, Authorize: permitAll, Logf: logf,
		Hold: r.held.hold, Memory: "memory", Card: testCard, Groups: r.groups,
		OpenDevice: func() (Device, error) {
			r.opened++
			r.dev = &fakeDevice{max: 40 << 20}
			r.devices = append(r.devices, r.dev)
			return r.dev, nil
		},
		TensorStarts: func(io.ReaderAt, int64) ([]int64, error) { return r.m.starts, nil },
	}
	if change != nil {
		change(&o)
	}
	r.l = New(o)
	t.Cleanup(func() {
		r.l.Close()
		r.proc.close(t)
		logMu.Lock()
		ended = true
		logMu.Unlock()
	})
	return r
}

var deviceAccepts = []loan.Delivery{loan.DeliveryMapping, loan.DeliveryDevice}
var vkNT = []loan.DeviceHandle{loan.DeviceHandleVkNt}

func (r *deviceRig) borrow(t *testing.T, lease string) *loan.Loan {
	t.Helper()
	got := r.l.Borrow(context.Background(), r.caller, r.m.model, "llama-server chat", deviceAccepts, vkNT, lease)
	if got.Outcome != loan.BorrowOutcomeLent || got.Loan == nil {
		t.Fatalf("Borrow = %+v", got)
	}
	return got.Loan
}

func fileDigest(t *testing.T, path string, off, n int64) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, n)
	if _, err := f.ReadAt(b, off); err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// KIT-MR9, KIT-MR10, KIT-MR14: a borrow that accepts device parts with
// vk_nt handles is lent the weights as a read-only file-backed mapping of
// the held model file and one read-only device part per allocation of
// whole tensors, each with the digest of its own bytes; the projector stays
// a section. One card lease counts the allocations and one memory lease
// the section. The borrower's resource lease joins both groups, named with
// the borrowing program, and leaves them at the loan's end. The model file refuses a writer while it is held.
func TestADeviceHoldingLendsTheFileMappingAndReadOnlyDeviceParts(t *testing.T) {
	r := newDeviceRig(t)
	got := r.borrow(t, "engine-lease")
	if got.Residence != loan.ResidenceDevice {
		t.Fatalf("the loan %+v, want a device residence", got)
	}
	// Parts: the weights mapping, its device parts, the projector section.
	if len(got.Parts) < 3 {
		t.Fatalf("%d parts", len(got.Parts))
	}
	w := got.Parts[0]
	if w.Role != "weights" || w.Delivery != loan.DeliveryMapping || w.Backing == nil || *w.Backing != loan.BackingFile ||
		w.Offset != 0 || w.Length != r.m.weights.Length || w.Digest != r.m.weights.Digest || w.Writable {
		t.Fatalf("the weights mapping %+v", w)
	}
	devParts := got.Parts[1 : len(got.Parts)-1]
	wantSpans := [][2]int64{{1 << 20, 40 << 20}, {41 << 20, 10 << 20}, {96 << 20, 4 << 20}}
	if len(devParts) != len(wantSpans) {
		t.Fatalf("%d device parts, want %d: %+v", len(devParts), len(wantSpans), devParts)
	}
	var total int64
	for i, p := range devParts {
		if p.Role != "weights" || p.Delivery != loan.DeliveryDevice || p.Device == nil || *p.Device != loan.DeviceHandleVkNt ||
			p.Backing != nil || p.Writable || p.Handle == 0 || p.Offset != wantSpans[i][0] || p.Length != wantSpans[i][1] {
			t.Fatalf("device part %d = %+v, want bytes %v", i, p, wantSpans[i])
		}
		if want := fileDigest(t, r.m.weights.Extent.Path, p.Offset, p.Length); p.Digest != want {
			t.Fatalf("device part %d's digest %s, want %s", i, p.Digest, want)
		}
		total += p.Length
	}
	if p := got.Parts[len(got.Parts)-1]; p.Role != "projector" || p.Backing == nil || *p.Backing != loan.BackingSection {
		t.Fatalf("the projector part %+v", p)
	}
	// The loan document encodes and decodes inside the receive bound.
	doc := loan.Encode(got)
	if len(doc) > int(loan.MaxLoanBytes) {
		t.Fatalf("the loan document is %d bytes", len(doc))
	}
	if _, err := loan.Decode(doc); err != nil {
		t.Fatalf("the loan document: %v", err)
	}

	// The mapping handle maps for reading and is never raised to write.
	section := windows.Handle(w.Handle)
	addr, err := windows.MapViewOfFile(section, windows.FILE_MAP_READ, 0, 0, 4096)
	if err != nil {
		t.Fatalf("mapping the weights section: %v", err)
	}
	windows.UnmapViewOfFile(addr)
	var raised windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), section, windows.CurrentProcess(), &raised, 0x0002, false, 0); err == nil {
		windows.CloseHandle(raised)
		t.Fatal("the weights section was raised to map for writing")
	}
	// The model file is held against writing while the holding stands.
	if f, err := os.OpenFile(r.m.weights.Extent.Path, os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Fatal("the held model file opened for writing")
	}

	// Counting: one card lease for the allocations, one memory lease for
	// the fill's read buffers, given back when the fill ends, and one memory
	// lease for the projector's section, all labelled for the model.
	r.held.mu.Lock()
	resources, taken, labels := slices.Clone(r.held.resources), slices.Clone(r.held.taken), slices.Clone(r.held.labels)
	released := r.held.released
	r.held.mu.Unlock()
	if !slices.Equal(resources, []string{testCard, "memory", "memory"}) || taken[0] != total || taken[1]%fillPiece != 0 || taken[1] == 0 ||
		taken[2] != r.m.projector.Length || labels[0] != "residency: "+r.m.model || labels[1] != labels[0] || labels[2] != labels[0] {
		t.Fatalf("leases on %v of %v labelled %v", resources, taken, labels)
	}
	if released != 1 {
		t.Fatalf("%d leases released after the fill, want the read buffers' one", released)
	}
	// Leases: lease-1 is the card's, lease-2 the read buffers', lease-3 the
	// memory's.
	r.groups.waitCalls(t, "add lease-3 engine-lease", "add lease-1 engine-lease")

	// A mapping-only borrower of the same holding is lent the file mapping
	// alone beside the section, and joins no group without a lease.
	plain := r.l.Borrow(context.Background(), r.caller, r.m.model, "engine", []loan.Delivery{loan.DeliveryMapping}, nil, "")
	if plain.Outcome != loan.BorrowOutcomeLent || len(plain.Loan.Parts) != 2 || plain.Loan.Residence != loan.ResidenceMemory ||
		*plain.Loan.Parts[0].Backing != loan.BackingFile {
		t.Fatalf("a mapping-only borrow = %+v", plain)
	}
	if r.opened != 1 || r.l.filled != 1 {
		t.Fatalf("%d devices opened and %d fills for one holding", r.opened, r.l.filled)
	}

	// Return leaves both groups.
	if got := r.l.Return(r.caller, got.ID); got.Outcome != loan.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v", got)
	}
	r.groups.waitCalls(t, "remove lease-3 engine-lease", "remove lease-1 engine-lease")

	// Closing the lender frees the allocations and the file once the last
	// loan ends, and ends both leases.
	r.l.Close()
	r.l.Return(r.caller, plain.Loan.ID)
	r.proc.close(t)
	deadline := time.Now().Add(10 * time.Second)
	for r.dev.live() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d allocations live after the last loan ended", r.dev.live())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if f, err := os.OpenFile(r.m.weights.Extent.Path, os.O_WRONLY, 0); err != nil {
		t.Fatalf("the model file is still held after the lender closed: %v", err)
	} else {
		f.Close()
	}
	if _, released := r.held.counts(); released != 3 {
		t.Fatalf("%d leases released, want all three", released)
	}
}

// KIT-MR14: AddBorrower names the borrowing program, and a resource lease
// another program holds is refused by the service and joins no group; a
// loan whose lease another loan in force of the model names leaves no group
// at its end.
func TestALeaseOfAnotherProgramJoinsNoGroupAndASharedLeaseStays(t *testing.T) {
	r := newDeviceRig(t)
	r.borrow(t, "other-lease")
	r.groups.waitCalls(t, "refused lease-1 other-lease "+r.caller.Program)
	for _, c := range r.groups.seen() {
		if c[:3] == "add" {
			t.Fatalf("another program's lease joined a group: %q", r.groups.seen())
		}
	}
	first := r.borrow(t, "engine-lease")
	second := r.borrow(t, "engine-lease")
	r.groups.waitCalls(t, "add lease-1 engine-lease", "add lease-3 engine-lease")
	r.l.Return(r.caller, first.ID)
	time.Sleep(100 * time.Millisecond)
	for _, c := range r.groups.seen() {
		if c[:6] == "remove" {
			t.Fatalf("a lease another loan names left its group: %q", r.groups.seen())
		}
	}
	r.l.Return(r.caller, second.ID)
	r.groups.waitCalls(t, "remove lease-1 engine-lease", "remove lease-3 engine-lease")
}

// KIT-MR14: a runtime that cannot answer the group calls, such as one
// without them (unknown_method), costs the borrower nothing: the loan is
// lent and stands, and its end makes no RemoveBorrower for groups it never
// joined.
func TestAFailedGroupCallLeavesTheLoanStanding(t *testing.T) {
	r := newDeviceRig(t)
	r.groups.mu.Lock()
	r.groups.err = &res.ServiceError{Code: "unknown_method", Message: "AddBorrower"}
	r.groups.mu.Unlock()
	got := r.borrow(t, "engine-lease")
	r.groups.waitCalls(t, "add lease-1 engine-lease", "add lease-3 engine-lease")
	if !r.l.inForce(got.ID) {
		t.Fatal("a failed group call ended the loan")
	}
	if ret := r.l.Return(r.caller, got.ID); ret.Outcome != loan.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v", ret)
	}
	time.Sleep(100 * time.Millisecond)
	for _, c := range r.groups.seen() {
		if c[:6] == "remove" {
			t.Fatalf("a loan that joined no group left one: %q", r.groups.seen())
		}
	}
}

// inForce reports whether the loan id is a ledger row.
func (l *Lender) inForce(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.ledger[id]
	return ok
}

// flipByte flips one byte of the device part holding role offset at, as a
// fault in device memory would: the test hook of KIT-MR11.
func flipByte(t *testing.T, l *Lender, model string, at int64) {
	t.Helper()
	l.mu.Lock()
	h := l.holdings[model]
	l.mu.Unlock()
	for _, r := range h.parts {
		if r.device == nil {
			continue
		}
		for _, a := range r.device.allocs {
			if a.Offset <= at && at < a.Offset+a.Length {
				var b [1]byte
				w := &byteSink{b: b[:0]}
				if err := r.device.dev.ReadBack(a.alloc, at-a.Offset, 1, w); err != nil {
					t.Fatal(err)
				}
				flipped := []byte{w.b[0] ^ 0xff}
				if _, err := r.device.dev.FillRange(a.alloc, at-a.Offset, 1, bytesAt(flipped), 0, nil); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
	}
	t.Fatalf("no device part holds byte %d", at)
}

type byteSink struct{ b []byte }

func (s *byteSink) Write(p []byte) (int, error) { s.b = append(s.b, p...); return len(p), nil }

type bytesAt []byte

func (b bytesAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(b)) {
		return 0, io.EOF
	}
	n := copy(p, b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// KIT-MR11: after a GPU reset the next borrow re-checks every chunk. A
// flipped byte marks the holding damaged; the chunk is refilled from the
// held file and proved, the card lease's borrowers are asked to yield with
// reason damaged, and the borrow is lent the repaired holding. A borrow
// whose deadline passes during the repair reads busy.
func TestAResetRechecksAndADamagedChunkIsRefilled(t *testing.T) {
	r := newDeviceRig(t)
	first := r.borrow(t, "engine-lease")
	at := first.Parts[1].Offset + 12345
	flipByte(t, r.l, r.m.model, at)
	reads := r.dev.reads
	r.l.GPUReset("test")
	second := r.borrow(t, "engine-lease")
	if r.dev.reads == reads {
		t.Fatal("the borrow after a reset read nothing back")
	}
	r.groups.waitCalls(t, "yield lease-1 damaged")
	if second.Parts[1].Digest != first.Parts[1].Digest || r.l.filled != 1 || r.opened != 1 {
		t.Fatalf("the repaired loan %+v after %d fills", second.Parts[1], r.l.filled)
	}
	// The repaired bytes are the file's.
	l := r.l
	l.mu.Lock()
	d := l.holdings[r.m.model].parts[0].device
	l.mu.Unlock()
	if bad, err := d.check(); err != nil || len(bad) != 0 {
		t.Fatalf("the repaired holding re-checks %v, %v", bad, err)
	}
	// With no reset, the next borrow reads nothing back.
	reads = r.dev.reads
	r.borrow(t, "engine-lease")
	if r.dev.reads != reads {
		t.Fatal("a borrow with no reset re-checked the holding")
	}
}

// KIT-MR11: a device lost at the re-check gives the holding up and closes
// the device; the borrow fills the holding again on a newly opened device.
func TestALostDeviceGivesTheHoldingUpAndTheBorrowRefills(t *testing.T) {
	r := newDeviceRig(t)
	first := r.borrow(t, "")
	old := r.dev
	old.mu.Lock()
	old.gone = true
	old.mu.Unlock()
	r.l.GPUReset("test")
	second := r.borrow(t, "")
	if r.opened != 2 || r.l.filled != 2 || !old.closed {
		t.Fatalf("%d devices opened, %d fills, the lost one closed %v", r.opened, r.l.filled, old.closed)
	}
	if second.Residence != loan.ResidenceDevice || second.Parts[1].Digest != first.Parts[1].Digest {
		t.Fatalf("the loan after the refill %+v", second)
	}
}

// KIT-MR9: a model whose tensor table cannot be read gets no device form
// and is lent from memory as stage 2c lends it.
func TestAModelWithNoTensorTableIsLentFromMemory(t *testing.T) {
	r := newDeviceRig(t)
	r.l.opts.TensorStarts = func(io.ReaderAt, int64) ([]int64, error) { return nil, errors.New("not GGUF") }
	got := r.borrow(t, "")
	if got.Residence != loan.ResidenceMemory || len(got.Parts) != 2 || *got.Parts[0].Backing != loan.BackingSection || r.opened != 0 {
		t.Fatalf("the loan %+v, want stage 2c sections", got)
	}
}

// KIT-MR9: the model file is held with FILE_SHARE_READ alone; a file
// another process holds open for writing refuses that open, and the model
// gets no device form.
func TestAFileOpenForWritingGetsNoDeviceForm(t *testing.T) {
	m := newDeviceModel(t)
	f, err := os.OpenFile(m.weights.Extent.Path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openHeldFile(m.weights.Extent); !errors.Is(err, errNoDeviceForm) {
		t.Fatalf("holding a file open for writing: %v", err)
	}
	f.Close()
	held, err := openHeldFile(m.weights.Extent)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if f, err := os.OpenFile(m.weights.Extent.Path, os.O_RDWR, 0); err == nil {
		f.Close()
		t.Fatal("a held file opened for writing")
	}
	if f, err := os.Open(m.weights.Extent.Path); err != nil {
		t.Fatalf("a held file refused a reader: %v", err)
	} else {
		f.Close()
	}
	if err := os.Rename(m.weights.Extent.Path, m.weights.Extent.Path+".moved"); err == nil {
		t.Fatal("a held file was renamed")
	}
}

// A device fill records the weights' spans once it has
// hashed them whole, and a later fill in a new lender is proven by that
// record: the same device parts with the same digests, re-checked against
// the same chunk digests. A record whose span differs from the file's
// bytes gives the weights no device form, and the fill from memory
// refuses them too.
func TestADeviceFillIsRecordedAndALaterFillIsProvenByTheRecord(t *testing.T) {
	m := newDeviceModel(t)
	records, err := storagefiles.OpenSpanRecords(filepath.Join(t.TempDir(), "spans"))
	if err != nil {
		t.Fatal(err)
	}
	withRecords := func(o *Options) { o.Records = records }
	first := newDeviceRigWith(t, m, withRecords)
	proved := make(chan error, 1)
	first.l.proved = func(_ string, err error) { proved <- err }
	got := first.borrow(t, "engine-lease")
	// The first fill lends before its proof; the proof behind it writes
	// the record.
	if err := <-proved; err != nil {
		t.Fatalf("the proof behind the first fill: %v", err)
	}
	rec, ok := records.Lookup(m.weights.Digest)
	if !ok || rec.Length != m.weights.Length {
		t.Fatalf("the first fill wrote no record of the weights: %+v, %v", rec, ok)
	}
	second := newDeviceRigWith(t, m, withRecords)
	again := second.borrow(t, "engine-lease")
	// The test folder's volume keeps a change journal, as C: does, so the
	// recorded fill is proven by its record at once; a volume without one
	// (exFAT) proves it behind the load.
	var bound string
	var journal error
	if f, err := os.Open(m.weights.Extent.Path); err == nil {
		bound, journal, _ = modelfiles.FileBindingJournal(f.Fd())
		f.Close()
	}
	journaled := modelfiles.BindingJournaled(bound)
	if !journaled && volumeKeepsJournal(t, m.weights.Extent.Path) {
		t.Fatalf("the volume keeps a change journal, but the file's binding %q holds no change number: %v", bound, journal)
	}
	if again.Residence != loan.ResidenceDevice || again.Proven != journaled || len(again.Parts) != len(got.Parts) {
		now, _ := records.Lookup(m.weights.Digest)
		t.Fatalf("the recorded fill's loan %+v, want the first fill's %+v; record bindings %q, the file's %q", again, got, now.Bindings, bound)
	}
	for i := range got.Parts {
		if again.Parts[i].Digest != got.Parts[i].Digest || again.Parts[i].Offset != got.Parts[i].Offset {
			t.Fatalf("part %d: recorded fill %+v, first fill %+v", i, again.Parts[i], got.Parts[i])
		}
	}
	h := second.l.holdings[m.model]
	if bad, err := h.parts[0].device.check(); err != nil || len(bad) != 0 {
		t.Fatalf("re-check of the recorded fill: bad chunks %v, %v", bad, err)
	}

	// A record with one wrong span digest: the fill goes on, the whole
	// object hashed from disk matches its digest, and the record is
	// rewritten from that pass; nothing is marked.
	good := slices.Clone(rec.Spans)
	rec.Spans[1] = strings.Repeat("0", 64)
	if err := records.Put(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	third := newDeviceRigWith(t, m, withRecords)
	thirdProved := make(chan error, 1) // third fill
	third.l.proved = func(_ string, err error) { thirdProved <- err }
	lent := third.l.Borrow(context.Background(), third.caller, m.model, "llama-server chat", deviceAccepts, vkNT, "engine-lease")
	if lent.Outcome != loan.BorrowOutcomeLent || lent.Loan.Proven {
		t.Fatalf("a fill against a wrong record = %+v, want lent unproven", lent)
	}
	if err := <-thirdProved; err != nil {
		t.Fatalf("the pass behind the load answered %v, want the record rewritten", err)
	}
	if now, _ := records.Lookup(m.weights.Digest); !slices.Equal(now.Spans, good) {
		t.Fatal("the wrong record was not rewritten from the whole-object pass")
	}
}

// volumeKeepsJournal reports that the volume holding path keeps a change
// journal (FSCTL_QUERY_USN_JOURNAL answers on a file of it).
func volumeKeepsJournal(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var data [80]byte
	var n uint32
	return windows.DeviceIoControl(windows.Handle(f.Fd()), 0x000900f4, nil, 0, &data[0], uint32(len(data)), &n, nil) == nil
}

// awaitedDevice makes its second and later allocations wait for the first
// allocation's first upload, as a slow allocation would, and notes whether
// that upload came.
type awaitedDevice struct {
	*fakeDevice
	mu       sync.Mutex
	first    Allocation
	uploaded chan struct{}
	// done ends the wait for an upload with the test.
	done       <-chan struct{}
	once       sync.Once
	overlapped bool
	// full, when set, refuses that allocation (counted from 1) as a card
	// with no room left does.
	full  int
	count int
}

func (d *awaitedDevice) Allocate(size int64) (Allocation, error) {
	d.mu.Lock()
	first := d.first == nil
	d.count++
	full := d.count == d.full
	d.mu.Unlock()
	if !first {
		select {
		case <-d.uploaded:
			d.mu.Lock()
			d.overlapped = true
			d.mu.Unlock()
		case <-d.done:
		}
	}
	if full {
		return nil, errors.New("VK_ERROR_OUT_OF_DEVICE_MEMORY")
	}
	a, err := d.fakeDevice.Allocate(size)
	if first {
		d.mu.Lock()
		d.first = a
		d.mu.Unlock()
	}
	return a, err
}

func (d *awaitedDevice) Upload(a Allocation, off int64, b []byte) error {
	d.mu.Lock()
	first := a == d.first
	d.mu.Unlock()
	if first {
		d.once.Do(func() { close(d.uploaded) })
	}
	return d.fakeDevice.Upload(a, off, b)
}

// TestAPartIsReadOnceItsOwnAllocationIsMade borrows a model of several
// device parts from a device whose later allocations wait for the first
// part's first upload: the fill reads each part as soon as its own
// allocation is made, so the allocations wait on no fill.
func TestAPartIsReadOnceItsOwnAllocationIsMade(t *testing.T) {
	m := newDeviceModel(t)
	var dev *awaitedDevice
	r := newDeviceRigWith(t, m, func(o *Options) {
		o.OpenDevice = func() (Device, error) {
			dev = &awaitedDevice{fakeDevice: &fakeDevice{max: 40 << 20}, uploaded: make(chan struct{}), done: t.Context().Done()}
			return dev, nil
		}
	})
	got := r.borrow(t, "engine-lease")
	devices := 0
	for _, p := range got.Parts {
		if p.Delivery == loan.DeliveryDevice {
			devices++
		}
	}
	if devices < 2 {
		t.Fatalf("the loan has %d device parts, want several", devices)
	}
	dev.mu.Lock()
	defer dev.mu.Unlock()
	if !dev.overlapped {
		t.Fatal("the later allocations were made before the first part's fill began")
	}
}

// TestALaterAllocationTheCardRefusesEndsTheFillAndLendsFromMemory borrows
// from a card that refuses the third allocation while the first part is
// already filling: the fill stops, every allocation made and the card
// lease are given back, and the weights are lent from memory as when no
// device form is made.
func TestALaterAllocationTheCardRefusesEndsTheFillAndLendsFromMemory(t *testing.T) {
	m := newDeviceModel(t)
	var dev *awaitedDevice
	r := newDeviceRigWith(t, m, func(o *Options) {
		o.OpenDevice = func() (Device, error) {
			dev = &awaitedDevice{fakeDevice: &fakeDevice{max: 40 << 20}, uploaded: make(chan struct{}), done: t.Context().Done(), full: 3}
			return dev, nil
		}
	})
	got := r.borrow(t, "engine-lease")
	if got.Residence != loan.ResidenceMemory {
		t.Fatalf("the loan %+v, want the weights lent from memory", got)
	}
	for _, p := range got.Parts {
		if p.Delivery == loan.DeliveryDevice {
			t.Fatalf("the loan %+v carries a device part", got)
		}
	}
	dev.mu.Lock()
	overlapped := dev.overlapped
	dev.mu.Unlock()
	if !overlapped {
		t.Fatal("the refused allocation came before the first part's fill began")
	}
	if live := dev.live(); live != 0 {
		t.Fatalf("%d allocations stay made after the fill stopped", live)
	}
	r.held.mu.Lock()
	defer r.held.mu.Unlock()
	// Only the sections' memory lease stands: the card lease and the read
	// buffers' lease are given back.
	if standing := len(r.held.taken) - r.held.released; standing != 1 {
		t.Fatalf("%d leases of %v stand, want the memory lease alone", standing, r.held.resources)
	}
}

// TestAPageTheDiskDoesNotGiveIsThePiecesReadError fills a device holding
// whose first view read faults, as a page the disk does not give does: the
// copy's fault is recovered as that piece's read error, naming the file and
// the offset, the fill stops, and the weights are lent from memory.
func TestAPageTheDiskDoesNotGiveIsThePiecesReadError(t *testing.T) {
	m := newDeviceModel(t)
	// Reserved, never committed memory: reading it faults.
	reserved, err := windows.VirtualAlloc(0, 64<<20, windows.MEM_RESERVE, windows.PAGE_NOACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.VirtualFree(reserved, 0, windows.MEM_RELEASE)
	var faults atomic.Int32
	real := viewSource
	viewSource = func(view uintptr, off int64) unsafe.Pointer {
		if faults.Add(1) == 1 {
			return real(reserved, off)
		}
		return real(view, off)
	}
	t.Cleanup(func() { viewSource = real })
	var logged sync.Mutex
	var lines []string
	r := newDeviceRigWith(t, m, func(o *Options) {
		next := o.Logf
		o.Logf = func(format string, args ...any) {
			logged.Lock()
			lines = append(lines, fmt.Sprintf(format, args...))
			logged.Unlock()
			next(format, args...)
		}
	})
	got := r.borrow(t, "engine-lease")
	if got.Residence != loan.ResidenceMemory {
		t.Fatalf("the loan %+v, want the weights lent from memory", got)
	}
	logged.Lock()
	defer logged.Unlock()
	for _, line := range lines {
		if strings.Contains(line, "lent from memory") && strings.Contains(line, "did not give the page") && strings.Contains(line, m.weights.Extent.Path+" at offset ") {
			return
		}
	}
	t.Fatalf("no log line names the piece's read error with its file and offset:\n%s", strings.Join(lines, "\n"))
}
