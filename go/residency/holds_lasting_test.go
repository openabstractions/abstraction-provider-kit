package residency

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	res "github.com/openabstractions/abstraction-resource/go/client"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	"github.com/openabstractions/abstraction-resource/go/service"
)

const holdsGiB = int64(1) << 30

// holdsRenew is the renewal interval the test gives ResourceHolds: short,
// so a renewal on a clock would show many times within holdsIdle.
const (
	holdsRenew = 10 * time.Millisecond
	holdsIdle  = 20 * holdsRenew
)

var holdsEndpointSequence atomic.Uint64

// countingLeases is the resource client with its renewals counted.
type countingLeases struct {
	*res.Client
	renews atomic.Int64
}

func (c *countingLeases) Renew(id string) (res.LeaseChange, error) {
	c.renews.Add(1)
	return c.Client.Renew(id)
}

// A holding's lease lives with residency's own process (RES-L4): through
// the real resource host and client it is bound to this process, nothing
// renews it while it stands, and a revocation reaches the holding as the
// service's notice and closes lost (RES-L7).
func TestHoldingLeaseLivesWithTheLendersProcess(t *testing.T) {
	in := instrument.NewFixed()
	in.Set("memory", instrument.FixedResource{Capacity: 64 * holdsGiB})
	table := service.NewTable(in, nil, time.Nanosecond)
	permit := func(context.Context, *identity.Peer, string, string) error { return nil }
	var revoked atomic.Bool
	standing := func(context.Context, service.Subject, string, string) error {
		if revoked.Load() {
			return errors.New("the hold rule was revoked")
		}
		return nil
	}
	book, err := service.OpenBook(service.BookOptions{Table: table, Hold: permit, Standing: standing, Settle: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := listen.Endpoint(fmt.Sprintf("kit-holds-test-%d-%d", os.Getpid(), holdsEndpointSequence.Add(1)))
	if err := listen.CanEver(endpoint, service.Bound); err != nil {
		t.Skip("this platform cannot bind callers here: ", err)
	}
	host, err := service.Listen(endpoint, table)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.EnablePolicy(permit); err != nil {
		t.Fatal(err)
	}
	if err := host.EnableLeases(book); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() { cancel(); host.Close(); <-done })
	leases := &countingLeases{Client: res.NewWithTransport(listen.FrameClient{Endpoint: endpoint})}

	held, err := ResourceHolds(leases, holdsRenew)(ctx, "memory", holdsGiB, "residency: m")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	standingLeases := book.Leases()
	if len(standingLeases) != 1 {
		t.Fatalf("leases %+v", standingLeases)
	}
	if renewBy, err := time.Parse(time.RFC3339Nano, standingLeases[0].RenewBy); err != nil || time.Until(renewBy) < 24*time.Hour {
		t.Fatalf("the holding's lease is on the clock: %+v", standingLeases[0])
	}
	time.Sleep(holdsIdle)
	if n := leases.renews.Load(); n != 0 {
		t.Fatalf("%d renewals of a lease that lives with its process", n)
	}
	revoked.Store(true)
	if err := book.RecheckChecked(ctx); err != nil {
		t.Fatal(err)
	}
	end := time.Hour
	if deadline, ok := t.Deadline(); ok {
		end = time.Until(deadline) * 19 / 20
	}
	select {
	case <-held.Lost:
	case <-time.After(end):
		t.Fatal("the revocation did not reach the holding")
	}
}
