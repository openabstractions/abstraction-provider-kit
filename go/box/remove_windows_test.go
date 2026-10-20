//go:build windows

package box

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"golang.org/x/sys/windows"
)

// loseChild is the program inside the box for TestRemoveFolderWhileRunning:
// it reads OA_BOX_TARGET until the file opens, saying "opened", then until
// an open fails, saying "lost".
func loseChild() {
	target := os.Getenv("OA_BOX_TARGET")
	for _, want := range []bool{true, false} {
		deadline := time.Now().Add(60 * time.Second)
		for {
			_, err := os.ReadFile(target)
			if (err == nil) == want {
				break
			}
			if time.Now().After(deadline) {
				fmt.Println("timeout")
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		if want {
			fmt.Println("opened")
		} else {
			fmt.Println("lost")
		}
	}
}

// TestRemoveFolderWhileRunning: a folder the person gave a running box and
// then removes is taken back live (KIT-B6, KIT-S8): the boxed program's next
// open of it fails with no restart, its access list equals the snapshot
// taken before the box first reached it, the box's record no longer holds
// it, and the box's next session does not grant it (ruling O4). The
// workspace itself is refused: removing it is removing the box.
func TestRemoveFolderWhileRunning(t *testing.T) {
	f := newFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(f.bin, "boxed-app.exe")
	copyFile(t, self, program)
	before, err := sddlOf(f.other)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: program})
	if err != nil {
		t.Fatal(err)
	}
	dropProfile(t, s.Box().Profile)
	closed := false
	t.Cleanup(func() {
		if !closed {
			s.Close()
		}
	})
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	env := append(Environment(os.Environ(), s.Home()), "OA_BOX_CHILD=lose", "OA_BOX_TARGET="+filepath.Join(f.other, "note.txt"))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	p, err := s.Start(ctx, program, nil, env, "", nil, outW, outW, false)
	outW.Close()
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(outR)
	next := func() string {
		if !lines.Scan() {
			return "(no line)"
		}
		return strings.TrimSpace(lines.Text())
	}
	if err := GrantFolder(f.root, "box-test", f.workspace, f.other, sandbox.ReadExecute, nil); err != nil {
		p.Stop()
		t.Fatal(err)
	}
	if line := next(); line != "opened" {
		p.Stop()
		t.Fatalf("after the live grant the boxed child said %q", line)
	}
	if err := RemoveFolder(t.Context(), f.root, "box-test", f.workspace, f.workspace); err == nil {
		p.Stop()
		t.Fatal("the workspace was removed as a folder")
	}
	if err := RemoveFolder(t.Context(), f.root, "box-test", f.workspace, f.other); err != nil {
		p.Stop()
		t.Fatal(err)
	}
	if line := next(); line != "lost" {
		p.Stop()
		t.Fatalf("after the live removal the boxed child said %q", line)
	}
	if code, err := p.Wait(); err != nil || code != 0 {
		t.Fatalf("child exit %d %v", code, err)
	}
	if after, err := sddlOf(f.other); err != nil || after != before {
		t.Fatalf("the removed folder's access list differs from its snapshot (%v):\n%s\n%s", err, before, after)
	}
	if holders, err := sandbox.Holders(f.other, s.SID()); err != nil || len(holders) != 0 {
		t.Fatalf("%s still names the running box: %v %v", f.other, holders, err)
	}
	if rec, why := readRecord(s.Box()); why != "" || len(rec.Grants) != 0 {
		t.Fatalf("the record still keeps %+v (%s)", rec.Grants, why)
	}
	if err := RemoveFolder(t.Context(), f.root, "box-test", f.workspace, f.other); err == nil {
		t.Fatal("a folder removed once was removed again")
	}
	if _, err := s.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true
	again, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: program})
	if err != nil {
		t.Fatal(err)
	}
	if holders, err := sandbox.Holders(f.other, again.SID()); err != nil || len(holders) != 0 {
		again.Close()
		t.Fatalf("the next session granted the removed folder: %v %v", holders, err)
	}
	if _, err := again.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestRemoveBox: a running box is not removed (ErrRunning). A stopped one
