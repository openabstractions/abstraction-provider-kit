//go:build windows

package residency

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
	"golang.org/x/sys/windows"
)

// backing is what a mapping part's handle names here: a sealed
// pagefile-backed section (INF-MS3).
const backing = loan.BackingSection

// leaseAccess is FILE_GENERIC_WRITE, what the borrower's copy of the lease
// pipe's write end may do; the engine only holds it and closes it.
const leaseAccess = 0x120116

// endedAccess is FILE_GENERIC_READ, what the borrower's copy of a loan's
// ended pipe may do: read its cause byte.
const endedAccess = 0x120089

// lenderPipe is os.Pipe with neither end inheritable: Go's pipe on Windows
// makes both ends inheritable, and a process this one starts must never
// hold the write end the lender alone may write.
func lenderPipe() (r, w *os.File, err error) {
	r, w, err = os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	for _, f := range []*os.File{r, w} {
		if err := windows.SetHandleInformation(windows.Handle(f.Fd()), windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			//unchecked: a pipe given up before any use
			r.Close()
			//unchecked: a pipe given up before any use
			w.Close()
			return nil, nil, err
		}
	}
	return r, w, nil
}

// borrower is the borrowing process, opened by the process id the
// transport bound to the call. The binding holds that process's handle for
// the call's lifetime, so the id cannot name a successor while it is open
// (abstraction-identity bind_windows.go); the creation time is checked as
// well.
type borrower struct{ h windows.Handle }

// openBorrower opens the bound peer for PROCESS_DUP_HANDLE.
func openBorrower(peer *identity.Peer) (*borrower, error) {
	p, err := peer.Process.AtLeast(identity.ProofPID)
	if err != nil {
		return nil, err
	}
	if p.Recycled || p.PID <= 0 {
		return nil, errors.New("residency: the caller's process id names no live process")
	}
	h, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(p.PID))
	if err != nil {
		return nil, fmt.Errorf("residency: open the borrowing process %d: %w", p.PID, err)
	}
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		//unchecked: closing this process's handle to a process it refuses; nothing else can be done with a failure
		windows.CloseHandle(h)
		return nil, fmt.Errorf("residency: the borrowing process %d: %w", p.PID, err)
	}
	if !p.StartTime.IsZero() && !time.Unix(0, creation.Nanoseconds()).Equal(p.StartTime) {
		//unchecked: closing this process's handle to a process it refuses; nothing else can be done with a failure
		windows.CloseHandle(h)
		return nil, fmt.Errorf("residency: process %d is another process than the caller", p.PID)
	}
	if status, err := windows.WaitForSingleObject(h, 0); err != nil || status != uint32(windows.WAIT_TIMEOUT) {
		//unchecked: closing this process's handle to a process it refuses; nothing else can be done with a failure
		windows.CloseHandle(h)
		return nil, fmt.Errorf("residency: the borrowing process %d has ended", p.PID)
	}
	return &borrower{h: h}, nil
}

func (b *borrower) Duplicate(src uintptr, access uint32) (uintptr, error) {
	if access == 0 {
		return 0, errors.New("residency: a duplicate names the access it carries")
	}
	var out windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(src), b.h, &out, access, false, 0); err != nil {
		return 0, err
	}
	return uintptr(out), nil
}

// DuplicateSame places a duplicate of src in the borrower with the access
// src carries, non-inheritable: a device export, read only by its DACL and
// its export access, with no access check to raise it (KIT-MR10).
func (b *borrower) DuplicateSame(src uintptr) (uintptr, error) {
	var out windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(src), b.h, &out, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return 0, err
	}
	return uintptr(out), nil
}

func (b *borrower) Revoke(value uintptr) {
	//unchecked: closing a duplicate in a borrower whose borrow failed; a borrower that exited closed it already
	windows.DuplicateHandle(b.h, windows.Handle(value), 0, nil, 0, false, windows.DUPLICATE_CLOSE_SOURCE)
}

func (b *borrower) Close() {
	//unchecked: closing this process's own handle to the borrower
	windows.CloseHandle(b.h)
}

