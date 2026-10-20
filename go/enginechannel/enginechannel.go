// Package enginechannel is the launcher's end of an engine's channel. A
// Handoff makes the channel before the engine starts and names the engine's
// end in ABSTRACTION_ENGINE; a Channel then runs calls on it. Each frame is a
// four-byte big-endian length and one compact base.Frame. The engine's end
// has exactly one other end, this process's, so no peer check applies.
package enginechannel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/openabstractions/abstraction-identity/go/abstraction/identity/api"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine/base"
)

const (
	// variable names the engine's end of its channel in its environment.
	variable = "ABSTRACTION_ENGINE"
	// prefix starts variable's value: oa-engine:<H> on Windows,
	// oa-engine:<read>,<write> elsewhere.
	prefix = "oa-engine:"
	// frameLimit is the largest frame body either end sends.
	frameLimit = int(api.IPCDefaultMaxFrame)
)

// errClosed is a call on a channel whose engine is gone.
var errClosed = errors.New("enginechannel: the engine's channel closed")

// Ended is a call that ended without its result, as the engine SDK's Done
// says: cancelled, refused, failed or unsupported. Detail is one
// display-grade sentence with its control characters removed.
type Ended struct {
	Reason base.DoneReason
	Detail string
}

func (e *Ended) Error() string {
	if e.Detail == "" {
		return "engine call " + e.Reason.String()
	}
	return "engine call " + e.Reason.String() + ": " + e.Detail
}

// Options configure a Channel.
type Options struct {
	// Fault receives each failure the engine reports beneath every request,
	// on the channel's reading goroutine.
	Fault func(*base.Fault)
	// Idle is how long a frame being written to the engine may move no
	// byte before the engine counts as stuck; zero never does.
	// Output silence is no sign: only a write the engine does not take.
	Idle time.Duration
	// Stalled receives the stuck write before the channel closes, on its
	// own goroutine.
	Stalled func(Stall)
	// Overrun receives a call the engine had not ended Idle after its
	// cancel; the call keeps running.
	Overrun func(request int64)
	// after replaces time.AfterFunc in tests.
	after func(time.Duration, func()) func() bool
}

// Stall is a write the engine stopped taking: the frame's kind and call
// (0 for none) and how long no byte of it moved.
type Stall struct {
	Kind    base.FrameKind
	Request int64
	Idle    time.Duration
}

// ErrNotReading answers every open call on a channel whose engine stopped
// reading it.
var ErrNotReading = errors.New("enginechannel: the engine stopped reading its channel")

// A Channel runs calls on one engine's channel. Calls run concurrently.
type Channel struct {
	conn io.ReadWriteCloser
	opts Options
	// out hands one encoded frame at a time to the writer, the only
	// goroutine that writes conn; first carries the credit with request 0,
	// which the writer sends before any other frame.
	out   chan []byte
	first chan []byte
	// stalled is set before the writer closes conn for a stuck engine.
	stalled atomic.Bool

	mu       sync.Mutex
	next     int64
	calls    map[int64]*call
	services []base.ServiceState
	// flow is set when the engine paces its input with credit frames.
	flow   bool
	err    error
	ready  chan struct{}
	closed chan struct{}
}

type call struct {
	// window is each input stream's unacknowledged chunks, by param, when
	// the engine paces its input.
	window    map[int32]*window
	mu        sync.Mutex
	out       map[int32]io.Writer
	event     func([]byte) error
	failed    error
	abandoned bool
	reply     chan *base.Frame
	// ended closes when Call returns; the call's input streams stop there.
	ended chan struct{}
}

// New reads frames from conn until it closes.
func New(conn io.ReadWriteCloser, opts Options) *Channel {
	c := &Channel{conn: conn, opts: opts, calls: map[int64]*call{}, ready: make(chan struct{}), closed: make(chan struct{}),
		out: make(chan []byte), first: make(chan []byte, 1)}
	go c.read()
	go c.writer()
	return c
}

