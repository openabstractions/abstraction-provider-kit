//go:build windows

package box

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/recordfile"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"golang.org/x/sys/windows"
)

// The admission files beside the boxes under the root (KIT-B7). The runtime
// holds the lock alone for its whole life; the record names every box
// container whose processes its endpoints admit.
func admissionLock(root string) string   { return filepath.Join(root, "admission.lock") }
func admissionRecord(root string) string { return filepath.Join(root, "admission.json") }

type admissionFile struct {
	Format     int      `json:"format"`
	Containers []string `json:"containers"`
	// Full names the boxes the runtime could not admit because its endpoints
	// admit as many boxes as they can hold.
	Full []string `json:"full,omitempty"`
}

// Entry is one box recorded under the root: its subject and its
// AppContainer's SID, derived from the profile name its folder names.
type Entry struct {
	Subject, Profile, SID string
}

// Boxes lists every box recorded under root, Root\<app>\<workspace id>, by
// its folder's name alone: the SID is derived from the profile name, so a box
// is known from the moment its first session makes its folder. A name that
// is no box is skipped. Only the account's own processes write under root;
// a box is never given it (KIT-B1).
func Boxes(root string) ([]Entry, error) {
	apps, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, app := range apps {
		if !app.IsDir() || !identity.ValidBoxApp(app.Name()) {
			continue
		}
		workspaces, err := os.ReadDir(filepath.Join(root, app.Name()))
		if err != nil {
			return nil, err
		}
		for _, ws := range workspaces {
			profile, ok := identity.BoxProfile(app.Name(), ws.Name())
			if !ws.IsDir() || !ok {
				continue
			}
			sid, err := sandbox.ProfileSID(profile)
			if err != nil {
				return nil, err
			}
			out = append(out, Entry{Subject: identity.BoxSubjectPrefix + app.Name() + "/" + ws.Name(), Profile: profile, SID: sid})
		}
	}
	return out, nil
}

// AdmissionHold is the runtime's claim to admit the boxes under one root,
// from HoldAdmission to Close.
type AdmissionHold struct {
	root   string
	lock   windows.Handle
	change windows.Handle
	stop   windows.Handle
	mu     sync.Mutex
}

// WaitForRoot waits until root exists, the folder the first box's start makes
// (KIT-B1), and reports true; it reports false once ctx ends. The runtime makes nothing under its state before a box
// exists.
func WaitForRoot(ctx context.Context, root string) bool {
	root = filepath.Clean(root)
	exists := func() bool { _, err := os.Lstat(root); return err == nil }
	if exists() {
		return true
	}
	change, err := windows.FindFirstChangeNotification(filepath.Dir(root), false, windows.FILE_NOTIFY_CHANGE_DIR_NAME)
	for err != nil {
		// The parent itself does not exist yet: look again each half second.
		select {
		case <-ctx.Done():
			return false
		case <-time.After(500 * time.Millisecond):
		}
		if exists() {
			return true
		}
		change, err = windows.FindFirstChangeNotification(filepath.Dir(root), false, windows.FILE_NOTIFY_CHANGE_DIR_NAME)
	}
	defer windows.FindCloseChangeNotification(change)
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(stop)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			//unchecked: the event only wakes the wait below
			windows.SetEvent(stop)
		case <-done:
		}
	}()
	for !exists() {
		event, err := windows.WaitForMultipleObjects([]windows.Handle{stop, change}, false, windows.INFINITE)
		if err != nil || event != windows.WAIT_OBJECT_0+1 || windows.FindNextChangeNotification(change) != nil {
			return false
		}
	}
	return true
}

// HoldAdmission takes root's admission lock alone, which tells a box's start
// that a runtime admits boxes there, and watches root for a new box's folder.
// root exists (WaitForRoot).
func HoldAdmission(root string) (_ *AdmissionHold, err error) {
	name, err := windows.UTF16PtrFromString(admissionLock(root))
	if err != nil {
		return nil, err
	}
	h := &AdmissionHold{root: filepath.Clean(root)}
	defer func() {
		if err != nil {
			h.Close()
		}
	}()
	// A box's start probes the lock for a moment; the hold waits it out.
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		h.lock, err = windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err == nil || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || time.Now().After(deadline) {
			break
		}
	}
	if err != nil {
		h.lock = 0
		return nil, fmt.Errorf("box: the admission lock of %s: %w", root, err)
	}
	if h.change, err = windows.FindFirstChangeNotification(h.root, true, windows.FILE_NOTIFY_CHANGE_DIR_NAME); err != nil {
		h.change = 0
		return nil, err
	}
	if h.stop, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		h.stop = 0
		return nil, err
	}
	return h, nil
}

