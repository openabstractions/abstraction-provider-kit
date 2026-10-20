package residency

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/modelpack"
	res "github.com/openabstractions/abstraction-resource/go/client"
)

// HoldingLease is one abstraction.resource lease a holding is counted in,
// the holding of its lease group (resource RES-L11): its lease id, which the
// lender's lease-group calls name (KIT-MR14); lost, which closes when the
// lease ends without the lender giving it up (the resource service asked it
// back); and release, which ends it once.
type HoldingLease struct {
	Lease   string
	Lost    <-chan struct{}
	Release func()
}

// Hold takes one model's holding of n bytes on resource, labelled
// "residency: <model>" for the person's Memory record (KIT-MR14). The
// lender takes one per model per resource: memory for the model's sections
// (KIT-MR2) and card:<n> for its device allocations (KIT-MR9).
type Hold func(ctx context.Context, resource string, n int64, label string) (HoldingLease, error)

// ResourceHolds is the Hold of the resource service svc (the resource
// client is one). It takes a lease
// only when it fits what is free and no acquire is asking holders to yield
// (AcquireFree) and labels it. Where svc binds a lease to its holder's own
// process (BindProcess with this process's PID, RES-L4), the lease lives as
// long as this process with no renewal, and the service's revocation
// notice (RES-L7) closes lost. Otherwise it renews the lease every renew
// while it stands. A
// renewal the service refuses ends the lease and closes lost; a renewal
// that fails to reach the service is tried again at the next tick, as
// RES-L4 lets one outage pass. renew is held between 10 ms and 10 s, well
// inside a lease's 30 s lifetime.
func ResourceHolds(svc modelpack.LeaseService, renew time.Duration) Hold {
	renew = min(max(renew, 10*time.Millisecond), 10*time.Second)
	lasting := &lastingHolds{lost: map[string]chan struct{}{}, retry: renew}
	lasting.svc, _ = svc.(lastingService)
	return func(ctx context.Context, resource string, n int64, label string) (HoldingLease, error) {
		result, err := svc.AcquireFree(resource, n)
		var refused *res.ServiceError
		if errors.As(err, &refused) && (refused.Code == res.ServiceErrorCodeUnknownMethod || refused.Code == res.ServiceErrorCodeUnknownService) {
			return HoldingLease{}, fmt.Errorf("%w: the resource service has no no-yield acquire", modelpack.ErrResourceHeld)
		}
		if err != nil {
			return HoldingLease{}, fmt.Errorf("residency: a lease on %s: %w", resource, err)
		}
		if result.Outcome != res.AcquireFreeOutcomeAcquired {
			return HoldingLease{}, fmt.Errorf("%w: %s reads %s", modelpack.ErrResourceHeld, resource, result.Outcome)
		}
		if result.Lease == nil || result.Lease.ID == "" {
			return HoldingLease{}, fmt.Errorf("residency: the lease on %s was granted with no lease id", resource)
		}
		id := result.Lease.ID
		//unchecked: the label is display text in the person's Memory record; the lease stands without it
		svc.Label(id, label)
		lost := make(chan struct{})
		if lasting.bind(ctx, id, lost) {
			var once sync.Once
			release := func() {
				once.Do(func() {
					lasting.forget(id)
					//unchecked: a lease the service could not release ends with this process (RES-L4)
					svc.Release(id)
				})
			}
			return HoldingLease{Lease: id, Lost: lost, Release: release}, nil
		}
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			t := time.NewTicker(renew)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ctx.Done():
					return
				case <-t.C:
					change, err := svc.Renew(id)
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
				svc.Release(id)
			})
		}
		return HoldingLease{Lease: id, Lost: lost, Release: release}, nil
	}
}

// lastingService is a lease service that binds a lease to its holder's
// process and delivers its revocation notices (the resource client is one).
type lastingService interface {
	BindProcess(string, int) (res.ProcessBindResult, error)
	Observe(context.Context, string, time.Duration) (res.YieldPage, error)
	Answer(context.Context, string, res.YieldAnswer, string) (res.AnswerResult, error)
}

// lastingHolds are the holdings whose leases live with this process. One
// parked observation follows the revocation notices for all of them.
type lastingHolds struct {
	svc       lastingService
	mu        sync.Mutex
	lost      map[string]chan struct{}
	following bool
	// retry is the pause after a failed observation before the next: the
	// holding's renewal interval, the wait its fallback renewal keeps.
	retry time.Duration
}

// bind binds lease id to this process and follows its revocation; false
// leaves it to renewal (a service that predates holder binding).
func (l *lastingHolds) bind(ctx context.Context, id string, lost chan struct{}) bool {
	if l.svc == nil {
		return false
	}
	bound, err := l.svc.BindProcess(id, os.Getpid())
	if err != nil || bound.Outcome != res.ProcessBindOutcomeBound {
		return false
	}
	l.mu.Lock()
	l.lost[id] = lost
	start := !l.following
	l.following = true
	l.mu.Unlock()
	if start {
		go l.follow(ctx)
	}
	return true
}

func (l *lastingHolds) forget(id string) {
	l.mu.Lock()
	delete(l.lost, id)
	l.mu.Unlock()
}

// follow reads this process's yield requests until ctx ends. A revocation
// notice closes its holding's lost and is answered; every other request
// stays the holding's to leave unanswered, as before.
func (l *lastingHolds) follow(ctx context.Context) {
	defer func() {
		l.mu.Lock()
		l.following = false
		l.mu.Unlock()
	}()
	cursor := ""
	for ctx.Err() == nil {
		page, err := l.svc.Observe(ctx, cursor, res.ObserveWait)
		if err != nil {
			// A restarted service expires the cursor; read from the start.
			cursor = ""
			select {
			case <-ctx.Done():
			case <-time.After(l.retry):
			}
			continue
		}
		if page.Next != "" {
			cursor = page.Next
		}
		for _, request := range page.Requests {
			if request.Reason != res.RevokedReason {
				continue
			}
			l.mu.Lock()
			lost, held := l.lost[request.Lease]
			delete(l.lost, request.Lease)
			l.mu.Unlock()
			if held {
				close(lost)
			}
			//unchecked: the notice's lease has already ended; an unanswered notice only stays in the service's queue
			l.svc.Answer(ctx, request.ID, res.YieldAnswerYielded, "")
		}
	}
}

// holdingLabel is the label of every lease a holding takes (KIT-MR14).
func holdingLabel(model string) string { return "residency: " + model }

// shared ends one lease once every user of it is done: the sections of a
// model's memory lease, freed one by one at their last loans' ends.
type shared struct {
	mu      sync.Mutex
	users   int
	release func()
}

// newShared is a release that runs release once users calls of done have
// been made; with no users it runs at once.
func newShared(users int, release func()) *shared {
	s := &shared{users: users, release: release}
	if users <= 0 && release != nil {
		release()
		s.release = nil
	}
	return s
}

// add counts one more user.
func (s *shared) add() {
	s.mu.Lock()
	s.users++
	s.mu.Unlock()
}

// done ends one user's use; the last ends the lease.
func (s *shared) done() {
	s.mu.Lock()
	s.users--
	run := s.users == 0 && s.release != nil
	release := s.release
	if run {
		s.release = nil
	}
	s.mu.Unlock()
	if run {
		release()
	}
}
