package residency

// Promise parts. A device form whose object OA's span record holds
// for the file's journaled binding is lent while it is still being filled:
// each allocation is exported as soon as it is made, the loan is made once
// every allocation exists, and a part still filling is lent as a promise
// with a ready pipe. The lender writes one byte on that pipe when the part's
// lane has uploaded every byte and checked each span against the record,
// and closes it with no byte when the fill fails. A loan of a form whose
// record holds the file's binding reads p on its ended pipe when the fill
// ends with every span matching; any other reads it once the proof behind
// the load has passed (ended.go).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
)

// readyAccess is what the borrower's copy of a ready pipe may do: read its
// one byte, as endedAccess allows for the ended pipe.
const readyAccess = endedAccess

// promiseFill is a device form's fill that goes on after the form is lent.
type promiseFill struct {
	cancel context.CancelFunc
	// allocated closes once every allocation is made and exported, or the
	// fill ended first.
	allocated chan struct{}
	// done closes when the fill ends; err is its outcome.
	done chan struct{}
	err  error

	mu        sync.Mutex
	left      int
	allocOnce sync.Once
	finished  bool
	filled    map[*deviceAlloc]bool
	waiting   map[*deviceAlloc][]*os.File
	// held marks the lanes that read a span other than their record; their
	// ready pipes wait for the proof behind the load (settleHeld).
	held map[*deviceAlloc]bool
	// heldEnd is the proof's word on the held lanes: 0 while it runs, 1
	// when the whole object proved its digest, -1 otherwise.
	heldEnd int
}

func newPromiseFill(allocs int) *promiseFill {
	return &promiseFill{allocated: make(chan struct{}), done: make(chan struct{}), left: allocs,
		filled: map[*deviceAlloc]bool{}, waiting: map[*deviceAlloc][]*os.File{}, held: map[*deviceAlloc]bool{}}
}

// madeOne counts one allocation made and exported.
func (p *promiseFill) madeOne() {
	p.mu.Lock()
	p.left--
	all := p.left == 0
	p.mu.Unlock()
	if all {
		p.allocOnce.Do(func() { close(p.allocated) })
	}
}

// laneFilled writes the ready byte of every loan waiting on a: its bytes
// are uploaded and their spans matched the record.
func (p *promiseFill) laneFilled(a *deviceAlloc) {
	p.mu.Lock()
	p.filled[a] = true
	waiting := p.waiting[a]
	delete(p.waiting, a)
	p.mu.Unlock()
	for _, w := range waiting {
		//unchecked: an engine that closed its ready end has nothing to wait for
		w.Write([]byte{1})
		//unchecked: closing the lender's own write end
		w.Close()
	}
}

// laneHeld marks a's lane as one that read a span other than its record:
// a is not filled, and its ready pipes wait for settleHeld.
func (p *promiseFill) laneHeld(a *deviceAlloc) {
	p.mu.Lock()
	p.held[a] = true
	p.mu.Unlock()
}

// settleHeld ends the wait of the held lanes once: their ready pipes read
// their byte when proven is set, the whole object having proved its digest,
// and close with no byte otherwise. A later call changes nothing.
func (p *promiseFill) settleHeld(proven bool) {
	p.mu.Lock()
	if p.heldEnd != 0 {
		p.mu.Unlock()
		return
	}
	p.heldEnd = -1
	if proven {
		p.heldEnd = 1
	}
	var waiting []*os.File
	for a := range p.held {
		waiting = append(waiting, p.waiting[a]...)
		delete(p.waiting, a)
	}
	p.mu.Unlock()
	for _, w := range waiting {
		if proven {
			//unchecked: an engine that closed its ready end has nothing to wait for
			w.Write([]byte{1})
		}
		//unchecked: closing the lender's own write end
		w.Close()
	}
}

