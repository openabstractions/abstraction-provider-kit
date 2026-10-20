package enginechannel

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

// stuckConn is an engine that never reads its channel and never answers:
// every write blocks until Close.
type stuckConn struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (s stuckConn) Read(b []byte) (int, error)  { return s.r.Read(b) }
func (s stuckConn) Write(b []byte) (int, error) { return s.w.Write(b) }
func (s stuckConn) Close() error {
	return errors.Join(s.r.Close(), s.w.Close())
}

// callerEnds is when the caller below gives up; returnWithin bounds the
// call's return after that, measured well under a millisecond, with a wide
// margin for a loaded machine.
const (
	callerEnds   = 50 * time.Millisecond
	returnWithin = 10 * time.Second
)

// TestCallReturnsWhenEngineStopsReading runs a call on an engine that takes
// no frame: the call answers its caller's end at once and keeps no record.
func TestCallReturnsWhenEngineStopsReading(t *testing.T) {
	r, _ := io.Pipe()
	_, w := io.Pipe()
	c := New(stuckConn{r: r, w: w}, Options{})
	t.Cleanup(func() {
		//unchecked: the stuck pipes close with it
		_ = c.Close()
	})
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(callerEnds, cancel)
	done := make(chan error, 1)
	go func() {
		_, err := c.Call(ctx, "s", "m", nil, nil, nil, nil, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("call: %v", err)
		}
	case <-time.After(returnWithin):
		t.Fatal("the call waited on an engine that reads nothing")
	}
	c.mu.Lock()
	n := len(c.calls)
	c.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d calls kept after their caller ended", n)
	}
}
