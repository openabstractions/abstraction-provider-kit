package enginechannel

import (
	"bytes"
	"context"
	"errors"
	"io"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine/base"
)

// testPipeConn is the launcher's end of a channel to an engine written in Go.
type testPipeConn struct {
	io.Reader
	io.Writer
	close func() error
}

func (p testPipeConn) Close() error { return p.close() }

// goEngine is an engine end that answers ready listing services and
// reports each frame the launcher sends.
func goEngine(t *testing.T, services ...string) (*Channel, io.Writer, <-chan *base.Frame) {
	t.Helper()
	toEngine, launcherOut := io.Pipe()
	launcherIn, fromEngine := io.Pipe()
	c := New(testPipeConn{Reader: launcherIn, Writer: launcherOut, close: func() error {
		return errors.Join(launcherIn.Close(), launcherOut.Close())
	}}, Options{})
	t.Cleanup(func() {
		//unchecked: the pipes close with it
		_ = c.Close()
	})
	ready := &base.Frame{Kind: base.FrameKindReady}
	for _, s := range services {
		ready.Services = append(ready.Services, base.ServiceState{Contract: s, Readiness: base.ServiceReadinessReady})
	}
	go func() {
		//unchecked: a closed channel ends the test's engine
		_, _ = fromEngine.Write(base.AppendFrame(nil, ready))
	}()
	frames := make(chan *base.Frame, 1024)
	go func() {
		defer close(frames)
		buf := make([]byte, 0, base.InlineLimit+4096)
		for {
			body, err := base.ReadFrame(toEngine, buf, frameLimit)
			if err != nil {
				return
			}
			var f base.Frame
			if f.UnmarshalCompact(body) != nil {
				return
			}
			f.Bytes = bytes.Clone(f.Bytes)
			frames <- &f
		}
	}()
	if _, err := c.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	return c, fromEngine, frames
}

// An engine that paces its input and credits nothing receives at most one
// frame's bytes of an input stream, and the call's end stops the stream.
func TestPacedEngineHoldsOneFrameOfInput(t *testing.T) {
	c, _, frames := goEngine(t, "s@1", base.FlowService)
	if f := <-frames; f.Kind != base.FrameKindCredit || f.Request != 0 {
		t.Fatalf("first frame %+v, want the credit with request 0", f)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := c.Call(ctx, "s@1", "m", nil, nil, map[int32]io.Reader{1: bytes.NewReader(make([]byte, 8<<20))}, nil, nil)
		done <- err
	}()
	got := 0
	for got < frameLimit {
		f := <-frames
		if f.Kind == base.FrameKindChunk {
			got += len(f.Bytes)
		}
	}
	cancel()
	for f := range frames {
		if f.Kind == base.FrameKindChunk {
			got += len(f.Bytes)
		}
		if f.Kind == base.FrameKindCancel {
			break
		}
	}
	if got > frameLimit {
		t.Fatalf("the launcher sent %d bytes without a credit, past one frame of %d", got, frameLimit)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("call: %v", err)
	}
}

// TestOlderEngineIsNotPaced: an engine that lists no flow service gets no
// credit frame, and its input goes whole without one.
func TestOlderEngineIsNotPaced(t *testing.T) {
	c, engine, frames := goEngine(t, "s@1")
	const size = 8 << 20
	done := make(chan error, 1)
	go func() {
		_, err := c.Call(t.Context(), "s@1", "m", nil, nil, map[int32]io.Reader{1: bytes.NewReader(make([]byte, size))}, nil, nil)
		done <- err
	}()
	got := 0
	for f := range frames {
		switch f.Kind {
		case base.FrameKindCredit:
			t.Fatalf("an older engine was sent a credit frame: %+v", f)
		case base.FrameKindChunk:
			got += len(f.Bytes)
		}
		if f.Kind == base.FrameKindEnd {
			break
		}
	}
	if got != size {
		t.Fatalf("an older engine received %d of %d bytes", got, size)
	}
	reply := &base.Frame{Kind: base.FrameKindReply, Request: 1, Done: &base.Done{Reason: base.DoneReasonFinished}}
	if _, err := engine.Write(base.AppendFrame(nil, reply)); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("call: %v", err)
	}
}

