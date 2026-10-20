//go:build windows

package residency

import (
	"context"
	"runtime"
	"testing"

	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
)

// A holding nobody borrows is given up as an eviction gives it up: it
// leaves the holdings, every resource lease it took is released, and its
// device allocations are freed.
func TestGiveUpUnborrowedFreesTheHolding(t *testing.T) {
	r := newDeviceRig(t)
	got, _ := lendDevice(t, r)
	if r.l.GiveUpUnborrowed(r.m.model, "test") {
		t.Fatal("a holding with a loan in force was given up")
	}
	if back := r.l.ReturnLoan(r.caller, got.Loan.ID); back.Outcome != lend2.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v", back)
	}
	if !r.l.GiveUpUnborrowed(r.m.model, "test") {
		t.Fatal("a holding nobody borrows was not given up")
	}
	r.l.mu.Lock()
	_, held := r.l.holdings[r.m.model]
	r.l.mu.Unlock()
	if held {
		t.Fatal("the given-up holding is still among the holdings")
	}
	r.held.mu.Lock()
	taken, released := len(r.held.taken), r.held.released
	r.held.mu.Unlock()
	if taken == 0 || released != taken {
		t.Fatalf("%d leases taken, %d released; want every one released", taken, released)
	}
	for _, d := range r.devices {
		if n := d.live(); n != 0 {
			t.Fatalf("%d device allocations are still live", n)
		}
	}
	if r.l.GiveUpUnborrowed(r.m.model, "test") {
		t.Fatal("a holding was given up twice")
	}
}

// A borrow that has reserved its loan wins over GiveUpUnborrowed: the
// holding stays and the borrow is lent from it. Run at the same moment,
// either the borrow keeps the holding or the holding was given up first and
// the borrow fills the model again; the borrow is lent in both.
func TestABorrowAtTheSameMomentKeepsTheHolding(t *testing.T) {
	r := newDeviceRig(t)
	first, _ := lendDevice(t, r)
	if back := r.l.ReturnLoan(r.caller, first.Loan.ID); back.Outcome != lend2.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v", back)
	}
	reserved, detail := r.l.reserve(r.caller.Program, r.m.model)
	if detail != "" {
		t.Fatal(detail)
	}
	if r.l.GiveUpUnborrowed(r.m.model, "test") {
		t.Fatal("a holding a borrow had reserved was given up")
	}
	r.l.unreserve(reserved)
	for range 20 {
		gave := make(chan bool, 1)
		go func() { gave <- r.l.GiveUpUnborrowed(r.m.model, "test") }()
		got := r.l.Lend(context.Background(), r.caller, "", r.m.model, "llama-server chat",
			[]lend2.Delivery{lend2.DeliveryMapping, lend2.DeliveryDevice}, []lend2.DeviceHandle{lend2.DeviceHandleVkNt}, "engine-lease")
		<-gave
		if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil {
			t.Fatalf("a borrow at the same moment as a give-up = %+v; want lent", got)
		}
		r.l.mu.Lock()
		h := r.l.holdings[r.m.model]
		r.l.mu.Unlock()
		if h == nil || h.gone {
			t.Fatal("the holding a loan was lent from is gone")
		}
		if back := r.l.ReturnLoan(r.caller, got.Loan.ID); back.Outcome != lend2.ReturnOutcomeReturned {
			t.Fatalf("Return = %+v", back)
		}
	}
}

// lendFlag lends r's model with give_up_after set as flag.
func lendFlag(t *testing.T, r *deviceRig, program string, flag bool) lend2.LendResult {
	t.Helper()
	got := r.l.LendWith(context.Background(), r.caller, "", r.m.model, program,
		[]lend2.Delivery{lend2.DeliveryMapping, lend2.DeliveryDevice}, []lend2.DeviceHandle{lend2.DeviceHandleVkNt}, "engine-lease", flag)
	if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil {
		t.Fatalf("Lend = %+v", got)
	}
	return got
}

// giveBack returns loan id.
func giveBack(t *testing.T, r *deviceRig, id string) {
	t.Helper()
	if back := r.l.ReturnLoan(r.caller, id); back.Outcome != lend2.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v", back)
	}
}

// heldNow reports whether r's model has a holding now.
func heldNow(r *deviceRig) bool {
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	h := r.l.holdings[r.m.model]
	return h != nil && !h.gone
}

// waitGone waits until r's model has no holding, or the test ends.
func waitGone(t *testing.T, r *deviceRig) {
	t.Helper()
	for heldNow(r) {
		select {
		case <-t.Context().Done():
			t.Fatal("the holding stayed in memory")
		default:
			runtime.Gosched()
		}
	}
}

// settledOf waits until the proof of r's model's device form has ended.
func settledOf(t *testing.T, r *deviceRig) {
	t.Helper()
	<-formOf(t, r, r.m.model).settled
}

// A loan lent with give_up_after ends, its proof ends, and the holding
// leaves memory with its leases released.
func TestGiveUpAfterLeavesWithItsLoan(t *testing.T) {
	r := newDeviceRig(t)
	got := lendFlag(t, r, "llama-server", true)
	settledOf(t, r)
	giveBack(t, r, got.Loan.ID)
	waitGone(t, r)
}