// Ready waits for the engine's SDK to list the services it serves.
func (c *Channel) Ready(ctx context.Context) ([]base.ServiceState, error) {
	select {
	case <-c.ready:
		return c.services, nil
	case <-c.closed:
		return nil, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Close closes this process's end; the engine's SDK then cancels its calls
// and serve returns.
func (c *Channel) Close() error {
	err := c.conn.Close()
	<-c.closed
	return err
}

// send hands f to the writer. It gives up when ctx ends, when ended closes
// (the call's reply came) or when the channel closes; a frame the writer
// took is written whole or the channel closes.
// doneOf is ctx's Done, or a channel that never closes for a nil ctx.
func doneOf(ctx context.Context) <-chan struct{} {
	if ctx == nil {
		return nil
	}
	return ctx.Done()
}

func (c *Channel) send(ctx context.Context, ended <-chan struct{}, f *base.Frame) error {
	out := base.AppendFrame(nil, f)
	if len(out)-4 > frameLimit {
		return fmt.Errorf("enginechannel: a %s frame of %d bytes is past one frame; values above inline_limit travel on a stream or in mapped memory", f.Kind, len(out)-4)
	}
	select {
	case c.out <- out:
		return nil
	case <-doneOf(ctx):
		return ctx.Err()
	case <-ended:
		return errCallEnded
	case <-c.closed:
		return c.err
	}
}

// sendUntilClosed is send for a frame no call waits on: it goes once the
// writer takes it, or never once the channel closes.
func (c *Channel) sendUntilClosed(f *base.Frame) error {
	return c.send(nil, nil, f)
}

// write writes one frame in steps of at most one inline value. With Idle
// set, a step the engine takes no byte of within Idle closes the channel.
func (c *Channel) write(out []byte) error {
	if c.opts.Idle <= 0 {
		_, err := c.conn.Write(out)
		return err
	}
	var f base.Frame
	//unchecked: the frame was encoded here; its kind and call only name the stall
	_ = f.UnmarshalCompact(out[4:])
	for len(out) > 0 {
		step := out[:min(len(out), int(base.InlineLimit))]
		// The first expiry arms the timer once more: a computer waking from
		// sleep fires timers before the engine's reader runs again. A
		// second expiry with the same step unmoved is a stuck engine.
		w := &stepWatch{c: c, f: &f}
		w.arm()
		n, err := c.conn.Write(step)
		w.done()
		if err != nil {
			return err
		}
		out = out[n:]
	}
	return nil
}

// stepWatch watches one step of a write. Its first expiry arms it once
// more: a computer waking from sleep fires timers before the engine's
// reader runs again. A second expiry with the step still unmoved is a stuck
// engine.
type stepWatch struct {
	c        *Channel
	f        *base.Frame
	mu       sync.Mutex
	stop     func() bool
	expired  bool
	finished bool
}

func (w *stepWatch) arm() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stop = w.c.after(w.c.opts.Idle, w.expire)
}

func (w *stepWatch) expire() {
	w.mu.Lock()
	if w.finished {
		w.mu.Unlock()
		return
	}
	if !w.expired {
		w.expired = true
		w.stop = w.c.after(w.c.opts.Idle, w.expire)
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()
	w.c.stall(Stall{Kind: w.f.Kind, Request: w.f.Request, Idle: 2 * w.c.opts.Idle})
}

func (w *stepWatch) done() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.finished = true
	w.stop()
}

// after runs f once d has passed and answers a stop; tests replace it with
// a clock that jumps.
func (c *Channel) after(d time.Duration, f func()) func() bool {
	if c.opts.after != nil {
		return c.opts.after(d, f)
	}
	return time.AfterFunc(d, f).Stop
}

// stall reports the stuck write and closes the channel; every open call is
// answered ErrNotReading.
func (c *Channel) stall(s Stall) {
	if c.stalled.Swap(true) {
		return
	}
	if c.opts.Stalled != nil {
		go c.opts.Stalled(s)
	}
	//unchecked: the reader's error closes the channel and answers every call
	_ = c.conn.Close()
}

// writer writes each frame handed to it, the credit with request 0 first.
// A failed write closes conn, which ends the reader and the channel.
func (c *Channel) writer() {
	for {
		var out []byte
		select {
		case out = <-c.first:
		default:
			select {
			case out = <-c.first:
			case out = <-c.out:
			case <-c.closed:
				return
			}
		}
		if err := c.write(out); err != nil {
			//unchecked: the reader's error closes the channel and answers every call
			_ = c.conn.Close()
			return
		}
	}
}

// Call runs one call of service's method and answers its result record's
// encoding; a handler without a result answers nil. args are each
// parameter's values by id, records each record input stream's source (one
// record's encoding per call, io.EOF at the end), in each byte input stream
// (nil is empty) and out each output stream (nil discards). Each source is
// pulled one record at a time as its stream's window allows.
// event receives each events record. ctx's end cancels the call: the engine
// sees its cancellation, and Call returns ctx's error at once.
func (c *Channel) Call(ctx context.Context, service, method string, args map[int32][][]byte, records map[int32]func() ([]byte, error), in map[int32]io.Reader, out map[int32]io.Writer, event func([]byte) error) ([]byte, error) {
	f := &base.Frame{Kind: base.FrameKindCall, Service: service, Method: method}
	for _, param := range sortedKeys(args) {
		for _, v := range args[param] {
			f.Args = append(f.Args, base.Arg{Param: param, Value: v})
		}
	}
	cl := &call{out: out, event: event, reply: make(chan *base.Frame, 1), ended: make(chan struct{})}
	defer close(cl.ended)
	c.mu.Lock()
	if c.flow {
		cl.window = map[int32]*window{}
		for param := range records {
			cl.window[param] = newWindow()
		}
		for param := range in {
			cl.window[param] = newWindow()
		}
	}
	if c.err != nil {
		c.mu.Unlock()
		return nil, c.err
	}
	c.next++
	f.Request = c.next
	c.calls[f.Request] = cl
	c.mu.Unlock()
	id := f.Request
	cancel := &base.Frame{Kind: base.FrameKindCancel, Request: id}
	// An engine that stops reading its channel holds the writer; the
	// caller's end still returns at once, and a call frame never handed to
	// the writer needs no cancel.
	if err := c.send(ctx, nil, f); err != nil {
		c.forget(id)
		return nil, err
	}
	feedErr := make(chan error, 1)
	go func() { feedErr <- c.feed(ctx, cl, id, records, in) }()
	select {
	case r := <-cl.reply:
		if r == nil {
			return nil, c.err
		}
		cl.mu.Lock()
		failed := cl.failed
		cl.mu.Unlock()
		if failed != nil {
			return nil, failed
		}
		return answer(r)
	case <-ctx.Done():
		cl.mu.Lock()
		cl.abandoned = true
		cl.mu.Unlock()
		// The engine's later frames for id are dropped. With Idle set the
		// call stays listed until its reply, and one still running Idle
		// after its cancel is reported.
		if c.opts.Idle > 0 && c.opts.Overrun != nil {
			time.AfterFunc(c.opts.Idle, func() {
				c.mu.Lock()
				running := c.calls[id] == cl
				c.mu.Unlock()
				if running {
					c.opts.Overrun(id)
				}
			})
		} else {
			c.forget(id)
		}
		go func() {
			//unchecked: the caller's end is the error returned; a closed channel cancels the call too
			_ = c.send(context.WithoutCancel(ctx), nil, cancel)
		}()
		return nil, ctx.Err()
	}
}

// feed writes the call's record and byte input streams, each closed by its
// end frame. Each stream runs on its own goroutine, since an engine reads
// its streams in the order its handler needs them and a paced stream waits
// for the engine to take its chunks.
func (c *Channel) feed(ctx context.Context, cl *call, id int64, records map[int32]func() ([]byte, error), in map[int32]io.Reader) error {
	var wg sync.WaitGroup
	errs := make(chan error, len(records)+len(in))
	for param, next := range records {
		wg.Go(func() { errs <- c.feedRecords(ctx, cl, id, param, next) })
	}
	for param, r := range in {
		wg.Go(func() { errs <- c.feedBytes(ctx, cl, id, param, r) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// feedRecords pulls next one record at a time, each once the window has
// room for it.
func (c *Channel) feedRecords(ctx context.Context, cl *call, id int64, param int32, next func() ([]byte, error)) error {
	for next != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-cl.ended:
			return nil
		default:
		}
		r, err := next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			c.fail(id, err)
			return err
		}
		if err := c.paced(ctx, cl, param, len(r)); err != nil {
			return err
		}
		if err := c.send(ctx, cl.ended, &base.Frame{Kind: base.FrameKindChunk, Request: id, Param: &param, Bytes: r}); err != nil {
			return err
		}
	}
	return c.send(ctx, cl.ended, &base.Frame{Kind: base.FrameKindEnd, Request: id, Param: &param})
}

// feedBytes sends r one read at a time; send encodes each chunk before the
// next read reuses the buffer.
func (c *Channel) feedBytes(ctx context.Context, cl *call, id int64, param int32, r io.Reader) error {
	buf := make([]byte, base.InlineLimit)
	for r != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-cl.ended:
			return nil
		default:
		}
		n, err := r.Read(buf)
		if n > 0 {
			if err := c.paced(ctx, cl, param, n); err != nil {
				return err
			}
			if err := c.send(ctx, cl.ended, &base.Frame{Kind: base.FrameKindChunk, Request: id, Param: &param, Bytes: buf[:n]}); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			c.fail(id, err)
			return err
		}
	}
	return c.send(ctx, cl.ended, &base.Frame{Kind: base.FrameKindEnd, Request: id, Param: &param})
}

