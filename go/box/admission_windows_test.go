//go:build windows

package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestAdmissionHandshake: with no runtime holding the root a box's start
// waits for nothing; a holder sees a new box's folder, lists it with the SID
// its profile name derives, and publishes it for the start to read; once the
// holder closes, nothing waits (KIT-B7).
func TestAdmissionHandshake(t *testing.T) {
	root := filepath.Join(t.TempDir(), "boxes")
	b, err := Locate(root, "box-test", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := WaitForAdmission(t.Context(), root, "S-1-15-2-1-2-3-4-5-6-7", nil); ok || err != nil {
		t.Fatalf("a root nobody holds: %v %v", ok, err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if !WaitForRoot(context.Background(), root) {
		t.Fatal("an existing root was not seen")
	}
	h, err := HoldAdmission(root)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan []Entry, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.Watch(func() {
			known, err := Boxes(root)
			if err != nil {
				t.Error(err)
			}
			var sids []string
			for _, k := range known {
				sids = append(sids, k.SID)
			}
			if err := h.Publish(sids, []string{"S-1-15-2-9-9-9-9-9-9-9"}, []string{"S-1-15-2-8-8-8-8-8-8-8"}); err != nil {
				t.Error(err)
			}
			seen <- known
		})
	}()
	if first := <-seen; len(first) != 0 {
		t.Fatalf("an empty root lists %v", first)
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A folder that names no box is skipped.
	if err := os.MkdirAll(filepath.Join(root, "Not-An-App", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	var known []Entry
	for deadline := time.After(holderSeesBoxWait); len(known) == 0; {
		select {
		case known = <-seen:
		case <-deadline:
			t.Fatal("the holder never saw the new box")
		}
	}
	if len(known) != 1 || known[0].Subject != b.Subject || known[0].Profile != b.Profile {
		t.Fatalf("listed %+v, want %s", known, b.Subject)
	}
	if ok, err := WaitForAdmission(t.Context(), root, known[0].SID, nil); !ok || err != nil {
		t.Fatalf("the published box was not admitted: %v %v", ok, err)
	}
	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if ok, err := WaitForAdmission(short, root, "S-1-15-2-1-2-3-4-5-6-7", nil); ok || !errors.Is(err, ErrNotAdmitted) {
		t.Fatalf("an unpublished container was admitted: %v %v", ok, err)
	}
	if ok, err := WaitForAdmission(t.Context(), root, "S-1-15-2-9-9-9-9-9-9-9", nil); ok || !errors.Is(err, ErrTooManyBoxes) {
		t.Fatalf("a box past the cap: %v %v", ok, err)
	}
	if ok, err := WaitForAdmission(t.Context(), root, "S-1-15-2-8-8-8-8-8-8-8", nil); ok || !errors.Is(err, ErrAdmissionFailed) {
		t.Fatalf("a box the runtime could not admit: %v %v", ok, err)
	}
	h.Close()
	<-done
	h.Release()
	if ok, err := WaitForAdmission(t.Context(), root, known[0].SID, nil); ok || err != nil {
		t.Fatalf("a closed holder still answers: %v %v", ok, err)
	}
}

// TestASlowRuntimeAdmitsBeforeTheBoxRuns: a runtime that serves the root and
// takes its admission lock well after a box's start began, as a slow runtime
// does, still admits the box before the start returns. Once no runtime
// serves the root, the start waits for nothing.
func TestASlowRuntimeAdmitsBeforeTheBoxRuns(t *testing.T) {
	root := filepath.Join(t.TempDir(), "boxes")
	b, err := Locate(root, "box-slow", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	known, err := Boxes(root)
	if err != nil || len(known) != 1 {
		t.Fatalf("the box is not listed: %v %v", known, err)
	}
	var serving atomic.Bool
	serving.Store(true)
	runs := func(context.Context) <-chan struct{} {
		if !serving.Load() {
			return nil
		}
		return make(chan struct{})
	}
	held := make(chan *AdmissionHold, 1)
	go func() {
		// Past the second a start used to give a lock that was not there.
		time.Sleep(slowRuntimeDelay)
		h, err := HoldAdmission(root)
		if err != nil {
			t.Error(err)
			held <- nil
			return
		}
		held <- h
		if err := h.Publish([]string{known[0].SID}, nil, nil); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ok, err := WaitForAdmission(ctx, root, known[0].SID, runs)
	h := <-held
	if !ok || err != nil {
		t.Fatalf("the box's start did not wait for the slow runtime: %v %v", ok, err)
	}
	h.Close()
	h.Release()
	serving.Store(false)
	if ok, err := WaitForAdmission(ctx, root, known[0].SID, runs); ok || err != nil {
		t.Fatalf("with no runtime the start waited: %v %v", ok, err)
	}
}

// TestAStoppedRuntimeEndsTheWait: a runtime holds the admission lock and has
// not admitted the box when it stops the way a crash does, letting go of its
// lock with no change in the root. The runtime watch tells the start, which
// returns as it does with no runtime.
func TestAStoppedRuntimeEndsTheWait(t *testing.T) {
	root := filepath.Join(t.TempDir(), "boxes")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	h, err := HoldAdmission(root)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	if err := h.Publish(nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	runtime := func(context.Context) <-chan struct{} { return gone }
	go func() {
		time.Sleep(runtimeStopDelay)
		h.mu.Lock()
		windows.CloseHandle(h.lock)
		h.lock = 0
		h.mu.Unlock()
		close(gone)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if ok, err := WaitForAdmission(ctx, root, "S-1-15-2-1-2-3-4-5-6-7", runtime); ok || err != nil {
		t.Fatalf("the start did not end with the runtime: %v %v", ok, err)
	}
	if ctx.Err() != nil {
		t.Fatal("the start waited for its budget")
	}
}

// holderSeesBoxWait bounds the folder watch's report of one new box. The watch
// reports within milliseconds; 10 s covers a loaded machine with a wide margin.
const holderSeesBoxWait = 10 * time.Second

// slowRuntimeDelay is past the one second a start once gave a lock that was not
// there yet, with half a second of margin. It is the case's input, not a limit.
const slowRuntimeDelay = 1500 * time.Millisecond

// runtimeStopDelay lets the start begin its wait before the runtime stops.
// It is the case's input, not a limit.
const runtimeStopDelay = 300 * time.Millisecond
