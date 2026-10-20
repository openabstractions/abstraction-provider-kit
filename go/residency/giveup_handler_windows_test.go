//go:build windows

package residency

import (
	"runtime"
	"testing"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/listen"
	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
)

// A Lend with give_up_after sent over the residency host's endpoint, as the
// model host sends it after reading the lender's Describe, reaches the
// lender: Describe lists the argument, and when the loan is returned the
// holding leaves memory. A Lend without it keeps the holding.
func TestGiveUpAfterReachesTheLenderThroughTheHandler(t *testing.T) {
	dir := t.TempDir()
	weights := writeModel(t, dir, "weights", 1<<20+7)
	other := writeModel(t, t.TempDir(), "weights", 1<<20+9)
	flagged, plain := digestOf([]byte("flagged manifest")), digestOf([]byte("plain manifest"))
	authorize, err := EngineProviders(selfProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	l := New(Options{Resolver: staticModels{flagged: {weights}, plain: {other}}, Hold: (&countedHold{}).hold, Memory: "memory", Authorize: authorize, Logf: t.Logf})
	defer l.Close()
	endpoint := serve(t, l)
	frames := listen.FrameClient{Endpoint: endpoint}.WithDefaults(time.Minute, MaxFrameBytes)
	d, err := facade.NewEndpointClient(frames).Describe()
	if err != nil || d.Outcome != facade.DescriptionOutcomeDescribed {
		t.Fatalf("Describe = %+v, %v", d, err)
	}
	desc := lend2.EndpointDescription{Outcome: lend2.EndpointDescriptionOutcomeDescribed}
	for _, s := range d.Services {
		state := lend2.EndpointServiceState{Service: s.Contract, Capabilities: s.Capabilities}
		if s.Readiness == facade.ServiceReadinessReady {
			state.Readiness = lend2.EndpointServiceReadinessReady
		}
		desc.Services = append(desc.Services, state)
	}
	c := lend2.NewLendingClient(frames).WithDescription(desc)
	yes := true
	for _, m := range []struct {
		model string
		flag  *bool
	}{{flagged, &yes}, {plain, nil}} {
		r, err := c.LendWithGiveUpAfter("", m.model, "sd-oa-engine.exe", []lend2.Delivery{lend2.DeliveryMapping}, nil, "", m.flag)
		if err != nil || r.Outcome != lend2.LendOutcomeLent || r.Loan == nil {
			t.Fatalf("Lend %s = %+v, %v", m.model, r, err)
		}
		if got, err := c.Return(r.Loan.ID); err != nil || got.Outcome != lend2.ReturnOutcomeReturned {
			t.Fatalf("Return = %+v, %v", got, err)
		}
	}
	held := func(model string) bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		h := l.holdings[model]
		return h != nil && !h.gone
	}
	for held(flagged) {
		select {
		case <-t.Context().Done():
			t.Fatal("the holding of a loan lent with give_up_after stayed after its return")
		default:
			runtime.Gosched()
		}
	}
	if !held(plain) {
		t.Fatal("a holding lent without give_up_after left memory")
	}
}
