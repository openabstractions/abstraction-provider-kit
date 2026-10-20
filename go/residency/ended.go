package residency

// The ended pipe of a lend@2 loan. The lender holds the pipe's only write end; the caller of
// Lend receives the read end. One cause byte then end of file means the
// lender ended the loan: endedDamaged for bytes other than their digest,
// endedReturned for a Return or another ledger end. End of file alone means
// the lender exited. Before any cause, a loan whose proven is false reads
// one release byte: endedProven or endedUnproven.

import (
	"os"
	"slices"
	"sync"

	"github.com/openabstractions/abstraction-provider-kit/go/modelpack"
)

const (
	endedDamaged  byte = 'd'
	endedReturned byte = 'r'
	// endedProven is a loan's release byte when every lent byte matched
	// its digest, or a span record bound to the file trusts it.
	endedProven byte = 'p'
	// endedUnproven is a loan's release byte when its proof stopped
	// without a verdict: on battery, or for a read error.
	endedUnproven byte = 'u'
)

// endedPipe is the write end of one loan's ended pipe.
type endedPipe struct {
	mu       sync.Mutex
	w        *os.File
	released bool
}

// release writes the release byte b, endedProven or endedUnproven, once
// and before any cause. The pipe stays open.
func (e *endedPipe) release(b byte) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.w == nil || e.released {
		return
	}
	e.released = true
	//unchecked: a borrower that closed its read end has nothing left to tell
	e.w.Write([]byte{b})
}

// releaseByte answers the release byte row's loan reads now, or 0 while its
// proof is pending or for a loan that reads none: endedProven when every
// form is proven or trusted by its bound record, endedUnproven when a proof
// stopped without a verdict or a part has no proof that tells this lender.
// A form whose record holds its file is trusted once its fill has ended
// with every span it read matching the record: the engine needs every
// part filled before its first answer, so this adds no wait.
// A section from a package proven once is trusted; one whose proof waits
// behind another package's, or was deferred, reads u, so no answer waits
// for another package's proof. A disproved form ends the loan with a cause
// instead.
func releaseByte(row *lent) byte {
	if !row.awaiting || row.released {
		return 0
	}
	b := endedProven
	for _, r := range row.unproven {
		switch o := modelpack.ProofOutcome(r.outcome.Load()); {
		case r.trusted, o == modelpack.ProofProven, r.section != nil && r.section.Proven():
		case o == modelpack.ProofDamaged, o == modelpack.ProofCopyDamaged:
			return 0
		case !r.told, o != 0:
			b = endedUnproven
		default:
			return 0
		}
	}
	for _, d := range row.devices {
		switch {
		case d.disproved.Load():
			return 0
		case d.proven.Load(), d.trusted.Load() && !d.mismatched.Load() && d.filledWell():
		case d.unsettled.Load():
			b = endedUnproven
		default:
			return 0
		}
	}
	return b
}

// releaseLoans writes the release byte of every loan in the ledger whose
// proof has a verdict now.
func (l *Lender) releaseLoans() {
	type release struct {
		pipe *endedPipe
		b    byte
	}
	var out []release
	l.mu.Lock()
	for _, row := range l.ledger {
		if row.ended == nil {
			continue
		}
		if b := releaseByte(row); b != 0 {
			row.released = true
			out = append(out, release{row.ended, b})
		}
	}
	l.mu.Unlock()
	for _, r := range out {
		r.pipe.release(r.b)
	}
}

// awaited reports whether a loan of d waits for its release byte: d's
// proof then runs at normal priority.
func (l *Lender) awaited(d *deviceForm) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, row := range l.ledger {
		if row.ended != nil && row.awaiting && !row.released && slices.Contains(row.devices, d) {
			return true
		}
	}
	return false
}

// end writes cause and closes the write end, once. A nil pipe, a loan@1
// loan's, does nothing.
func (e *endedPipe) end(cause byte) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.w == nil {
		return
	}
	//unchecked: a borrower that closed its read end has nothing left to tell
	e.w.Write([]byte{cause})
	//unchecked: closing the lender's own write end
	e.w.Close()
	e.w = nil
}