// heldImage opens the file the borrowing process runs, bound to that
// process, for KIT-MR12's verification. The handle shares reading only:
// while it is open no one writes, renames or deletes the file, nor renames
// a folder above it.
//
// The binding has three steps:
//
//   - QueryFullProcessImageName names the image file object as it is named
//     now; it follows a rename of the running image. The file at that name
//     is opened.
//   - The name is read again and must be the opened handle's final path.
//     Two files never hold one name at once, and the held file's name
//     cannot change, so the held file is the image.
//   - The process's image name, the name it was started by
//     (ProcessImageFileName), is opened as well, and its volume serial
//     number and file id must equal the held file's. A borrower renamed
//     away and replaced while it runs fails here.
func (b *borrower) heldImage() (*os.File, error) {
	name, err := currentImageName(b.h)
	if err != nil {
		return nil, err
	}
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, fmt.Errorf("the borrowing process's image could not be held: %w", err)
	}
	f := os.NewFile(uintptr(h), name)
	held, err := finalPath(h)
	if err == nil {
		err = sameImage(b.h, held)
	}
	if err == nil {
		err = startedFrom(b.h, f)
	}
	if err != nil {
		//unchecked: closing the refused image's handle; nothing else can be done with a failure
		f.Close()
		return nil, err
	}
	return f, nil
}

// currentImageName is QueryFullProcessImageName's name of proc's image.
func currentImageName(proc windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(proc, 0, &buf[0], &n); err != nil {
		return "", fmt.Errorf("the borrowing process's image could not be named: %w", err)
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// finalPath is the normalized DOS path of an open handle without its
// \\?\ prefix.
func finalPath(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return "", fmt.Errorf("the held image could not be named: %w", err)
	}
	if n == 0 || n >= uint32(len(buf)) {
		return "", errors.New("the held image's name exceeds the buffer")
	}
	return strings.TrimPrefix(windows.UTF16ToString(buf[:n]), `\\?\`), nil
}

// sameImage requires proc's image to be named held now. A short-name
// spelling is expanded before the comparison.
func sameImage(proc windows.Handle, held string) error {
	now, err := currentImageName(proc)
	if err != nil {
		return err
	}
	if identity.SamePathName(now, held) {
		return nil
	}
	if p, err := windows.UTF16PtrFromString(now); err == nil {
		buf := make([]uint16, windows.MAX_LONG_PATH)
		if n, err := windows.GetLongPathName(p, &buf[0], uint32(len(buf))); err == nil && n > 0 && n < uint32(len(buf)) &&
			identity.SamePathName(strings.TrimPrefix(windows.UTF16ToString(buf[:n]), `\\?\`), held) {
			return nil
		}
	}
	return fmt.Errorf("the borrowing process's image is %s, not the held file %s", now, held)
}

// startedFrom requires the file at proc's image name, the name it was
// started by, to be held: the same volume serial number and file id.
func startedFrom(proc windows.Handle, held *os.File) error {
	buf := make([]byte, 2*windows.MAX_LONG_PATH+int(unsafe.Sizeof(windows.NTUnicodeString{})))
	var n uint32
	if err := windows.NtQueryInformationProcess(proc, windows.ProcessImageFileName, unsafe.Pointer(&buf[0]), uint32(len(buf)), &n); err != nil {
		return fmt.Errorf("the borrowing process's image name could not be read: %w", err)
	}
	started := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0])).String()
	if !strings.HasPrefix(started, `\Device\`) {
		return fmt.Errorf("the borrowing process's image name %q is not a device path", started)
	}
	p, err := windows.UTF16PtrFromString(`\\?\GLOBALROOT` + started)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return fmt.Errorf("the file at the borrowing process's image name %s could not be opened: %w", started, err)
	}
	named := os.NewFile(uintptr(h), started)
	defer named.Close()
	want, err := identity.FileKeyOf(held)
	if err != nil {
		return err
	}
	got, err := identity.FileKeyOf(named)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("the file at the borrowing process's image name %s is not the file it was started from", started)
	}
	return nil
}
