//go:build windows

package box

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

// spawnChild is the boxed app starting a child of its own: the child dials
// OA_BOX_PIPE (dialChild), and this process waits for it, repeats what it
// said and keeps running until the file OA_BOX_RELEASE exists, at most a
// minute.
func spawnChild() {
	self, err := os.Executable()
	if err != nil {
		fmt.Println("spawn: " + err.Error())
		return
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), "OA_BOX_CHILD=dial")
	out, err := cmd.CombinedOutput()
	fmt.Print(string(out))
	if err != nil {
		fmt.Println("spawn: " + err.Error())
	}
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(os.Getenv("OA_BOX_RELEASE")); err == nil {
			return
		}
	}
}

// startDialer starts a program that dials pipe and returns its process and
// a reader of what it printed.
func startDialer(t *testing.T, start func(env []string, out *os.File) (*supervision.Process, error), mode, pipe string) (*supervision.Process, func() string) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	p, err := start([]string{"OA_BOX_CHILD=" + mode, "OA_BOX_PIPE=" + pipe}, outW)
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
	return p, func() string {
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

// openPID opens pid for the membership checks.
func openPID(t *testing.T, pid int) windows.Handle {
	t.Helper()
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatalf("open pid %d: %v", pid, err)
	}
	t.Cleanup(func() { windows.CloseHandle(h) })
	return h
}