// lendEnded makes the ended pipe of the loan id, places its read end in
// the caller's process and keeps the write end in the loan's row. A loan
// that left the ledger meanwhile is told its end at once, and a loan whose
// weights a proof found damaged meanwhile is ended as damaged. It answers
// the read end's value in the caller, or 0 when the pipe could not be made:
// the loan then stands without one.
func (l *Lender) lendEnded(c Caller, id string) uintptr {
	l.mu.Lock()
	var forms []*deviceForm
	if row := l.ledger[id]; row != nil {
		forms = row.devices
	}
	l.mu.Unlock()
	damaged := func() bool { return slices.ContainsFunc(forms, func(d *deviceForm) bool { return d.disproved.Load() }) }
	r, w, err := lenderPipe()
	if err != nil {
		l.logf("residency: loan %s has no ended pipe: %v", id, err)
		return 0
	}
	value, err := c.Process.Duplicate(r.Fd(), endedAccess)
	//unchecked: the lender keeps no read end; the caller's copy is the only one
	r.Close()
	if err != nil {
		//unchecked: closing the write end of a pipe nobody reads
		w.Close()
		l.logf("residency: loan %s has no ended pipe: %v", id, err)
		return 0
	}
	pipe := &endedPipe{w: w}
	l.mu.Lock()
	row := l.ledger[id]
	if row != nil {
		row.ended = pipe
	}
	l.mu.Unlock()
	if row != nil {
		if b := l.releaseAtLend(row); b != 0 {
			pipe.release(b)
		}
	}
	switch {
	case row == nil && damaged():
		pipe.end(endedDamaged)
	case row == nil:
		pipe.end(endedReturned)
	case damaged():
		l.endDamaged(forms...)
	}
	return value
}

// endDamaged ends, as damaged, every loan in the ledger that lends one of
// forms: each borrower reads the cause byte endedDamaged on its ended pipe,
// and the loan leaves the ledger.
func (l *Lender) endDamaged(forms ...*deviceForm) {
	l.endDamagedWhere(func(row *lent) bool {
		return slices.ContainsFunc(row.devices, func(d *deviceForm) bool { return slices.Contains(forms, d) })
	})
}

// endDamagedLoans ends, as damaged, every loan in the ledger of one of
// models, whose holdings a damaged file gave up.
func (l *Lender) endDamagedLoans(models ...string) {
	l.endDamagedWhere(func(row *lent) bool { return slices.Contains(models, row.loan.Model) })
}

func (l *Lender) endDamagedWhere(damaged func(*lent) bool) {
	l.mu.Lock()
	var rows []*lent
	var pipes []*endedPipe
	for _, row := range l.ledger {
		if damaged(row) {
			rows = append(rows, row)
			pipes = append(pipes, row.ended)
		}
	}
	l.mu.Unlock()
	for i, row := range rows {
		pipes[i].end(endedDamaged)
		if l.drop(row) {
			l.logf("residency: loan %s of %s ended: its weights are damaged", row.loan.ID, row.loan.Model)
		}
	}
}

// releaseAtLend answers the release byte row's loan reads at Lend, and
// marks it released: endedUnproven at once on battery for a proof still
// pending, while no form of the row is filling or has met a span other
// than its record. Those wait for the fill's end or the whole proof.
func (l *Lender) releaseAtLend(row *lent) byte {
	l.mu.Lock()
	b := releaseByte(row)
	pending := b == 0 && row.awaiting && !row.released &&
		!slices.ContainsFunc(row.devices, func(d *deviceForm) bool {
			return d.disproved.Load() || d.mismatched.Load() || d.filling()
		})
	l.mu.Unlock()
	if pending {
		if battery, err := l.onBattery(); err == nil && battery {
			b = endedUnproven
		}
	}
	if b == 0 {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if row.released {
		return 0
	}
	row.released = true
	return b
}

// endForms ends, with r, every loan in the ledger that lends one of forms:
// a holding given up with nothing proven damaged.
func (l *Lender) endForms(forms ...*deviceForm) {
	l.mu.Lock()
	var rows []*lent
	for _, row := range l.ledger {
		if slices.ContainsFunc(row.devices, func(d *deviceForm) bool { return slices.Contains(forms, d) }) {
			rows = append(rows, row)
		}
	}
	l.mu.Unlock()
	for _, row := range rows {
		if l.drop(row) {
			l.logf("residency: loan %s of %s ended: its holding is given up", row.loan.ID, row.loan.Model)
		}
	}
}
