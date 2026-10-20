package engineproc

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"github.com/openabstractions/abstraction-provider-kit/go/enginelaunch"
	"golang.org/x/sys/windows"
)

// processHandleEntry is PROCESS_HANDLE_TABLE_ENTRY_INFO.
type processHandleEntry struct {
	HandleValue      windows.Handle
	HandleCount      uintptr
	PointerCount     uintptr
	GrantedAccess    uint32
	ObjectTypeIndex  uint32
	HandleAttributes uint32
	Reserved         uint32
}

// ownHandles is this process's handle table (ProcessHandleInformation).
func ownHandles() ([]processHandleEntry, error) {
	size := uint32(1 << 16)
	for {
		buf := make([]byte, size)
		var need uint32
		err := windows.NtQueryInformationProcess(windows.CurrentProcess(), windows.ProcessHandleInformation,
			unsafe.Pointer(&buf[0]), size, &need)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH || err == windows.STATUS_BUFFER_TOO_SMALL {
			size = need + 4096
			continue
		}
		if err != nil {
			return nil, err
		}
		count := *(*uintptr)(unsafe.Pointer(&buf[0]))
		first := unsafe.Pointer(&buf[2*unsafe.Sizeof(uintptr(0))])
		return append([]processHandleEntry(nil), unsafe.Slice((*processHandleEntry)(first), count)...), nil
	}
}

// launcherChild reports, as one line, what the engine side sees of its
// launcher handle: the value the variable names, the process handles it
// holds, their access and the process the handle names.
func launcherChild() {
	value := os.Getenv(enginelaunch.LauncherVariable)
	n, err := strconv.ParseUint(strings.TrimPrefix(value, enginelaunch.LauncherPrefix), 10, 64)
	if err != nil || !strings.HasPrefix(value, enginelaunch.LauncherPrefix) {
		fmt.Printf("no launcher variable: %q\n", value)
		os.Exit(0)
	}
	named := windows.Handle(n)
	pid, err := windows.GetProcessId(named)
	if err != nil {
		fmt.Printf("the named handle is no process: %v\n", err)
		os.Exit(0)
	}
	entries, err := ownHandles()
	if err != nil {
		fmt.Printf("handle table: %v\n", err)
		os.Exit(0)
	}
	var kind uint32
	for _, e := range entries {
		if e.HandleValue == named {
			kind = e.ObjectTypeIndex
		}
	}
	var processes []string
	for _, e := range entries {
		if e.ObjectTypeIndex == kind {
			processes = append(processes, fmt.Sprintf("%d:%#x", e.HandleValue, e.GrantedAccess))
		}
	}
	fmt.Printf("launcher=%d parent=%d named=%d processes=%s\n", pid, os.Getppid(), n, strings.Join(processes, ","))
	os.Exit(0)
}

// TestLauncherHandleHelper is the engine the launcher-handle test starts.
func TestLauncherHandleHelper(t *testing.T) {
	if os.Getenv("OA_KIT_LAUNCHER_CHILD") == "1" {
		launcherChild()
	}
}

// Ruling 2026-11-28, amendment "the contained engine's launcher" (KIT-PK4):
// a launch with an inherited endpoint hands the engine one handle to the
// launcher's own process, with SYNCHRONIZE and
// PROCESS_QUERY_LIMITED_INFORMATION alone, named by ABSTRACTION_LAUNCHER
// in oa-launcher:<H>'s form; it is the only process handle the engine
// holds, and the launcher's copy is closed once the start returns.
func TestLauncherHandleIsTheOnlyProcessHandleHanded(t *testing.T) {
	root, err := os.MkdirTemp("", "oa-lh-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	dir, err := enginelaunch.NewSocketDir(filepath.Join(root, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Remove()
	endpoint, err := enginelaunch.NewInheritedEndpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer endpoint.Close()
	inherit := endpoint.Inherit()
	env := endpoint.Environment()
	if len(inherit) != 2 || len(env) != 1 || !strings.HasPrefix(env[0], enginelaunch.LauncherVariable+"="+enginelaunch.LauncherPrefix) {
		t.Fatalf("inherit %v, environment %q", inherit, env)
	}
	launcher := windows.Handle(inherit[1])
	var output syncBuffer
	p, err := Start(Spec{Program: program(t), Args: []string{"-test.run=^TestLauncherHandleHelper$"},
		Env: childEnv("", append([]string{"OA_KIT_LAUNCHER_CHILD=1"}, env...)...), Inherit: inherit, Output: &output})
	if handedErr := endpoint.Handed(); handedErr != nil {
		t.Fatal(handedErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Stop(StopWithin) })
	// The launcher's copy is closed: this process holds no handle to itself
	// with the handed access any more.
	entries, err := ownHandles()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.HandleValue == launcher && e.GrantedAccess == windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION {
			if pid, err := windows.GetProcessId(e.HandleValue); err == nil && int(pid) == os.Getpid() {
				t.Fatal("the launcher kept its copy of the handed launcher handle")
			}
		}
	}
	<-p.Exited()
	line := strings.TrimSpace(output.String())
	want := fmt.Sprintf("launcher=%d parent=%d named=%d processes=%d:%#x", os.Getpid(), os.Getpid(), inherit[1], inherit[1],
		windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION)
	if !strings.Contains(line, want) {
		t.Fatalf("the engine saw %q, want %q", line, want)
	}
}
