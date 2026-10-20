package videoops

import (
	"context"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-resource/go/gpufault"
)

type standbyEvents struct{ events chan gpufault.Event }

func (s standbyEvents) Watch(ctx context.Context, deliver func(gpufault.Event)) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-s.events:
			deliver(ev)
		}
	}
}

// standbyGuard is a guard whose machine has entered Modern Standby.
func standbyGuard(t *testing.T) (*gpufault.Guard, standbyEvents) {
	t.Helper()
	src := standbyEvents{events: make(chan gpufault.Event)}
	guard, err := gpufault.New(gpufault.Options{
		Records: src, Settle: 100 * time.Millisecond, Window: 2 * time.Second,
		Probe: func(context.Context) error { return nil },
		Wake:  func(string) (func(), error) { return func() {}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go guard.Run(ctx)
	src.events <- gpufault.Event{Kind: gpufault.StandbyEnter, Source: "Kernel-Power 506"}
	deadline := time.Now().Add(5 * time.Second)
	for guard.AdmitLoad(context.Background()) == nil {
		if time.Now().After(deadline) {
			t.Fatal("the guard never entered standby")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return guard, src
}

// A queued video held by standby ends gpu:standby when its caller's
// deadline passes.
func TestVideoGPUWaitEndsAtTheCallersDeadline(t *testing.T) {
	guard, _ := standbyGuard(t)
	table := idleTable(t, defaultBounds(), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if word := table.admitGPU(ctx, guard, &Op{}); word != gpufault.WordStandby {
		t.Fatalf("word %q", word)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("waited %s", d)
	}
}

// A queued video without a deadline waits in standby until its caller
// cancels, with no bound of its own.
func TestVideoGPUWaitWithoutDeadlineEndsAtTheCallersCancel(t *testing.T) {
	guard, _ := standbyGuard(t)
	table := idleTable(t, defaultBounds(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	op := &Op{}
	done := make(chan string, 1)
	go func() { done <- table.admitGPU(ctx, guard, op) }()
	waitQueuedForGPU(t, table, op)
	select {
	case word := <-done:
		t.Fatalf("the wait ended with %q before the caller cancelled", word)
	default:
	}
	cancel()
	if word := <-done; word != gpufault.WordStandby {
		t.Fatalf("word %q", word)
	}
}

// waitQueuedForGPU returns once op waits for the GPU: admitGPU marks it
// queued at position 1.
func waitQueuedForGPU(t *testing.T, table *Table, op *Op) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		table.mu.Lock()
		waiting := op.position == 1
		table.mu.Unlock()
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the op never waited for the GPU")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A queued video whose standby clears before the bound proceeds.
func TestVideoGPUWaitProceedsAfterWake(t *testing.T) {
	guard, src := standbyGuard(t)
	table := idleTable(t, defaultBounds(), nil)
	go func() {
		time.Sleep(300 * time.Millisecond)
		src.events <- gpufault.Event{Kind: gpufault.StandbyExit, Source: "Kernel-Power 507"}
	}()
	if word := table.admitGPU(context.Background(), guard, &Op{}); word != "" {
		t.Fatalf("word %q", word)
	}
}
