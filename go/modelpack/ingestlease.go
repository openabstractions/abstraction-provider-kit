package modelpack

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	res "github.com/openabstractions/abstraction-resource/go/client"
)

// LeaseService is the part of the resource client a pack's lease uses: the
// no-yield acquire (RES-L6), renewal (RES-L4), release and the label the
// person's Memory record shows (RES-L10).
type LeaseService interface {
	AcquireFree(string, int64) (res.AcquireFreeResult, error)
	Renew(string) (res.LeaseChange, error)
	Release(string) (res.LeaseChange, error)
	Label(string, string) (res.LeaseChange, error)
}

// ResourceLease is the PackLease of the resource service svc on resource. It
// takes the pack's working set only when it fits what is free and no
// acquire is asking holders to yield (AcquireFree); otherwise, and on a
// service without AcquireFree, it reads ErrResourceHeld. It renews the lease
// every renew while the pack runs. A renewal the service refuses ends the
// lease and stops the pack; a renewal that fails to reach the service is
// tried again at the next tick, as RES-L4 lets one outage pass. renew is
// held between 10 ms and 10 s, well inside a lease's 30 s lifetime. The
// lease answers no yield: the pack's working set is below the instrument's
// floor, so a yield asked of it reads unanswered after the settle bound and
// the book ends the lease (RES-L3); the next renewal then stops the pack.
func ResourceLease(svc LeaseService, resource string, renew time.Duration) PackLease {
	return &resourceLease{svc: svc, resource: resource, renew: min(max(renew, 10*time.Millisecond), 10*time.Second)}
}

type resourceLease struct {
	svc      LeaseService
	resource string
	renew    time.Duration
}

func (l *resourceLease) TakeFree(ctx context.Context, amount int64, label string) (<-chan struct{}, func(), error) {
	result, err := l.svc.AcquireFree(l.resource, amount)
	var refused *res.ServiceError
	if errors.As(err, &refused) && (refused.Code == res.ServiceErrorCodeUnknownMethod || refused.Code == res.ServiceErrorCodeUnknownService) {
		return nil, nil, fmt.Errorf("%w: the resource service has no no-yield acquire", ErrResourceHeld)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("modelpack: the pack's lease on %s: %w", l.resource, err)
	}
	if result.Outcome != res.AcquireFreeOutcomeAcquired {
		return nil, nil, fmt.Errorf("%w: %s reads %s", ErrResourceHeld, l.resource, result.Outcome)
	}
	if result.Lease == nil || result.Lease.ID == "" {
		return nil, nil, fmt.Errorf("modelpack: the pack's lease on %s was granted with no lease ID", l.resource)
	}
	id := result.Lease.ID
	//unchecked: the label is display text in the person's Memory record; the lease stands without it
	l.svc.Label(id, label)
	lost := make(chan struct{})
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(l.renew)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				change, err := l.svc.Renew(id)
				if err == nil && !change.Applied {
					close(lost)
					return
				}
			}
		}
	}()
	var once sync.Once
	release := func() {
		once.Do(func() {
			close(stop)
			<-done
			//unchecked: a lease the service could not release ends at its renew_by (RES-L4)
			l.svc.Release(id)
		})
	}
	return lost, release, nil
}
