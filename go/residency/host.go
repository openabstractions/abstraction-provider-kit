package residency

import (
	"context"
	"errors"
	"os/user"
	"path/filepath"
	"sync"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	storage "github.com/openabstractions/abstraction-storage/go"
	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
)

// MaxFrameBytes bounds one request or reply frame: the profile's 1 MiB
// (idl/LANGUAGE.md DEF-A12). A page of 64 loans of 16 parts each fits in it;
// loans of 128 parts (STO-N7) fit 14 to a reply at their largest encoding.
const MaxFrameBytes = 1 << 20

// LoanCallBudget bounds a call whose frame carries no timeout_ms
// (abstraction-ipc IPC-A1) and caps one that does. A first borrow waits for
// the model's fill, which reads every byte once.
const LoanCallBudget = 10 * time.Minute

// EngineProviders is the Authorizer that grants storage.BorrowAction to the named
// programs alone: the engine providers the installation registered
// (architect rulings 2026-11-23, A7). Each is a clean absolute executable
// path. A shared interpreter (python.exe, node.exe and the rest) is
// refused: it runs any script, and every script would borrow. It decides
// nothing else.
//
// Before granting, it checks the borrowing image's signature (KIT-MR12;
// architect ruling 2026-11-24, R2): the Host carries the borrowing process
// to it, and the image that process runs must carry the publisher of this
// process's own image, signed as the matching program's file name. A
// refusal reads not_permitted with the detail "borrower signature". When
// this process's own image carries no signature (a developer build), a
// program is admitted by path, and the Lender's Logf receives one record
// per program per EngineProviders naming the path rule.
func EngineProviders(programs ...string) (Authorizer, error) {
	allowed := make([]string, 0, len(programs))
	for _, p := range programs {
		if !identity.ValidSubjectProgram(p) || !filepath.IsAbs(p) {
			return nil, errors.New("residency: an engine provider is a clean absolute executable path")
		}
		if identity.ScriptHostProgram(p, identity.Code{}) {
			return nil, errors.New("residency: an engine provider is its own program; a shared interpreter runs any script")
		}
		allowed = append(allowed, identity.CanonicalProgramPath(p))
	}
	rule := &signatureRule{own: readOwnSigner()}
	return func(ctx context.Context, program, action, _ string) error {
		if action != storage.BorrowAction {
			return errors.New("residency: no such action")
		}
		for _, p := range allowed {
			if identity.SameSubjectProgram(p, program) {
				return rule.admit(ctx, p)
			}
		}
		return errors.New("residency: the program is no registered engine provider")
	}, nil
}

// Host serves one Lender as abstraction.storage/loan@1 on the shared
// identity-bound native transport: a named pipe restricted to this account
// on Windows, a socket in a per-account directory elsewhere. Every call
// rechecks the bound peer: an identity the transport could not obtain is the
// error code caller_unavailable, one below the Program proof is
// identity_required, and a peer of another account reads forbidden.
type Host struct {
	lender   *Lender
	listener listen.Listener
	owner    string
	ctx      context.Context
	cancel   context.CancelFunc
	once     sync.Once
	workers  sync.WaitGroup
	slots    listen.CallAdmission

	lifecycle sync.Mutex
	serving   bool
	// OnError, assigned before Serve, hears failed calls.
	OnError func(error)
	// Ready, assigned before Serve, is loan@1's readiness as
	// abstraction.facade/endpoint@2 Describe reports it; nil reads ready.
	Ready func() (bool, string)
}

// describedProgram is the display name Describe gives; it is no authority.
const describedProgram = "residencyd"

// Listen binds endpoint for lender. The endpoint is explicit; Listen refuses
// one another listener holds.
func Listen(endpoint string, lender *Lender) (*Host, error) {
	if lender == nil {
		return nil, errors.New("residency: lender required")
	}
	owner, err := user.Current()
	if err != nil {
		return nil, err
	}
	if owner.Uid == "" {
		return nil, errors.New("residency: service principal unavailable")
	}
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Host{lender: lender, listener: listen.Sessions(l, listen.SessionOptions{MaxSessions: 16, Capabilities: listen.CapabilityTimeout}), owner: owner.Uid,
		ctx: ctx, cancel: cancel, slots: listen.NewCallAdmission(16)}, nil
}

// Close stops accepting and ends calls in progress.
func (h *Host) Close() error {
	var err error
	h.once.Do(func() { h.cancel(); err = h.listener.Close() })
	return err
}

