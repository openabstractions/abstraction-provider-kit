package videoops

import (
	"context"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-resource/go/gpufault"
)

// resettingGuard is a guard whose driver reset moments ago; loads wait
// for settle to pass.
func resettingGuard(t *testing.T, settle time.Duration) *gpufault.Guard {
	t.Helper()
	guard, err := gpufault.New(gpufault.Options{
		Settle: settle, Window: 2 * time.Second,
		Probe: func(context.Context) error { return nil },
		Wake:  func(string) (func(), error) { return func() {}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	guard.Report(gpufault.Event{Kind: gpufault.Reset, Source: "WerKernel 1001 WATCHDOG"})
	t.Cleanup(guard.Flush)
	return guard
}

// A queued video held by a driver reset ends gpu:resetting when its
// caller's deadline passes.
func TestVideoGPUWaitEndsAtTheCallersDeadline(t *testing.T) {
	guard := resettingGuard(t, time.Hour)
	table := idleTable(t, defaultBounds(), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if word := table.admitGPU(ctx, guard, &Op{}); word != gpufault.WordResetting {
		t.Fatalf("word %q", word)
	}
}

// A queued video without a deadline waits for the driver until its caller
// cancels, with no bound of its own.
func TestVideoGPUWaitWithoutDeadlineEndsAtTheCallersCancel(t *testing.T) {
	guard := resettingGuard(t, time.Hour)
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
	if word := <-done; word != gpufault.WordResetting {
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

// A queued video whose driver settles before the bound proceeds.
func TestVideoGPUWaitProceedsAfterTheDriverSettles(t *testing.T) {
	guard := resettingGuard(t, 300*time.Millisecond)
	table := idleTable(t, defaultBounds(), nil)
	if word := table.admitGPU(context.Background(), guard, &Op{}); word != "" {
		t.Fatalf("word %q", word)
	}
}
