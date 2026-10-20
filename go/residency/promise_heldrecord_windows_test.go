//go:build windows

package residency

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
)

// A span record file another program holds without delete sharing never
// holds up a loan: the proof behind the load ends, and the loan reads p,
// while the file stays held. The record is written once the holder lets go.
func TestAHeldSpanRecordFileNeverHoldsUpTheLoan(t *testing.T) {
	m := newDeviceModel(t)
	dir := filepath.Join(t.TempDir(), "spans")
	records := unboundRecordIn(t, m, dir)
	// os.Open shares reads and writes, never delete: the record cannot be
	// replaced while it stays open, as a scanner's open holds it.
	holder, err := os.Open(filepath.Join(dir, strings.TrimPrefix(m.weights.Digest, "sha256:")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	r, open, release, proved := unboundRig(t, m, records)
	got := lendPromise(t, r, m)
	if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil || got.Ended == nil {
		t.Fatalf("Lend = %+v; want a loan", got)
	}
	ended, readies := promiseFiles(t, r, got)
	open()
	for i, f := range readies {
		var b [1]byte
		if n, err := f.Read(b[:]); n != 1 {
			t.Fatalf("ready pipe %d read nothing: %v", i, err)
		}
	}
	select {
	case err := <-proved:
		if err != nil {
			t.Fatalf("the proof behind the load: %v", err)
		}
	case <-t.Context().Done():
		t.Fatal("the proof behind the load waited for the held record file")
	}
	release()
	var b [1]byte
	if n, err := ended.Read(b[:]); n != 1 || b[0] != 'p' {
		t.Fatalf("the ended pipe read %q, %v while the record was held; want p", b[:n], err)
	}
	if rec, ok := records.Lookup(m.weights.Digest); ok && rec.Holds(fileBindingOf(t, m.weights.Extent.Path)) {
		t.Fatal("the held record was replaced while another program held it")
	}
	holder.Close()
	for {
		if rec, ok := records.Lookup(m.weights.Digest); ok && rec.Holds(fileBindingOf(t, m.weights.Extent.Path)) {
			return
		}
		if t.Context().Err() != nil {
			t.Fatal("the record was never written after its holder let go")
		}
	}
}
