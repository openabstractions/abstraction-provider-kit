//go:build windows

package box

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/internal/personfolders"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"golang.org/x/sys/windows"
)

// TestMain runs the test binary as the boxed child when OA_BOX_CHILD asks.
func TestMain(m *testing.M) {
	if os.Getenv("OA_BOX_CHILD") == "watch" {
		watchChild()
		os.Exit(0)
	}
	if os.Getenv("OA_BOX_CHILD") == "lose" {
		loseChild()
		os.Exit(0)
	}
	if os.Getenv("OA_BOX_CHILD") == "dial" {
		dialChild()
		os.Exit(0)
	}
	if os.Getenv("OA_BOX_CHILD") == "spawn" {
		spawnChild()
		os.Exit(0)
	}
	if os.Getenv("OA_BOX_CHILD") == "capabilities" {
		capabilitiesChild()
		os.Exit(0)
	}
	if os.Getenv("OA_BOX_CHILD") == "reparse" {
		reparseChild()
		os.Exit(0)
	}
	os.Exit(personfolders.Main(m))
}

// watchChild is the program inside the box: it connects to OA_BOX_PIPE once,
// so the test reads its identity, then reads OA_BOX_TARGET until the file
// opens, saying "denied" once before and "opened" when it does.
func watchChild() {
	if c, err := listen.Dial(os.Getenv("OA_BOX_PIPE")); err == nil {
		_, _ = c.Write([]byte("hello\n"))
		_, _ = bufio.NewReader(c).ReadString('\n')
		c.Close()
	} else {
		fmt.Println("pipe: " + err.Error())
	}
	said := false
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := os.ReadFile(os.Getenv("OA_BOX_TARGET")); err == nil {
			fmt.Println("opened")
			return
		}
		if !said {
			fmt.Println("denied")
			said = true
		}
	}
	fmt.Println("timeout")
}

