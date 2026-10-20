//go:build windows

package residency

import (
	"context"
	"strings"
	"testing"

	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
)

// A borrow whose caller stops waiting as the fill places the model leaves
// nothing in memory: the holding is freed and its leases released before
// the borrow answers, so the engine that reads the file reads it alone.
func TestABorrowThatStopsWaitingAsTheFillEndsLeavesNoHolding(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := newDeviceRigWith(t, newDeviceModel(t), func(o *Options) {
		logf := o.Logf
		o.Logf = func(format string, args ...any) {
			if strings.Contains(format, "is resident in") {
				cancel()
			}
			logf(format, args...)
		}
	})
	got := r.l.Lend(ctx, r.caller, "", r.m.model, "llama-server chat",
		[]lend2.Delivery{lend2.DeliveryMapping, lend2.DeliveryDevice}, []lend2.DeviceHandle{lend2.DeviceHandleVkNt}, "engine-lease")
	if got.Outcome == lend2.LendOutcomeLent {
		t.Fatalf("a borrow that stopped waiting was lent: %+v", got)
	}
	if heldNow(r) {
		t.Fatal("the model stays in memory after the borrow that filled it stopped waiting")
	}
	r.held.mu.Lock()
	taken, released := len(r.held.taken), r.held.released
	r.held.mu.Unlock()
	if taken == 0 || released != taken {
		t.Fatalf("%d leases taken, %d released; want every one released", taken, released)
	}
}