// finish ends the fill with err: every ready pipe still waiting closes
// with no byte when err is set, and with its byte otherwise, except those
// of held lanes, which wait for settleHeld after a fill without error.
func (p *promiseFill) finish(err error) {
	p.mu.Lock()
	p.err, p.finished = err, true
	if err != nil && p.heldEnd == 0 {
		p.heldEnd = -1
	}
	waiting := p.waiting
	p.waiting = map[*deviceAlloc][]*os.File{}
	if err == nil {
		for a := range p.held {
			if ws, ok := waiting[a]; ok && p.heldEnd == 0 {
				p.waiting[a] = ws
				delete(waiting, a)
			}
		}
	}
	p.mu.Unlock()
	for _, ws := range waiting {
		for _, w := range ws {
			if err == nil {
				//unchecked: an engine that closed its ready end has nothing to wait for
				w.Write([]byte{1})
			}
			//unchecked: closing the lender's own write end
			w.Close()
		}
	}
	p.allocOnce.Do(func() { close(p.allocated) })
	close(p.done)
}

// ready answers a ready pipe for a, still filling, whose write end the fill
// keeps; nil when a is filled, and lent as a device part.
func (p *promiseFill) ready(a *deviceAlloc) (*os.File, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.finished && p.err != nil:
		return nil, fmt.Errorf("%w: the fill failed: %v", errGivenUp, p.err)
	case p.held[a] && p.heldEnd < 0:
		return nil, fmt.Errorf("%w: a span of its weights differs from their record", errGivenUp)
	case p.held[a] && p.heldEnd == 0:
		// Waits for the proof behind the load, also after the fill ended.
	case p.finished || p.filled[a]:
		return nil, nil
	}
	r, w, err := lenderPipe()
	if err != nil {
		return nil, err
	}
	p.waiting[a] = append(p.waiting[a], w)
	return r, nil
}

// pending reports whether the fill has not ended.
func (p *promiseFill) pending() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// filling reports whether d's fill goes on after its first loan.
func (d *deviceForm) filling() bool {
	return d.promise != nil && d.promise.pending()
}

// laneFilled is the fill's word that a's lane ended: every byte of a is
// uploaded and checked.
func (d *deviceForm) laneFilled(a *deviceAlloc) {
	if d.promise != nil {
		d.promise.laneFilled(a)
	}
}

// laneHeld is the fill's word that a's lane ended having read a span other
// than its record.
func (d *deviceForm) laneHeld(a *deviceAlloc) {
	if d.promise != nil {
		d.promise.laneHeld(a)
	}
}

// settleHeld ends the wait of d's held lanes (promiseFill.settleHeld).
func (d *deviceForm) settleHeld(proven bool) {
	if d.promise != nil {
		d.promise.settleHeld(proven)
	}
}

// filledWell reports that d's fill ended without an error; a fill that
// ended before the loan did.
func (d *deviceForm) filledWell() bool {
	if d.promise == nil {
		return true
	}
	d.promise.mu.Lock()
	defer d.promise.mu.Unlock()
	return d.promise.finished && d.promise.err == nil
}

// waitFilled waits for d's fill when it goes on after the loan, and
// answers its error.
func (d *deviceForm) waitFilled() error {
	if d.promise == nil {
		return nil
	}
	<-d.promise.done
	return d.promise.err
}

// stopFill stops d's fill and waits for it to end, before d's allocations
// are freed.
func (d *deviceForm) stopFill() {
	if d.promise != nil {
		d.promise.cancel()
		<-d.promise.done
	}
}

// notEarly answers why the role d's object may not be lent while it is
// filled, or "" when it may: OA's span record holds the object, so the fill
// proves every span it reads against the record before the engine may use
// it, and the file's binding has a change journal. A record that does not
// name this file yet has the spans the fill does not read proven behind the
// load. The words are the log line's and the model page's.
func (l *Lender) notEarly(d *deviceForm) string {
	binding := d.binding
	if l.opts.Records == nil {
		return "the span record folder is unavailable"
	}
	if r := d.spanRecord(l.opts.Records); r.want == nil {
		if r.found {
			return "its span record is of other bytes; this load's proof writes it again"
		}
		return "no span record of its bytes yet; this load's proof writes one"
	}
	switch {
	case binding == "":
		return "its file's identity could not be read"
	case !modelfiles.BindingJournaled(binding):
		return "its file's volume keeps no change journal"
	}
	return ""
}