// is: the access lists a stopped session left are restored, its profile and
// home are deleted, and its folder under the root is gone, which drops it
// from Boxes and so from the runtime's admission (KIT-B7).
func TestRemoveBox(t *testing.T) {
	f := newFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(f.bin, "boxed-app.exe")
	copyFile(t, self, program)
	before, err := sddlOf(f.workspace)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: program})
	if err != nil {
		t.Fatal(err)
	}
	b, sid, home := s.Box(), s.SID(), s.Home()
	t.Cleanup(func() {
		if sandbox.ProfileExists(sid) {
			if err := sandbox.DeleteProfile(b.Profile); err != nil {
				t.Error(err)
			}
		}
	})
	if err := Remove(f.root, "box-test", f.workspace); !errors.Is(err, ErrRunning) {
		s.Close()
		t.Fatalf("a running box was removed: %v", err)
	}
	// The session stops without Close, as a crash stops it: its grants stay
	// for the removal to restore.
	s.launch.Close()
	closeHandle(s.lock)
	if err := Remove(f.root, "box-test", f.workspace); err != nil {
		t.Fatal(err)
	}
	if after, err := sddlOf(f.workspace); err != nil || after != before {
		t.Fatalf("the workspace access list was not restored (%v):\n%s\n%s", err, before, after)
	}
	if sandbox.ProfileExists(sid) {
		t.Fatal("the box's profile is still there")
	}
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the box's home %s is still there: %v", home, err)
	}
	if _, err := os.Stat(b.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the box's folder %s is still there: %v", b.Dir, err)
	}
	if listed, err := Boxes(f.root); err != nil || len(listed) != 0 {
		t.Fatalf("the removed box is still listed: %+v %v", listed, err)
	}
	if err := Remove(f.root, "box-test", f.workspace); err == nil {
		t.Fatal("a removed box was removed again")
	}
}

// holdLiveLock takes the sandbox's .live lock beside manifest, as another
// live change holds it, until the returned release.
func holdLiveLock(t *testing.T, manifest string) (release func()) {
	t.Helper()
	p, err := windows.UTF16PtrFromString(manifest + ".live")
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		windows.CloseHandle(h)
		t.Fatal(err)
	}
	return func() { windows.CloseHandle(h) }
}

// TestRemoveFolderStopsTheBoxAtTheCallersDeadline: with the sandbox's lock
// held past the caller's deadline, RemoveFolder returns by that deadline
// (KIT-B3, KIT-S8): the folder has left the box's record, the session's job
// has ended, the error names the folder and says the box was stopped, and
// the stopped session starts nothing more.
func TestRemoveFolderStopsTheBoxAtTheCallersDeadline(t *testing.T) {
	err := removeFolderAtDeadline(t, RemoveFolder, true)
	if !strings.Contains(err.Error(), "the box was stopped") {
		t.Fatalf("RemoveFolder at the deadline: %v", err)
	}
}

