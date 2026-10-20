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
}

// A Channel runs calls on one engine's channel. Calls run concurrently.
type Channel struct {
	conn  io.ReadWriteCloser
	opts  Options
	write sync.Mutex

	mu       sync.Mutex
	next     int64
	calls    map[int64]*call
	services []base.ServiceState
	err      error
	ready    chan struct{}
	closed   chan struct{}
}

type call struct {
	mu        sync.Mutex
	out       map[int32]io.Writer
	event     func([]byte) error
	failed    error
	abandoned bool
	reply     chan *base.Frame
}

// New reads frames from conn until it closes.
func New(conn io.ReadWriteCloser, opts Options) *Channel {
	c := &Channel{conn: conn, opts: opts, calls: map[int64]*call{}, ready: make(chan struct{}), closed: make(chan struct{})}
	go c.read()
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

func (c *Channel) send(f *base.Frame) error {
	out := base.AppendFrame(nil, f)
	if len(out)-4 > frameLimit {
		return fmt.Errorf("enginechannel: a %s frame of %d bytes is past one frame; values above inline_limit travel on a stream or in mapped memory", f.Kind, len(out)-4)
	}
	c.write.Lock()
	defer c.write.Unlock()
	_, err := c.conn.Write(out)
	return err
}

// Call runs one call of service's method and answers its result record's
// encoding; a handler without a result answers nil. args are each
// parameter's values by id, records each record stream's records, in each
// input stream (nil is empty) and out each output stream (nil discards).
// event receives each events record. ctx's end cancels the call: the engine
// sees its cancellation, and Call returns ctx's error at once.
func (c *Channel) Call(ctx context.Context, service, method string, args, records map[int32][][]byte, in map[int32]io.Reader, out map[int32]io.Writer, event func([]byte) error) ([]byte, error) {
	f := &base.Frame{Kind: base.FrameKindCall, Service: service, Method: method}
	for _, param := range sortedKeys(args) {
		for _, v := range args[param] {
			f.Args = append(f.Args, base.Arg{Param: param, Value: v})
		}
	}
	cl := &call{out: out, event: event, reply: make(chan *base.Frame, 1)}
	c.mu.Lock()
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
	// An engine that stops reading its channel holds a send; the caller's
	// end still returns at once, and the cancel follows the call frame.
	sent := make(chan error, 1)
	go func() { sent <- c.send(f) }()
	select {
	case err := <-sent:
		if err != nil {
			c.forget(id)
			return nil, err
		}
	case <-ctx.Done():
		c.forget(id)
		go func() {
			if <-sent == nil {
				//unchecked: the caller's end is the error returned; a closed channel cancels the call too
				_ = c.send(cancel)
			}
		}()
		return nil, ctx.Err()
	}
	feedErr := make(chan error, 1)
	go func() { feedErr <- c.feed(ctx, id, records, in) }()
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
		// The engine's later frames for id find no call and are dropped.
		c.forget(id)
		go func() {
			//unchecked: the caller's end is the error returned; a closed channel cancels the call too
			_ = c.send(cancel)
		}()
		return nil, ctx.Err()
	}
}

// feed writes the call's record and byte input streams, each closed by its
// end frame.
func (c *Channel) feed(ctx context.Context, id int64, records map[int32][][]byte, in map[int32]io.Reader) error {
	for _, param := range sortedKeys(records) {
		for _, r := range records[param] {
			if err := c.send(&base.Frame{Kind: base.FrameKindChunk, Request: id, Param: &param, Bytes: r}); err != nil {
				return err
			}
		}
		if err := c.send(&base.Frame{Kind: base.FrameKindEnd, Request: id, Param: &param}); err != nil {
			return err
		}
	}
	buf := make([]byte, base.InlineLimit)
	for _, param := range sortedKeys(in) {
		for r := in[param]; r != nil; {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			n, err := r.Read(buf)
			if n > 0 {
				if err := c.send(&base.Frame{Kind: base.FrameKindChunk, Request: id, Param: &param, Bytes: slices.Clone(buf[:n])}); err != nil {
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
		if err := c.send(&base.Frame{Kind: base.FrameKindEnd, Request: id, Param: &param}); err != nil {
			return err
		}
	}
	return nil
}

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
		//unchecked: the recorded error is the call's answer
		_ = c.send(&base.Frame{Kind: base.FrameKindCancel, Request: id})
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
		c.mu.Lock()
		select {
		case <-c.ready:
		default:
			c.services = f.Services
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
