//go:build windows

package residency

import (
	"context"
	"io"
	"os"
	"testing"
	"unsafe"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
	"golang.org/x/sys/windows"
)

var getHandleInformation = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")

// A lend@2 loan's caller receives the read end of
// its ended pipe. A proof that finds the lent weights other than their
// digest ends the loan in the ledger and writes d; a Return writes r. Each
// is one byte, then end of file.
func TestTheEndedPipeTellsTheCallerWhyItsLoanEnded(t *testing.T) {
	lend := func(t *testing.T, r *deviceRig) (lend2.LendResult, *os.File) {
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
	cause := func(t *testing.T, f *os.File) string {
		t.Helper()
		b, err := io.ReadAll(f)
		if err != nil {
			t.Fatalf("reading the ended pipe: %v", err)
		}
		// A loan lent before its proof ended may read its release byte
		// before its cause.
		if len(b) > 1 && (b[0] == 'p' || b[0] == 'u') {
			b = b[1:]
		}
		return string(b)
	}
	t.Run("damaged", func(t *testing.T) {
		r := newDeviceRig(t)
		got, f := lend(t, r)
		r.l.mu.Lock()
		var d *deviceForm
		for _, p := range r.l.holdings[r.m.model].parts {
			if p.device != nil {
				d = p.device
			}
		}
		r.l.mu.Unlock()
		r.l.proveBehind(r.m.model, d, func(context.Context) error { return modelfiles.ErrDigest })
		if c := cause(t, f); c != "d" {
			t.Fatalf("the ended pipe read %q, want d", c)
		}
		r.l.mu.Lock()
		_, held := r.l.ledger[got.Loan.ID]
		r.l.mu.Unlock()
		if held {
			t.Fatal("the damaged loan is still in the ledger")
		}
	})
	t.Run("another holding of the damaged file", func(t *testing.T) {
		// The same file under a second model id, lent as a mapping alone:
		// a proof that finds the file damaged ends that loan too.
		other := digestOf([]byte("the same weights under another manifest"))
		m := newDeviceModel(t)
		r := newDeviceRigWith(t, m, func(o *Options) {
			o.Resolver = staticModels{m.model: {m.weights, m.projector}, other: {m.weights}}
		})
		mapped := r.l.Lend(context.Background(), r.caller, "", other, "sd-oa-engine.exe", []lend2.Delivery{lend2.DeliveryMapping}, nil, "")
		if mapped.Outcome != lend2.LendOutcomeLent || mapped.Ended == nil {
			t.Fatalf("Lend of the mapping = %+v", mapped)
		}
		f := r.proc.take(*mapped.Ended, "ended")
		t.Cleanup(func() { f.Close() })
		lend(t, r)
		r.l.mu.Lock()
		var d *deviceForm
		for _, p := range r.l.holdings[r.m.model].parts {
			if p.device != nil {
				d = p.device
			}
		}
		r.l.mu.Unlock()
		r.l.proveBehind(r.m.model, d, func(context.Context) error { return modelfiles.ErrDigest })
		if c := cause(t, f); c != "d" {
			t.Fatalf("the other holding's ended pipe read %q, want d", c)
		}
	})
	t.Run("returned", func(t *testing.T) {
		r := newDeviceRig(t)
		got, f := lend(t, r)
		// The lender's write end is its own: no process it starts inherits it.
		r.l.mu.Lock()
		w := r.l.ledger[got.Loan.ID].ended.w
		r.l.mu.Unlock()
		var flags uint32
		if ok, _, err := getHandleInformation.Call(w.Fd(), uintptr(unsafe.Pointer(&flags))); ok == 0 || flags&windows.HANDLE_FLAG_INHERIT != 0 {
			t.Fatalf("the lender's write end: flags %#x, %v; want it not inheritable", flags, err)
		}
		if back := r.l.ReturnLoan(r.caller, got.Loan.ID); back.Outcome != lend2.ReturnOutcomeReturned {
			t.Fatalf("Return = %+v", back)
		}
		if c := cause(t, f); c != "r" {
			t.Fatalf("the ended pipe read %q, want r", c)
		}
	})
}