// Publish records containers as admitted and full as refused for the cap,
// for a box's start to read (WaitForAdmission). The record is replaced whole.
func (h *AdmissionHold) Publish(containers, full []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, err := json.Marshal(admissionFile{Format: 1, Containers: containers, Full: full})
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(h.root, "admission.*.part")
	if err != nil {
		return err
	}
	_, werr := temp.Write(raw)
	cerr := temp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		//unchecked: the write failure is the error returned
		os.Remove(temp.Name())
		return err
	}
	// A box's start reads the record with delete sharing, so the replace
	// never waits for it.
	if err := recordfile.Replace(context.Background(), temp.Name(), admissionRecord(h.root)); err != nil {
		//unchecked: the rename failure is the error returned
		os.Remove(temp.Name())
		return err
	}
	return nil
}

// Watch calls changed each time a folder appears or goes under the root, and
// once at its start, until Close. It returns when the hold closes.
func (h *AdmissionHold) Watch(changed func()) {
	changed()
	for {
		event, err := windows.WaitForMultipleObjects([]windows.Handle{h.stop, h.change}, false, windows.INFINITE)
		if err != nil || event != windows.WAIT_OBJECT_0+1 {
			return
		}
		changed()
		if windows.FindNextChangeNotification(h.change) != nil {
			return
		}
	}
}

// Close ends the hold: Watch returns, the lock is let go and the record
// removed, so no box's start waits for a runtime that is gone.
func (h *AdmissionHold) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stop != 0 {
		//unchecked: the event only wakes Watch; a failure leaves it waiting for the next change
		windows.SetEvent(h.stop)
	}
	if h.lock != 0 {
		//unchecked: a record left without its lock is never read (WaitForAdmission)
		os.Remove(admissionRecord(h.root))
		windows.CloseHandle(h.lock)
		h.lock = 0
	}
}

// Release closes the watch handles once Watch has returned.
func (h *AdmissionHold) Release() {
	if h == nil {
		return
	}
	h.Close()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.change != 0 {
		windows.FindCloseChangeNotification(h.change)
		h.change = 0
	}
	if h.stop != 0 {
		windows.CloseHandle(h.stop)
		h.stop = 0
	}
}

// readAdmission reads the admission record with delete sharing, so the
// runtime's Publish can replace it while this read holds it.
func readAdmission(root string) ([]byte, error) {
	f, err := recordfile.Open(admissionRecord(root))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// WaitForAdmission waits up to wait for the runtime holding root's admission
// to record sid. It reports false with no error at once when no runtime
// holds it: the runtime admits every box under root when it starts.
func WaitForAdmission(root, sid string, wait time.Duration) (bool, error) {
	name, err := windows.UTF16PtrFromString(admissionLock(root))
	if err != nil {
		return false, err
	}
	deadline := time.Now().Add(wait)
	// A runtime notices a new root a moment after the first box's start made
	// it, and only then makes the lock: a lock not there yet gets that moment.
	missingUntil := time.Now().Add(time.Second)
	for {
		h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err == nil {
			// Nobody holds the lock: no runtime admits boxes under root now.
			windows.CloseHandle(h)
			return false, nil
		}
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			if time.Now().After(missingUntil) {
				return false, nil
			}
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return false, err
		}
		if raw, err := readAdmission(root); err == nil {
			var f admissionFile
			if json.Unmarshal(raw, &f) == nil && f.Format == 1 {
				if slices.Contains(f.Containers, sid) {
					return true, nil
				}
				if slices.Contains(f.Full, sid) {
					return false, ErrTooManyBoxes
				}
			}
		}
		if time.Now().After(deadline) {
			return false, fmt.Errorf("box: the runtime did not admit %s within %v", sid, wait)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
