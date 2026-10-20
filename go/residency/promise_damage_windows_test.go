//go:build windows

package residency

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
)

// A file proven once whose bytes changed without its binding changing: one
// byte inside a device part's lane differs from the record that still
// holds the file. The loan reads no release byte while the fill runs, and
// once the whole object from disk disproves it, its ended pipe reads the
// damage cause with no p or u before it.
func TestATrustedFormWithOneChangedByteReadsOnlyTheDamage(t *testing.T) {
	m := newDeviceModel(t)
	path := m.weights.Extent.Path
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rec := storagefiles.SpanRecord{Digest: m.weights.Digest, Length: int64(len(body))}
	for at := 0; at < len(body); at += spanBytes {
		sum := sha256.Sum256(body[at:min(at+spanBytes, len(body))])
		rec.Spans = append(rec.Spans, hex.EncodeToString(sum[:]))
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Span 1 lies inside a device part, which the fill reads.
	at := int64(spanBytes) + 17
	if _, err := f.WriteAt([]byte{body[at] ^ 0xff}, at); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	// The binding is read after the writer closed, as the lender reads it.
	if f, err = os.Open(path); err != nil {
		t.Fatal(err)
	}
	bound, _, err := modelfiles.FileBindingJournal(f.Fd())
	f.Close()
	if err != nil || !modelfiles.BindingJournaled(bound) {
		t.Skip("the test folder's volume keeps no change journal; a trusted form needs a journaled record")
	}
	rec.Bindings = []string{bound}
	records, err := storagefiles.OpenSpanRecords(filepath.Join(t.TempDir(), "spans"))
	if err != nil {
		t.Fatal(err)
	}
	if err := records.Put(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	r := newDeviceRigWith(t, m, func(o *Options) {
		o.Records = records
		o.OpenDevice = func() (Device, error) {
			return &gatedDevice{fakeDevice: &fakeDevice{max: 40 << 20}, gate: gate}, nil
		}
	})
	disproved := make(chan struct{}, 1)
	r.l.opts.Disproved = func(string, Part) {
		select {
		case disproved <- struct{}{}:
		default:
		}
	}
	got := lendPromise(t, r, m)
	if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil || got.Ended == nil {
		close(gate)
		t.Fatalf("Lend while the fill runs = %+v", got)
	}
	ended := r.proc.take(*got.Ended, "ended")
	t.Cleanup(func() { ended.Close() })
	// The ready pipe of the part that holds the changed byte.
	var changed *os.File
	for _, p := range got.Loan.Parts {
		if p.Ready != nil {
			f := r.proc.take(*p.Ready, "ready")
			t.Cleanup(func() { f.Close() })
			if p.Offset <= at && at < p.Offset+p.Length {
				changed = f
			}
		}
	}
	if changed == nil {
		close(gate)
		t.Fatal("no promise part holds the changed byte")
	}
	close(gate)
	if b, err := io.ReadAll(changed); err != nil || len(b) != 0 {
		t.Fatalf("the changed part's ready pipe read %q, %v; want its end with no byte", b, err)
	}
	rest, err := io.ReadAll(ended)
	if err != nil || string(rest) != "d" {
		t.Fatalf("the ended pipe read %q, %v; want only the damage cause d", rest, err)
	}
	select {
	case <-disproved:
	default:
		t.Fatal("the changed file was not marked damaged")
	}
}
