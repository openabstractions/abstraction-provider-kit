package residency

// The ended pipe of a lend@2 loan. The lender holds the pipe's only write end; the caller of
// Lend receives the read end. One cause byte then end of file means the
// lender ended the loan: endedDamaged for bytes other than their digest,
// endedReturned for a Return or another ledger end. End of file alone means
// the lender exited.

import (
	"os"
	"slices"
	"sync"
)

const (
	endedDamaged  byte = 'd'
	endedReturned byte = 'r'
	// endedProven is written once, before any cause, on a loan with a
	// promise part when every promise part matched its digest.
	endedProven byte = 'p'
)

// endedPipe is the write end of one loan's ended pipe.
type endedPipe struct {
	mu         sync.Mutex
	w          *os.File
	sentProven bool
}

// proven writes endedProven once, before any cause: every promise part of
// the loan matched its digest. The pipe stays open.
func (e *endedPipe) proven() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.w == nil || e.sentProven {
		return
	}
	e.sentProven = true
	//unchecked: a borrower that closed its read end has nothing left to tell
	e.w.Write([]byte{endedProven})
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
	proven := false
	if row != nil {
		row.ended = pipe
		proven = row.promised != nil && promisesProven(row.promised)
	}
	l.mu.Unlock()
	if proven {
		pipe.proven()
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