// fixture is one box's folders, all inside the test's own temporary tree.
type fixture struct {
	root, workspace, other, bin string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	if err := refuseElevated(); err != nil {
		t.Skipf("boxes open only from a process that is not elevated: %v", err)
	}
	base := t.TempDir()
	f := fixture{root: filepath.Join(base, "boxes"), workspace: filepath.Join(base, "ws"), other: filepath.Join(base, "other"), bin: filepath.Join(base, "bin")}
	for _, dir := range []string{f.workspace, f.other, f.bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(f.other, "note.txt"), []byte("granted later"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// ownChanges is the part of a removal's Changed this test judges. A folder
// at or below base is the test's own. A folder above it is shared with every
// sandbox other tests and other test processes install at the same time,
// whose Attributes entries come and go there (KIT-S7): it counts only when
// it still names sid.
func ownChanges(t *testing.T, base, sid string, changed []string) []string {
	t.Helper()
	var own []string
	for _, p := range changed {
		rel, err := filepath.Rel(p, base)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			own = append(own, p)
			continue
		}
		sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil || strings.Contains(sd.String(), sid) {
			t.Logf("the shared folder %s: %v", p, err)
			own = append(own, p)
		}
	}
	return own
}

// copyFile copies src to dst.
func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// dropProfile deletes the box's profile, which a session keeps for its home.
func dropProfile(t *testing.T, profile string) {
	t.Cleanup(func() {
		if err := sandbox.DeleteProfile(profile); err != nil {
			t.Error(err)
		}
	})
}

// acceptPeer serves one connection on pipe, admitting the box sid, and
// sends its bound peer. Like the runtime, it holds the server query
// admission for the box it records (identity.AdmitServerQueries), the box
// record identity's low-integrity rule reads.
func acceptPeer(t *testing.T, pipe, sid string) <-chan *identity.Peer {
	t.Helper()
	release, err := identity.AdmitServerQueries(sid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	return acceptUnrecorded(t, pipe, sid)
}

// acceptUnrecorded is acceptPeer without the box record: the pipe admits the
// container and this process holds no server query admission for it.
func acceptUnrecorded(t *testing.T, pipe, sid string) <-chan *identity.Peer {
	t.Helper()
	ln, err := listen.ListenAdmitting(pipe, sid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	peers := make(chan *identity.Peer, 1)
	go func() {
		defer close(peers)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		if _, err := r.ReadString('\n'); err != nil {
			return
		}
		b, err := c.Bind()
		if err == nil {
			if p, err := b.Peer(); err == nil {
				peers <- p
			}
			b.Close()
		}
		_, _ = c.Write([]byte("bye\n"))
	}()
	return peers
}

// checkBoxedPeer requires p to be a process of the session's box: its
// container SID, its box name and the box as its rights subject.
func checkBoxedPeer(t *testing.T, s *Session, p *identity.Peer, image string) {
	t.Helper()
	u, err := p.User.AtLeast(identity.ProofKernel)
	if err != nil {
		t.Fatal(err)
	}
	box := s.Box().App + "/" + s.Box().WorkspaceID
	if u.Container.Kind != "appcontainer" || u.Container.ID != s.SID() || u.Container.Box != box {
		t.Fatalf("identity reported container %+v, want the box %s with SID %s (notes %v)", u.Container, box, s.SID(), p.Notes)
	}
	path, err := p.Path.AtLeast(identity.ProofBound)
	if err != nil {
		t.Fatal(err)
	}
	if same, err := identity.SameFile(path, image); err != nil || !same {
		t.Fatalf("peer image %s, want %s: %v", path, image, err)
	}
	subject, err := identity.SubjectOf(p, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	if subject.Program != s.Box().Subject {
		t.Fatalf("subject program %q, want %q", subject.Program, s.Box().Subject)
	}
}

// TestBoxRuntime is stage 1's acceptance on the real platform: a real box
// starts, identity reports its SID and box, and a folder the person grants
// while the program runs opens without a restart (KIT-B1, KIT-S8, ID-O1).
func TestBoxRuntime(t *testing.T) {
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
	closed := false
	t.Cleanup(func() {
		if !closed {
			s.Close()
		}
	})
	if !strings.HasPrefix(s.SID(), "S-1-15-2-") || s.Box().Profile != "oa.app.box-test."+s.Box().WorkspaceID {
		t.Fatalf("box %+v SID %s", s.Box(), s.SID())
	}
	// The first start records the workspace the runtime shows the box by.
	if workspaces, unreadable, err := Workspaces(f.root); err != nil || len(unreadable) != 0 || workspaces[s.Box().Subject] != s.Box().Workspace {
		t.Fatalf("the first start recorded no workspace: %v %v %v", workspaces, unreadable, err)
	}
	pipe := fmt.Sprintf(`\\.\pipe\oa-box-test-%d`, os.Getpid())
	peers := acceptPeer(t, pipe, s.SID())
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	env := append(Environment(os.Environ(), s.Home()), "OA_BOX_CHILD=watch", "OA_BOX_PIPE="+pipe, "OA_BOX_TARGET="+filepath.Join(f.other, "note.txt"))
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
	if line := next(); line != "denied" {
		p.Stop()
		t.Fatalf("before the grant the boxed child said %q", line)
	}
	select {
	case peer := <-peers:
		if peer == nil {
			t.Fatal("the boxed child's connection was not bound")
		}
		checkBoxedPeer(t, s, peer, program)
	case <-time.After(30 * time.Second):
		t.Fatal("the boxed child never connected")
	}
	if err := s.Grant(f.other, sandbox.ReadExecute); err != nil {
		p.Stop()
		t.Fatal(err)
	}
	if line := next(); line != "opened" {
		p.Stop()
		t.Fatalf("after the live grant the boxed child said %q", line)
	}
	if code, err := p.Wait(); err != nil || code != 0 {
		t.Fatalf("child exit %d %v", code, err)
	}
	removal, err := s.Close()
	closed = true
	if err != nil {
		t.Fatal(err)
	}
	if changed := ownChanges(t, filepath.Dir(f.root), s.SID(), removal.Changed); len(changed) != 0 {
		t.Fatalf("access lists differ from their snapshots after removal: %v", changed)
	}
	for _, folder := range []string{f.workspace, f.other, f.bin} {
		if holders, err := sandbox.Holders(folder, s.SID()); err != nil || len(holders) != 0 {
			t.Fatalf("%s still names the box: %v %v", folder, holders, err)
		}
	}
	// The grant is kept for the box's next session (ruling O4).
	rec, why := readRecord(s.Box())
	if why != "" || len(rec.Grants) != 1 || rec.Grants[0].Access != sandbox.ReadExecute {
		t.Fatalf("kept grants %+v (%s)", rec.Grants, why)
	}
}

func TestBoxRecordReplacementKeepsHeldReader(t *testing.T) {
	root := t.TempDir()
	b, err := Locate(root, "probe", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ensureRecord(b); err != nil {
		t.Fatal(err)
	}

	held, err := openBoxRecord(recordPath(b))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	path := t.TempDir()
	id, err := identity.FileKey(path)
	if err != nil {
		t.Fatal(err)
	}
	grant := kept{Path: path, ID: id, Access: sandbox.ReadExecute, Picked: true}
	if err := keep(b, grant); err != nil {
		t.Fatalf("replace box record with a held reader: %v", err)
	}

	raw, err := io.ReadAll(held)
	if err != nil {
		t.Fatal(err)
	}
	var old record
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	if old.Format != recordFormat || old.App != b.App || old.WorkspaceID != b.WorkspaceID || len(old.Grants) != 0 {
		t.Fatalf("held reader has %+v, want the previous box record without grants", old)
	}
	if current, note := readRecord(b); note != "" || len(current.Grants) != 1 || current.Grants[0] != grant {
		t.Fatalf("current box record has %+v with note %q, want the new grant", current, note)
	}
	workspaces, unreadable, err := Workspaces(root)
	if err != nil || len(unreadable) != 0 || len(workspaces) != 1 || workspaces[b.Subject] != b.Workspace {
		t.Fatalf("Workspaces: %v, unreadable %v, error %v", workspaces, unreadable, err)
	}
	boxes, skipped, err := AppBoxes(root, b.App)
	if err != nil || skipped != 0 || len(boxes) != 1 || boxes[0].Workspace != b.Workspace ||
		len(boxes[0].Grants) != 1 || boxes[0].Grants[0] != (KeptGrant{Path: grant.Path, Read: true, Picked: true}) {
		t.Fatalf("AppBoxes: %+v, skipped %d, error %v", boxes, skipped, err)
	}
}

// TestBoxRecoversStoppedSession: a session whose owner stopped without
// Close leaves its grants; the box's next start restores them from the kit
// manifest and snapshots and runs again (KIT-B5, ruling A3).
func TestBoxRecoversStoppedSession(t *testing.T) {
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
	dropProfile(t, s.Box().Profile)
	// A crash: the process holding the session ends; its handles close and
	// nothing is restored.
	s.launch.Close()
	closeHandle(s.lock)
	if holders, err := sandbox.Holders(f.workspace, s.SID()); err != nil || len(holders) == 0 {
		t.Fatalf("the stopped session left no grant to restore: %v", err)
	}
	var said strings.Builder
	again, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: program, Diagnostics: &said})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(said.String(), "Restored") {
		t.Fatalf("the restart did not report the restoration: %q", said.String())
	}
	if _, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: program}); err != ErrRunning {
		t.Fatalf("a second session of a running box: %v", err)
	}
	if _, err := again.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := sddlOf(f.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the workspace access list changed:\n%s\n%s", before, after)
	}
}

// TestBoxRefusesFolders: a drive root, the home folder, a folder holding
// OA's box state and the person's key and browser folders are never a
// workspace or a grant; a system program folder is read, never changed
// (KIT-B2).
func TestBoxRefusesFolders(t *testing.T) {
	f := newFixture(t)
	// The account's recorded folders, which the checks read; the test only
	// reads them. A key or browser folder that does not exist compares by
	// its spelling.
	home, err := windows.KnownFolderPath(windows.FOLDERID_Profile, windows.KF_FLAG_DEFAULT)
	if err != nil {
		t.Fatal(err)
	}
	ssh := filepath.Join(home, ".ssh")
	browser := filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data", "Default")
	for _, folder := range []string{filepath.VolumeName(f.root) + `\`, home, filepath.Dir(f.root), ssh, browser, filepath.Dir(browser)} {
		_, err := Open(Options{Root: f.root, App: "box-test", Workspace: folder, Program: filepath.Join(f.bin, "x.exe")})
		if _, missing := os.Lstat(folder); missing == nil && (err == nil || !strings.Contains(err.Error(), "cannot be given") && !strings.Contains(err.Error(), "not a file")) {
			t.Errorf("workspace %s: %v", folder, err)
		} else if missing != nil && err == nil {
			t.Errorf("workspace %s that does not exist opened", folder)
		}
		for _, modify := range []bool{true, false} {
			if err := checkGrantable(folder, []string{f.root}, modify); err == nil {
				t.Errorf("grant %s (modify %v) was allowed", folder, modify)
			}
		}
	}
	system := filepath.Join(os.Getenv("SystemRoot"), "System32")
	if err := checkGrantable(system, nil, true); err == nil {
		t.Error("a box may change the Windows folder")
	}
	if err := checkGrantable(system, nil, false); err != nil {
		t.Errorf("a box may not read the Windows folder: %v", err)
	}
}

// TestBoxEnvironment keeps the system's variables and the ones the caller
// names, and drops every other one (KIT-B4).
func TestBoxEnvironment(t *testing.T) {
	env := Environment([]string{"PATH=x", "GITHUB_TOKEN=t", "OPENAI_API_KEY=k", "USERPROFILE=C:\\Users\\p", "APPDATA=a", "WT_SESSION=1",
		"SystemRoot=C:\\Windows", "DATABASE_URL=postgres://u:pw@h", "GH_PAT=p", "SSH_AUTH_SOCK=s", "NODE_ENV=dev"}, `C:\box`, "node_env")
	joined := strings.Join(env, "\n")
	for _, gone := range []string{"GITHUB_TOKEN", "OPENAI_API_KEY", `USERPROFILE=C:\Users\p`, "APPDATA=a", "DATABASE_URL", "GH_PAT", "SSH_AUTH_SOCK"} {
		if strings.Contains(joined, gone) {
			t.Errorf("%s reached the box", gone)
		}
	}
	for _, kept := range []string{"PATH=x", "WT_SESSION=1", `SystemRoot=C:\Windows`, "NODE_ENV=dev", `LOCALAPPDATA=C:\box\local`, `USERPROFILE=C:\box\home`} {
		if !strings.Contains(joined, kept) {
			t.Errorf("%s is missing", kept)
		}
	}
}

// TestBoxPythonActsAsApp: python.exe inside a box reports as the box's app
// (ruling A1). It runs a private copy of this machine's Python, so the
// person's own installation's access list is never touched.
func TestBoxPythonActsAsApp(t *testing.T) {
	base := pythonBase(t)
	f := newFixture(t)
	py := filepath.Join(f.bin, "python")
	copyPython(t, base, py)
	program := filepath.Join(py, "python.exe")
	s, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: program})
	if err != nil {
		t.Fatal(err)
	}
	dropProfile(t, s.Box().Profile)
	defer s.Close()
	pipe := fmt.Sprintf(`\\.\pipe\oa-box-python-%d`, os.Getpid())
	peers := acceptPeer(t, pipe, s.SID())
	script := "import sys\nf=open(sys.argv[1],'r+b',buffering=0)\nf.write(b'hello\\n')\nf.read(4)\nprint('connected')\n"
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	p, err := s.Start(ctx, program, []string{"-I", "-S", "-c", script, pipe}, Environment(os.Environ(), s.Home()), "", nil, outW, outW, false)
	outW.Close()
	if err != nil {
		t.Fatal(err)
	}
	output, _ := io.ReadAll(outR)
	code, err := p.Wait()
	if err != nil || code != 0 {
		t.Fatalf("boxed python exited %d %v: %s", code, err, output)
	}
	select {
	case peer := <-peers:
		if peer == nil {
			t.Fatalf("python's connection was not bound: %s", output)
		}
		checkBoxedPeer(t, s, peer, program)
	case <-time.After(10 * time.Second):
		t.Fatalf("boxed python never connected: %s", output)
	}
}

// pythonBase is the folder of the Python the py launcher names, or skips.
func pythonBase(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("py", "-3.12", "-I", "-c", "import sys;print(sys.base_prefix)").Output()
	if err != nil {
		t.Skipf("no Python 3.12 on this machine: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// copyPython copies the interpreter, its DLLs and the standard library
// modules a -I -S start imports into dst.
func copyPython(t *testing.T, base, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dst, "Lib", "encodings"), 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := strings.ToLower(e.Name())
		if !e.IsDir() && (name == "python.exe" || strings.HasSuffix(name, ".dll")) {
			copyFile(t, filepath.Join(base, e.Name()), filepath.Join(dst, e.Name()))
		}
	}
	lib := filepath.Join(base, "Lib")
	for _, name := range []string{"os.py", "codecs.py", "io.py", "abc.py", "stat.py", "ntpath.py", "genericpath.py", "_collections_abc.py"} {
		if _, err := os.Stat(filepath.Join(lib, name)); err == nil {
			copyFile(t, filepath.Join(lib, name), filepath.Join(dst, "Lib", name))
		}
	}
	encodings, err := os.ReadDir(filepath.Join(lib, "encodings"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range encodings {
		if strings.HasSuffix(e.Name(), ".py") {
			copyFile(t, filepath.Join(lib, "encodings", e.Name()), filepath.Join(dst, "Lib", "encodings", e.Name()))
		}
	}
}

// sddlOf is path's access list in SDDL.
func sddlOf(path string) (string, error) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	// The access list alone: Windows may or may not spell the owner and
	// group it was not asked for.
	s := sd.String()
	if i := strings.Index(s, "D:"); i >= 0 {
		s = s[i:]
	}
	return s, nil
}

func closeHandle(h windows.Handle) { windows.CloseHandle(h) }

// TestCheckGrantJudgesAFolderWithNoEffect: CheckGrant says what Grant would
// refuse (KIT-B2) and changes no access list.
func TestCheckGrantJudgesAFolderWithNoEffect(t *testing.T) {
	f := newFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(f.bin, "boxed-app.exe")
	copyFile(t, self, program)
	s, err := Open(Options{Root: f.root, App: "box-check", Workspace: f.workspace, Program: program})
	if err != nil {
		t.Fatal(err)
	}
	dropProfile(t, s.Box().Profile)
	t.Cleanup(func() { s.Close() })
	if err := s.CheckGrant(f.other, sandbox.Modify); err != nil {
		t.Fatalf("a plain folder: %v", err)
	}
	if holders, err := sandbox.Holders(f.other, s.SID()); err != nil || len(holders) != 0 {
		t.Fatalf("CheckGrant changed %s: %v %v", f.other, holders, err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{home, f.root, filepath.VolumeName(f.other) + `\`} {
		if err := s.CheckGrant(folder, sandbox.Modify); err == nil {
			t.Errorf("CheckGrant gave %s", folder)
		}
	}
	if err := s.CheckGrant(f.other, sandbox.ReadExecuteAttributes); err == nil {
		t.Error("CheckGrant took an access Grant never gives")
	}
}
