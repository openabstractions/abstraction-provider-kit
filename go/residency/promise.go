package residency

// Promise parts. A device form whose object OA's span record holds
// for the file's journaled binding is lent while it is still being filled:
// each allocation is exported as soon as it is made, the loan is made once
// every allocation exists, and a part still filling is lent as a promise
// with a ready pipe. The lender writes one byte on that pipe when the part's
// lane has uploaded every byte and checked each span against the record,
// and closes it with no byte when the fill fails. Once the whole fill has
// matched the record, each loan with a promise part of the form reads p on
// its ended pipe.

import (
	"context"
	"errors"
	"fmt"
	"os"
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
}

func newPromiseFill(allocs int) *promiseFill {
	return &promiseFill{allocated: make(chan struct{}), done: make(chan struct{}), left: allocs,
		filled: map[*deviceAlloc]bool{}, waiting: map[*deviceAlloc][]*os.File{}}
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

// finish ends the fill with err: every ready pipe still waiting closes
// with no byte when err is set, and with its byte otherwise.
func (p *promiseFill) finish(err error) {
	p.mu.Lock()
	p.err, p.finished = err, true
	waiting := p.waiting
	p.waiting = map[*deviceAlloc][]*os.File{}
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

// laneFilled is the fill's word that a's lane ended: every byte of a is
// uploaded and checked.
func (d *deviceForm) laneFilled(a *deviceAlloc) {
	if d.promise != nil {
		d.promise.laneFilled(a)
	}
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

// lendsEarly reports whether the role p's object may be lent while it is
// filled: OA's span record holds it for the file's binding, and the binding
// has a change journal, so the fill proves every span against the record
// as it reads it and no proof runs behind the load.
func (l *Lender) lendsEarly(p Part, binding string) bool {
	_, ok := recordFor(l.opts.Records, p, binding)
	return ok && modelfiles.BindingJournaled(binding)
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
		chunks, _, err := fillAllocations(fill, d, d.file, l.opts.Records)
		if err == nil {
			d.chunks = chunks
			d.proven.Store(true)
		}
		d.promise.finish(err)
		logged(err)
		l.earlyFilled(model, d, err)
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
// matched the record writes p to the ended pipe of every loan whose promise
// parts are all proven now. Bytes other than the record's are damage, as a
// proof behind the load finds it; any other failure gives the holding up,
// and each engine waiting on a ready pipe reads its end.
func (l *Lender) earlyFilled(model string, d *deviceForm, err error) {
	if l.earlyEnded != nil {
		defer l.earlyEnded(model, err)
	}
	switch {
	case err == nil:
		l.provenLoans()
	case errors.Is(err, modelfiles.ErrDigest):
		l.disprove(model, d, err)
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

// provenLoans writes p to the ended pipe of every loan with a promise part
// whose forms' fills have all matched the record.
func (l *Lender) provenLoans() {
	l.mu.Lock()
	var pipes []*endedPipe
	for _, row := range l.ledger {
		if row.promised != nil && row.ended != nil && promisesProven(row.promised) {
			pipes = append(pipes, row.ended)
		}
	}
	l.mu.Unlock()
	for _, p := range pipes {
		p.proven()
	}
}

func promisesProven(forms []*deviceForm) bool {
	return !slices.ContainsFunc(forms, func(d *deviceForm) bool { return d.promise.pending() || d.promise.err != nil })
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