// Architect ruling 40, second addendum, on real AppContainers and job
// objects (KIT-B8): a box peer counts as the box only as a member of the job
// the box's launch created. A child the boxed app starts stays in that job,
// which forbids breakaway, and keeps the box's identity. A process started
// outside the launch with the box's AppContainer SID, admitted to the pipe
// and to server queries as the runtime admits the box, reports the
// container with no box and is proven to its user only. The runtime's check
// (JobMembers) reads the session's job record and answers the same: the
// boxed app is a member and the outside process is not, a contained launcher
// is refused, and once the session closes its record is gone.
func TestBoxPeerIsTheBoxOnlyInsideTheLaunchJob(t *testing.T) {
	f := newFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(f.bin, "boxed-app.exe")
	copyFile(t, self, program)
	keep, revision := strings.Repeat("a", 64), strings.Repeat("b", 48)
	s, err := Open(Options{Root: f.root, App: "box-test", Workspace: f.workspace, Program: program,
		Keep: keep, Revision: revision})
	if err != nil {
		t.Fatal(err)
	}
	dropProfile(t, s.Box().Profile)
	closed := false
	defer func() {
		if !closed {
			s.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	release := filepath.Join(f.workspace, "release")
	inBox := func(env []string, out *os.File) (*supervision.Process, error) {
		return s.Start(ctx, program, nil, append(Environment(os.Environ(), s.Home()), append(env, "OA_BOX_RELEASE="+release)...), "", nil, out, out, false)
	}
	outside := func(env []string, out *os.File) (*supervision.Process, error) {
		return supervision.Start(ctx, supervision.Options{Executable: program, Dir: f.workspace,
			Env: append(Environment(os.Environ(), s.Home()), env...), Stdout: out, Stderr: out, Container: s.SID(), ForceTimeout: 5 * time.Second})
	}

	// A child of the boxed app keeps the box's identity.
	pipe := fmt.Sprintf(`\\.\pipe\oa-box-job-child-%d`, os.Getpid())
	peers := acceptPeer(t, pipe, s.SID())
	boxed, output := startDialer(t, inBox, "spawn", pipe)
	child := boundOnce(t, peers, output)
	if pid, _ := child.Process.Get(); pid.PID == boxed.PID() {
		t.Fatalf("the peer is the boxed app itself, not its child: %s", output())
	}
	checkBoxedPeer(t, s, child, program)

	// A process outside the launch, in the box's AppContainer.
	pipe = fmt.Sprintf(`\\.\pipe\oa-box-job-outside-%d`, os.Getpid())
	peers = acceptPeer(t, pipe, s.SID())
	stranger, output := startDialer(t, outside, "dial", pipe)
	peer := boundOnce(t, peers, output)
	u, _ := peer.User.Get()
	if u.Container.ID != s.SID() || u.Container.Box != "" {
		t.Fatalf("the outside process's container %+v (notes %v)", u.Container, peer.Notes)
	}
	if _, boxed := identity.BoxSubjectOf(peer); boxed {
		t.Fatal("the outside process is its box's subject")
	}
	requireUserOnly(t, "a process with the box's AppContainer SID outside its job", peer)

	// The runtime's check, through the session's job record.
	entry := Entry{Subject: s.Box().Subject, Profile: s.Box().Profile, SID: s.SID()}
	members := JobMembers(f.root, entry)
	if !members(openPID(t, boxed.PID())) {
		t.Fatal("the runtime's check does not find the boxed app in its job")
	}
	if members(openPID(t, stranger.PID())) {
		t.Fatal("the runtime's check finds the outside process in the box's job")
	}
	if members(windows.CurrentProcess()) {
		t.Fatal("the runtime's check finds the launcher in the box's job")
	}
	rootProc := identity.Process{PID: boxed.PID(), StartTime: boxed.StartTime()}
	checkRoot := func(root JobRoot) error {
		if root.PID != boxed.PID() || !root.Started.Equal(boxed.StartTime()) || !identity.SameSubjectProgram(root.Program, program) ||
			root.Keep != keep || root.Revision != revision {
			return fmt.Errorf("wrong original root: %+v", root)
		}
		return nil
	}
	if err := WithJobRoot(f.root, entry, rootProc, checkRoot); err != nil {
		t.Fatal(err)
	}
	outsideProc, _ := peer.Process.Get()
	if err := WithJobRoot(f.root, entry, outsideProc, checkRoot); !errors.Is(err, ErrJobRootUnavailable) {
		t.Fatalf("same AppContainer outside the job proved a root: %v", err)
	}
	recordPath := jobRecordPath(s.Box())
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var record jobRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record.Format != jobRecordFormat || len(record.Roots) != 1 || record.Roots[0].Keep != keep ||
		record.Roots[0].Revision != revision || !sameJobRootProgram(record.Roots[0].Program, program) {
		t.Fatalf("the suspended launch did not publish its exact occurrence: %+v", record.Roots)
	}
	originalRoot := record.Roots[0]
	record.Roots[0] = jobRootRecord{PID: originalRoot.PID, Created: originalRoot.Created}
	oldRecord, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath, oldRecord, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WithJobRoot(f.root, entry, rootProc, func(root JobRoot) error {
		if root.PID != boxed.PID() || root.Keep != "" || root.Revision != "" {
			return fmt.Errorf("legacy job root acquired a Keep: %+v", root)
		}
		return nil
	}); err != nil {
		t.Fatalf("format 1 still proves an ordinary job root: %v", err)
	}
	record.Roots[0] = originalRoot
	record.Roots[0].Program = filepath.Join(f.bin, "other-app.exe")
	changedProgram, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath, changedProgram, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WithJobRoot(f.root, entry, rootProc, func(JobRoot) error {
		t.Fatal("the mismatched image reached the caller's authority check")
		return nil
	}); !errors.Is(err, ErrJobRootUnavailable) {
		t.Fatalf("the mismatched recorded image proved a root: %v", err)
	}
	record.Roots[0] = originalRoot
	record.Roots[0].Created++
	changed, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WithJobRoot(f.root, entry, rootProc, checkRoot); !errors.Is(err, ErrJobRootUnavailable) {
		t.Fatalf("the original PID with a different FILETIME proved a root: %v", err)
	}
	if err := os.WriteFile(recordPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// A record that names a contained process as its launcher is refused
	// before any handle is read: the box itself cannot vouch for a job.
	if !trustedLauncher(windows.CurrentProcess()) || trustedLauncher(openPID(t, boxed.PID())) {
		t.Fatal("the launcher check does not tell this process from the boxed app")
	}
	s.mu.Lock()
	sessionJob := s.jobs[0]
	s.mu.Unlock()
	if !forbidsBreakaway(sessionJob) {
		t.Fatal("the box's job lets a member break away")
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := boxed.Wait(); err != nil || code != 0 {
		t.Fatalf("the boxed app: %d %v: %s", code, err, output())
	}
	if err := WithJobRoot(f.root, entry, rootProc, checkRoot); !errors.Is(err, ErrJobRootUnavailable) {
		t.Fatalf("an exited initial process still supplied proof: %v", err)
	}
	if _, err := stranger.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true
	if _, err := os.Stat(jobRecordPath(s.Box())); !os.IsNotExist(err) {
		t.Fatalf("the job record outlived the session: %v", err)
	}
}
