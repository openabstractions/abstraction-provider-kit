package residency

// lend@2 (storage lends stored content to a
// process). The lender answers abstraction.storage/lend@2 beside loan@1 from
// one ledger: a lend@2 loan is a holding's loan with the store and object the
// caller named and the holding process's program. This lender makes mapping
// and device parts; link and copy deliveries read no_acceptable_delivery
// until modelbridge's placement code moves here. The rights decision stays
// the one loan@1 takes until the security review folds it into
// abstraction.storage/lend.

import (
	"context"
	"slices"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
)

// lendMeta is what a lend@2 loan names beside its holding's loan.
type lendMeta struct {
	store, program string
}

func lendRefuse(outcome lend2.LendOutcome, detail string) lend2.LendResult {
	return lend2.LendResult{Outcome: outcome, Detail: detail}
}

// Lend lends the stored content store and object name to the proven caller:
// every handle lands in the caller's process, and program is the caller's
// own label for the process it hands them to. object is a model manifest id;
// any other object reads not_permitted.
func (l *Lender) Lend(ctx context.Context, c Caller, store, object, program string, accepts []lend2.Delivery, devices []lend2.DeviceHandle, resourceLease string) lend2.LendResult {
	return l.LendWith(ctx, c, store, object, program, accepts, devices, resourceLease, false)
}

// LendWith is Lend with its give_up_after argument: true marks
// the loan as wanting no holding after it.
func (l *Lender) LendWith(ctx context.Context, c Caller, store, object, program string, accepts []lend2.Delivery, devices []lend2.DeviceHandle, resourceLease string, giveUpAfter bool) lend2.LendResult {
	switch {
	case len(store) > 128 || !validLaunch(store) && store != "":
		return lendRefuse(lend2.LendOutcomeInvalid, "store is at most 128 characters with no control character")
	case !validLaunch(program):
		return lendRefuse(lend2.LendOutcomeInvalid, "program is 1 to 128 characters with no control character")
	case len(accepts) == 0 || len(accepts) > 6:
		return lendRefuse(lend2.LendOutcomeInvalid, "accepts names 1 to 6 deliveries")
	case object == "" || len(object) > 256:
		return lendRefuse(lend2.LendOutcomeInvalid, "object is 1 to 256 characters")
	case modelfiles.CheckDigest(object) != nil:
		// Until the security review of the fold into abstraction.storage/lend
		// lend@2 is decided by loan@1's
		// borrow right on a model, and lends model manifests only.
		return lendRefuse(lend2.LendOutcomeNotPermitted, "this lender lends model manifests only, by manifest id")
	case c.Process == nil:
		// The parts are placed in the caller's process; a caller whose
		// process the transport could not open receives none.
		return lendRefuse(lend2.LendOutcomeNotPermitted, "the loan's handles land in the caller's process, which is unavailable")
	}
	// link and copy deliveries, hard links among them, are never made until
	// that review: they map to no loan@1 delivery and drop out below.
	var old []loan.Delivery
	for _, d := range accepts {
		if w, ok := d.WireName(); ok {
			if w == "stream" {
				w = "bytes"
			}
			if v, ok := loan.ParseDelivery(w); ok && !slices.Contains(old, v) {
				old = append(old, v)
			}
		}
	}
	if len(old) == 0 {
		return lendRefuse(lend2.LendOutcomeNoAcceptableDelivery, "this lender lends a mapping part of every role")
	}
	var oldDevices []loan.DeviceHandle
	for _, d := range devices {
		if w, ok := d.WireName(); ok {
			if v, ok := loan.ParseDeviceHandle(w); ok {
				oldDevices = append(oldDevices, v)
			}
		}
	}
	r := l.borrow(ctx, c, object, program, old, oldDevices, resourceLease, slices.Contains(accepts, lend2.DeliveryPromise), giveUpAfter)
	result := lend2.LendResult{Outcome: lendOutcome(r.Outcome), Detail: r.Detail, Refusal: r.Refusal}
	if r.Loan != nil {
		meta := lendMeta{store: store, program: program}
		var ready map[int]int64
		l.mu.Lock()
		if row := l.ledger[r.Loan.ID]; row != nil {
			row.meta = &meta
			ready = row.ready
		}
		l.mu.Unlock()
		v := toLending(r.Loan, meta)
		// A promise part carries its ready pipe, which loan@1 has no field
		// for.
		for i, h := range ready {
			v.Parts[i].Ready = &h
		}
		result.Loan = &v
		if ended := l.lendEnded(c, r.Loan.ID); ended != 0 {
			e := int64(ended)
			result.Ended = &e
		}
	}
	return result
}

