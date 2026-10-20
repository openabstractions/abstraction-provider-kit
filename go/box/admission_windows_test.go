//go:build windows

package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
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
	if ok, err := WaitForAdmission(root, "S-1-15-2-1-2-3-4-5-6-7", time.Second); ok || err != nil {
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
			if err := h.Publish(sids, []string{"S-1-15-2-9-9-9-9-9-9-9"}); err != nil {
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
	for deadline := time.After(10 * time.Second); len(known) == 0; {
		select {
		case known = <-seen:
		case <-deadline:
			t.Fatal("the holder never saw the new box")
		}
	}
	if len(known) != 1 || known[0].Subject != b.Subject || known[0].Profile != b.Profile {
		t.Fatalf("listed %+v, want %s", known, b.Subject)
	}
	if ok, err := WaitForAdmission(root, known[0].SID, 5*time.Second); !ok || err != nil {
		t.Fatalf("the published box was not admitted: %v %v", ok, err)
	}
	if ok, err := WaitForAdmission(root, "S-1-15-2-1-2-3-4-5-6-7", 100*time.Millisecond); ok || err == nil {
		t.Fatalf("an unpublished container was admitted: %v %v", ok, err)
	}
	if ok, err := WaitForAdmission(root, "S-1-15-2-9-9-9-9-9-9-9", time.Second); ok || !errors.Is(err, ErrTooManyBoxes) {
		t.Fatalf("a box past the cap: %v %v", ok, err)
	}
	h.Close()
	<-done
	h.Release()
	if ok, err := WaitForAdmission(root, known[0].SID, time.Second); ok || err != nil {
		t.Fatalf("a closed holder still answers: %v %v", ok, err)
	}
}