// fillEarly runs d's fill on its own context, which only d's free ends, and
// answers d once every allocation is made and exported. The fill goes on;
// its end proves the form, writes p to its loans' ended pipes, or gives
// the holding up. ctx is the borrowers' wait: when it ends before the
// allocations are made, the fill stops.
func (l *Lender) fillEarly(ctx context.Context, model string, d *deviceForm, logged func(error)) (*deviceForm, error) {
	fill, cancel := context.WithCancel(l.ctx)
	d.promise.cancel = cancel
	d.buffers = func(streams int, piece int64) (int, <-chan struct{}, func()) {
		return l.fillBuffers(fill, model, streams, piece)
	}
	go func() {
		chunks, behind, err := fillAllocations(fill, d, d.file, l.opts.Records)
		if err == nil {
			d.chunks = chunks
			d.proven.Store(behind == nil)
		}
		d.promise.finish(err)
		logged(err)
		l.earlyFilled(model, d, err)
		// The fill's read buffers go back to the system once its loans
		// read their release byte.
		debug.FreeOSMemory()
		if err != nil || behind == nil {
			d.settle()
		}
		if err == nil && behind != nil {
			// The proof begins as the fill ends. Its loans read p only once
			// it has passed, and it runs at normal priority while one
			// waits for that.
			if d.mismatched.Load() {
				l.logf("residency: a span of %s differs from its record; the whole object is hashed from disk", model)
			} else {
				l.logf("residency: %s's span record does not name its file as it is now; the bytes the fill did not read are proven behind the load", model)
			}
			l.behind.Go(func() { l.proveBehind(model, d, behind) })
		}
	}()
	select {
	case <-d.promise.allocated:
	case <-ctx.Done():
	}
	if ctx.Err() != nil || !d.promise.pending() && d.promise.err != nil {
		cancel()
		<-d.promise.done
		err := d.promise.err
		if err == nil {
			err = ctx.Err()
		}
		d.free()
		return nil, fmt.Errorf("%w: the fill: %v", errNoDeviceForm, err)
	}
	return d, nil
}

// earlyFilled ends a fill that went on after its form was lent. A fill that
// matched the record writes p to the ended pipe of every loan whose forms
// are all proven or trusted now. A span other than the record's let the fill
// go on, and the proof behind the load decides it. Two reads of one span
// that differed are judged by the whole object from disk; any other failure
// gives the holding up, and each engine waiting on a ready pipe reads its
// end.
func (l *Lender) earlyFilled(model string, d *deviceForm, err error) {
	if l.earlyEnded != nil {
		defer l.earlyEnded(model, err)
	}
	switch {
	case err == nil:
		l.releaseLoans()
	case errors.Is(err, modelfiles.ErrDigest):
		// Two reads of one span differed during the fill. The whole object
		// is hashed from disk before the file is marked: a good file gives
		// up this holding alone.
		if whole := passWhole(l.ctx, d, d.file, nil, nil, nil, nil); whole == nil {
			l.holdingDiffers(model, d, err)
		} else if errors.Is(whole, modelfiles.ErrDigest) {
			l.disprove(model, d, whole)
		} else {
			l.logf("residency: %s's file could not be hashed after its fill failed: %v", model, whole)
			d.unsettled.Store(true)
			l.releaseLoans()
			l.endForms(d)
			l.deviceFailed(d.dev, err)
			if h := l.placedWith(model, d); h != nil {
				l.evict(h, "its fill failed after its first loan: "+err.Error())
			}
		}
	default:
		l.deviceFailed(d.dev, err)
		if h := l.placedWith(model, d); h != nil {
			l.evict(h, "its fill failed after its first loan: "+err.Error())
		}
	}
}

