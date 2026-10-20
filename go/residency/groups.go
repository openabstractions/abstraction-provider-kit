package residency

import (
	"context"
	"time"

	res "github.com/openabstractions/abstraction-resource/go/client"
)

// Groups is the resource service's lease groups as the lender calls them
// (resource RES-L11; KIT-MR14). *abstraction-resource client.Client is one.
type Groups interface {
	AddBorrower(ctx context.Context, holding, borrowerLease, borrowerProgram string) (res.GroupChangeResult, error)
	RemoveBorrower(ctx context.Context, holding, borrowerLease string) (res.GroupChangeResult, error)
	YieldBorrowers(ctx context.Context, holding, reason string) (res.GroupChangeResult, error)
}

// groupBudget bounds the group calls one loan makes.
const groupBudget = 5 * time.Second

// holdingLease is one resource lease a holding is counted in.
type holdingLease struct {
	resource string
	lease    string
}

// leases are h's holding leases: its memory lease and its device form's
// card lease. l.mu is held, or h is not yet shared.
func (h *holding) holdingLeases() []holdingLease {
	out := append([]holdingLease(nil), h.leases...)
	for _, r := range h.parts {
		if r.device != nil && r.device.lease != "" {
			out = append(out, holdingLease{resource: "", lease: r.device.lease})
		}
	}
	return out
}

// group records row's resource lease as a borrower of each of the model's
// holding leases (KIT-MR14): AddBorrower on each holding, naming the
// borrowing program the transport bound to the Borrow call. The resource
// service compares it with the lease's holder (RES-L11); a lease another
// program holds reads not_permitted and joins no group. A failed call
// writes one log line, and the loan stands.
func (l *Lender) group(row *lent, h *holding) {
	groups := l.opts.Groups
	if groups == nil || row.resourceLease == "" {
		return
	}
	l.mu.Lock()
	holdings := h.holdingLeases()
	l.mu.Unlock()
	if len(holdings) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(l.ctx, groupBudget)
	defer cancel()
	var added []string
	for _, hl := range holdings {
		result, err := groups.AddBorrower(ctx, hl.lease, row.resourceLease, row.program)
		switch {
		case err != nil:
			l.logf("residency: loan %s did not join the group of %s: %v", row.loan.ID, hl.lease, err)
		case result.Outcome != res.GroupChangeOutcomeApplied:
			l.logf("residency: loan %s did not join the group of %s: %s", row.loan.ID, hl.lease, result.Outcome)
		default:
			added = append(added, hl.lease)
		}
	}
	l.mu.Lock()
	row.grouped = added
	ended := l.ledger[row.loan.ID] != row
	l.mu.Unlock()
	// A loan that ended while its group calls ran leaves the groups now.
	if ended {
		l.ungroup(row)
	}
}

// ungroup ends row's group records at its loan's end (KIT-MR14): a
// RemoveBorrower on each holding it joined, unless another loan in force of
// the same model names the same resource lease. It runs on its own
// goroutine; a failed call writes one log line.
func (l *Lender) ungroup(row *lent) {
	groups := l.opts.Groups
	if groups == nil {
		return
	}
	l.mu.Lock()
	grouped := row.grouped
	row.grouped = nil
	for _, other := range l.ledger {
		if other != row && other.resourceLease == row.resourceLease && other.loan.Model == row.loan.Model {
			grouped = nil
			break
		}
	}
	l.mu.Unlock()
	if len(grouped) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), groupBudget)
		defer cancel()
		for _, holding := range grouped {
			result, err := groups.RemoveBorrower(ctx, holding, row.resourceLease)
			switch {
			case err != nil:
				l.logf("residency: loan %s did not leave the group of %s: %v", row.loan.ID, holding, err)
			case result.Outcome != res.GroupChangeOutcomeApplied:
				l.logf("residency: loan %s did not leave the group of %s: %s", row.loan.ID, holding, result.Outcome)
			}
		}
	}()
}

// yieldDamaged asks every borrower of the repaired device holding's card
// lease to yield, so each engine restarts on the repaired holding
// (KIT-MR11).
func (l *Lender) yieldDamaged(model, lease string) {
	groups := l.opts.Groups
	if groups == nil || lease == "" {
		return
	}
	ctx, cancel := context.WithTimeout(l.ctx, groupBudget)
	defer cancel()
	result, err := groups.YieldBorrowers(ctx, lease, "damaged")
	switch {
	case err != nil:
		l.logf("residency: the borrowers of %s were not asked to yield after its repair: %v", model, err)
	case result.Outcome != res.GroupChangeOutcomeApplied:
		l.logf("residency: the borrowers of %s were not asked to yield after its repair: %s", model, result.Outcome)
	default:
		l.logf("residency: %d borrowers of %s were asked to yield after its repair", result.Borrowers, model)
	}
}
