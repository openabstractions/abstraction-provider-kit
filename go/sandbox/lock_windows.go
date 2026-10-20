//go:build windows

package sandbox

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/windows"
)

// errLockHeld is a lock another handle holds: at once for a lock taken
// without a wait, at the wait's end for one taken with it.
var errLockHeld = errors.New("sandbox: the lock is held")

// lockFile opens path and takes a LockFileEx byte-range lock on its first
// byte, exclusive or shared (KIT-S8). Every OA opener shares the file, so
// the lock alone keeps holders apart. An exclusive locker also opens the
// file for writing, so an earlier OA's opener that holds it shared for
// reading, or alone, reads as held. create opens the file always. With wait nil, a held lock reads errLockHeld at once; with wait,
// the lock is an overlapped request that CancelIoEx ends when wait ends,
// and that end reads errLockHeld joined with wait's error. The lock lasts
// until the returned handle closes.
func lockFile(path string, exclusive, create bool, wait context.Context) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	disposition := uint32(windows.OPEN_EXISTING)
	if create {
		disposition = windows.OPEN_ALWAYS
	}
	access := uint32(windows.GENERIC_READ)
	if exclusive {
		access |= windows.GENERIC_WRITE
	}
	h, err := windows.CreateFile(p, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, disposition,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OVERLAPPED, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return 0, errLockHeld
	}
	if err != nil {
		return 0, err
	}
	if err := takeLock(h, exclusive, wait); err != nil {
		//unchecked: closing the handle this call opened; the lock error is the one reported
		windows.CloseHandle(h)
		return 0, err
	}
	return h, nil
}

// takeLock locks the first byte of h, which was opened for overlapped I/O.
func takeLock(h windows.Handle, exclusive bool, wait context.Context) error {
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(event)
	flags := uint32(0)
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	if wait == nil {
		flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	ol := &windows.Overlapped{HEvent: event}
	err = windows.LockFileEx(h, flags, 0, 1, 0, ol)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, windows.ERROR_LOCK_VIOLATION):
		return errLockHeld
	case !errors.Is(err, windows.ERROR_IO_PENDING) || wait == nil:
		return err
	}
	// The request waits for the holder. The wait's end cancels it; the
	// cancel has run before ol is let go.
	cancelled := make(chan struct{})
	stop := context.AfterFunc(wait, func() {
		//unchecked: a request already granted has nothing to cancel
		windows.CancelIoEx(h, ol)
		close(cancelled)
	})
	var n uint32
	err = windows.GetOverlappedResult(h, ol, &n, true)
	if !stop() {
		<-cancelled
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, windows.ERROR_OPERATION_ABORTED):
		return errors.Join(errLockHeld, wait.Err())
	}
	return err
}

// editDeadlineOf is the deadline a live change's access list edits wait for
// their edit locks until: ctx's, when it comes before editLockWait from now.
func editDeadlineOf(ctx context.Context) time.Time {
	deadline := time.Now().Add(editLockWait)
	if at, ok := ctx.Deadline(); ok && at.Before(deadline) {
		return at
	}
	return deadline
}
