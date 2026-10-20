//go:build windows

package box

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"golang.org/x/sys/windows"
)

func systemCmd() string { return filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe") }

// makeJunction makes link a junction to target as the person, outside every
// box.
func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command(systemCmd(), "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %s: %v %s", link, err, out)
	}
}

// runBoxed runs one cmd.exe script inside the session's box, in its
// workspace, and returns what it printed.
func runBoxed(t *testing.T, s *Session, script string) string {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	p, err := s.Start(ctx, systemCmd(), []string{"/d", "/c", script}, Environment(os.Environ(), s.Home()), "", nil, outW, outW, false)
	outW.Close()
	if err != nil {
		outR.Close()
		t.Fatal(err)
	}
	var out bytes.Buffer
	done := make(chan struct{})
	go func() { out.ReadFrom(outR); close(done) }()
	if _, err := p.Wait(); err != nil {
		t.Fatal(err)
	}
	<-done
	outR.Close()
	return out.String()
}

// TestABoxMadeJunctionDoesNotPinItsGrants: a program inside the box makes
// junctions in its workspace: one to a folder the person gave it while it
// runs and one back to the workspace itself. Windows lets a boxed program
// point a junction only at a folder it may change. The program cannot change
// an access list itself. The session ends with every access list restored,
// the junctions' own entries included. Once the person takes the folder back,
// the box's next start succeeds, never grants the junction's target and
// cannot read through it (KIT-S2, KIT-S4, KIT-B5).
func TestABoxMadeJunctionDoesNotPinItsGrants(t *testing.T) {
	f := newFixture(t)
	otherBefore, err := sddlOf(f.other)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: systemCmd()})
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
	if err := s.Grant(f.other, sandbox.Modify); err != nil {
		t.Fatal(err)
	}
	out := runBoxed(t, s, `mkdir sub & mklink /J out ..\other & mklink /J sub\loop . & `+
		`icacls sub /deny *S-1-3-4:(WDAC) & icacls out /deny *S-1-3-4:(WDAC) & echo done`)
	links := []string{filepath.Join(f.workspace, "out"), filepath.Join(f.workspace, "sub", "loop")}
	for _, link := range links {
		if info, err := os.Lstat(link); err != nil || info.Mode()&(os.ModeIrregular|os.ModeSymlink) == 0 {
			t.Fatalf("the box did not make the junction %s: %v\n%s", link, err, out)
		}
	}
	closed = true
	if _, err := s.Close(); err != nil {
		t.Fatalf("a junction the box made stopped its revoke: %v\n%s", err, out)
	}
	sid := s.SID()
	for _, dir := range []string{f.workspace, f.other} {
		if holders, err := sandbox.Holders(dir, sid); err != nil || len(holders) > 0 {
			t.Fatalf("%s still names the box: %v %v", dir, holders, err)
		}
	}
	if after, err := sddlOf(f.other); err != nil || after != otherBefore {
		t.Fatalf("the granted folder's access list was not restored: %v\n%s\n%s", err, otherBefore, after)
	}
	// The person takes the folder back: the box's record no longer keeps it.
	if err := os.Remove(recordPath(s.Box())); err != nil {
		t.Fatal(err)
	}
	again, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: systemCmd()})
	if err != nil {
		t.Fatalf("the box's next start failed on its own junction: %v", err)
	}
	read := runBoxed(t, again, `type out\note.txt & echo end`)
	if strings.Contains(read, "granted later") {
		t.Fatalf("the box read a folder nobody gave it through its junction: %q", read)
	}
	if holders, err := sandbox.Holders(f.other, again.SID()); err != nil || len(holders) > 0 {
		t.Fatalf("the next start granted the junction's target: %v %v", holders, err)
	}
	if _, err := again.Close(); err != nil {
		t.Fatal(err)
	}
	if holders, err := sandbox.Holders(f.workspace, sid); err != nil || len(holders) > 0 {
		t.Fatalf("the workspace still names the box: %v %v", holders, err)
	}
	if after, err := sddlOf(f.other); err != nil || after != otherBefore {
		t.Fatalf("the junction's target access list changed: %v", err)
	}
	for _, link := range links {
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAPnpmWorkspaceBoxes: a pnpm project, whose node_modules holds
// junctions into its .pnpm folder, files hard-linked from a package store
// outside it and a junction to a linked package outside it, boxes. The box
// reads its packages through the junctions, relinks one as an install does,
// cannot change the store's files or read the outside package, and its end
// restores every access list (KIT-S2, KIT-B3).
func TestAPnpmWorkspaceBoxes(t *testing.T) {
	f := newFixture(t)
	base := filepath.Dir(f.workspace)
	store, linked := filepath.Join(base, "store"), filepath.Join(base, "linked")
	pkg := filepath.Join(f.workspace, "node_modules", ".pnpm", "left-pad@1.3.0", "node_modules", "left-pad")
	for _, dir := range []string{store, linked, pkg} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range map[string]string{filepath.Join(pkg, "index.js"): "module.exports = 'pad'", filepath.Join(store, "package.json"): `{"name":"left-pad"}`,
		filepath.Join(linked, "secret.txt"): "outside the workspace"} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(store, "package.json"), filepath.Join(pkg, "package.json")); err != nil {
		t.Fatal(err)
	}
	makeJunction(t, filepath.Join(f.workspace, "node_modules", "left-pad"), pkg)
	makeJunction(t, filepath.Join(f.workspace, "node_modules", "linked"), linked)
	storeBefore, err := sddlOf(filepath.Join(store, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	linkedBefore, err := sddlOf(linked)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: systemCmd()})
	if err != nil {
		t.Fatalf("a pnpm workspace did not box: %v", err)
	}
	dropProfile(t, s.Box().Profile)
	out := runBoxed(t, s, `type node_modules\left-pad\index.js & echo. & type node_modules\left-pad\package.json & echo. & `+
		`(echo changed>> node_modules\left-pad\package.json && echo STORE-CHANGED) & `+
		`(type node_modules\linked\secret.txt && echo LINKED-READ) & `+
		`rmdir node_modules\left-pad & mklink /J node_modules\left-pad node_modules\.pnpm\left-pad@1.3.0\node_modules\left-pad & `+
		`type node_modules\left-pad\index.js > relinked.txt & echo end`)
	for _, want := range []string{"module.exports = 'pad'", `{"name":"left-pad"}`} {
		if !strings.Contains(out, want) {
			t.Errorf("the box did not read %q through its junction:\n%s", want, out)
		}
	}
	for _, refused := range []string{"STORE-CHANGED", "LINKED-READ", "outside the workspace"} {
		if strings.Contains(out, refused) {
			t.Errorf("the box got %q:\n%s", refused, out)
		}
	}
	if data, err := os.ReadFile(filepath.Join(f.workspace, "relinked.txt")); err != nil || !strings.Contains(string(data), "pad") {
		t.Errorf("the box could not relink a package: %q %v\n%s", data, err, out)
	}
	if _, err := s.Close(); err != nil {
		t.Fatalf("the session's end: %v\n%s", err, out)
	}
	for _, dir := range []string{f.workspace, store, linked} {
		if holders, err := sandbox.Holders(dir, s.SID()); err != nil || len(holders) > 0 {
			t.Fatalf("%s still names the box: %v %v", dir, holders, err)
		}
	}
	if after, err := sddlOf(filepath.Join(store, "package.json")); err != nil || after != storeBefore {
		t.Fatalf("the store file's access list changed: %v\n%s\n%s", err, storeBefore, after)
	}
	if after, err := sddlOf(linked); err != nil || after != linkedBefore {
		t.Fatalf("the linked package's access list changed: %v", err)
	}
	for _, link := range []string{filepath.Join(f.workspace, "node_modules", "left-pad"), filepath.Join(f.workspace, "node_modules", "linked")} {
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
}

// A third party's reparse tag: no filter on this machine knows it, so a plain
// open of the folder carrying it fails.
const (
	foreignReparseTag       = 0x00000099
	fsctlSetReparsePoint    = 0x000900A4
	fsctlDeleteReparsePoint = 0x000900AC
)

// guidReparse is REPARSE_GUID_DATA_BUFFER with four bytes of data.
type guidReparse struct {
	Tag      uint32
	Length   uint16
	Reserved uint16
	GUID     windows.GUID
	Data     [4]byte
}

// foreignReparse sets (or with remove, deletes) the third party's reparse
// point on the folder dir, opened as itself.
func foreignReparse(dir string, remove bool) error {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	b := guidReparse{Tag: foreignReparseTag, Length: 4, GUID: windows.GUID{Data1: 0x0a5b0c99, Data2: 0x1, Data3: 0x2, Data4: [8]byte{1, 2, 3, 4, 5, 6, 7, 8}}, Data: [4]byte{'o', 'a', 'b', 'x'}}
	code, size := uint32(fsctlSetReparsePoint), uint32(unsafe.Sizeof(b))
	if remove {
		code, b.Length, size = fsctlDeleteReparsePoint, 0, uint32(unsafe.Offsetof(b.Data))
	}
	var n uint32
	return windows.DeviceIoControl(h, code, (*byte)(unsafe.Pointer(&b)), size, nil, 0, &n, nil)
}

// reparseChild runs inside the box: it makes the empty folder OA_BOX_TARGET
// and puts the third party's reparse point on it, then tries to put a file
// inside it through a handle on the folder itself, made there or moved there
// from beside it, where no path open could reach it.
func reparseChild() {
	dir := os.Getenv("OA_BOX_TARGET")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Println("mkdir: " + err.Error())
		return
	}
	if err := foreignReparse(dir, false); err != nil {
		fmt.Println("reparse: " + err.Error())
		return
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		fmt.Println("name: " + err.Error())
		return
	}
	parent, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY|0x0002|windows.SYNCHRONIZE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		fmt.Println("set\nopen: " + err.Error())
		return
	}
	defer windows.CloseHandle(parent)
	name, err := windows.NewNTUnicodeString("child.txt")
	if err != nil {
		fmt.Println("set\nname: " + err.Error())
		return
	}
	attrs := windows.OBJECT_ATTRIBUTES{Length: uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})), RootDirectory: parent, ObjectName: name}
	var child windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&child, windows.GENERIC_WRITE|windows.SYNCHRONIZE, &attrs, &status, nil, windows.FILE_ATTRIBUTE_NORMAL, 0,
		windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err == nil {
		windows.CloseHandle(child)
		fmt.Println("set\nchild")
		return
	}
	// A file made beside the folder, renamed into it through its handle.
	beside := filepath.Join(filepath.Dir(dir), "moved.txt")
	if err := os.WriteFile(beside, []byte("moved"), 0o600); err != nil {
		fmt.Println("set\nbeside: " + err.Error())
		return
	}
	bp, _ := windows.UTF16PtrFromString(beside)
	moved, err := windows.CreateFile(bp, windows.DELETE|windows.SYNCHRONIZE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		fmt.Println("set\nopen moved: " + err.Error())
		return
	}
	defer windows.CloseHandle(moved)
	target := windows.StringToUTF16("moved.txt")
	info := make([]byte, 24+len(target)*2)
	*(*windows.Handle)(unsafe.Pointer(&info[8])) = parent
	*(*uint32)(unsafe.Pointer(&info[16])) = uint32((len(target) - 1) * 2)
	copy(unsafe.Slice((*uint16)(unsafe.Pointer(&info[20])), len(target)), target)
	// The same rename into a plain folder shows the request itself is sound.
	plainDir := filepath.Join(filepath.Dir(dir), "plain")
	os.Mkdir(plainDir, 0o700)
	pp, _ := windows.UTF16PtrFromString(plainDir)
	plain, err := windows.CreateFile(pp, windows.FILE_LIST_DIRECTORY|0x0002|windows.SYNCHRONIZE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err == nil {
		*(*windows.Handle)(unsafe.Pointer(&info[8])) = plain
		perr := windows.NtSetInformationFile(moved, &windows.IO_STATUS_BLOCK{}, &info[0], uint32(len(info)), 10)
		fmt.Printf("plain rename: %v\n", perr)
		windows.CloseHandle(plain)
		*(*windows.Handle)(unsafe.Pointer(&info[8])) = parent
	}
	if err := windows.NtSetInformationFile(moved, &windows.IO_STATUS_BLOCK{}, &info[0], uint32(len(info)), 10); err != nil {
		fmt.Println("set\nnochild\nnorename: " + err.Error())
		return
	}
	fmt.Println("set\nnochild\nrenamed")
}