// Serve answers calls until ctx ends or Close.
func (h *Host) Serve(ctx context.Context) error {
	h.lifecycle.Lock()
	if h.serving {
		h.lifecycle.Unlock()
		return errors.New("residency: host already served")
	}
	h.serving = true
	h.lifecycle.Unlock()
	//unchecked: Close is idempotent (sync.Once); this async cancellation callback has no caller to report the error to
	stop := context.AfterFunc(ctx, func() { h.Close() })
	defer stop()
	defer h.workers.Wait()
	defer h.Close()
	for {
		conn, err := h.listener.Accept()
		if err != nil {
			if ctx.Err() != nil || h.ctx.Err() != nil {
				return nil
			}
			return err
		}
		release, admitted := h.slots.Take(conn)
		if !admitted {
			continue
		}
		h.workers.Add(1)
		go func() {
			defer h.workers.Done()
			defer release()
			defer conn.Close()
			callCtx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			call, err := listen.ReceiveFramed(callCtx, conn, listen.Program, MaxFrameBytes)
			if call != nil {
				defer call.Close()
			}
			if err == nil {
				// One endpoint answers loan@1 and endpoint@2 Describe, which
				// the runtime's supervisor probes (KIT-MR15; FAC-R8).
				// The handler runs until the caller's timeout_ms or its close,
				// and a caller past either reads no reply.
				ctx, done := loan.CallContext(call.WaitContext(), call.Frame)
				r := &receiver{host: h, call: call, ctx: ctx}
				dispatcher := loan.BorrowingDispatcher{Handler: r}
				lendDispatcher := lend2.LendingDispatcher{Handler: lendReceiver{r}}
				var reply []byte
				reply, err = loan.ServeEndpointContext(listen.CallContext(call), call.Frame, describedProgram, "", &dispatcher, &lendDispatcher)
				if err == nil {
					if err = ctx.Err(); err == nil {
						err = call.Reply(reply)
					}
				}
				done()
			}
			if err != nil && h.OnError != nil && h.ctx.Err() == nil {
				h.OnError(err)
			}
		}()
	}
}

type receiver struct {
	host *Host
	call *listen.FramedCall
	ctx  context.Context
}

// Ready is loan@1's readiness for Describe.
func (r *receiver) Ready() (bool, string) {
	if r.host.Ready == nil {
		return true, ""
	}
	return r.host.Ready()
}

// admit answers the caller's program for this account's peer, forbidden for
// another account, and a ServiceError when no identity is established.
func (r *receiver) admit() (peer *identity.Peer, program string, forbidden bool, err error) {
	peer, err = r.call.Peer()
	if err != nil || r.call.Recheck() != nil {
		return nil, "", false, &loan.ServiceError{Code: loan.ServiceErrorCodeCallerUnavailable}
	}
	_, verdict := identity.AdmitOwner(peer, identity.Need{User: listen.Program.User}, r.host.owner)
	switch verdict {
	case identity.OwnerAdmitted:
	case identity.OwnerOtherAccount:
		return nil, "", true, nil
	case identity.OwnerIdentityRequired, identity.OwnerUnavailable:
		return nil, "", false, &loan.ServiceError{Code: loan.ServiceErrorCodeIdentityRequired}
	default:
		return nil, "", false, &loan.ServiceError{Code: loan.ServiceErrorCodeCallerUnavailable}
	}
	program, err = identity.SubjectProgram(peer, listen.Program.Path)
	if err != nil {
		return nil, "", false, &loan.ServiceError{Code: loan.ServiceErrorCodeIdentityRequired}
	}
	return peer, program, false, nil
}

func (r *receiver) Borrow(model, launch string, accepts []loan.Delivery, devices []loan.DeviceHandle, resourceLease string) (loan.BorrowResult, error) {
	peer, program, forbidden, err := r.admit()
	if err != nil || forbidden {
		return refuse(loan.BorrowOutcomeForbidden, "another account's program"), err
	}
	c := Caller{Program: program}
	b, err := openBorrower(peer)
	if err == nil {
		defer b.Close()
		c.Process = b
	} else if r.host.OnError != nil {
		r.host.OnError(err)
	}
	// The borrowing process goes to EngineProviders' signature check
	// (KIT-MR12), which runs before its rights decision.
	ctx, image := withBorrowerImage(r.ctx, b, r.host.lender.opts.Logf)
	ctx = context.WithValue(ctx, borrowPeerKey{}, boundBorrower{peer: peer, recheck: r.call.Recheck})
	result := r.host.lender.Borrow(ctx, c, model, launch, accepts, devices, resourceLease)
	if image.refused.Load() && result.Outcome == loan.BorrowOutcomeNotPermitted {
		result.Detail = borrowerSignatureDetail
		result.Refusal = &rights.RefusalDetail{Source: rights.RefusalSourceIdentity, Decision: rights.RefusalDecisionDenied, Ask: rights.RefusalAskNone, Action: storage.BorrowAction}
	}
	return result, nil
}

