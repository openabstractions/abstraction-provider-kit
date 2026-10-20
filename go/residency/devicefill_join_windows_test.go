//go:build windows

package residency

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	res "github.com/openabstractions/abstraction-resource/go/client"
)

// joinHook runs fail once, inside the first AddBorrower, before the
// borrower is in the group.
type joinHook struct {
	*fakeGroups
	once sync.Once
	fail func()
}

func (g *joinHook) AddBorrower(ctx context.Context, holding, lease, program string) (res.GroupChangeResult, error) {
	g.once.Do(g.fail)
	return g.fakeGroups.AddBorrower(ctx, holding, lease, program)
}

// A proof behind the load that fails while an engine is just borrowing,
// after its loan is recorded and before it joins the card lease's group,
// still reaches that engine: it is asked to yield after it joined.
func TestAProofThatFailsWhileAnEngineJoinsStillStopsIt(t *testing.T) {
	m := newDeviceModel(t)
	var r *deviceRig
	hook := &joinHook{}
	r = newDeviceRigWith(t, m, func(o *Options) {
		hook.fakeGroups = o.Groups.(*fakeGroups)
		o.Groups = hook
	})
	hook.fail = func() {
		r.l.mu.Lock()
		var d *deviceForm
		for _, p := range r.l.holdings[m.model].parts {
			if p.device != nil {
				d = p.device
			}
		}
		r.l.mu.Unlock()
		r.l.proveBehind(m.model, d, func(context.Context) error { return modelfiles.ErrDigest })
	}
	r.borrow(t, "engine-lease")
	calls := r.groups.seen()
	lastAdd := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "add ") })
	for i := len(calls) - 1; i >= 0; i-- {
		if strings.HasPrefix(calls[i], "add ") {
			lastAdd = i
			break
		}
	}
	if lastAdd < 0 || !slices.ContainsFunc(calls[lastAdd:], func(c string) bool { return strings.HasPrefix(c, "yield ") }) {
		t.Fatalf("the engine that joined after the failed proof was not asked to yield: %v", calls)
	}
}