// The loan ends while the proof runs: the holding stays until the proof
// ends and its record is written.
func TestGiveUpAfterWaitsForProof(t *testing.T) {
	m := newDeviceModel(t)
	r := newDeviceRigWith(t, m, nil)
	began, release := heldProof(t, r)
	got := lendFlag(t, r, "llama-server", true)
	<-began
	giveBack(t, r, got.Loan.ID)
	if !heldNow(r) {
		t.Fatal("the holding left before its proof ended")
	}
	release()
	waitGone(t, r)
}

// The loan ends while a packaged section's proof runs: the holding stays
// until that proof tells its outcome.
func TestGiveUpAfterWaitsForPackageProof(t *testing.T) {
	r := newDeviceRig(t)
	got := lendFlag(t, r, "llama-server", true)
	settledOf(t, r)
	packaged := &resident{proofEnded: make(chan struct{})}
	r.l.mu.Lock()
	row := r.l.ledger[got.Loan.ID]
	row.unproven = append(row.unproven, packaged)
	r.l.mu.Unlock()
	giveBack(t, r, got.Loan.ID)
	if !heldNow(r) {
		t.Fatal("the holding left before its package proof ended")
	}
	packaged.endProof.Do(func() { close(packaged.proofEnded) })
	waitGone(t, r)
}

// A loan in force, a reserved borrow, or a borrow waiting for the fill keeps
// the holding after a flagged loan ends.
func TestGiveUpAfterYieldsToBorrow(t *testing.T) {
	t.Run("a loan in force", func(t *testing.T) {
		r := newDeviceRig(t)
		flagged := lendFlag(t, r, "llama-server", true)
		other := lendFlag(t, r, "llama-server", true)
		settledOf(t, r)
		giveBack(t, r, flagged.Loan.ID)
		if r.l.giveUp(r.m.model, "test", true) || !heldNow(r) {
			t.Fatal("a holding with a loan in force was given up")
		}
		giveBack(t, r, other.Loan.ID)
		waitGone(t, r)
	})
	t.Run("a reserved borrow", func(t *testing.T) {
		r := newDeviceRig(t)
		flagged := lendFlag(t, r, "llama-server", true)
		settledOf(t, r)
		reserved, detail := r.l.reserve(r.caller.Program, r.m.model)
		if detail != "" {
			t.Fatal(detail)
		}
		giveBack(t, r, flagged.Loan.ID)
		if r.l.giveUp(r.m.model, "test", true) || !heldNow(r) {
			t.Fatal("a holding a borrow had reserved was given up")
		}
		r.l.unreserve(reserved)
	})
	t.Run("a borrow waiting for the fill", func(t *testing.T) {
		r := newDeviceRig(t)
		flagged := lendFlag(t, r, "llama-server", true)
		settledOf(t, r)
		r.l.mu.Lock()
		r.l.holdings[r.m.model].waiters++
		r.l.mu.Unlock()
		giveBack(t, r, flagged.Loan.ID)
		if r.l.giveUp(r.m.model, "test", true) || !heldNow(r) {
			t.Fatal("a holding a borrow waits for was given up")
		}
		r.l.mu.Lock()
		r.l.holdings[r.m.model].waiters--
		r.l.mu.Unlock()
	})
}

// A holding once lent without the flag stays after a flagged loan ends.
func TestGiveUpAfterKeepsUnflaggedHolding(t *testing.T) {
	r := newDeviceRig(t)
	plain := lendFlag(t, r, "llama-server", false)
	giveBack(t, r, plain.Loan.ID)
	flagged := lendFlag(t, r, "llama-server", true)
	settledOf(t, r)
	giveBack(t, r, flagged.Loan.ID)
	if r.l.giveUp(r.m.model, "test", true) || !heldNow(r) {
		t.Fatal("a holding an unflagged loan borrowed was given up")
	}
}

// Without give_up_after the holding is kept after its loan ends.
func TestLendWithoutGiveUpAfterKeepsHolding(t *testing.T) {
	r := newDeviceRig(t)
	got := lendFlag(t, r, "llama-server", false)
	settledOf(t, r)
	giveBack(t, r, got.Loan.ID)
	if r.l.giveUp(r.m.model, "test", true) || !heldNow(r) {
		t.Fatal("a holding lent without the flag was given up")
	}
}

// A program text ending in " (prepare)" is lent and kept like any other.
func TestProgramTextCarriesNoBehaviour(t *testing.T) {
	r := newDeviceRig(t)
	got := r.l.Lend(context.Background(), r.caller, "", r.m.model, "llama-server (prepare)",
		[]lend2.Delivery{lend2.DeliveryMapping, lend2.DeliveryDevice}, []lend2.DeviceHandle{lend2.DeviceHandleVkNt}, "engine-lease")
	if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil {
		t.Fatalf("Lend = %+v", got)
	}
	settledOf(t, r)
	giveBack(t, r, got.Loan.ID)
	if r.l.giveUp(r.m.model, "test", true) || !heldNow(r) {
		t.Fatal("a program text gave the holding up")
	}
}
