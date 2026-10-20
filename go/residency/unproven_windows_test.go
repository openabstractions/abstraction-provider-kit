//go:build windows

package residency

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
)

// lendDevice lends r's model to a borrower that takes no promise part.
func lendDevice(t *testing.T, r *deviceRig) (lend2.LendResult, *os.File) {
	t.Helper()
	got := r.l.Lend(context.Background(), r.caller, "", r.m.model, "llama-server chat",
		[]lend2.Delivery{lend2.DeliveryMapping, lend2.DeliveryDevice}, []lend2.DeviceHandle{lend2.DeviceHandleVkNt}, "engine-lease")
	if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil || got.Ended == nil || *got.Ended == 0 {
		t.Fatalf("Lend = %+v, want a loan with its ended pipe", got)
	}
	f := r.proc.take(*got.Ended, "ended")
	t.Cleanup(func() { f.Close() })
	return got, f
}

// formOf answers the device form of model's holding.
func formOf(t *testing.T, r *deviceRig, model string) *deviceForm {
	t.Helper()
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	if h := r.l.holdings[model]; h != nil {
		for _, p := range h.parts {
			if p.device != nil {
				return p.device
			}
		}
	}
	t.Fatalf("%s holds no device form", model)
	return nil
}

// released reports whether loan id's release byte was written.
func released(r *deviceRig, id string) bool {
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	row := r.l.ledger[id]
	return row != nil && row.released
}

// heldProof makes the first proof behind a load wait at its start until
// the returned function is called; began closes once it waits.
func heldProof(t *testing.T, r *deviceRig) (began chan struct{}, release func()) {
	began, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var started atomic.Bool
	// Only the first proof waits; a later one, such as a test's own call,
	// runs through.
	r.l.beforeProof = func(string) {
		if started.CompareAndSwap(false, true) {
			close(began)
			<-gate
		}
	}
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	return began, release
}

// A loan made after the fill ends and before its proof ends carries no
// promise part and reads proven false. It reads no release byte until the
// proof passes, then p. With one changed byte in a span the fill did not
// read, the proof ends it with d and no p.
func TestALoanMadeBeforeItsProofEndsReadsPOnlyAfterIt(t *testing.T) {
	for _, damaged := range []bool{false, true} {
		t.Run(fmt.Sprintf("damaged=%v", damaged), func(t *testing.T) {
			m := newDeviceModel(t)
			if damaged {
				// 98 MiB lies past the last tensor start the device parts hold.
				flipFileByte(t, m.weights.Extent.Path, 98<<20)
			}
			r := newDeviceRigWith(t, m, nil)
			began, release := heldProof(t, r)
			got, ended := lendDevice(t, r)
			<-began
			if got.Loan.Proven {
				t.Fatal("a loan lent before its proof ended reads proven true")
			}
			for _, p := range got.Loan.Parts {
				if p.Delivery == lend2.DeliveryPromise {
					t.Fatalf("the loan carries a promise part %+v", p)
				}
			}
			if released(r, got.Loan.ID) {
				t.Fatal("the loan was released before its proof ran")
			}
			release()
			if damaged {
				if b, err := io.ReadAll(ended); err != nil || string(b) != "d" {
					t.Fatalf("the ended pipe read %q, %v; want d then end of file, with no p", b, err)
				}
				return
			}
			var b [1]byte
			if n, err := ended.Read(b[:]); n != 1 || b[0] != 'p' {
				t.Fatalf("the ended pipe read %q, %v; want p once the proof passed", b[:n], err)
			}
		})
	}
}

// On battery the proof is deferred: a loan with proven false reads u at
// Lend, and no answer waits for a proof.
func TestOnBatteryALoanReadsUAtOnce(t *testing.T) {
	m := newDeviceModel(t)
	proved := make(chan error, 1)
	r := newDeviceRigWith(t, m, func(o *Options) { o.OnBattery = func() (bool, error) { return true, nil } })
	r.l.proved = func(_ string, err error) { proved <- err }
	got, ended := lendDevice(t, r)
	if got.Loan.Proven {
		t.Fatal("an unrecorded loan reads proven true")
	}
	var b [1]byte
	if n, err := ended.Read(b[:]); n != 1 || b[0] != 'u' {
		t.Fatalf("the ended pipe read %q, %v; want u at once", b[:n], err)
	}
	if err := <-proved; !errors.Is(err, errOnBattery) {
		t.Fatalf("the proof behind the load = %v; want it deferred on battery", err)
	}
}