// window counts one input stream's chunks the engine has not credited yet:
// at most one frame's bytes, and always one chunk when none is pending.
type window struct {
	mu      sync.Mutex
	pending []int
	bytes   int
	// freed signals a credit to the stream's waiting feeder.
	freed chan struct{}
}

func newWindow() *window { return &window{freed: make(chan struct{}, 1)} }

// take adds a chunk of size when it fits.
func (w *window) take(size int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) > 0 && w.bytes+size > frameLimit {
		return false
	}
	w.pending = append(w.pending, size)
	w.bytes += size
	return true
}

// credit frees the oldest pending chunk; a credit with none pending is
// dropped.
func (w *window) credit() {
	w.mu.Lock()
	if len(w.pending) > 0 {
		w.bytes -= w.pending[0]
		w.pending = w.pending[1:]
	}
	w.mu.Unlock()
	select {
	case w.freed <- struct{}{}:
	default:
	}
}

// paced waits until a chunk of size fits param's window. An engine that does
// not pace its input never waits.
func (c *Channel) paced(ctx context.Context, cl *call, param int32, size int) error {
	w := cl.window[param]
	if w == nil {
		return nil
	}
	for !w.take(size) {
		select {
		case <-w.freed:
		case <-ctx.Done():
			return ctx.Err()
		case <-cl.ended:
			return errCallEnded
		case <-c.closed:
			return c.err
		}
	}
	return nil
}

