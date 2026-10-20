//go:build windows

package pythonreceiver

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-provider-kit/go/enginelaunch"
	"github.com/openabstractions/abstraction-provider-kit/go/engineproc"
	"golang.org/x/sys/windows"
)

// launcherHandle is a handle to this process with exactly the access the
// launcher hands an engine, inheritable through a handle list alone.
func launcherHandle(t *testing.T) windows.Handle {
	t.Helper()
	self := windows.CurrentProcess()
	var h windows.Handle
	if err := windows.DuplicateHandle(self, self, self, &h, windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, true, 0); err != nil {
		t.Fatal(err)
	}
	return h
}

func launcherVariable(h windows.Handle) string {
	return enginelaunch.LauncherVariable + "=" + enginelaunch.LauncherPrefix + strconv.FormatUint(uint64(h), 10)
}

var (
	userenv            = windows.NewLazySystemDLL("userenv.dll")
	createProfile      = userenv.NewProc("CreateAppContainerProfile")
	deriveProfile      = userenv.NewProc("DeriveAppContainerSidFromAppContainerName")
	deleteProfile      = userenv.NewProc("DeleteAppContainerProfile")
	errProfileExisting = uint32(0x800700B7)
)

// testContainer is an AppContainer profile of this test run, deleted when
// the test ends.
func testContainer(t *testing.T, kind string) *windows.SID {
	t.Helper()
	name := fmt.Sprintf("example.receiverlauncher.%s.%d", kind, os.Getpid())
	n, _ := windows.UTF16PtrFromString(name)
	var sid *windows.SID
	hr, _, _ := createProfile.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(n)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if uint32(hr) == errProfileExisting {
		hr, _, _ = deriveProfile.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(&sid)))
	}
	if hr != 0 {
		t.Fatalf("the test profile: HRESULT 0x%08X", uint32(hr))
	}
	copied, err := sid.Copy()
	if err != nil {
		t.Fatal(err)
	}
	windows.FreeSid(sid)
	t.Cleanup(func() { deleteProfile.Call(uintptr(unsafe.Pointer(n))) })
	return copied
}

// grantReadTo lets sid read and run what folder holds.
func grantReadTo(t *testing.T, folder string, sid *windows.SID) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE, AccessMode: windows.GRANT_ACCESS,
		Inheritance: windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(sid)},
	}}, old)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

// A refused receiver exits without serving. Keep a 30-second bound for
// Windows process startup and Python or the native runtime to report refusal.
const receiverStartupRefusalBudget = 30 * time.Second

// startRefused starts the Python probe on program with an inherited endpoint, the listener
// alone in its handle list, the environment env and the extra handles,
// and answers its standard error once it exits, failing if it serves.
func startRefused(t *testing.T, program, probe string, env []string, extra ...windows.Handle) string {
	t.Helper()
	root, err := os.MkdirTemp("", "oa-rr-")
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
	handles := []syscall.Handle{syscall.Handle(endpoint.Inherit()[0])}
	for _, h := range extra {
		handles = append(handles, syscall.Handle(h))
	}
	cmd := exec.Command(program, "-I", "-B", probe, endpoint.Argument())
	cmd.Env = append([]string{"SystemRoot=" + os.Getenv("SystemRoot")}, env...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: handles}
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	endpoint.Handed()
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("the engine started and ended cleanly: %s", stderr.String())
		}
	case <-time.After(receiverStartupRefusalBudget):
		cmd.Process.Kill()
		<-done
		t.Fatalf("the engine served: %s", stderr.String())
	}
	return stderr.String()
}

// copyTree copies the regular files under from into to, leaving out the
// folders skip names.
func copyTree(t *testing.T, from, to string, skip ...string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		for _, s := range skip {
			if strings.EqualFold(rel, s) {
				return filepath.SkipDir
			}
		}
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// privateInput names input supplied by a sibling repository in the private
// workspace. A standalone provider-kit checkout may lack that repository.
func privateInput(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(parts...)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			t.Skipf("%s is private-workspace input this repository does not publish; the private gate runs this check", filepath.ToSlash(path))
		}
		t.Fatal(err)
	}
	return path
}

// Ruling 2026-11-28, amendment "the contained engine's launcher": the Python
// receiver names its launcher by the handle ABSTRACTION_LAUNCHER names. In
// an AppContainer, started through enginelaunch and engineproc on a copy of
// the interpreter the container may read, it serves its launcher; an absent
// variable and a handle naming another process each refuse the start. A
// handle naming a process younger than the engine needs the parent's id
// reused; test_receiver.py holds that refusal.
func TestReceiverNamesItsLauncherByTheInheritedHandle(t *testing.T) {
	identityPython := privateInput(t, "..", "..", "..", "..", "abstraction-identity", "py", "abstraction")
	program := python(t)
	sid := testContainer(t, "py")
	folder, err := os.MkdirTemp("", "oa-rp-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(folder)
	// The interpreter and its standard library, without site-packages and
	// the test suite, and the receiver's package where the probe finds it.
	home := filepath.Dir(program)
	copyTree(t, home, filepath.Join(folder, "python"), `Lib\site-packages`, `Lib\test`, "Scripts", "Doc", "tcl", "include", "libs", "Tools")
	copyTree(t, identityPython, filepath.Join(folder, "flat", "abstraction-identity", "py", "abstraction"))
	probeDir := filepath.Join(folder, "flat", "abstraction-provider-kit", "go", "examples", "pythonreceiver", "testdata")
	copyTree(t, filepath.Join("testdata"), probeDir)
	grantReadTo(t, folder, sid)
	interpreter, probe := filepath.Join(folder, "python", filepath.Base(program)), filepath.Join(probeDir, "probe.py")
	dir, err := enginelaunch.NewSocketDirAdmitting(filepath.Join(folder, "s"), sid.String())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Remove()
	endpoint, err := enginelaunch.NewInheritedEndpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer endpoint.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr lockedBuilder
	p, err := engineproc.Start(engineproc.Spec{Program: interpreter, Args: []string{"-I", "-B", probe, endpoint.Argument()},
		Env:     append([]string{"SystemRoot=" + os.Getenv("SystemRoot"), "LOCALAPPDATA=" + os.Getenv("LOCALAPPDATA")}, endpoint.Environment()...),
		Inherit: endpoint.Inherit(), Stdout: outW, Output: &stderr, Container: sid.String(), DenyNetwork: true,
		Engine: "probe.py", Model: "launcher", Provider: "kit-test"})
	outW.Close()
	if handedErr := endpoint.Handed(); handedErr != nil {
		t.Fatal(handedErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Stop(engineproc.StopWithin) })
	line, err := bufio.NewReader(outR).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != fmt.Sprintf("launcher %d", os.Getpid()) {
		t.Fatalf("the contained receiver named %q (%v); stderr %s", line, err, stderr.String())
	}
	client := enginelaunch.EndpointClient(dir.Socket, p.Contains(), 10*time.Second, 0)
	if reply, err := client.ExchangeFrame([]byte("ping")); err != nil || string(reply) != "echo:ping" {
		t.Fatalf("the contained receiver answered %q, %v; %s", reply, err, stderr.String())
	}

	if got := startRefused(t, program, script(t, "probe.py"), nil); !strings.Contains(got, "no launcher handle is named") {
		t.Fatalf("an absent variable: %s", got)
	}
	other, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, true, uint32(os.Getppid()))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(other)
	if got := startRefused(t, program, script(t, "probe.py"), []string{launcherVariable(other)}, other); !strings.Contains(got, "names another process") {
		t.Fatalf("a handle naming another process: %s", got)
	}
}
