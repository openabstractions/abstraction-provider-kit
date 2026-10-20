//go:build windows

package residency

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/authorization"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	storage "github.com/openabstractions/abstraction-storage/go"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
)

type borrowRightsFixture struct {
	client   *rightsclient.Client
	policy   *rights.DecisionPolicy
	subject  rwire.Subject
	resource string
	current  atomic.Bool
	calls    atomic.Int64
}

func liveBorrowRights(t *testing.T, borrower, model string) *borrowRightsFixture {
	t.Helper()
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	owner, err := principal.Account()
	if err != nil {
		t.Fatal(err)
	}
	process, err := identity.SelfProcess()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rights.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), []string{storage.BorrowAction})
	if err != nil {
		t.Fatal(err)
	}
	fixture := &borrowRightsFixture{policy: policy, resource: ResourceModel(model), subject: rwire.Subject{Account: owner, Program: identity.CanonicalProgramPath(borrower)}}
	fixture.current.Store(true)
	if err := policy.Set(fixture.subject, storage.BorrowAction, fixture.resource, true); err != nil {
		t.Fatal(err)
	}
	endpoint := testEndpoint() + "-rights"
	h, err := authorization.Listen(endpoint, policy, func(_ context.Context, peer *identity.Peer, action, resource string) bool {
		actual, err := peer.Process.AtLeast(identity.ProofKernel)
		if err != nil || actual.Recycled || actual.PID != process.PID || !actual.StartTime.Equal(process.StartTime) ||
			action != storage.BorrowAction || resource != fixture.resource {
			return false
		}
		fixture.calls.Add(1)
		return fixture.current.Load()
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background()) }()
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	fixture.client = rightsclient.NewWithTransport(listen.FrameClient{Endpoint: endpoint,
		Server: &listen.ServerExpectation{Principal: principal, Program: selfProgram(t), Process: &process}})
	return fixture
}

func TestBorrowRechecksRightsAtTheHandleEffect(t *testing.T) {
	for _, change := range []string{"Block", "Withdraw inventory"} {
		t.Run(change, func(t *testing.T) {
			program := selfProgram(t)
			model := digestOf([]byte("effect fence manifest"))
			weights := writeModel(t, t.TempDir(), "weights", 4096)
			rights := liveBorrowRights(t, program, model)
			wait, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			engine, err := EngineProviders(program)
			if err != nil {
				t.Fatal(err)
			}
			lender := New(Options{Resolver: staticModels{model: {weights}}, Authorize: RequireBorrowRights(engine, rights.client), Memory: "memory",
				Hold: func(ctx context.Context, _ string, _ int64, _ string) (HoldingLease, error) {
					close(wait)
					select {
					case <-ctx.Done():
						return HoldingLease{}, ctx.Err()
					case <-release:
						return HoldingLease{}, nil
					}
				}})
			defer lender.Close()
			defer resume()
			endpoint := serve(t, lender)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			c := loan.NewBorrowingClient(listen.FrameClient{Endpoint: endpoint}.WithContext(ctx))
			type borrowReply struct {
				value loan.BorrowResult
				err   error
			}
			done := make(chan borrowReply, 1)
			go func() {
				value, err := c.Borrow(model, "engine", []loan.Delivery{loan.DeliveryMapping}, nil, "")
				done <- borrowReply{value, err}
			}()
			select {
			case <-wait:
			case early := <-done:
				t.Fatalf("Borrow completed before the holding could be checked: %+v", early)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if calls := rights.calls.Load(); calls != 1 {
				t.Fatalf("before fill, Rights received %d calls, want 1", calls)
			}
			if change == "Block" {
				if err := rights.policy.Set(rights.subject, storage.BorrowAction, rights.resource, false); err != nil {
					t.Fatal(err)
				}
			} else {
				rights.current.Store(false)
			}
			resume()
			select {
			case result := <-done:
				got := result.value
				if result.err != nil || got.Outcome != loan.BorrowOutcomeNotPermitted || got.Loan != nil || rights.calls.Load() != 2 {
					t.Fatalf("after %s, Borrow = %+v, %v, Rights calls %d", change, got, result.err, rights.calls.Load())
				}
				if change == "Block" && (got.Refusal == nil || got.Refusal.Decision != rwire.RefusalDecisionDenied) {
					t.Fatalf("missing current Block refusal: %+v", got)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			waitLoans(t, c, 0)
		})
	}
}

func TestForeignAccountLoanMethodsRefuseBeforeRights(t *testing.T) {
	program := selfProgram(t)
	model := digestOf([]byte("foreign account manifest"))
	rights := liveBorrowRights(t, program, model)
	engine, err := EngineProviders(program)
	if err != nil {
		t.Fatal(err)
	}
	lender := New(Options{Authorize: RequireBorrowRights(engine, rights.client)})
	defer lender.Close()
	// The native connection proves the test's real account. Set a different
	// owner only in the isolated receiver, leaving its transport ACL intact.
	c := client(serveWithOwner(t, lender, "S-1-0-0"))
	borrowed, err := c.Borrow(model, "foreign engine", []loan.Delivery{loan.DeliveryMapping}, nil, "")
	if err != nil || borrowed.Outcome != loan.BorrowOutcomeForbidden || borrowed.Loan != nil {
		t.Fatalf("foreign Borrow: %+v, %v", borrowed, err)
	}
	returned, err := c.Return("foreign-loan")
	if err != nil || returned.Outcome != loan.ReturnOutcomeForbidden {
		t.Fatalf("foreign Return: %+v, %v", returned, err)
	}
	listed, err := c.Loans("", 1)
	if err != nil || listed.Outcome != loan.LoansOutcomeForbidden || len(listed.Loans) != 0 || rights.calls.Load() != 0 {
		t.Fatalf("foreign Loans: %+v, %v, Rights calls %d", listed, err, rights.calls.Load())
	}
}
