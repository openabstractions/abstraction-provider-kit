package providerhost

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// PrepareStateFolder admits and makes a provider's local state folder.
func PrepareStateFolder(request string, resolve func(string) (string, error), report func(error)) (string, error) {
	dir, err := ResolveStateFolder(request, resolve, report)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// ResolveStateFolder admits a provider's local state folder without creating it.
// resolve resolves the caller's spelling or, for an empty spelling, the
// provider's existing default. Serving callers pass report to allow that
// default when the requested folder is off-machine. Other commands return
// the refusal so an explicit operation cannot silently target another folder.
func ResolveStateFolder(request string, resolve func(string) (string, error), report func(error)) (string, error) {
	dir, err := resolveLocalStateFolder(request, resolve)
	// Only a refused folder falls back to the default; a folder whose volume
	// did not answer returns its error.
	if request != "" && report != nil && errors.Is(err, identity.ErrNotLocalPath) && !errors.Is(err, identity.ErrLocalityUnknown) {
		report(fmt.Errorf("%q: provider state must be on this machine's own disk", request))
		return resolveLocalStateFolder("", resolve)
	}
	return dir, err
}

func resolveLocalStateFolder(path string, resolve func(string) (string, error)) (string, error) {
	dir, err := resolve(path)
	if err != nil {
		return "", err
	}
	if err := cas.LocalPath(dir); err != nil {
		return "", err
	}
	// CAS's pending-path walk checks the existing physical ancestors before
	// making a missing folder. Create and use that physical spelling.
	pending, err := fileid.Pending(context.Background(), fileid.Self, dir)
	if err != nil {
		return "", err
	}
	return pending.Path(), nil
}
