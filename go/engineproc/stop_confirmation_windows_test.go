package engineproc

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	res "github.com/openabstractions/abstraction-resource/go/client"
	"github.com/openabstractions/abstraction-resource/go/holder"
)

type stopFixtureLeases struct {
	holder.Leases // Unused broker operations have no implementation in this fixture.
	released      []string
}

const stopFixtureLease = "engine-stop-fixture"

func (*stopFixtureLeases) Acquire(resource string, amount int64, _ time.Duration) (res.AcquireResult, error) {
	return res.AcquireResult{Outcome: res.AcquireOutcomeAcquired,
		Lease: &res.Lease{ID: stopFixtureLease, Resource: resource, Amount: amount}}, nil
}

func (*stopFixtureLeases) BindProcess(string, int) (res.ProcessBindResult, error) {
	return res.ProcessBindResult{Outcome: res.ProcessBindOutcomeBound}, nil
}

// Renew answers the holder's one renewal after a bind (RES-L4).
func (*stopFixtureLeases) Renew(string) (res.LeaseChange, error) {
	return res.LeaseChange{Applied: true}, nil
}

func (*stopFixtureLeases) Label(string, string) (res.LeaseChange, error) {
	return res.LeaseChange{Applied: true}, nil
}

func (l *stopFixtureLeases) Release(id string) (res.LeaseChange, error) {
	l.released = append(l.released, id)
	return res.LeaseChange{Applied: true}, nil
}

func TestWindowsEngineStopRequiresConfirmedTreeExit(t *testing.T) {
	waitErr := errors.New("fixture descendant observation failed")
	stopErr := errors.New("fixture termination request failed")
	for _, test := range []struct {
		name       string
		waited     bool
		waitErr    error
		stopErr    error
		wantReport string
	}{
		{name: "tree confirmed", waited: true},
		{name: "root ended but tree unconfirmed", waited: true, waitErr: waitErr, wantReport: waitErr.Error()},
		{name: "termination request failed", stopErr: stopErr, wantReport: stopErr.Error()},
		{name: "confirmation deadline", wantReport: context.DeadlineExceeded.Error()},
	} {
		t.Run(test.name, func(t *testing.T) {
			var diagnostics bytes.Buffer
			log := slog.New(slog.NewTextHandler(&diagnostics, nil))
			var recorded []Exit
			spec := Spec{Engine: "fixture", Log: &Log{logger: log}, Exited: func(e Exit) { recorded = append(recorded, e) }}
			process := &Process{id: 1, exited: make(chan struct{})}
			stop := stopChild(process, func() error { return test.stopErr }, spec)
			process.stopOwned = func(time.Duration) { stop(0) }
			cleanups := 0
			owned := &Owned{Name: "fixture", Process: process, ReadyWithin: StopWithin,
				Probe: func(context.Context) (bool, error) { return true, nil }, OnStop: func() { cleanups++ }}
			leases := &stopFixtureLeases{}
			h, err := holder.New(holder.Options{Leases: leases, Resource: "card:0"})
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Ensure(t.Context(), owned.Name, func() (holder.Component, error) {
				return holder.Component{Amount: 4096, Start: func(context.Context) (holder.Owned, error) { return owned, nil }}, nil
			}); err != nil {
				t.Fatal(err)
			}
			if test.waited {
				finishWindowsWait(process, spec, test.waitErr, func() (supervision.Exit, bool) {
					return supervision.Exit{Stopped: true}, true
				}, func(exit supervision.Exit) {
					if process.Gone() {
						t.Error("exit completion preceded the provider record")
					}
					reportExit(spec, Exit{Engine: spec.Engine, PID: process.PID(), Exit: exit}, nil)
				})
			}
			unloaded := h.Unload(owned.Name, "test shutdown")
			lease, resident := h.Snapshot(owned.Name)
			if test.wantReport == "" {
				if !unloaded || resident || lease != "" || !process.Gone() || cleanups != 1 ||
					len(recorded) != 1 || !recorded[0].Stopped || len(leases.released) != 1 || leases.released[0] != stopFixtureLease {
					t.Fatalf("confirmed stop: unloaded %v, resident %v, lease %q, cleanups %d, records %v, released %v",
						unloaded, resident, lease, cleanups, recorded, leases.released)
				}
				if diagnostics.Len() != 0 {
					t.Fatalf("confirmed stop reported failure: %s", &diagnostics)
				}
				return
			}
			if unloaded || !resident || lease != stopFixtureLease || process.Gone() ||
				cleanups != 0 || len(recorded) != 0 || len(leases.released) != 0 {
				t.Fatalf("unconfirmed stop: unloaded %v, resident %v, lease %q, cleanups %d, records %v, released %v",
					unloaded, resident, lease, cleanups, recorded, leases.released)
			}
			if !strings.Contains(diagnostics.String(), "unconfirmed") || !strings.Contains(diagnostics.String(), test.wantReport) {
				t.Fatalf("unconfirmed stop lacked %q: %s", test.wantReport, &diagnostics)
			}
		})
	}
}