// TestEngineThatStopsReadingHoldsNoCall: an engine that credits but never
// reads its channel holds the writer with the first call's frame. A second
// call on the channel still ends at its own cancel, and nothing of either
// call stays running once the channel closes.
func TestEngineThatStopsReadingHoldsNoCall(t *testing.T) {
	before := runtime.NumGoroutine()
	toEngine, launcherOut := io.Pipe()
	launcherIn, fromEngine := io.Pipe()
	c := New(testPipeConn{Reader: launcherIn, Writer: launcherOut, close: func() error {
		return errors.Join(launcherIn.Close(), launcherOut.Close())
	}}, Options{})
	ready := &base.Frame{Kind: base.FrameKindReady, Services: []base.ServiceState{
		{Contract: "s@1", Readiness: base.ServiceReadinessReady}, {Contract: base.FlowService, Readiness: base.ServiceReadinessReady}}}
	go func() {
		//unchecked: a closed channel ends the test's engine
		_, _ = fromEngine.Write(base.AppendFrame(nil, ready))
		param := int32(1)
		for range 64 {
			//unchecked: a closed channel ends the test's engine
			_, _ = fromEngine.Write(base.AppendFrame(nil, &base.Frame{Kind: base.FrameKindCredit, Request: 1, Param: &param}))
		}
	}()
	if _, err := c.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, cancelFirst := context.WithCancel(t.Context())
	firstDone := make(chan error, 1)
	go func() {
		_, err := c.Call(first, "s@1", "m", nil, nil, map[int32]io.Reader{1: bytes.NewReader(make([]byte, 4<<20))}, nil, nil)
		firstDone <- err
	}()
	// The engine reads one byte of the credit frame the writer sends first,
	// then nothing more: the writer stays inside that write.
	one := make([]byte, 1)
	if _, err := toEngine.Read(one); err != nil {
		t.Fatal(err)
	}
	second, cancelSecond := context.WithCancel(t.Context())
	secondDone := make(chan error, 1)
	go func() {
		_, err := c.Call(second, "s@1", "m", nil, nil, map[int32]io.Reader{1: bytes.NewReader(make([]byte, 1<<20))}, nil, nil)
		secondDone <- err
	}()
	cancelSecond()
	select {
	case err := <-secondDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("second call: %v", err)
		}
	case <-t.Context().Done():
		t.Fatal("a call waited on an engine that stopped reading past its own cancel")
	}
	cancelFirst()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("first call: %v", err)
	}
	//unchecked: the engine's end closes below; the launcher's close is what is tested
	_ = c.Close()
	//unchecked: the test's engine end
	_ = errors.Join(toEngine.Close(), fromEngine.Close())
	for runtime.NumGoroutine() > before {
		select {
		case <-t.Context().Done():
			t.Fatalf("%d goroutines remain after the channel closed", runtime.NumGoroutine()-before)
		default:
			runtime.Gosched()
		}
	}
}

// stuckIdle is the idle limit the stuck-engine tests set.
const stuckIdle = 50 * time.Millisecond

// An engine that stops reading is stuck: the call answers ErrNotReading and
// the stall names the write that did not move.
func TestStoppedReaderIsStuck(t *testing.T) {
	toEngine, launcherOut := io.Pipe()
	launcherIn, fromEngine := io.Pipe()
	stalls := make(chan Stall, 1)
	c := New(testPipeConn{Reader: launcherIn, Writer: launcherOut, close: func() error {
		return errors.Join(launcherIn.Close(), launcherOut.Close())
	}}, Options{Idle: stuckIdle, Stalled: func(s Stall) { stalls <- s }})
	t.Cleanup(func() {
		//unchecked: the pipes close with it
		_ = errors.Join(c.Close(), toEngine.Close(), fromEngine.Close())
	})
	go func() {
		//unchecked: a closed channel ends the test's engine
		_, _ = fromEngine.Write(base.AppendFrame(nil, &base.Frame{Kind: base.FrameKindReady,
			Services: []base.ServiceState{{Contract: "s@1", Readiness: base.ServiceReadinessReady}}}))
	}()
	if _, err := c.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err := c.Call(t.Context(), "s@1", "m", nil, nil, nil, nil, nil)
	if !errors.Is(err, ErrNotReading) {
		t.Fatalf("call to an engine that reads nothing: %v", err)
	}
	if s := <-stalls; s.Kind != base.FrameKindCall || s.Request != 1 {
		t.Fatalf("stall %+v, want the call frame of request 1", s)
	}
}