func (r *receiver) Return(id string) (loan.ReturnResult, error) {
	_, program, forbidden, err := r.admit()
	if err != nil || forbidden {
		return loan.ReturnResult{Outcome: loan.ReturnOutcomeForbidden, Detail: "another account's program"}, err
	}
	return r.host.lender.Return(Caller{Program: program}, id), nil
}

func (r *receiver) Loans(continuation string, limit int64) (loan.LoanPage, error) {
	_, program, forbidden, err := r.admit()
	if err != nil || forbidden {
		return loan.LoanPage{Outcome: loan.LoansOutcomeForbidden, Loans: []loan.Loan{}}, err
	}
	return r.host.lender.Loans(Caller{Program: program}, continuation, limit), nil
}

// lendReceiver answers lend@2 on the same endpoint and ledger as loan@1.
type lendReceiver struct{ *receiver }

func (r lendReceiver) Lend(store, object, program string, accepts []lend2.Delivery, devices []lend2.DeviceHandle, resourceLease string) (lend2.LendResult, error) {
	return r.lend(store, object, program, accepts, devices, resourceLease, false)
}

// LendWithGiveUpAfter is Lend with the give_up_after argument: true marks
// the loan as wanting no holding after it.
func (r lendReceiver) LendWithGiveUpAfter(store, object, program string, accepts []lend2.Delivery, devices []lend2.DeviceHandle, resourceLease string, giveUpAfter *bool) (lend2.LendResult, error) {
	return r.lend(store, object, program, accepts, devices, resourceLease, giveUpAfter != nil && *giveUpAfter)
}

// DescribeMetadata tells Describe the lend@2 arguments this lender takes
// beyond the first version's: give_up_after.
func (r lendReceiver) DescribeMetadata() ([]string, map[string]string) {
	return nil, map[string]string{"Lend.give_up_after": "true"}
}

func (r lendReceiver) lend(store, object, program string, accepts []lend2.Delivery, devices []lend2.DeviceHandle, resourceLease string, giveUpAfter bool) (lend2.LendResult, error) {
	peer, caller, forbidden, err := r.admit()
	if err != nil || forbidden {
		return lendRefuse(lend2.LendOutcomeForbidden, "another account's program"), lendServiceError(err)
	}
	c := Caller{Program: caller}
	b, err := openBorrower(peer)
	if err == nil {
		defer b.Close()
		c.Process = b
	} else if r.host.OnError != nil {
		r.host.OnError(err)
	}
	ctx, image := withBorrowerImage(r.ctx, b, r.host.lender.opts.Logf)
	ctx = context.WithValue(ctx, borrowPeerKey{}, boundBorrower{peer: peer, recheck: r.call.Recheck})
	result := r.host.lender.LendWith(ctx, c, store, object, program, accepts, devices, resourceLease, giveUpAfter)
	if image.refused.Load() && result.Outcome == lend2.LendOutcomeNotPermitted {
		result.Detail = borrowerSignatureDetail
		result.Refusal = &rights.RefusalDetail{Source: rights.RefusalSourceIdentity, Decision: rights.RefusalDecisionDenied, Ask: rights.RefusalAskNone, Action: storage.BorrowAction}
	}
	return result, nil
}

func (r lendReceiver) Return(id string) (lend2.ReturnResult, error) {
	_, program, forbidden, err := r.admit()
	if err != nil || forbidden {
		return lend2.ReturnResult{Outcome: lend2.ReturnOutcomeForbidden, Detail: "another account's program"}, lendServiceError(err)
	}
	return r.host.lender.ReturnLoan(Caller{Program: program}, id), nil
}

func (r lendReceiver) Loans(continuation string, limit int64) (lend2.LoanPage, error) {
	_, program, forbidden, err := r.admit()
	if err != nil || forbidden {
		return lend2.LoanPage{Outcome: lend2.LoansOutcomeForbidden, Loans: []lend2.Loan{}}, lendServiceError(err)
	}
	return r.host.lender.LoansV2(Caller{Program: program}, continuation, limit), nil
}

// lendServiceError spells admit's loan@1 service error in lend@2's words.
func lendServiceError(err error) error {
	var e *loan.ServiceError
	if errors.As(err, &e) {
		return &lend2.ServiceError{Code: lend2.ServiceErrorCode(e.Code)}
	}
	return err
}
