//go:build windows

package box

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"golang.org/x/sys/windows"
)

// dialChild is a program inside a container: it connects to OA_BOX_PIPE
// once, so the test reads its identity, and exits.
func dialChild() {
	c, err := listen.Dial(os.Getenv("OA_BOX_PIPE"))
	if err != nil {
		fmt.Println("pipe: " + err.Error())
		return
	}
	defer c.Close()
	_, _ = c.Write([]byte("hello\n"))
	_, _ = bufio.NewReader(c).ReadString('\n')
	fmt.Println("connected")
}

var (
	userenvTest       = windows.NewLazySystemDLL("userenv.dll")
	createProfileTest = userenvTest.NewProc("CreateAppContainerProfile")
	deleteProfileTest = userenvTest.NewProc("DeleteAppContainerProfile")
	deriveSidTest     = userenvTest.NewProc("DeriveAppContainerSidFromAppContainerName")
)

// foreignContainer creates an AppContainer profile whose name is no OA box's
// for this test alone and deletes it when the test ends.
func foreignContainer(t *testing.T) *windows.SID {
	t.Helper()
	name := fmt.Sprintf("example.lowintegrity.%d", os.Getpid())
	n, _ := windows.UTF16PtrFromString(name)
	var sid *windows.SID
	hr, _, _ := createProfileTest.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(n)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if uint32(hr) == 0x800700B7 { // a crashed earlier run of this process id left it
		hr, _, _ = deriveSidTest.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(&sid)))
	}
	if hr != 0 {
		t.Fatalf("the test profile: HRESULT 0x%08X", uint32(hr))
	}
	copied, err := sid.Copy()
	if err != nil {
		t.Fatal(err)
	}
	windows.FreeSid(sid)
	t.Cleanup(func() {
		if hr, _, _ := deleteProfileTest.Call(uintptr(unsafe.Pointer(n))); hr != 0 {
			t.Errorf("delete the test profile: HRESULT 0x%08X", uint32(hr))
		}
	})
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

// boundOnce waits for the one peer peers sends, failing with the child's
// output when none comes.
func boundOnce(t *testing.T, peers <-chan *identity.Peer, output func() string) *identity.Peer {
	t.Helper()
	select {
	case peer := <-peers:
		if peer == nil {
			t.Fatalf("the contained child's connection was not bound: %s", output())
		}
		return peer
	case <-time.After(30 * time.Second):
		t.Fatalf("the contained child never connected: %s", output())
	}
	return nil
}

// requireUserOnly requires p to be proven to its user only: SubjectOf
// refuses its program with ErrLowIntegrity and a user-only need still names
// the account.
func requireUserOnly(t *testing.T, what string, p *identity.Peer) {
	t.Helper()
	u, err := p.User.AtLeast(identity.ProofKernel)
	if err != nil || !u.Container.In() || u.Integrity == "medium" {
		t.Fatalf("%s: user %+v %v", what, u, err)
	}
	if s, err := identity.SubjectOf(p, listen.Program); !errors.Is(err, identity.ErrLowIntegrity) || s != (identity.Subject{}) {
		t.Fatalf("%s: SubjectOf the program: %+v %v (notes %v)", what, s, err, p.Notes)
	}
	if _, proof := p.Path.Get(); proof > identity.ProofPID {
		t.Fatalf("%s: the path kept %s proof", what, proof)
	}
	if p.Code.Known() || p.Package.Known() {
		t.Fatalf("%s: kept code %v or package %v", what, p.Code, p.Package)
	}
	if s, err := identity.SubjectOf(p, identity.Need{User: identity.ProofKernel}); err != nil || s.Account != u.SID || s.Program != "" {
		t.Fatalf("%s: a user-only need: %+v %v", what, s, err)
	}
}

// Architect ruling 40 addendum (2026-11-24), point 2, on real AppContainers:
// a process in an AppContainer whose name is no OA box's is proven to its
// user only and refused low_integrity, even where this process admitted its
// container; so is a process of an OA box this process holds no record of.
// The same box, recorded as the runtime records every box under its root,
// keeps its box subject.
func TestLowIntegrityKeepsOnlyARecordedBoxsIdentity(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	run := func(pipe string, start func(env []string, out *os.File) (*supervision.Process, error)) func() string {
		t.Helper()
		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		p, err := start([]string{"OA_BOX_CHILD=dial", "OA_BOX_PIPE=" + pipe}, outW)
		outW.Close()
		if err != nil {
			outR.Close()
			t.Fatal(err)
		}
		output := make(chan string, 1)
		go func() {
			raw, _ := io.ReadAll(outR)
			outR.Close()
			output <- string(raw)
		}()
		t.Cleanup(func() {
			if _, err := p.Wait(); err != nil {
				t.Error(err)
			}
		})
		var said string
		return func() string {
			if said == "" {
				select {
				case said = <-output:
				case <-time.After(10 * time.Second):
					said = "(no output)"
				}
			}
			return said
		}
	}
	inBox := func(env []string, out *os.File) (*supervision.Process, error) {
		return s.Start(ctx, program, nil, append(Environment(os.Environ(), s.Home()), env...), "", nil, out, out, false)
	}

	// The box with no record in this process: proven to its user only.
	pipe := fmt.Sprintf(`\\.\pipe\oa-box-lowint-unrecorded-%d`, os.Getpid())
	peers := acceptUnrecorded(t, pipe, s.SID())
	output := run(pipe, inBox)
	unrecorded := boundOnce(t, peers, output)
	if u, _ := unrecorded.User.Get(); u.Container.Box != s.Box().App+"/"+s.Box().WorkspaceID {
		t.Fatalf("the unrecorded box's container %+v", u.Container)
	}
	requireUserOnly(t, "an OA box this process has not recorded", unrecorded)

	// The recorded box keeps its box subject.
	pipe = fmt.Sprintf(`\\.\pipe\oa-box-lowint-recorded-%d`, os.Getpid())
	peers = acceptPeer(t, pipe, s.SID())
	output = run(pipe, inBox)
	checkBoxedPeer(t, s, boundOnce(t, peers, output), program)

	// An AppContainer of another name, admitted to the pipe and to server
	// queries alike, is no box: proven to its user only.
	sid := foreignContainer(t)
	other := filepath.Join(t.TempDir(), "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(other, "contained-app.exe")
	copyFile(t, self, image)
	grantReadTo(t, other, sid)
	pipe = fmt.Sprintf(`\\.\pipe\oa-box-lowint-foreign-%d`, os.Getpid())
	peers = acceptPeer(t, pipe, sid.String())
	output = run(pipe, func(env []string, out *os.File) (*supervision.Process, error) {
		return supervision.Start(ctx, supervision.Options{Executable: image, Dir: other, Env: append(os.Environ(), env...),
			Stdout: out, Stderr: out, Container: sid.String(), ForceTimeout: 5 * time.Second})
	})
	foreign := boundOnce(t, peers, output)
	if u, _ := foreign.User.Get(); u.Container.ID != sid.String() || u.Container.Box != "" {
		t.Fatalf("the foreign container %+v", u.Container)
	}
	requireUserOnly(t, "an AppContainer that is no OA box", foreign)
}