// A read error stops the proof without a verdict: the loan reads u, the
// holding keeps serving, the file gains no record, and the next load
// proves it.
func TestAProofThatCannotReadReleasesUnproven(t *testing.T) {
	m := newDeviceModel(t)
	records, err := storagefiles.OpenSpanRecords(filepath.Join(t.TempDir(), "spans"))
	if err != nil {
		t.Fatal(err)
	}
	r := newDeviceRigWith(t, m, func(o *Options) { o.Records = records })
	began, _ := heldProof(t, r)
	got, ended := lendDevice(t, r)
	<-began
	r.l.proveBehind(m.model, formOf(t, r, m.model), func(context.Context) error {
		return fmt.Errorf("%w: an injected read error", errProofRead)
	})
	var b [1]byte
	if n, err := ended.Read(b[:]); n != 1 || b[0] != 'u' {
		t.Fatalf("the ended pipe read %q, %v; want u", b[:n], err)
	}
	if _, ok := records.Lookup(m.weights.Digest); ok {
		t.Fatal("a proof that could not read wrote a record")
	}
	again, _ := lendDevice(t, r)
	if again.Loan.ID == got.Loan.ID || formOf(t, r, m.model).disproved.Load() {
		t.Fatal("the holding stopped serving after a read error")
	}
}

// A version 1 record that names the file, written by an earlier release,
// keeps the file trusted: the loan made while it fills reads p when the
// fill ends, and no proof runs behind it.
func TestAnOlderBoundRecordLoadsWithNoDoneHeld(t *testing.T) {
	m := newDeviceModel(t)
	binding := fileBindingOf(t, m.weights.Extent.Path)
	if !modelfiles.BindingJournaled(binding) {
		t.Skip("the test folder's volume keeps no change journal")
	}
	data, err := os.ReadFile(m.weights.Extent.Path)
	if err != nil {
		t.Fatal(err)
	}
	var spans []string
	for lo := 0; lo < len(data); lo += spanBytes {
		s := sha256.Sum256(data[lo:min(lo+spanBytes, len(data))])
		spans = append(spans, hex.EncodeToString(s[:]))
	}
	dir := filepath.Join(t.TempDir(), "spans")
	records, err := storagefiles.OpenSpanRecords(dir)
	if err != nil {
		t.Fatal(err)
	}
	old, err := json.Marshal(map[string]any{"version": 1, "span": spanBytes, "digest": m.weights.Digest,
		"length": len(data), "spans": spans, "bindings": []string{binding}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strings.TrimPrefix(m.weights.Digest, "sha256:")+".json"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	r, open, _, _ := unboundRig(t, m, records)
	got := lendPromise(t, r, m)
	if got.Outcome != lend2.LendOutcomeLent || got.Ended == nil {
		t.Fatalf("Lend = %+v", got)
	}
	ended, _ := promiseFiles(t, r, got)
	open()
	var b [1]byte
	if n, err := ended.Read(b[:]); n != 1 || b[0] != 'p' {
		t.Fatalf("the ended pipe read %q, %v; want p when the fill ends", b[:n], err)
	}
}

// A file proven once reads p when its fill ends. When the proof behind the load then
// finds the copy in memory other than the good file, d follows p on the
// same pipe and ends the loan; the file is not marked, and nothing is
// fetched. Answers already released stay released.
func TestADamagedCopyAfterPEndsTheLoanWithD(t *testing.T) {
	m, r, gate, got := lendWhileFilling(t, nil)
	marked := false
	r.l.opts.Disproved = func(string, Part) { marked = true }
	ended := r.proc.take(*got.Ended, "ended")
	t.Cleanup(func() { ended.Close() })
	close(gate)
	var b [1]byte
	if n, err := ended.Read(b[:]); n != 1 || b[0] != 'p' {
		t.Fatalf("the ended pipe read %q, %v; want p when the fill ends", b[:n], err)
	}
	d := formOf(t, r, m.model)
	r.l.proveBehind(m.model, d, func(context.Context) error {
		return fmt.Errorf("%w: span 1 read for the fill differs from the file", errHoldingDiffers)
	})
	if rest, err := io.ReadAll(ended); err != nil || string(rest) != "d" {
		t.Fatalf("the ended pipe read %q after p, %v; want d then end of file", rest, err)
	}
	if marked {
		t.Fatal("a good file was marked damaged for a damaged copy in memory")
	}
}

// flipFileByte changes one byte of the file at path.
func flipFileByte(t *testing.T, path string, at int64) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var b [1]byte
	if _, err := f.ReadAt(b[:], at); err != nil {
		t.Fatal(err)
	}
	b[0] ^= 0xff
	if _, err := f.WriteAt(b[:], at); err != nil {
		t.Fatal(err)
	}
}