// placedWith answers model's holding when it is placed and holds d; nil
// otherwise. A holding still being placed sees d's end itself (failed).
func (l *Lender) placedWith(model string, d *deviceForm) *holding {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.holdings[model]
	if h == nil || !h.placed || !slices.ContainsFunc(h.parts, func(r *resident) bool { return r.device == d }) {
		return nil
	}
	return h
}

// failed answers why d may not be placed: its bytes were disproved, or its
// fill, which went on after d was lent, has failed. nil for no form.
func (d *deviceForm) failed() error {
	switch {
	case d == nil:
		return nil
	case d.disproved.Load():
		return fmt.Errorf("%w: its weights differ from their record", errDamaged)
	case d.promise == nil:
		return nil
	}
	d.promise.mu.Lock()
	defer d.promise.mu.Unlock()
	if !d.promise.finished || d.promise.err == nil {
		return nil
	}
	return fmt.Errorf("%w: its device fill failed: %v", errGivenUp, d.promise.err)
}

// waitFills waits, for a borrower that takes no promise, until every device
// form of h that is still filling has filled.
func (l *Lender) waitFills(ctx context.Context, h *holding) error {
	for _, r := range h.parts {
		d := r.device
		if d == nil || d.promise == nil {
			continue
		}
		select {
		case <-d.promise.done:
		case <-ctx.Done():
			return errBusy
		}
		if err := l.failedFill(h, d); err != nil {
			return err
		}
	}
	return nil
}

// failedFill gives h up when d's fill, which went on after d was lent,
// failed, and answers errGivenUp, so the borrow fills the model again; nil
// while the fill runs or after it filled. A fill can fail before its
// holding holds the form, and earlyFilled then finds no holding to give up.
func (l *Lender) failedFill(h *holding, d *deviceForm) error {
	if d.promise == nil || d.promise.pending() || d.promise.err == nil {
		return nil
	}
	l.evict(h, "its fill failed after its first loan: "+d.promise.err.Error())
	return fmt.Errorf("%w: the fill failed: %v", errGivenUp, d.promise.err)
}

// promisePart lends a, still filling, as a promise part: its role object's
// digest (the mapping part's value), the allocation's export and a
// ready pipe whose read end lands in the borrower. It answers ok false when
// a is filled and is lent as a device part.
func (d *deviceForm) promisePart(p Process, values *[]uintptr, a *deviceAlloc, vk *loan.DeviceHandle) (part loan.Part, ready int64, ok bool, err error) {
	r, err := d.promise.ready(a)
	if err != nil || r == nil {
		return loan.Part{}, 0, false, err
	}
	readyEnd, err := p.Duplicate(r.Fd(), readyAccess)
	//unchecked: the lender keeps no read end; the borrower's copy is the only one
	r.Close()
	if err != nil {
		return loan.Part{}, 0, false, fmt.Errorf("a ready pipe: %w", err)
	}
	*values = append(*values, readyEnd)
	v, err := p.DuplicateSame(a.export)
	if err != nil {
		return loan.Part{}, 0, false, fmt.Errorf("a device part: %w", err)
	}
	*values = append(*values, v)
	return loan.Part{Role: d.part.Role, Digest: d.part.Digest, Length: a.Length, Delivery: loan.DeliveryPromise,
		Device: vk, Handle: int64(v), Offset: a.Offset, Writable: false}, int64(readyEnd), true, nil
}

// fillLogged is the device form's one log line, written when its fill ends.
func (l *Lender) fillLogged(model string, d *deviceForm, began, tabled, opened, leased time.Time) func(error) {
	ms := func(a, b time.Time) int64 { return b.Sub(a).Milliseconds() }
	return func(err error) {
		outcome := "lent while filling"
		if err != nil {
			outcome = "failed after its first loan: " + err.Error()
		}
		l.logf("residency: the device form of %s: file and tensor table %d ms, device %d ms, card lease %d ms, allocation and fill %d ms (%s), %s",
			model, ms(began, tabled), ms(tabled, opened), ms(opened, leased), ms(leased, time.Now()), &d.times, outcome)
	}
}
