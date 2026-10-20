package residency

import "slices"

// GiveUpUnborrowed gives up model's holding when nobody borrows it: no loan
// of it is in the ledger, no borrow has reserved one, and no borrow waits
// for its fill. It frees the holding as an eviction does. It reports
// whether it gave the holding up; a holding still filling, or one a borrow
// reached first, stays. The check and the mark are one step under the
// lender's lock, and a borrow reserves its loan under the same lock before
// it looks for the holding, so a borrow that arrives at the same moment
// either keeps the holding or fills the model again.
func (l *Lender) GiveUpUnborrowed(model, why string) bool {
	return l.giveUp(model, why, false)
}

// giveUp is GiveUpUnborrowed; flaggedOnly also keeps a holding any loan
// without give_up_after was lent from.
func (l *Lender) giveUp(model, why string, flaggedOnly bool) bool {
	l.mu.Lock()
	h := l.holdings[model]
	if h == nil || h.gone || !h.placed || h.waiters > 0 || flaggedOnly && h.kept ||
		slices.ContainsFunc(l.pending, func(p *pendingLoan) bool { return p.model == model }) ||
		l.lentLocked(model) {
		l.mu.Unlock()
		return false
	}
	l.leave(h)
	l.mu.Unlock()
	l.freeGone(h, why)
	return true
}

// lentLocked reports whether a loan of model is in the ledger; the caller
// holds the lender's mu.
func (l *Lender) lentLocked(model string) bool {
	for _, row := range l.ledger {
		if row.loan.Model == model {
			return true
		}
	}
	return false
}

// giveUpAfterProof gives up model's holding after a loan lent with
// give_up_after ended. It waits until every one of forms has no proof
// running and every one of sections has its package proof's outcome. It
// then gives the holding up when flagged loans alone have borrowed it and
// nobody borrows it now.
func (l *Lender) giveUpAfterProof(model string, forms []*deviceForm, sections []*resident) {
	for _, r := range sections {
		if r.proofEnded == nil {
			continue
		}
		select {
		case <-r.proofEnded:
		case <-l.ctx.Done():
			return
		}
	}
	for _, d := range forms {
		if d.settled == nil {
			continue
		}
		select {
		case <-d.settled:
		case <-l.ctx.Done():
			return
		}
	}
	if l.giveUp(model, "the loans that asked for it have ended", true) {
		return
	}
	l.logf("residency: %s stays in memory after a loan that wanted none: another loan or borrow holds it", model)
}
