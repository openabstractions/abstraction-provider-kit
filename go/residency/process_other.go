//go:build !windows

package residency

import (
	"errors"
	"os"

	identity "github.com/openabstractions/abstraction-identity"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
)

// backing is a sealed memfd (INF-MS6). modelfiles builds no memfd yet, and
// every fill answers errors.ErrUnsupported, so a borrow reads unavailable.
const backing = loan.BackingMemfd

// leaseAccess is unused outside Windows: a descriptor carries no access mask.
const leaseAccess = 0

// endedAccess is unused outside Windows, like leaseAccess.
const endedAccess = 0

// lenderPipe is os.Pipe, whose descriptors Go opens close-on-exec.
func lenderPipe() (r, w *os.File, err error) { return os.Pipe() }

// borrower places descriptors in the borrowing process. Linux has no
// primitive that pushes a descriptor into another process; the identity
// transport would carry it with SCM_RIGHTS, which it does not yet do.
type borrower struct{}

func openBorrower(*identity.Peer) (*borrower, error) { return nil, errors.ErrUnsupported }

func (*borrower) Duplicate(uintptr, uint32) (uintptr, error) { return 0, errors.ErrUnsupported }
func (*borrower) DuplicateSame(uintptr) (uintptr, error)     { return 0, errors.ErrUnsupported }
func (*borrower) Revoke(uintptr)                             {}
func (*borrower) Close()                                     {}

// heldImage is Windows' alone: a borrow reads unavailable here first.
func (*borrower) heldImage() (*os.File, error) { return nil, errors.ErrUnsupported }
