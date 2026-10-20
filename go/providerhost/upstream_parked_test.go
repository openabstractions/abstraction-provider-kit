package providerhost

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

type observeHandler struct{ applications.Applications }

func (observeHandler) ObserveLocalHost(application, cursor string, waitMs int64) (applications.LocalHostObservation, error) {
	return applications.LocalHostObservation{Outcome: applications.OutcomePage, Cursor: "e.1", Host: &applications.LocalHost{Base: "http://127.0.0.1:8188", Profiles: []string{"image"}, PID: 7}}, nil
}

// parkingTransport answers ordinary frames through the generated dispatcher
// and holds every parked wait until its context ends, as a runtime does
// while the server stays.
type parkingTransport struct {
	ctx    context.Context
	timed  *atomic.Int32
	parked chan struct{}
}

func (t parkingTransport) ExchangeFrame(frame []byte) ([]byte, error) {
	t.timed.Add(1)
	d := &applications.ApplicationsDispatcher{Handler: observeHandler{}}
	return d.ExchangeFrame(frame)
}

func (t parkingTransport) ExchangeFrameParked(frame []byte, timed func(int64) ([]byte, error), parked func(*int64) ([]byte, error)) ([]byte, bool, error) {
	if _, err := parked(nil); err != nil {
		return nil, false, err
	}
	t.parked <- struct{}{}
	<-t.ctx.Done()
	return nil, false, t.ctx.Err()
}

// While the server stays, the reader makes one read and then one parked
// wait, and no further call.
func TestUpstreamFollowParksWhileServerStays(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var timed atomic.Int32
	parked := make(chan struct{}, 2)
	u := &Upstream{Application: "comfyui", Observe: parkedObserver(func(call context.Context) *applications.ApplicationsClient {
		return applications.NewApplicationsClient(parkingTransport{ctx: call, timed: &timed, parked: parked})
	})}
	done := make(chan error, 1)
	go func() { done <- u.Follow(ctx) }()
	select {
	case <-parked:
	case err := <-done:
		t.Fatalf("the reader ended before parking: %v", err)
	case <-t.Context().Done():
		t.Fatal("the reader never parked")
	}
	if n := timed.Load(); n != 1 {
		t.Fatalf("the reader made %d ordinary reads before parking", n)
	}
	u.mu.Lock()
	current := u.current
	u.mu.Unlock()
	if current == nil || current.PID != 7 {
		t.Fatalf("the reader lost the server: %+v", current)
	}
	cancel()
	<-done
	if n := timed.Load(); n != 1 || len(parked) != 0 {
		t.Fatalf("the reader called again while parked: %d reads, %d parks", n, len(parked))
	}
}
