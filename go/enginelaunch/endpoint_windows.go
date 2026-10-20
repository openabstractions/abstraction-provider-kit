//go:build windows

package enginelaunch

import (
	"golang.org/x/sys/windows"
)

// listenInherited creates an AF_UNIX stream socket that no start inherits
// (WSA_FLAG_NO_HANDLE_INHERIT) and that blocking and overlapped engines alike
// can accept on (WSA_FLAG_OVERLAPPED, which Go's network poller needs),
// binds it at socket and listens, then marks it inheritable: a start
// inherits it only when its explicit handle list names it
// (PROC_THREAD_ATTRIBUTE_HANDLE_LIST, supervision FAC-P1), and every start
// this process makes passes such a list.
//
// The socket file stays open without delete sharing (FILE_SHARE_READ and
// FILE_SHARE_WRITE, opened as the reparse point it is) until Close, so it
// cannot be deleted or renamed and no other listener's file can be moved
// onto the path; dials still reach the listener.
func listenInherited(socket string) (uintptr, uintptr, error) {
	var data windows.WSAData
	if err := windows.WSAStartup(uint32(0x0202), &data); err != nil {
		return 0, 0, err
	}
	s, err := windows.WSASocket(windows.AF_UNIX, windows.SOCK_STREAM, 0, nil, 0, windows.WSA_FLAG_NO_HANDLE_INHERIT|windows.WSA_FLAG_OVERLAPPED)
	if err != nil {
		return 0, 0, err
	}
	fail := func(err error) (uintptr, uintptr, error) {
		//unchecked: the setup failure is the error returned
		windows.Closesocket(s)
		return 0, 0, err
	}
	if err := windows.Bind(s, &windows.SockaddrUnix{Name: socket}); err != nil {
		return fail(err)
	}
	if err := windows.Listen(s, windows.SOMAXCONN); err != nil {
		return fail(err)
	}
	name, err := windows.UTF16PtrFromString(socket)
	if err != nil {
		return fail(err)
	}
	pin, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fail(err)
	}
	if err := windows.SetHandleInformation(s, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		//unchecked: the setup failure is the error returned
		windows.CloseHandle(pin)
		return fail(err)
	}
	return uintptr(s), uintptr(pin), nil
}

func unpinSocket(pin uintptr) error { return windows.CloseHandle(windows.Handle(pin)) }

// launcherHandle duplicates a handle to this process with SYNCHRONIZE and
// PROCESS_QUERY_LIMITED_INFORMATION alone, inheritable: a start inherits it
// only when its explicit handle list names it (FAC-P1), as the listener.
func launcherHandle() (uintptr, error) {
	self := windows.CurrentProcess()
	var h windows.Handle
	if err := windows.DuplicateHandle(self, self, self, &h, windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, true, 0); err != nil {
		return 0, err
	}
	return uintptr(h), nil
}

func closeLauncher(h uintptr) error { return windows.CloseHandle(windows.Handle(h)) }

func closeListener(handle uintptr) error { return windows.Closesocket(windows.Handle(handle)) }