func TestRemoveFolderDistinguishesStopFromHandleCleanup(t *testing.T) {
	closeFault := errors.New("fixture handle close diagnostic")
	stopFault := errors.New("fixture job termination failure")
	waitFault := errors.New("fixture process wait failure")
	for _, tc := range []struct {
		name    string
		closeAt int
		stopErr error
		waitErr error
		timeout bool
	}{
		{name: "query-close", closeAt: 1},
		{name: "launcher-close", closeAt: 2},
		{name: "member-close", closeAt: 3},
		{name: "stop-and-close", closeAt: 1, stopErr: stopFault},
		{name: "wait-error", waitErr: waitFault},
		{name: "wait-timeout", timeout: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stopped, waited bool
			var closes, stops int
			ops := nativeSessionStopOps()
			closeHandle, stopJob, waitForProcess := ops.closeHandle, ops.stopJob, ops.waitForProcess
			ops.closeHandle = func(handle windows.Handle) error {
				if err := closeHandle(handle); err != nil {
					return err
				}
				closes++
				if closes == tc.closeAt {
					if tc.closeAt == 2 && !stopped || tc.closeAt == 3 && !waited {
						t.Error("the tested close diagnostic arrived before its preceding operation")
					}
					return closeFault
				}
				return nil
			}
			ops.stopJob = func(launcher windows.Handle, query uintptr) error {
				stops++
				if tc.stopErr != nil {
					return tc.stopErr
				}
				err := stopJob(launcher, query)
				stopped = err == nil
				return err
			}
			ops.waitForProcess = func(handle windows.Handle, ms uint32) (uint32, error) {
				if !stopped || ms > uint32(stopForceTime.Milliseconds()) {
					t.Errorf("unexpected wait before job stop or beyond the force time: stopped=%t, ms=%d", stopped, ms)
				}
				waited = true
				if tc.waitErr != nil {
					return windows.WAIT_FAILED, tc.waitErr
				}
				if tc.timeout {
					return uint32(windows.WAIT_TIMEOUT), nil
				}
				return waitForProcess(handle, ms)
			}
			err := removeFolderAtDeadline(t, func(ctx context.Context, root, app, workspace, folder string) error {
				return removeFolder(ctx, root, app, workspace, folder, ops)
			}, false)
			if stops != 1 || stopped != (tc.stopErr == nil) || waited != (tc.stopErr == nil) {
				t.Errorf("unexpected stop or wait: attempts=%d, stopped=%t, waited=%t, err=%v", stops, stopped, waited, err)
			}
			if !errors.Is(err, context.DeadlineExceeded) || tc.closeAt != 0 && !errors.Is(err, closeFault) ||
				tc.stopErr != nil && !errors.Is(err, tc.stopErr) || tc.waitErr != nil && !errors.Is(err, tc.waitErr) {
				t.Errorf("lost deadline, stop, wait or cleanup cause: %v", err)
			}
			wantStopped := tc.stopErr == nil && tc.waitErr == nil && !tc.timeout
			if strings.Contains(err.Error(), "the box was stopped") != wantStopped ||
				strings.Contains(err.Error(), "could not be stopped") == wantStopped {
				t.Errorf("stop outcome does not agree with the confirmed wait: %v", err)
			}
			if tc.timeout && !strings.Contains(err.Error(), "did not end within its force time") {
				t.Errorf("lost the process wait timeout: %v", err)
			}
		})
	}
}

func removeFolderAtDeadline(t *testing.T, remove func(context.Context, string, string, string, string) error, confirmExit bool) error {
	t.Helper()
	f := newFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(f.bin, "boxed-app.exe")
	copyFile(t, self, program)
	s, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: program})
	if err != nil {
		t.Fatal(err)
	}
	dropProfile(t, s.Box().Profile)
	defer s.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	env := append(Environment(os.Environ(), s.Home()), "OA_BOX_CHILD=lose", "OA_BOX_TARGET="+filepath.Join(f.other, "note.txt"))
	p, err := s.Start(t.Context(), program, nil, env, "", nil, outW, outW, false)
	outW.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	lines := bufio.NewScanner(outR)
	if err := GrantFolder(f.root, "box-test", f.workspace, f.other, sandbox.ReadExecute, nil); err != nil {
		t.Fatal(err)
	}
	if !lines.Scan() || strings.TrimSpace(lines.Text()) != "opened" {
		t.Fatalf("after the live grant the boxed child said %q", lines.Text())
	}
	release := holdLiveLock(t, manifestPath(s.Box()))
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second) // product wait: RemoveFolder waits on the held lock until this deadline, then stops the box.
	defer cancel()
	err = remove(ctx, f.root, "box-test", f.workspace, f.other)
	deadline, _ := ctx.Deadline()
	if late := time.Since(deadline); late > stopForceTime {
		t.Fatalf("RemoveFolder returned %v after its caller's deadline", late)
	}
	if err == nil || !strings.Contains(err.Error(), f.other) {
		t.Fatalf("RemoveFolder at the deadline: %v", err)
	}
	if rec, why := readRecord(s.Box()); why != "" || len(rec.Grants) != 0 {
		t.Fatalf("the record still keeps %+v (%s)", rec.Grants, why)
	}
	if confirmExit && stillRunning(p.PID()) {
		t.Fatal("the box's program was still running when RemoveFolder returned")
	}
	if _, err := s.Start(t.Context(), program, nil, env, "", nil, nil, nil, false); err == nil {
		t.Fatal("the stopped session started another program")
	}
	return err
}

// stillRunning reports whether the process pid is still running; one already
// gone reads as ended.
func stillRunning(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	event, err := windows.WaitForSingleObject(h, 0)
	return err == nil && event == uint32(windows.WAIT_TIMEOUT)
}
