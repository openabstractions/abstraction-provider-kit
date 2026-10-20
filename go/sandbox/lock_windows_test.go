//go:build windows

package sandbox

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// KIT-S8: the sandbox's locks are waitable. A shared lock waits for an
// exclusive holder and is granted once the holder lets go; a lock taken
// without a wait reads held at once; a wait whose context ends reads held
// with the context's error and holds nothing.
func TestSandboxLocksAreWaitable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json.lock")
	holder, err := lockFile(path, true, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockFile(path, false, false, nil); !errors.Is(err, errLockHeld) {
		t.Fatalf("a lock taken without a wait read %v", err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := lockFile(path, false, false, ended); !errors.Is(err, errLockHeld) || !errors.Is(err, context.Canceled) {
		t.Fatalf("a wait whose context ended read %v", err)
	}
	granted := make(chan error, 1)
	waiting := make(chan struct{})
	go func() {
		close(waiting)
		h, err := lockFile(path, false, false, t.Context())
		if err == nil {
			windows.CloseHandle(h)
		}
		granted <- err
	}()
	<-waiting
	select {
	case err := <-granted:
		t.Fatalf("a shared lock was granted while an exclusive one was held: %v", err)
	default:
	}
	windows.CloseHandle(holder)
	if err := <-granted; err != nil {
		t.Fatalf("the waiter was not granted the lock its holder let go: %v", err)
	}
}