// errCallEnded stops the input of a call whose reply came before the engine
// read all of it.
var errCallEnded = errors.New("enginechannel: the call ended before its input")

func answer(r *base.Frame) ([]byte, error) {
	if r.Done == nil || (r.Done.Reason == base.DoneReasonCancelled && len(r.Bytes) > 0) {
		return r.Bytes, nil
	}
	if r.Done.Reason == base.DoneReasonFinished {
		return nil, nil
	}
	return nil, &Ended{Reason: r.Done.Reason, Detail: CleanDetail(r.Done.Detail)}
}

// CleanDetail is an engine-supplied sentence fit to show: each control
// character becomes a space, and it keeps at most 512 bytes.
func CleanDetail(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return ' '
		}
		return r
	}, s)
	for len(s) > 512 {
		s = s[:len(s)-1]
	}
	return strings.TrimSpace(strings.ToValidUTF8(s, ""))
}

// fail records a call's first output or input error and cancels the call.
func (c *Channel) fail(id int64, err error) {
	c.mu.Lock()
	cl := c.calls[id]
	c.mu.Unlock()
	if cl == nil {
		return
	}
	cl.mu.Lock()
	first := cl.failed == nil
	if first {
		cl.failed = err
	}
	cl.mu.Unlock()
	if first {
		// The reader calls fail too; the cancel waits for the writer apart
		// from it.
		go func() {
			//unchecked: the recorded error is the call's answer
			_ = c.sendUntilClosed(&base.Frame{Kind: base.FrameKindCancel, Request: id})
		}()
	}
}

