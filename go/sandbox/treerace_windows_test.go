//go:build windows

package sandbox

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

// treeObjects is every path of the tree at root, with whether it is a
// folder, in the order a tree edit visits them.
func treeObjects(t *testing.T, root string) (paths []string, folders map[string]bool) {
	t.Helper()
	folders = map[string]bool{}
	if err := walkTree(root, func(p string, directory, _ bool) error {
		paths = append(paths, p)
		folders[p] = directory
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return paths, folders
}

func treeSnapshots(t *testing.T, root string) map[string]string {
	t.Helper()
	paths, _ := treeObjects(t, root)
	out := map[string]string{}
	for _, p := range paths {
		s, err := snapshot(p)
		if err != nil {
			t.Fatal(err)
		}
		out[p] = s
	}
	return out
}

func sameTreeSnapshots(t *testing.T, root string, before map[string]string) {
	t.Helper()
	for p, s := range treeSnapshots(t, root) {
		if before[p] != s {
			t.Errorf("%s's access list changed:\n%s\n%s", p, before[p], s)
		}
	}
}

// installed is one sandbox installed beside a shared tree: its manifest,
// its own engine folder granted read-execute, and its container's SID.
type installed struct{ manifest, profile, sid string }

func installBeside(t *testing.T, dir string) *installed {
	t.Helper()
	engine := filepath.Join(dir, "engine")
	write(t, filepath.Join(engine, "a.txt"), "x")
	in := &installed{manifest: filepath.Join(dir, "sandbox.json"), profile: testProfile(t)}
	if err := in.install(); err != nil {
		t.Fatal(err)
	}
	m, err := ReadManifest(in.manifest)
	if err != nil {
		t.Fatal(err)
	}
	in.sid = m.SID
	return in
}

func (in *installed) install() error {
	s, err := Begin(in.manifest, in.profile)
	if err != nil {
		return err
	}
	if err := s.Grant(Grant{Path: filepath.Join(filepath.Dir(in.manifest), "engine"), Access: ReadExecute}); err != nil {
		s.Close()
		return err
	}
	return s.Commit()
}

// treeRaceChild names the variable that runs
// TestConcurrentTreeEditsKeepEachOthersEntries as one of its processes:
// "<sandbox folder>|<granted folder>|<rounds>".
const treeRaceChild = "OA_SANDBOX_TREE_RACE"

// TestConcurrentTreeEditsKeepEachOthersEntries: three processes grant
// Modify live on one shared tree and revoke it, round after round. Two
// grant the shared folder itself; the third grants a folder inside it, so
// its Attributes edit of the shared folder meets the others' tree edits.
// Each process's entries stay on every object of its grant from the grant
// until the revoke, none comes back after the revoke, no grant or revoke
// fails, and the tree ends with the access lists it started with (KIT-S2,
// KIT-S7, KIT-S8).
func TestConcurrentTreeEditsKeepEachOthersEntries(t *testing.T) {
	if spec := os.Getenv(treeRaceChild); spec != "" {
		treeRaceRounds(t, spec)
		return
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(root, "shared")
	for i := range 4 {
		write(t, filepath.Join(shared, fmt.Sprintf("f%d.txt", i)), "x")
		write(t, filepath.Join(shared, "sub", fmt.Sprintf("g%d.txt", i)), "x")
		write(t, filepath.Join(shared, "sub", "deep", fmt.Sprintf("h%d.txt", i)), "x")
	}
	before := treeSnapshots(t, shared)
	targets := []string{shared, shared, filepath.Join(shared, "sub")}
	const rounds = 15
	cmds := make([]*exec.Cmd, len(targets))
	outs := make([]*bytes.Buffer, len(targets))
	for i, target := range targets {
		outs[i] = &bytes.Buffer{}
		cmds[i] = exec.Command(os.Args[0], "-test.run=^TestConcurrentTreeEditsKeepEachOthersEntries$", "-test.count=1", "-test.v")
		cmds[i].Env = append(os.Environ(), fmt.Sprintf("%s=%s|%s|%d", treeRaceChild, filepath.Join(root, fmt.Sprintf("p%d", i)), target, rounds))
		cmds[i].Stdout, cmds[i].Stderr = outs[i], outs[i]
		if err := cmds[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Errorf("process %d (%s): %v\n%s", i, targets[i], err, outs[i])
		}
	}
	sameTreeSnapshots(t, shared, before)
}

// treeRaceRounds is one process of the concurrent tree test. It counts
// every entry of its own that went missing while granted, every one that
// came back after a revoke, and every grant or revoke that failed, and
// reinstalls its sandbox after a failure so the rounds go on.
func treeRaceRounds(t *testing.T, spec string) {
	parts := strings.Split(spec, "|")
	if len(parts) != 3 {
		t.Fatalf("%s=%q", treeRaceChild, spec)
	}
	dir, target := parts[0], parts[1]
	rounds, err := strconv.Atoi(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	in := installBeside(t, dir)
	id, err := identity.FileKey(target)
	if err != nil {
		t.Fatal(err)
	}
	paths, folders := treeObjects(t, target)
	var lost, resurrected, failed int
	var notes []string
	note := func(count *int, format string, args ...any) {
		*count++
		if len(notes) < 12 {
			notes = append(notes, fmt.Sprintf(format, args...))
		}
	}
	holdsAll := func(when string) {
		for _, p := range paths {
			ok, err := explicitGrant(p, "", in.sid, Modify, folders[p])
			if err != nil {
				note(&failed, "%s: read %s: %v", when, p, err)
			} else if !ok {
				note(&lost, "%s: %s lost this sandbox's Modify entry", when, p)
			}
		}
	}
	holdsNone := func(when string) {
		holders, err := Holders(target, in.sid)
		if err != nil {
			note(&failed, "%s: %v", when, err)
		} else if len(holders) > 0 {
			note(&resurrected, "%s: %d paths name this sandbox after its revoke, first %s", when, len(holders), holders[0])
		}
	}
	remove := func() error {
		var err error
		for range 5 {
			if _, err = Remove(in.manifest, true); err == nil {
				return nil
			}
			time.Sleep(10 * time.Millisecond)
		}
		return err
	}
	restart := func(what string, round int, err error) bool {
		// A read-back that differs from the list this edit wrote is
		// another process's write built from an older read: the entry the
		// edit wrote, or another sandbox's, is gone.
		count := &failed
		if strings.Contains(err.Error(), "readback") {
			count = &lost
		}
		note(count, "round %d, %s: %v", round, what, err)
		if err := remove(); err != nil {
			note(&failed, "round %d, removal after a failure: %v", round, err)
			return false
		}
		if err := in.install(); err != nil {
			note(&failed, "round %d, reinstall: %v", round, err)
			return false
		}
		return true
	}
	for round := 0; round < rounds; round++ {
		holdsNone(fmt.Sprintf("round %d, before the grant", round))
		if err := GrantLive(in.manifest, Grant{Path: target, Access: Modify}, id); err != nil {
			if !restart("the live grant", round, err) {
				break
			}
			continue
		}
		holdsAll(fmt.Sprintf("round %d, after the grant", round))
		time.Sleep(time.Duration(round%3) * time.Millisecond)
		holdsAll(fmt.Sprintf("round %d, before the revoke", round))
		if _, err := RevokeLive(in.manifest, target, id); err != nil {
			if !restart("the live revoke", round, err) {
				break
			}
			continue
		}
		holdsNone(fmt.Sprintf("round %d, after the revoke", round))
		time.Sleep(time.Duration(round%3) * time.Millisecond)
		holdsNone(fmt.Sprintf("round %d, later", round))
	}
	if err := remove(); err != nil {
		note(&failed, "the last removal: %v", err)
	}
	if lost+resurrected+failed > 0 {
		t.Fatalf("lost %d, resurrected %d, failed %d:\n%s", lost, resurrected, failed, strings.Join(notes, "\n"))
	}
}

// treeRevokeChild names the variable that runs
// TestARevokedModifyEntryStaysRevoked's second process:
// "<manifest>|<granted folder>|<file identity>".
const treeRevokeChild = "OA_SANDBOX_TREE_REVOKE"

// TestARevokedModifyEntryStaysRevoked: sandbox A holds Modify on a shared
// folder. Sandbox B starts a live grant of the same folder and reads the
// folder's access list, A's entry still in it. Another process then revokes
// A's grant. B's write must not bring A's Modify entry back: A's manifest no
// longer records it, and nothing would ever take it away. The revoke waits
// for the folder's edit lock that B holds, and B's grant completes (KIT-S7,
// KIT-S8).
func TestARevokedModifyEntryStaysRevoked(t *testing.T) {
	if spec := os.Getenv(treeRevokeChild); spec != "" {
		treeRevoke(t, spec)
		return
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(root, "shared")
	write(t, filepath.Join(shared, "f.txt"), "x")
	write(t, filepath.Join(shared, "sub", "g.txt"), "x")
	before := treeSnapshots(t, shared)
	id, err := identity.FileKey(shared)
	if err != nil {
		t.Fatal(err)
	}
	a := installBeside(t, filepath.Join(root, "a"))
	if err := GrantLive(a.manifest, Grant{Path: shared, Access: Modify}, id); err != nil {
		t.Fatal(err)
	}
	b := installBeside(t, filepath.Join(root, "b"))

	child := exec.Command(os.Args[0], "-test.run=^TestARevokedModifyEntryStaysRevoked$", "-test.count=1", "-test.v")
	child.Env = append(os.Environ(), fmt.Sprintf("%s=%s|%s|%s", treeRevokeChild, a.manifest, shared, id))
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	child.Stderr = child.Stdout
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(stdout)
	var output strings.Builder
	for {
		line, err := lines.ReadString('\n')
		output.WriteString(line)
		if strings.TrimSpace(line) == "ready" {
			break
		}
		if err != nil {
			t.Fatalf("the revoking process never got ready: %v\n%s", err, output.String())
		}
	}
	rest := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(lines)
		rest <- string(b)
	}()
	done := make(chan error, 1)
	go func() {
		out := <-rest
		output.WriteString(out)
		done <- child.Wait()
	}()

	var revoked, fired bool
	var revokeErr error
	afterStep = func(at string) error {
		if at != "tree object read" || fired {
			return nil
		}
		fired = true
		if _, err := io.WriteString(stdin, "go\n"); err != nil {
			return err
		}
		select {
		case revokeErr = <-done:
			revoked = true
		case <-time.After(time.Second): // the scenario's window for A inside B's edit; A may also end after it
		}
		return nil
	}
	grantErr := GrantLive(b.manifest, Grant{Path: shared, Access: ReadExecute}, id)
	afterStep = nil
	if !fired {
		t.Fatal("B's tree edit never read an access list")
	}
	if !revoked {
		revokeEnd := time.Now().Add(10 * time.Minute)
		if end, ok := t.Deadline(); ok {
			revokeEnd = end.Add(-time.Second)
		}
		select {
		case revokeErr = <-done:
		case <-time.After(time.Until(revokeEnd)):
			t.Fatal("A's revoke never ended")
		}
	}
	if revokeErr != nil {
		t.Errorf("A's revoke: %v\n%s", revokeErr, output.String())
	}
	if revoked {
		t.Errorf("A's revoke of the shared folder finished while B held the folder's edit lock")
	}
	if grantErr != nil {
		t.Errorf("B's live grant: %v", grantErr)
	}
	if holders, err := Holders(shared, a.sid); err != nil || len(holders) > 0 {
		t.Errorf("A's revoked Modify entry came back on %v (%v)", holders, err)
	}
	if grantErr == nil {
		paths, folders := treeObjects(t, shared)
		for _, p := range paths {
			if ok, err := explicitGrant(p, "", b.sid, ReadExecute, folders[p]); err != nil || !ok {
				t.Errorf("%s lost B's entry (%v)", p, err)
			}
		}
	}
	for _, in := range []*installed{b, a} {
		if _, err := Remove(in.manifest, true); err != nil {
			t.Errorf("remove %s: %v", in.manifest, err)
		}
	}
	sameTreeSnapshots(t, shared, before)
}

// treeRevoke is A's revoking process: it says ready, waits for a line, then
// revokes A's grant of the shared folder live.
func treeRevoke(t *testing.T, spec string) {
	parts := strings.Split(spec, "|")
	if len(parts) != 3 {
		t.Fatalf("%s=%q", treeRevokeChild, spec)
	}
	fmt.Println("ready")
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if _, err := RevokeLive(parts[0], parts[1], parts[2]); err != nil {
		t.Fatal(err)
	}
}

// TestATreeEditKeepsAnotherSandboxsEntryAndRefusesOtherChanges: between a
// tree edit's capture and its write, another sandbox's entry put on an
// object stays through a grant and a revoke, and the object keeps its
// captured form around it; any other change refuses the grant (KIT-S2).
func TestATreeEditKeepsAnotherSandboxsEntryAndRefusesOtherChanges(t *testing.T) {
	r := newRig(t)
	child := filepath.Join(r.engine, "sub", "b.txt")
	before := treeSnapshots(t, r.engine)
	own, err := deriveSID("oa.tree-edit-own")
	if err != nil {
		t.Fatal(err)
	}
	other, err := deriveSID("oa.tree-edit-other")
	if err != nil {
		t.Fatal(err)
	}
	const person = "S-1-5-21-1-2-3-1000"
	edit := func(change func(string) (string, error)) {
		t.Helper()
		if _, err := rewriteDACL(child, "", time.Now().Add(editLockWait), change); err != nil {
			t.Fatal(err)
		}
	}
	run := func(mode string, between func()) error {
		t.Helper()
		held, err := captureTree(r.engine, "", Modify, true, mode)
		if err != nil {
			t.Fatal(err)
		}
		defer held.close()
		between()
		_, err = held.apply(own, mode, time.Now().Add(editLockWait))
		return err
	}
	holds := func(sid string) bool {
		t.Helper()
		_, _, list, err := readSecurity(child, "")
		if err != nil {
			t.Fatal(err)
		}
		return hasAttributeEntry(list, sid)
	}
	if err := run("grant", func() { edit(func(d string) (string, error) { return withAttributeACE(d, other.String()) }) }); err != nil {
		t.Fatalf("a grant over another sandbox's new entry: %v", err)
	}
	if ok, err := explicitGrant(child, "", own.String(), Modify, false); err != nil || !ok || !holds(other.String()) {
		t.Fatalf("after the grant: own %v (%v), other's entry %v", ok, err, holds(other.String()))
	}
	if err := run("revoke", func() { edit(func(d string) (string, error) { return withoutExplicit(d, other.String(), true) }) }); err != nil {
		t.Fatalf("a revoke over another sandbox's removed entry: %v", err)
	}
	if holds(other.String()) {
		t.Fatal("the revoke brought back the entry another sandbox removed")
	}
	sameTreeSnapshots(t, r.engine, before)
	err = run("grant", func() { edit(func(d string) (string, error) { return withAttributeACE(d, person) }) })
	if err == nil || !strings.Contains(err.Error(), "changed after its tree was captured") {
		t.Fatalf("a grant over a change to the person's entries: %v", err)
	}
	if err := run("revoke", func() {}); err != nil {
		t.Fatal(err)
	}
	if !holds(person) {
		t.Fatal("the revoke lost the person's entry")
	}
	edit(func(d string) (string, error) { return withoutExplicit(d, person, true) })
	sameTreeSnapshots(t, r.engine, before)
}

// TestABusyTreeEditEndsAndIsFinishedLater: an object's edit lock held past
// a grant's deadline ends the grant with ErrBusy after editLockFloor, that
// object unwritten; the captured edit stays in the manifest and Remove
// finishes it (KIT-S2, KIT-S7).
func TestABusyTreeEditEndsAndIsFinishedLater(t *testing.T) {
	r := newRig(t)
	child := filepath.Join(r.engine, "sub", "b.txt")
	before := treeSnapshots(t, r.engine)
	f, err := openACL(child, false, "")
	if err != nil {
		t.Fatal(err)
	}
	key, err := (handleSecurity{f}).Key()
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	taken, stop, released := make(chan error), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(released)
		release, err := lockEdit(key, time.Now().Add(editLockWait))
		taken <- err
		if err != nil {
			return
		}
		<-stop
		release()
	}()
	if err := <-taken; err != nil {
		t.Fatal(err)
	}
	s, err := Begin(r.manifest, r.profile)
	if err != nil {
		t.Fatal(err)
	}
	s.deadline = time.Now()
	start := time.Now()
	err = s.Grant(Grant{Path: r.engine, Access: Modify})
	waited := time.Since(start)
	sid := s.SID()
	s.Close()
	if !errors.Is(err, ErrBusy) || waited < editLockFloor/2 {
		close(stop)
		t.Fatalf("a grant past its deadline with an object's lock held: %v after %s", err, waited)
	}
	// The write of its folder may have rewritten it (protectedExplicit);
	// the grant itself never reached it.
	if _, dacl, list, err := readSecurity(child, ""); err != nil || namesSID(list, sid) {
		close(stop)
		t.Fatalf("the object whose lock was held was granted: %q (%v)", dacl, err)
	}
	disk, err := readManifestDisk(r.manifest)
	if err != nil || disk.TreeEdit == nil {
		close(stop)
		t.Fatalf("the captured edit left the manifest: %v", err)
	}
	close(stop)
	<-released
	if _, err := Remove(r.manifest, false); err != nil {
		t.Fatal(err)
	}
	sameTreeSnapshots(t, r.engine, before)
}

// TestReshapedKeepsTheCapturedForm: app container entries of a rewritten
// list go into the captured list's form, after its explicit entries.
func TestReshapedKeepsTheCapturedForm(t *testing.T) {
	const pkg = "S-1-15-2-1-2-3-4-5-6-7"
	before := "D:(A;;FA;;;BA)(A;ID;FA;;;SY)(A;ID;0x1200a9;;;S-1-15-2-9-9-9-9-9-9-9)"
	current := "D:P(A;;FA;;;BA)(A;;FA;;;SY)(A;;0x100080;;;" + pkg + ")"
	got, err := reshaped(before, current)
	if want := "D:(A;;FA;;;BA)(A;;0x100080;;;" + pkg + ")(A;ID;FA;;;SY)"; err != nil || got != want {
		t.Fatalf("reshaped %q (%v), want %q", got, err, want)
	}
	if got, err := reshaped(before, current+"(D;;FA;;;"+pkg+")"); err != nil || got != current+"(D;;FA;;;"+pkg+")" {
		t.Fatalf("a deny entry: %q (%v)", got, err)
	}
	for sid, want := range map[string]bool{pkg: true, "S-1-15-2-1": false, "AC": false, "S-1-15-3-1024": false, "S-1-15-2-1-2-3-4-5-6-7-8": false} {
		if isPackageSID(sid) != want {
			t.Errorf("isPackageSID(%q) = %v", sid, !want)
		}
	}
}
