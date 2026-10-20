//go:build windows

package residency

import (
	"context"
	"errors"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
)

// gatedDevice holds every upload until gate closes, so a fill is still
// running when its first loan is made.
type gatedDevice struct {
	*fakeDevice
	gate chan struct{}
}

func (d *gatedDevice) Upload(a Allocation, off int64, b []byte) error {
	<-d.gate
	return d.fakeDevice.Upload(a, off, b)
}

// A recorded object on a
// journaled file is lent to a borrower that accepts promise once every
// allocation exists, before any byte is uploaded. Each device part is a
// promise carrying its role object's digest, the mapping part's value,
// and a ready pipe. A borrower that takes no promise
// waits for the fill and is lent device parts. When the fill ends, every ready pipe reads one byte then end of
// file, and the loan's ended pipe reads p and stays open until the loan's
// end writes r.
func TestAPromisePartCarriesItsRoleObjectsDigest(t *testing.T) {
	m, r, gate, got := lendWhileFilling(t, nil)
	var readies []*os.File
	for _, p := range got.Loan.Parts {
		if p.Role != "weights" || p.Delivery == lend2.DeliveryMapping {
			continue
		}
		if p.Delivery != lend2.DeliveryPromise || p.Ready == nil || p.Device == nil || p.Backing != nil || p.Digest != m.weights.Digest {
			close(gate)
			t.Fatalf("a weights part lent while it fills: %+v; want a promise with its role object's digest %s and a ready pipe", p, m.weights.Digest)
		}
		f := r.proc.take(*p.Ready, "ready")
		t.Cleanup(func() { f.Close() })
		readies = append(readies, f)
	}
	if len(readies) == 0 || got.Loan.Proven {
		close(gate)
		t.Fatalf("the loan %+v lends no promise part, or reads proven before its fill", got.Loan)
	}
	ended := r.proc.take(*got.Ended, "ended")
	t.Cleanup(func() { ended.Close() })

	// A borrower that takes no promise is lent once the fill has ended.
	later := make(chan loan.BorrowResult, 1)
	go func() {
		later <- r.l.Borrow(context.Background(), r.caller, m.model, "llama-server other", deviceAccepts, vkNT, "engine-lease")
	}()
	close(gate)
	for i, f := range readies {
		if b, err := io.ReadAll(f); err != nil || len(b) != 1 {
			t.Fatalf("ready pipe %d read %q, %v; want one byte then end of file", i, b, err)
		}
	}
	var b [1]byte
	if n, err := ended.Read(b[:]); n != 1 || b[0] != 'p' {
		t.Fatalf("the ended pipe read %q, %v; want p once the fill matched the record", b[:n], err)
	}
	other := <-later
	if other.Outcome != loan.BorrowOutcomeLent || other.Loan == nil {
		t.Fatalf("the borrow that takes no promise = %+v", other)
	}
	for _, p := range other.Loan.Parts {
		if p.Delivery == loan.DeliveryPromise {
			t.Fatalf("a borrower that takes no promise was lent %+v", p)
		}
	}
	if back := r.l.ReturnLoan(r.caller, got.Loan.ID); back.Outcome != lend2.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v", back)
	}
	if rest, err := io.ReadAll(ended); err != nil || string(rest) != "r" {
		t.Fatalf("the ended pipe read %q after p, %v; want r then end of file", rest, err)
	}
}

// lendWhileFilling records m's weights through a first lender, then lends
// them in a second whose device holds every upload until gate closes. A
// non-nil change alters the record between the two.
func lendWhileFilling(t *testing.T, change func(*modelfiles.SpanRecord)) (deviceModel, *deviceRig, chan struct{}, lend2.LendResult) {
	t.Helper()
	m, records := recordedModel(t)
	if change != nil {
		rec, _ := records.Lookup(m.weights.Digest)
		change(&rec)
		if err := records.Put(t.Context(), rec); err != nil {
			t.Fatal(err)
		}
	}
	gate := make(chan struct{})
	r := newDeviceRigWith(t, m, func(o *Options) {
		o.Records = records
		o.OpenDevice = func() (Device, error) {
			return &gatedDevice{fakeDevice: &fakeDevice{max: 40 << 20}, gate: gate}, nil
		}
	})
	got := lendPromise(t, r, m)
	if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil || got.Ended == nil {
		close(gate)
		t.Fatalf("Lend while the fill runs = %+v", got)
	}
	return m, r, gate, got
}

func lendPromise(t *testing.T, r *deviceRig, m deviceModel) lend2.LendResult {
	t.Helper()
	return r.l.Lend(context.Background(), r.caller, "", m.model, "llama-server chat",
		[]lend2.Delivery{lend2.DeliveryMapping, lend2.DeliveryPromise, lend2.DeliveryDevice}, []lend2.DeviceHandle{lend2.DeviceHandleVkNt}, "engine-lease")
}

// recordedModel records a device model's weights through a first lender,
// so a second lends them while it fills; it skips on a volume with no
// change journal.
func recordedModel(t *testing.T) (deviceModel, *storagefiles.SpanRecords) {
	t.Helper()
	m := newDeviceModel(t)
	records, err := storagefiles.OpenSpanRecords(filepath.Join(t.TempDir(), "spans"))
	if err != nil {
		t.Fatal(err)
	}
	first := newDeviceRigWith(t, m, func(o *Options) { o.Records = records })
	proved := make(chan error, 1)
	first.l.proved = func(_ string, err error) { proved <- err }
	first.borrow(t, "engine-lease")
	if err := <-proved; err != nil {
		t.Fatalf("the proof behind the first fill: %v", err)
	}
	if f, err := os.Open(m.weights.Extent.Path); err == nil {
		bound, _, _ := modelfiles.FileBindingJournal(f.Fd())
		f.Close()
		if !modelfiles.BindingJournaled(bound) {
			t.Skip("the test folder's volume keeps no change journal; a promise needs a journaled record")
		}
	}
	return m, records
}

