//go:build windows

package residency

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
)

// unboundRecord writes OA's span record of m's weights as an earlier
// release, or a model seen for the first time, has it: of the object's
// bytes, naming no file. It skips on a volume with no change journal,
// where nothing is lent while it fills.
func unboundRecord(t *testing.T, m deviceModel) *storagefiles.SpanRecords {
	t.Helper()
	return unboundRecordIn(t, m, filepath.Join(t.TempDir(), "spans"))
}

// unboundRecordIn writes unboundRecord's record in the folder dir.
func unboundRecordIn(t *testing.T, m deviceModel, dir string) *storagefiles.SpanRecords {
	t.Helper()
	b, err := os.ReadFile(m.weights.Extent.Path)
	if err != nil {
		t.Fatal(err)
	}
	rec := storagefiles.SpanRecord{Digest: m.weights.Digest, Length: int64(len(b))}
	for lo := 0; lo < len(b); lo += spanBytes {
		sum := sha256.Sum256(b[lo:min(lo+spanBytes, len(b))])
		rec.Spans = append(rec.Spans, hex.EncodeToString(sum[:]))
	}
	records, err := storagefiles.OpenSpanRecords(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := records.Put(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	if binding := fileBindingOf(t, m.weights.Extent.Path); !modelfiles.BindingJournaled(binding) {
		t.Skip("the test folder's volume keeps no change journal; nothing is lent while it fills there")
	}
	return records
}

func fileBindingOf(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	binding, _, _ := modelfiles.FileBindingJournal(f.Fd())
	return binding
}

// unboundRig lends m from records on a device that holds every upload until
// open is called. The proof behind the load reports to proved and then
// waits for release, so the test sees the loan before p can be written.
func unboundRig(t *testing.T, m deviceModel, records *storagefiles.SpanRecords) (r *deviceRig, open, release func(), proved chan error) {
	t.Helper()
	gate, hold := make(chan struct{}), make(chan struct{})
	proved = make(chan error, 1)
	r = newDeviceRigWith(t, m, func(o *Options) {
		o.Records = records
		o.OpenDevice = func() (Device, error) {
			return &gatedDevice{fakeDevice: &fakeDevice{max: 40 << 20}, gate: gate}, nil
		}
	})
	r.l.proved = func(_ string, err error) {
		proved <- err
		<-hold
	}
	var gateOnce, holdOnce sync.Once
	open = func() { gateOnce.Do(func() { close(gate) }) }
	release = func() { holdOnce.Do(func() { close(hold) }) }
	// Cleanups run last first: the gate and the hold open before the
	// lender closes and waits for its proofs.
	t.Cleanup(func() {
		release()
		open()
	})
	return r, open, release, proved
}

func promiseFiles(t *testing.T, r *deviceRig, got lend2.LendResult) (ended *os.File, readies []*os.File) {
	t.Helper()
	ended = r.proc.take(*got.Ended, "ended")
	t.Cleanup(func() { ended.Close() })
	for _, p := range got.Loan.Parts {
		if p.Ready != nil {
			f := r.proc.take(*p.Ready, "ready")
			t.Cleanup(func() { f.Close() })
			readies = append(readies, f)
		}
	}
	return ended, readies
}

// A span record of the object's bytes that names no file (one of 0.9.0, or
// of a model OA sees for the first time) lends while it fills: the fill
// checks the spans the card holds against the record, and the spans only
// the processor reads are proven behind the load. The loan reads p only
// once that proof has passed, and only then does the record name the file.
// The file is held against writing for the whole load.
func TestARecordThatNamesNoFileLendsWhileFillingAndProvesTheRestBehind(t *testing.T) {
	m := newDeviceModel(t)
	records := unboundRecord(t, m)
	r, open, release, proved := unboundRig(t, m, records)
	got := lendPromise(t, r, m)
	if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil || got.Ended == nil {
		t.Fatalf("Lend = %+v; want a loan while the fill runs", got)
	}
	promised := 0
	for _, p := range got.Loan.Parts {
		if p.Delivery == lend2.DeliveryPromise {
			promised++
		}
	}
	if promised == 0 || got.Loan.Proven {
		t.Fatalf("the loan %+v lends no promise part, or reads proven before its fill", got.Loan)
	}
	ended, readies := promiseFiles(t, r, got)
	if f, err := os.OpenFile(m.weights.Extent.Path, os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Fatal("the weights file opened for writing while its load runs")
	}
	open()
	for i, f := range readies {
		if b, err := io.ReadAll(f); err != nil || len(b) != 1 {
			t.Fatalf("ready pipe %d read %q, %v; want one byte then end of file", i, b, err)
		}
	}
	if err := <-proved; err != nil {
		t.Fatalf("the proof behind the load: %v", err)
	}
	first := make(chan byte, 1)
	go func() {
		var b [1]byte
		if n, _ := ended.Read(b[:]); n == 1 {
			first <- b[0]
		}
		close(first)
	}()
	select {
	case b := <-first:
		t.Fatalf("the ended pipe read %q before the proof behind the load ended", b)
	case <-time.After(quietWindow):
	}
	release()
	if b := <-first; b != 'p' {
		t.Fatalf("the ended pipe read %q once the proof passed; want p", b)
	}
	rec, ok := records.Lookup(m.weights.Digest)
	if !ok || !rec.Holds(fileBindingOf(t, m.weights.Extent.Path)) {
		t.Fatalf("after the proof the record %+v does not name the file", rec.Bindings)
	}
}

// A file written since its record was made, at a byte the card holds or at
// one only the processor reads, ends the loan lent while it filled as
// damaged: d on the ended pipe and never p, and the file is marked so no
// fill reads it again.
func TestAFileWrittenSinceItsRecordEndsTheLoanAsDamaged(t *testing.T) {
	for _, c := range []struct {
		name string
		at   int64
		card bool
	}{
		{"a byte the card holds", 20 << 20, true},
		{"a byte only the processor reads", 70 << 20, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newDeviceModel(t)
			records := unboundRecord(t, m)
			f, err := os.OpenFile(m.weights.Extent.Path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			var b [1]byte
			if _, err := f.ReadAt(b[:], c.at); err != nil {
				t.Fatal(err)
			}
			b[0] ^= 0xff
			if _, err := f.WriteAt(b[:], c.at); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var disproved []string
			r, open, release, proved := unboundRig(t, m, records)
			r.l.opts.Disproved = func(model string, p Part) {
				mu.Lock()
				disproved = append(disproved, p.Role)
				mu.Unlock()
			}
			release()
			got := lendPromise(t, r, m)
			if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil || got.Ended == nil {
				t.Fatalf("Lend = %+v; want a loan while the fill runs", got)
			}
			ended, _ := promiseFiles(t, r, got)
			open()
			if b, err := io.ReadAll(ended); err != nil || string(b) != "d" {
				t.Fatalf("the ended pipe read %q, %v; want d then end of file, with no p", b, err)
			}
			if !c.card {
				if err := <-proved; !errors.Is(err, modelfiles.ErrDigest) {
					t.Fatalf("the proof behind the load = %v; want a digest error", err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(disproved) != 1 || disproved[0] != "weights" {
				t.Fatalf("disproved %v; want the weights once", disproved)
			}
			if rec, _ := records.Lookup(m.weights.Digest); len(rec.Bindings) != 0 {
				t.Fatalf("the record names %v after a failed proof", rec.Bindings)
			}
		})
	}
}