func (c *Channel) forget(id int64) {
	c.mu.Lock()
	delete(c.calls, id)
	c.mu.Unlock()
}

func (c *Channel) read() {
	buf := make([]byte, 0, base.InlineLimit+4096)
	var err error
	for {
		var body []byte
		if body, err = base.ReadFrame(c.conn, buf, frameLimit); err != nil {
			break
		}
		var f base.Frame
		if err = f.UnmarshalCompact(body); err != nil {
			break
		}
		c.dispatch(&f)
	}
	c.mu.Lock()
	c.err = fmt.Errorf("%w: %v", errClosed, err)
	if c.stalled.Load() {
		c.err = ErrNotReading
	}
	calls := c.calls
	c.calls = map[int64]*call{}
	c.mu.Unlock()
	for _, cl := range calls {
		cl.reply <- nil
	}
	close(c.closed)
}

func (c *Channel) dispatch(f *base.Frame) {
	switch f.Kind {
	case base.FrameKindReady:
		var services []base.ServiceState
		flow := false
		for _, s := range f.Services {
			if s.Contract == base.FlowService {
				flow = true
				continue
			}
			services = append(services, s)
		}
		// The credit with request 0 asks the engine for credits. The writer
		// sends it before any frame of a paced call, so the engine credits
		// every paced chunk; a call that starts sooner runs unpaced. A
		// second ready frame asks nothing more.
		if flow {
			select {
			case c.first <- base.AppendFrame(nil, &base.Frame{Kind: base.FrameKindCredit}):
			default:
				flow = false
			}
		}
		c.mu.Lock()
		select {
		case <-c.ready:
		default:
			c.services, c.flow = services, flow
			close(c.ready)
		}
		c.mu.Unlock()
		return
	case base.FrameKindFault:
		if c.opts.Fault != nil && f.Fault != nil {
			c.opts.Fault(f.Fault)
		}
		return
	}
	c.mu.Lock()
	cl := c.calls[f.Request]
	if f.Kind == base.FrameKindReply {
		delete(c.calls, f.Request)
	}
	c.mu.Unlock()
	if cl == nil {
		return
	}
	switch f.Kind {
	case base.FrameKindCredit:
		if f.Param != nil {
			if w := cl.window[*f.Param]; w != nil {
				w.credit()
			}
		}
	case base.FrameKindReply:
		cl.reply <- f
	case base.FrameKindChunk, base.FrameKindEvent:
		cl.mu.Lock()
		var err error
		switch {
		case cl.abandoned || cl.failed != nil:
		case f.Kind == base.FrameKindEvent && cl.event != nil:
			err = cl.event(f.Bytes)
		case f.Kind == base.FrameKindChunk && f.Param != nil && cl.out[*f.Param] != nil:
			_, err = cl.out[*f.Param].Write(f.Bytes)
		}
		cl.mu.Unlock()
		if err != nil {
			c.fail(f.Request, err)
		}
	}
}

func sortedKeys[V any](m map[int32]V) []int32 {
	keys := make([]int32, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
