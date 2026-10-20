package modelpack

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	res "github.com/openabstractions/abstraction-resource/go/client"
)

// leaseService is an injected resource service.
type leaseService struct {
	mu       sync.Mutex
	outcome  res.AcquireFreeOutcome
	err      error
	renewed  int
	refuse   bool
	released []string
	labels   []string
}

func (s *leaseService) AcquireFree(resource string, amount int64) (res.AcquireFreeResult, error) {
	if s.err != nil {
		return res.AcquireFreeResult{}, s.err
	}
	r := res.AcquireFreeResult{Outcome: s.outcome}
	if s.outcome == res.AcquireFreeOutcomeAcquired {
		r.Lease = &res.Lease{ID: "lease-1", Resource: resource, Amount: amount}
	}
	return r, nil
}

func (s *leaseService) Renew(id string) (res.LeaseChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.renewed++
	return res.LeaseChange{Applied: !s.refuse}, nil
}

func (s *leaseService) Release(id string) (res.LeaseChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = append(s.released, id)
	return res.LeaseChange{Applied: true}, nil
}

func (s *leaseService) Label(id, text string) (res.LeaseChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.labels = append(s.labels, text)
	return res.LeaseChange{Applied: true}, nil
}

// RES-L6, RES-L4, INF-MP15: the pack's lease is a no-yield acquire. Held,
// insufficient and a service without AcquireFree read ErrResourceHeld; a
// granted lease is labelled and renewed, a refused renewal ends it, and
// release releases it once.
func TestFreeLeases(t *testing.T) {
	for _, s := range []*leaseService{
		{outcome: res.AcquireFreeOutcomeHeld},
		{outcome: res.AcquireFreeOutcomeInsufficient},
		{err: &res.ServiceError{Code: res.ServiceErrorCodeUnknownMethod}},
	} {
		if _, _, err := ResourceLease(s, "card:0", time.Millisecond).TakeFree(context.Background(), 1<<20, "packing m"); !errors.Is(err, ErrResourceHeld) {
			t.Errorf("%+v: %v", s, err)
		}
	}
	s := &leaseService{outcome: res.AcquireFreeOutcomeAcquired}
	lost, release, err := ResourceLease(s, "card:0", time.Millisecond).TakeFree(context.Background(), 1<<20, "packing m")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	select {
	case <-lost:
		t.Fatal("a renewed lease was lost")
	default:
	}
	s.mu.Lock()
	s.refuse = true
	s.mu.Unlock()
	select {
	case <-lost:
	case <-t.Context().Done():
		t.Fatal("a refused renewal did not end the lease")
	}
	release()
	release()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.renewed < 2 || !slices.Equal(s.released, []string{"lease-1"}) || !slices.Equal(s.labels, []string{"packing m"}) {
		t.Fatalf("renewed %d, released %v, labels %v", s.renewed, s.released, s.labels)
	}
}
