//go:build windows

package sandbox

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// editLockWait bounds the waits of one call for other OA processes' edits:
// a grant's ancestors, or a removal's, share one deadline. An edit holds a
// lock for one read, one write and one read-back; the wait matches the 10
// seconds box gives a live grant or revoke to start.
const editLockWait = 10 * time.Second

// editLockFloor is how long a wait that starts at or after its call's
// deadline still lasts: the time another process's single read, write and
// read-back of one list takes, many times over. A grant of a large folder
// outlasts the deadline on its own, and its next lock is then most likely
// held for that one edit.
const editLockFloor = time.Second

// errEditLockTimeout is a wait for an edit lock that ended: nothing was
// written. It is ErrBusy.
var errEditLockTimeout = fmt.Errorf("%w: another process held the access list until the wait ended; nothing was written", ErrBusy)

// The edit locks live in one private namespace per account. Its boundary
// holds the account's SID and the medium integrity label: Windows lets a
// process create or open it only when its token holds that SID at medium
// integrity or above, so another account, a low-integrity process and an
// app container (low integrity, and named by no entry) can neither create
// it first nor open it. Its own descriptor and every lock's descriptor
// grant the account and SYSTEM alone, labelled medium with no read, write
// or execute up, so an elevated OA process and an unelevated one share them.
// The locks serialize the account's own processes: another account that
// controls one of these folders edits it under its own namespace, and a
// medium process of the account, which may rewrite the list itself, may
// also hold a lock until each wait ends.
const (
	editName    = "OpenAbstractions.SandboxAccessListEdits"
	mediumLabel = "S-1-16-8192"
)

// editScope separates a test process's namespace from the account's; the
// product leaves it empty.
var editScope string

func editAlias() string { return editName + editScope }

var (
	kernel32                             = windows.NewLazySystemDLL("kernel32.dll")
	procCreateBoundaryDescriptorW        = kernel32.NewProc("CreateBoundaryDescriptorW")
	procDeleteBoundaryDescriptor         = kernel32.NewProc("DeleteBoundaryDescriptor")
	procAddSIDToBoundaryDescriptor       = kernel32.NewProc("AddSIDToBoundaryDescriptor")
	procAddIntegrityLabelToBoundaryDescr = kernel32.NewProc("AddIntegrityLabelToBoundaryDescriptor")
	procCreatePrivateNamespaceW          = kernel32.NewProc("CreatePrivateNamespaceW")
	procOpenPrivateNamespaceW            = kernel32.NewProc("OpenPrivateNamespaceW")
)

// editNamespace is this process's handle on the namespace, opened once and
// kept for the process's life, so the alias names one namespace for every
// lock this process takes.
var editNamespace struct {
	sync.Mutex
	handle uintptr
	sa     *windows.SecurityAttributes
}

// editAttributes is the descriptor of the namespace and of each lock.
func editAttributes() (*windows.SecurityAttributes, string, error) {
	token, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, "", err
	}
	user := token.User.Sid.String()
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + user + ")(A;;GA;;;SY)S:(ML;;NWNRNX;;;ME)")
	if err != nil {
		return nil, "", err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	return sa, user, nil
}

// openEditNamespace creates the account's namespace, or opens it when
// another OA process holds it.
func openEditNamespace() (*windows.SecurityAttributes, error) {
	editNamespace.Lock()
	defer editNamespace.Unlock()
	if editNamespace.handle != 0 {
		return editNamespace.sa, nil
	}
	sa, user, err := editAttributes()
	if err != nil {
		return nil, err
	}
	userSID, err := windows.StringToSid(user)
	if err != nil {
		return nil, err
	}
	label, err := windows.StringToSid(mediumLabel)
	if err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(editAlias())
	if err != nil {
		return nil, err
	}
	alias, err := windows.UTF16PtrFromString(editAlias())
	if err != nil {
		return nil, err
	}
	boundary, _, err := procCreateBoundaryDescriptorW.Call(uintptr(unsafe.Pointer(name)), 0)
	if boundary == 0 {
		return nil, fmt.Errorf("sandbox: the edit lock boundary: %w", err)
	}
	// The Add calls may move the descriptor and update boundary.
	//unchecked: DeleteBoundaryDescriptor returns nothing
	defer func() { procDeleteBoundaryDescriptor.Call(boundary) }()
	if ok, _, err := procAddSIDToBoundaryDescriptor.Call(uintptr(unsafe.Pointer(&boundary)), uintptr(unsafe.Pointer(userSID))); ok == 0 {
		return nil, fmt.Errorf("sandbox: the edit lock boundary: %w", err)
	}
	if ok, _, err := procAddIntegrityLabelToBoundaryDescr.Call(uintptr(unsafe.Pointer(&boundary)), uintptr(unsafe.Pointer(label))); ok == 0 {
		return nil, fmt.Errorf("sandbox: the edit lock boundary: %w", err)
	}
	// The last other holder may close the namespace between a create that
	// finds it and the open: a few rounds settle that.
	for range 8 {
		h, _, err := procCreatePrivateNamespaceW.Call(uintptr(unsafe.Pointer(sa)), boundary, uintptr(unsafe.Pointer(alias)))
		if h == 0 && errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			h, _, err = procOpenPrivateNamespaceW.Call(boundary, uintptr(unsafe.Pointer(alias)))
			if h == 0 && (errors.Is(err, windows.ERROR_PATH_NOT_FOUND) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND)) {
				continue
			}
		}
		if h == 0 {
			return nil, fmt.Errorf("sandbox: the edit lock namespace: %w", err)
		}
		editNamespace.handle, editNamespace.sa = h, sa
		return sa, nil
	}
	return nil, errors.New("sandbox: the edit lock namespace kept closing while it was opened")
}

// lockEdit takes the lock on one access list, named by the object's file
// identity, which every OA process of this account shares (KIT-S7). It
// waits for another holder until deadline, or editLockFloor after the wait
// starts when that is later (errEditLockTimeout); a holder
// that exited while holding it hands it on, which is safe because every
// edit re-reads the list under the lock. The lock belongs to the calling
// thread until release.
func lockEdit(key string, deadline time.Time) (release func(), err error) {
	sa, err := openEditNamespace()
	if err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(editAlias() + `\` + key)
	if err != nil {
		return nil, err
	}
	// A Windows mutex belongs to a thread.
	runtime.LockOSThread()
	h, err := windows.CreateMutex(sa, false, name)
	if h == 0 {
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("sandbox: the edit lock: %w", err)
	}
	wait := max(time.Until(deadline), editLockFloor)
	event, err := windows.WaitForSingleObject(h, uint32(wait.Milliseconds()))
	if err == nil && (event == windows.WAIT_OBJECT_0 || event == windows.WAIT_ABANDONED) {
		return func() {
			//unchecked: this thread owns the mutex it waited for; release fails only for a mutex the thread does not own
			windows.ReleaseMutex(h)
			//unchecked: closing a handle this process opened; nothing to undo on failure
			windows.CloseHandle(h)
			runtime.UnlockOSThread()
		}, nil
	}
	//unchecked: closing a handle this process opened; nothing to undo on failure
	windows.CloseHandle(h)
	runtime.UnlockOSThread()
	if err == nil && event == uint32(windows.WAIT_TIMEOUT) {
		return nil, errEditLockTimeout
	}
	return nil, fmt.Errorf("sandbox: the edit lock: %w (wait %#x)", err, event)
}