// TestABoxMadeReparsePointDoesNotPinItsGrants: a program inside the box puts
// a third party's reparse point on a folder it made in its workspace, which
// Go reports as an irregular folder and a plain open cannot reach. It is no
// link: the session's end enters it through a handle on the folder itself
// and restores its file's list too, and the box's next start succeeds
// (KIT-S2, KIT-S4, KIT-B5).
func TestABoxMadeReparsePointDoesNotPinItsGrants(t *testing.T) {
	f := newFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(f.bin, "boxed-app.exe")
	copyFile(t, self, program)
	target := filepath.Join(f.workspace, "x")
	t.Cleanup(func() {
		//unchecked: a folder never marked has no point to delete
		foreignReparse(target, true)
	})
	s, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: program})
	if err != nil {
		t.Fatal(err)
	}
	dropProfile(t, s.Box().Profile)
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	p, err := s.Start(ctx, program, nil, append(Environment(os.Environ(), s.Home()), "OA_BOX_CHILD=reparse", "OA_BOX_TARGET="+target), "", nil, outW, outW, false)
	outW.Close()
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	var out bytes.Buffer
	out.ReadFrom(outR)
	outR.Close()
	said := out.String()
	if _, err := p.Wait(); err != nil || !strings.Contains(said, "set\n") {
		s.Close()
		t.Fatalf("the boxed program did not mark its folder: %v %q", err, said)
	}
	// Windows lets nothing into the marked folder, made or moved through its
	// handle, while the same move into a plain folder succeeds (measured): a
	// box's reparse point holds nothing a path cannot reach.
	if !strings.Contains(said, "plain rename: <nil>") || !strings.Contains(said, "nochild") || !strings.Contains(said, "norename") {
		s.Close()
		t.Fatalf("the boxed program put a file into its marked folder: %q", said)
	}
	if _, err := os.ReadDir(target); err == nil {
		t.Log("this machine reads the marked folder with a plain open")
	}
	if _, err := s.Close(); err != nil {
		t.Fatalf("a reparse point the box made stopped its revoke: %v", err)
	}
	if holders, err := sandbox.Holders(f.workspace, s.SID()); err != nil || len(holders) > 0 {
		t.Fatalf("the workspace still names the box: %v %v", holders, err)
	}
	again, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: program})
	if err != nil {
		t.Fatalf("the box's next start failed on its reparse point: %v", err)
	}
	if _, err := again.Close(); err != nil {
		t.Fatal(err)
	}
	if holders, err := sandbox.Holders(f.workspace, s.SID()); err != nil || len(holders) > 0 {
		t.Fatalf("the workspace still names the box after the second session: %v %v", holders, err)
	}
}