// failingOnceDevice holds every upload until gate closes and fails the
// first one.
type failingOnceDevice struct {
	*fakeDevice
	gate chan struct{}
	once sync.Once
}

func (d *failingOnceDevice) Upload(a Allocation, off int64, b []byte) error {
	<-d.gate
	failed := false
	d.once.Do(func() { failed = true })
	if failed {
		return errors.New("the copy to the device failed")
	}
	return d.fakeDevice.Upload(a, off, b)
}

// A fill lent as promises that fails while the model's other sections are
// still being placed is never placed: the placement gives its holding and
// device memory up, the borrow fills the model again and is lent, and only
// the new form's allocations stay on the device.
func TestAFillThatFailsWhileTheSectionsArePlacedIsNeverPlaced(t *testing.T) {
	m, records := recordedModel(t)
	dev := &failingOnceDevice{fakeDevice: &fakeDevice{max: 40 << 20}, gate: make(chan struct{})}
	var opened, ended sync.Once
	filled := make(chan struct{})
	r := newDeviceRigWith(t, m, func(o *Options) {
		o.Records = records
		o.OpenDevice = func() (Device, error) { return dev, nil }
		hold := o.Hold
		o.Hold = func(ctx context.Context, resource string, n int64, label string) (HoldingLease, error) {
			if resource == "memory" && n == m.projector.Length {
				// The sections' lease (the fill's buffers take another):
				// the device form is made, and the lease waits until its
				// fill has failed and ended.
				opened.Do(func() { close(dev.gate) })
				<-filled
			}
			return hold(ctx, resource, n, label)
		}
	})
	r.l.earlyEnded = func(string, error) { ended.Do(func() { close(filled) }) }
	got := lendPromise(t, r, m)
	if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil || got.Ended == nil {
		t.Fatalf("Lend after the first fill failed = %+v; want the model filled again and lent", got)
	}
	endedPipe := r.proc.take(*got.Ended, "ended")
	t.Cleanup(func() { endedPipe.Close() })
	var b [1]byte
	if n, err := endedPipe.Read(b[:]); n != 1 || b[0] != 'p' {
		t.Fatalf("the ended pipe read %q, %v; want p once the second fill matched the record", b[:n], err)
	}
	lent := 0
	for _, p := range got.Loan.Parts {
		if p.Device != nil {
			lent++
		}
		if p.Ready != nil {
			//unchecked: the test's copy of a ready pipe
			r.proc.take(*p.Ready, "ready").Close()
		}
	}
	r.l.mu.Lock()
	placed := r.l.filled
	r.l.mu.Unlock()
	if placed != 1 {
		t.Fatalf("%d holdings placed; want the second fill's alone, the failed one given up at its placement", placed)
	}
	if live := dev.live(); lent == 0 || live != lent {
		t.Fatalf("%d device allocations are live for a loan of %d device parts; the failed fill's form kept its memory", live, lent)
	}
}

// A record with one changed span digest, bound to its file: the fill goes
// on past the span that differs, and the loan reads no release byte until
// the whole object hashed from disk matches its digest. The record is
// wrong: it is written again from that pass, nothing is marked or fetched,
// the loan reads p, and it stays open until its Return writes r.
func TestARecordWithOneChangedSpanIsRewritten(t *testing.T) {
	m, r, gate, got := lendWhileFilling(t, func(rec *modelfiles.SpanRecord) {
		// Span 1 lies inside a device part, which the fill reads.
		rec.Spans[1] = strings.Repeat("0", 64)
	})
	proved := make(chan error, 1)
	r.l.proved = func(_ string, err error) { proved <- err }
	disproved := false
	r.l.opts.Disproved = func(string, Part) { disproved = true }
	ended := r.proc.take(*got.Ended, "ended")
	t.Cleanup(func() { ended.Close() })
	var readies []*os.File
	for _, p := range got.Loan.Parts {
		if p.Ready != nil {
			f := r.proc.take(*p.Ready, "ready")
			t.Cleanup(func() { f.Close() })
			readies = append(readies, f)
		}
	}
	close(gate)
	for i, f := range readies {
		if b, err := io.ReadAll(f); err != nil || len(b) != 1 {
			t.Fatalf("ready pipe %d read %q, %v; want its byte once the whole object is proven", i, b, err)
		}
	}
	if err := <-proved; err != nil {
		t.Fatalf("the whole-object pass = %v; want the file proven", err)
	}
	var b [1]byte
	if n, err := ended.Read(b[:]); n != 1 || b[0] != 'p' {
		t.Fatalf("the ended pipe read %q, %v; want p once the whole object is proven", b[:n], err)
	}
	if rec, ok := r.l.opts.Records.Lookup(m.weights.Digest); !ok || rec.Spans[1] == strings.Repeat("0", 64) {
		t.Fatalf("the wrong record was not written again: %+v", rec)
	}
	if disproved {
		t.Fatal("a good file was marked damaged")
	}
	if back := r.l.ReturnLoan(r.caller, got.Loan.ID); back.Outcome != lend2.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v", back)
	}
	if rest, err := io.ReadAll(ended); err != nil || string(rest) != "r" {
		t.Fatalf("the ended pipe read %q after p, %v; want r then end of file", rest, err)
	}
}
