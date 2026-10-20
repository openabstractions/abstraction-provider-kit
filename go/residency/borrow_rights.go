package residency

import (
	"context"
	"errors"
	"io/fs"
	"syscall"

	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	storage "github.com/openabstractions/abstraction-storage/go"
)

type borrowPeerKey struct{}

type boundBorrower struct {
	peer    *identity.Peer
	recheck func() error
	effect  bool
}

type borrowRightsError struct {
	decision rights.DecisionOutcome
}

func (e *borrowRightsError) Error() string { return "residency: Rights refused the Borrow" }

// RequireBorrowRights composes the installed borrower allowlist and image
// check with the Rights decision for the borrower proved by the loan listener.
func RequireBorrowRights(engine Authorizer, rightsClient *rightsclient.Client) Authorizer {
	return func(ctx context.Context, program, action, resource string) error {
		if engine == nil || action != storage.BorrowAction {
			return errors.New("residency: the borrowing program is unavailable")
		}
		if err := engine(ctx, program, action, resource); err != nil {
			return err
		}
		if rightsClient == nil {
			return &borrowRightsError{rights.DecisionOutcomeUnavailable}
		}
		caller, ok := ctx.Value(borrowPeerKey{}).(boundBorrower)
		if !ok || caller.recheck() != nil {
			return errors.New("residency: the borrowing process is no longer bound")
		}
		subject, err := enforce.SubjectFromPeer(caller.peer)
		if err != nil || !identity.SameSubjectProgram(subject.Program, program) {
			return errors.New("residency: the borrowing program could not be proved")
		}
		decision, err := rightsClient.DecideForContext(ctx, subject, action, resource)
		// A live service can return unavailable while it recovers. No dial
		// failure starts a second connection, and the final effect check is
		// always one fresh unary decision.
		if !caller.effect && err == nil && decision.Outcome == rights.DecisionOutcomeUnavailable {
			decision, err = rightsClient.DecideForOnReadyConnectionContext(ctx, subject, action, resource)
		}
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
			borrowerImageOf(ctx).log("residency: Rights listener absent")
		}
		if err != nil || ctx.Err() != nil {
			if err != nil {
				borrowerImageOf(ctx).log("residency: the Rights decision failed: %v", err)
			}
			return &borrowRightsError{rights.DecisionOutcomeUnavailable}
		}
		if decision.Outcome != rights.DecisionOutcomePermitted {
			return &borrowRightsError{decision.Outcome}
		}
		return caller.recheck()
	}
}