// testEngine answers ready on a pipe channel built with opts and hands each
// frame the launcher writes to handle, which may answer on reply.
func testEngine(t *testing.T, opts Options, handle func(f *base.Frame, reply func(*base.Frame))) *Channel {
	t.Helper()
	toEngine, launcherOut := io.Pipe()
	launcherIn, fromEngine := io.Pipe()
	c := New(testPipeConn{Reader: launcherIn, Writer: launcherOut, close: func() error {
		return errors.Join(launcherIn.Close(), launcherOut.Close())
	}}, opts)
	t.Cleanup(func() {
		//unchecked: the pipes close with it
		_ = errors.Join(c.Close(), toEngine.Close(), fromEngine.Close())
	})
	var write sync.Mutex
	reply := func(f *base.Frame) {
		write.Lock()
		defer write.Unlock()
		//unchecked: a closed channel ends the test's engine
		_, _ = fromEngine.Write(base.AppendFrame(nil, f))
	}
	go func() {
		reply(&base.Frame{Kind: base.FrameKindReady, Services: []base.ServiceState{{Contract: "s@1", Readiness: base.ServiceReadinessReady}}})
		buf := make([]byte, 0, base.InlineLimit+4096)
		for {
			body, err := base.ReadFrame(toEngine, buf, frameLimit)
			if err != nil {
				return
			}
			f := new(base.Frame)
			if f.UnmarshalCompact(body) != nil {
				return
			}
			f.Bytes = bytes.Clone(f.Bytes)
			handle(f, reply)
		}
	}()
	if _, err := c.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	return c
}

func done(request int64, reason base.DoneReason) *base.Frame {
	return &base.Frame{Kind: base.FrameKindReply, Request: request, Done: &base.Done{Reason: reason}}
}

// An engine that keeps reading while it computes for four idle limits is
// not stuck, though the launcher writes a second call and its cancel
// meanwhile.
func TestSlowEngineIsNotStopped(t *testing.T) {
	computed := make(chan struct{})
	var computedOnce sync.Once
	c := testEngine(t, Options{Idle: stuckIdle, Stalled: func(s Stall) { t.Errorf("a slow engine counted as stuck: %+v", s) }},
		func(f *base.Frame, reply func(*base.Frame)) {
			switch f.Kind {
			case base.FrameKindEnd:
				// Computing on its own thread; the reader goes on reading.
				go func() {
					<-time.After(stuckIdle * 4)
					computedOnce.Do(func() { close(computed) })
					reply(done(f.Request, base.DoneReasonFinished))
				}()
			case base.FrameKindCancel:
				reply(done(f.Request, base.DoneReasonCancelled))
			}
		})
	first := make(chan error, 1)
	go func() {
		_, err := c.Call(t.Context(), "s@1", "m", nil, nil, map[int32]io.Reader{1: bytes.NewReader(make([]byte, 4<<20))}, nil, nil)
		first <- err
	}()
	second, cancel := context.WithCancel(t.Context())
	secondDone := make(chan error, 1)
	go func() {
		_, err := c.Call(second, "s@1", "m", nil, nil, map[int32]io.Reader{1: bytes.NewReader(make([]byte, 1<<20))}, nil, nil)
		secondDone <- err
	}()
	cancel()
	if err := <-secondDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancelled call: %v", err)
	}
	if err := <-first; err != nil {
		t.Fatalf("a slow engine's call: %v", err)
	}
	select {
	case <-computed:
	default:
		t.Fatal("the call ended before the engine computed")
	}
}

// A timer that fires at once, as on a computer waking from sleep, is armed
// once more: an engine that then reads is not stuck.
func TestWakeIsNotAStall(t *testing.T) {
	woke := make(chan struct{})
	var once sync.Once
	opts := Options{Idle: stuckIdle, Stalled: func(s Stall) { t.Errorf("a wake counted as a stuck engine: %+v", s) }}
	opts.after = func(d time.Duration, f func()) func() bool {
		jumped := false
		once.Do(func() { jumped = true })
		if jumped {
			go func() { f(); close(woke) }()
			return func() bool { return true }
		}
		return time.AfterFunc(d, f).Stop
	}
	c := testEngine(t, opts, func(f *base.Frame, reply func(*base.Frame)) {
		if f.Kind == base.FrameKindCall {
			reply(done(f.Request, base.DoneReasonFinished))
		}
	})
	if _, err := c.Call(t.Context(), "s@1", "m", nil, nil, nil, nil, nil); err != nil {
		t.Fatalf("a call across a wake: %v", err)
	}
	<-woke
}

// A call the engine does not end Idle after its cancel is reported and
// keeps running.
func TestCallPastItsCancelIsReported(t *testing.T) {
	overrun := make(chan int64, 1)
	c := testEngine(t, Options{Idle: stuckIdle, Overrun: func(r int64) { overrun <- r }}, func(*base.Frame, func(*base.Frame)) {})
	ctx2, cancel2 := context.WithCancel(t.Context())
	called := make(chan error, 1)
	go func() {
		_, err := c.Call(ctx2, "s@1", "m", nil, nil, nil, nil, nil)
		called <- err
	}()
	// The call frame reaches the engine, which never answers.
	<-time.After(stuckIdle)
	cancel2()
	if err := <-called; !errors.Is(err, context.Canceled) {
		t.Fatalf("call: %v", err)
	}
	select {
	case <-overrun:
	case <-t.Context().Done():
		t.Fatal("a call past its cancel was not reported")
	}
}
