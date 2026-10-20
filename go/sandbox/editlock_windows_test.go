//go:build windows

package sandbox

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// lockFor takes key's edit lock, waiting up to wait.
func lockFor(key string, wait time.Duration) (func(), error) {
	return lockEdit(key, time.Now().Add(wait))
}

// squatEditLock is the child of TestALowIntegrityProcessCannotHoldAnEditLock:
// it tries to take the lock the parent names, in the namespace scope the
// parent names, and prints "taken", "denied: ..." for an access refusal, or
// "error: ...".
func squatEditLock() {
	editScope = os.Getenv("OA_EDIT_LOCK_SCOPE")
	release, err := lockFor(os.Getenv("OA_EDIT_LOCK_KEY"), time.Second)
	switch {
	case err == nil:
		release()
		fmt.Println("taken")
	case errors.Is(err, windows.ERROR_ACCESS_DENIED):
		fmt.Printf("denied: %v\n", err)
	default:
		fmt.Printf("error: %v\n", err)
	}
}

// TestALowIntegrityProcessCannotHoldAnEditLock: a process of this account
// lowered to low integrity, as a browser renderer runs and as every app
// container runs, is denied the account's edit locks, both when it comes
// first and would create their namespace and when an OA process holds the
// namespace already (KIT-S7). A medium process of the account takes the
// same lock.
func TestALowIntegrityProcessCannotHoldAnEditLock(t *testing.T) {
	var cur windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_ADJUST_DEFAULT|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &cur); err != nil {
		t.Fatal(err)
	}
	defer cur.Close()
	var low windows.Token
	if err := windows.DuplicateTokenEx(cur, 0, nil, windows.SecurityImpersonation, windows.TokenPrimary, &low); err != nil {
		t.Fatal(err)
	}
	defer low.Close()
	sid, err := windows.StringToSid("S-1-16-4096")
	if err != nil {
		t.Fatal(err)
	}
	label := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: sid, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(low, windows.TokenIntegrityLevel,
		(*byte)(unsafe.Pointer(&label)), uint32(unsafe.Sizeof(label))+windows.GetLengthSid(sid)); err != nil {
		t.Fatal(err)
	}
	key := "squat-" + strconv.Itoa(os.Getpid())
	child := func(t *testing.T, scope string, token windows.Token) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), "OA_SANDBOX_CHILD=edit-lock-squat", "OA_EDIT_LOCK_KEY="+key, "OA_EDIT_LOCK_SCOPE="+scope)
		if token != 0 {
			cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token)}
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("the child: %q, %v", out, err)
		}
		return string(out)
	}
	t.Run("child first", func(t *testing.T) {
		// A namespace scope no process has opened: the low child would
		// create it.
		scope := fmt.Sprintf("-squat-%d-%d", os.Getpid(), time.Now().UnixNano())
		if out := child(t, scope, low); !strings.HasPrefix(out, "denied: ") {
			t.Fatalf("a low-integrity process creating the edit lock namespace: %q", out)
		}
		if out := child(t, scope, 0); out != "taken\n" {
			t.Fatalf("a medium process in the same scope: %q", out)
		}
	})
	t.Run("parent first", func(t *testing.T) {
		// This process holds the account's namespace open.
		release, err := lockFor(key, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		release()
		if out := child(t, "", low); !strings.HasPrefix(out, "denied: ") {
			t.Fatalf("a low-integrity process opening the edit lock namespace: %q", out)
		}
		start := time.Now()
		release, err = lockFor(key, 2*time.Second)
		if err != nil {
			t.Fatalf("the lock after the low-integrity process: %v", err)
		}
		release()
		if waited := time.Since(start); waited > time.Second {
			t.Fatalf("the lock took %s", waited)
		}
	})
}

// TestAnEditLockWaitsForItsHolderAndEnds: a second holder of one access
// list's lock waits for the first and is refused when its wait ends first;
// the lock of another access list is free meanwhile (KIT-S7).
func TestAnEditLockWaitsForItsHolderAndEnds(t *testing.T) {
	key := "wait-" + strconv.Itoa(os.Getpid())
	release, err := lockFor(key, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	other, err := lockFor(key+"-other", time.Second)
	if err != nil {
		t.Fatalf("another access list's lock: %v", err)
	}
	other()
	done := make(chan error, 1)
	go func() {
		second, err := lockFor(key, 100*time.Millisecond)
		if err == nil {
			second()
		}
		done <- err
	}()
	if err := <-done; !errors.Is(err, errEditLockTimeout) || !errors.Is(err, ErrBusy) {
		t.Fatalf("a second holder while the first holds: %v", err)
	}
	go func() {
		second, err := lockFor(key, 5*time.Second)
		if err == nil {
			second()
		}
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	release()
	if err := <-done; err != nil {
		t.Fatalf("a second holder after the first released: %v", err)
	}
}

// TestAnEditLockOfAnExitedHolderPassesOn: a holder that exits while holding
// an access list's lock hands it to the edit waiting for it; that edit
// re-reads the list under the lock (KIT-S7).
func TestAnEditLockOfAnExitedHolderPassesOn(t *testing.T) {
	key := "exited-" + strconv.Itoa(os.Getpid())
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "OA_SANDBOX_CHILD=edit-lock-exit", "OA_EDIT_LOCK_KEY="+key)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "taken\n" {
		stdin.Close()
		t.Fatalf("the holder: %q, %v", line, err)
	}
	done := make(chan error, 1)
	go func() {
		release, err := lockFor(key, 10*time.Second)
		if err == nil {
			release()
		}
		done <- err
	}()
	time.Sleep(200 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("the lock was taken while its holder lived: %v", err)
	default:
	}
	stdin.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the lock its holder left: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the lock its holder left was not passed on")
	}
}
