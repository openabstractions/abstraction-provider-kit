//go:build windows

package residency

import (
	"context"
	"sync"
	"testing"

	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
)

// resetDuringDuplicate is a borrowing process during whose first device-part
// duplication the GPU resets, as a reset may land while lend places the
// handles.
type resetDuringDuplicate struct {
	*selfProcess
	once  sync.Once
	reset func()
}

func (p *resetDuringDuplicate) DuplicateSame(h uintptr) (uintptr, error) {
	p.once.Do(p.reset)
	return p.selfProcess.DuplicateSame(h)
}

// KIT-MR11: no loan is made from a holding with an unverified chunk. A GPU
// reset that lands after the borrow's re-check, while the lender places the
// handles, makes that loan wait for the re-check the reset asks for: the
// borrow reads the device back before it is lent.
func TestAResetDuringTheLoanIsRecheckedBeforeTheLoanStands(t *testing.T) {
	r := newDeviceRig(t)
	r.borrow(t, "")
	reads := r.dev.reads
	proc := &resetDuringDuplicate{selfProcess: r.proc, reset: func() { r.l.GPUReset("test") }}
	caller := Caller{Program: r.caller.Program, Process: proc}
	got := r.l.Borrow(context.Background(), caller, r.m.model, "llama-server chat", deviceAccepts, vkNT, "")
	if got.Outcome != loan.BorrowOutcomeLent || got.Loan == nil {
		t.Fatalf("Borrow = %+v", got)
	}
	if r.dev.reads == reads {
		t.Fatal("a loan made across a GPU reset was lent without the re-check the reset asked for")
	}
	r.l.mu.Lock()
	h := r.l.holdings[r.m.model]
	checked, resets := h.checked, h.resets
	r.l.mu.Unlock()
	if checked != resets {
		t.Fatalf("the holding lent with %d resets checked of %d", checked, resets)
	}
}