func lendOutcome(o loan.BorrowOutcome) lend2.LendOutcome {
	switch o {
	case loan.BorrowOutcomeLent:
		return lend2.LendOutcomeLent
	case loan.BorrowOutcomeUnknownModel:
		return lend2.LendOutcomeUnknownObject
	case loan.BorrowOutcomeNoAcceptableDelivery:
		return lend2.LendOutcomeNoAcceptableDelivery
	case loan.BorrowOutcomeBusy:
		return lend2.LendOutcomeBusy
	case loan.BorrowOutcomeNotPermitted:
		return lend2.LendOutcomeNotPermitted
	case loan.BorrowOutcomeInvalid:
		return lend2.LendOutcomeInvalid
	case loan.BorrowOutcomeForbidden:
		return lend2.LendOutcomeForbidden
	}
	return lend2.LendOutcomeUnavailable
}

// toLending spells a holding's loan in lend@2's words: model is the object,
// bytes is stream; every other name keeps its spelling.
func toLending(v *loan.Loan, meta lendMeta) lend2.Loan {
	out := lend2.Loan{ID: v.ID, Store: meta.store, Object: v.Model, Program: meta.program,
		Lease: v.Lease, Residence: lend2.Residence(v.Residence), Proven: v.Proven, Parts: make([]lend2.Part, 0, len(v.Parts))}
	for _, p := range v.Parts {
		q := lend2.Part{Role: p.Role, Digest: p.Digest, Length: p.Length, Handle: p.Handle, Offset: p.Offset, Writable: p.Writable}
		w, _ := p.Delivery.WireName()
		if w == "bytes" {
			w = "stream"
		}
		q.Delivery, _ = lend2.ParseDelivery(w)
		if p.Backing != nil {
			bw, _ := p.Backing.WireName()
			if b, ok := lend2.ParseBacking(bw); ok {
				q.Backing = &b
			}
		}
		if p.Device != nil {
			dw, _ := p.Device.WireName()
			if d, ok := lend2.ParseDeviceHandle(dw); ok {
				q.Device = &d
			}
		}
		out.Parts = append(out.Parts, q)
	}
	return out
}

// ReturnLoan is lend@2's Return; loan@1 and lend@2 share one ledger.
func (l *Lender) ReturnLoan(c Caller, id string) lend2.ReturnResult {
	r := l.Return(c, id)
	w, _ := r.Outcome.WireName()
	o, _ := lend2.ParseReturnOutcome(w)
	return lend2.ReturnResult{Outcome: o, Detail: r.Detail}
}

// LoansV2 is lend@2's Loans: the caller's loans in force in lend@2's words.
func (l *Lender) LoansV2(c Caller, continuation string, limit int64) lend2.LoanPage {
	p := l.Loans(c, continuation, limit)
	w, _ := p.Outcome.WireName()
	o, _ := lend2.ParseLoansOutcome(w)
	out := lend2.LoanPage{Outcome: o, Continuation: p.Continuation, Complete: p.Complete, Loans: make([]lend2.Loan, 0, len(p.Loans))}
	l.mu.Lock()
	metas := make([]*lendMeta, len(p.Loans))
	for i := range p.Loans {
		// A loan@1 loan, or a lend@2 loan whose store is not yet recorded,
		// names its launch as its program: lend@2's program is never empty.
		// A loan that left the ledger since the page was read is not listed.
		if row := l.ledger[p.Loans[i].ID]; row != nil {
			metas[i] = &lendMeta{program: row.launch}
			if row.meta != nil {
				metas[i] = row.meta
			}
		}
	}
	l.mu.Unlock()
	for i := range p.Loans {
		if metas[i] != nil {
			out.Loans = append(out.Loans, toLending(&p.Loans[i], *metas[i]))
		}
	}
	return out
}
