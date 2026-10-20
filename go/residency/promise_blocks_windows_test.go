//go:build windows

package residency

import (
	"golang.org/x/sys/windows"
	"os"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-facade/go-core/handles"
	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
)

// blockGatedDevice holds the first allocation's uploads until first closes
// and every other allocation's until rest closes, so one block of a device
// form fills while the others wait.
type blockGatedDevice struct {
	*fakeDevice
	first, rest chan struct{}
}

func (d *blockGatedDevice) Upload(a Allocation, off int64, b []byte) error {
	d.mu.Lock()
	gate := d.rest
	if len(d.allocs) > 0 && Allocation(d.allocs[0]) == a {
		gate = d.first
	}
	d.mu.Unlock()
	<-gate
	return d.fakeDevice.Upload(a, off, b)
}

// namingOps is the runtime's handle primitives, telling which ready pipe the
// receiver reads.
type namingOps struct {
	handles.Ops
	reading chan int64
}

func (o namingOps) ReadDocument(handle int64, limit int) ([]byte, error) {
	if limit == 1 {
		o.reading <- handle
	}
	return o.Ops.ReadDocument(handle, limit)
}

// A model lent while it fills is several promised blocks of one role, each
// with its own ready pipe. The generated receiver an engine uses waits for
// all of them: with the first block filled it goes on to read the second
// block's pipe and has not answered; it answers filled once every block is.
func TestAnEngineWaitsForEveryPromisedBlockOfItsRole(t *testing.T) {
	m, records := recordedModel(t)
	gated := &blockGatedDevice{fakeDevice: &fakeDevice{max: 40 << 20}, first: make(chan struct{}), rest: make(chan struct{})}
	var openFirst, openRest sync.Once
	t.Cleanup(func() {
		openFirst.Do(func() { close(gated.first) })
		openRest.Do(func() { close(gated.rest) })
	})
	r := newDeviceRigWith(t, m, func(o *Options) {
		o.Records = records
		o.OpenDevice = func() (Device, error) { return gated, nil }
	})
	got := lendPromise(t, r, m)
	if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil || got.Ended == nil {
		t.Fatalf("Lend while the fill runs = %+v", got)
	}
	ended := r.proc.take(*got.Ended, "ended")
	t.Cleanup(func() { ended.Close() })
	var blocks []int64
	for _, p := range got.Loan.Parts {
		if p.Role == "weights" && p.Delivery == lend2.DeliveryPromise {
			blocks = append(blocks, *p.Ready)
		}
	}
	gated.mu.Lock()
	allocs := len(gated.allocs)
	gated.mu.Unlock()
	if len(blocks) < 2 || len(blocks) != allocs {
		t.Fatalf("the loan lends %d promised weights blocks over %d allocations; the test needs two or more, one per allocation", len(blocks), allocs)
	}

	// The document reaches the receiver on a pipe, as oa-loan:<N> does. The
	// receiver closes the read end and, at Release, every handle the loan
	// names: none of them is the test's to close again.
	var docReadHandle, docWriteHandle windows.Handle
	if err := windows.CreatePipe(&docReadHandle, &docWriteHandle, nil, 0); err != nil {
		t.Fatal(err)
	}
	docWrite := os.NewFile(uintptr(docWriteHandle), "loan document")
	r.proc.handOver(got.Loan.Lease)
	for _, p := range got.Loan.Parts {
		r.proc.handOver(p.Handle)
		if p.Ready != nil {
			r.proc.handOver(*p.Ready)
		}
	}
	go func() {
		//unchecked: a receiver that stops reading early refuses the document
		docWrite.Write(lend2.EncodeLoan(got.Loan))
		docWrite.Close()
	}()
	ops := namingOps{reading: make(chan int64, len(blocks))}
	received, err := lend2.ReceiveLoan(int64(docReadHandle), ops)
	if err != nil {
		t.Fatalf("receive the loan: %v", err)
	}
	type answer struct {
		filled bool
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		filled, err := received.WaitPart("weights")
		answered <- answer{filled, err}
	}()
	if h := <-ops.reading; h != blocks[0] {
		t.Errorf("the receiver read ready pipe %d first, want the first block's %d", h, blocks[0])
	}
	openFirst.Do(func() { close(gated.first) })
	select {
	case a := <-answered:
		t.Fatalf("WaitPart answered %v, %v with only the first of %d blocks filled", a.filled, a.err, len(blocks))
	case h := <-ops.reading:
		if h != blocks[1] {
			t.Errorf("the receiver read ready pipe %d second, want the second block's %d", h, blocks[1])
		}
	}
	openRest.Do(func() { close(gated.rest) })
	a := <-answered
	if !a.filled || a.err != nil {
		t.Fatalf("WaitPart with every block filled = %v, %v; want filled", a.filled, a.err)
	}
	var b [1]byte
	if n, err := ended.Read(b[:]); n != 1 || b[0] != 'p' {
		t.Fatalf("the ended pipe read %q, %v; want p once the fill matched the record", b[:n], err)
	}
	received.Release()
	if back := r.l.ReturnLoan(r.caller, got.Loan.ID); back.Outcome != lend2.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v", back)
	}
}
