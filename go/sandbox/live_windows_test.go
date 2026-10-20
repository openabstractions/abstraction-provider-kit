//go:build windows

package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

// TestGrantLiveWhileLaunched: a grant added while a launch holds the
// sandbox is recorded with its snapshot, carried by the path's tree and
// removed with the rest; Setup still waits for the launch (KIT-S8).
func TestGrantLiveWhileLaunched(t *testing.T) {
	r := newRig(t)
	before, err := snapshot(r.outside)
	if err != nil {
		t.Fatal(err)
	}
	r.install(t)
	l, err := Prepare(r.manifest, r.grants())
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity.FileKey(r.outside)
	if err != nil {
		t.Fatal(err)
	}
	if err := GrantLive(r.manifest, Grant{Path: r.outside, Access: Modify}, "wrong"); err == nil {
		t.Fatal("a live grant of another file identity applied")
	}
	if err := GrantLive(r.manifest, Grant{Path: r.outside, Access: Modify}, id); err != nil {
		t.Fatal(err)
	}
	m, err := ReadManifest(r.manifest)
	if err != nil {
		t.Fatal(err)
	}
	if m.Phase != PhaseReady {
		t.Fatalf("phase %s after a live grant", m.Phase)
	}
	found := false
	for _, e := range m.Grants {
		if e.Path == r.outside {
			found = e.Applied && e.Before == before && e.Access == Modify
		}
	}
	if !found {
		t.Fatalf("the live grant is not recorded with its snapshot: %+v", m.Grants)
	}
	if ok, err := reaches(filepath.Join(r.outside, "d.txt"), m.SID, Modify); err != nil || !ok {
		t.Fatalf("a file in the live grant does not carry it: %v %v", ok, err)
	}
	if _, err := Begin(r.manifest, r.profile); !errors.Is(err, ErrInUse) {
		t.Fatalf("Setup during a launch: %v", err)
	}
	l.Close()
	r.removeAll(t, m.SID)
}

// TestAHardLinkedFileIsGivenReadOnly: a file in a Modify grant that has
// another name outside the grant shares one access list with it, and is
// given read-execute alone; removal restores it (KIT-S2).
func TestAHardLinkedFileIsGivenReadOnly(t *testing.T) {
	r := newRig(t)
	outside := filepath.Join(r.outside, "store.bin")
	write(t, outside, "shared")
	linked := filepath.Join(r.state, "linked.bin")
	if err := os.Link(outside, linked); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	before, err := snapshot(outside)
	if err != nil {
		t.Fatal(err)
	}
	r.install(t)
	m, err := ReadManifest(r.manifest)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := reaches(outside, m.SID, Modify); err != nil || ok {
		t.Fatalf("the box may change a file outside its grant through a hard link: %v %v", ok, err)
	}
	if ok, err := reaches(linked, m.SID, ReadExecute); err != nil || !ok {
		t.Fatalf("the hard-linked file is not readable in the grant: %v %v", ok, err)
	}
	if ok, err := reaches(filepath.Join(r.state, "cache", "c.txt"), m.SID, Modify); err != nil || !ok {
		t.Fatalf("a plain file lost its Modify grant: %v %v", ok, err)
	}
	r.removeAll(t, m.SID)
	after, err := snapshot(outside)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the shared access list changed:\n%s\n%s", before, after)
	}
}

// TestAStoppedLiveGrantIsRestored: a live grant that stops after its phase
// or its record refuses launches until Remove restores every access list
// from the manifest's snapshots (KIT-S8, KIT-S4). One that fails after its
// grant applied in full leaves a ready sandbox.
func TestAStoppedLiveGrantIsRestored(t *testing.T) {
	crash := errors.New("the live grant stopped here")
	for _, at := range []string{"granting", "recorded", "applied"} {
		t.Run(at, func(t *testing.T) {
			r := newRig(t)
			r.install(t)
			m, err := ReadManifest(r.manifest)
			if err != nil {
				t.Fatal(err)
			}
			id, err := identity.FileKey(r.outside)
			if err != nil {
				t.Fatal(err)
			}
			afterStep = func(step string) error {
				if step == at {
					return crash
				}
				return nil
			}
			err = GrantLive(r.manifest, Grant{Path: r.outside, Access: Modify}, id)
			afterStep = nil
			if !errors.Is(err, crash) {
				t.Fatalf("the live grant did not stop: %v", err)
			}
			l, err := Prepare(r.manifest, nil)
			l.Close()
			if at == "applied" && err != nil || at != "applied" && !errors.Is(err, ErrBusy) {
				t.Fatalf("a launch after a live grant stopped at %s: %v", at, err)
			}
			r.removeAll(t, m.SID)
		})
	}
}

// TestRevokeLiveWhileLaunched: a grant taken back while a launch holds the
// sandbox leaves the manifest, its path's access list equals its snapshot
// and no path below names the container; the rest stays granted and Setup
// still waits for the launch (KIT-S8). A grant that holds or lies in another
// recorded folder grant, an ancestor's Attributes entry and a path no grant
// records are refused with no change.
func TestRevokeLiveWhileLaunched(t *testing.T) {
	r := newRig(t)
	before, err := snapshot(r.outside)
	if err != nil {
		t.Fatal(err)
	}
	r.install(t)
	l, err := Prepare(r.manifest, r.grants())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	id, err := identity.FileKey(r.outside)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RevokeLive(r.manifest, r.outside, id); !errors.Is(err, ErrNotGranted) {
		t.Fatalf("a revoke of a path no grant records: %v", err)
	}
	if err := GrantLive(r.manifest, Grant{Path: r.outside, Access: Modify}, id); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(r.state, "cache")
	nestedID, err := identity.FileKey(nested)
	if err != nil {
		t.Fatal(err)
	}
	if err := GrantLive(r.manifest, Grant{Path: nested, Access: Modify}, nestedID); err != nil {
		t.Fatal(err)
	}
	m, err := ReadManifest(r.manifest)
	if err != nil {
		t.Fatal(err)
	}
	stateID, err := identity.FileKey(r.state)
	if err != nil {
		t.Fatal(err)
	}
	for _, refused := range []struct{ path, id string }{{nested, nestedID}, {r.state, stateID}} {
		if _, err := RevokeLive(r.manifest, refused.path, refused.id); err == nil {
			t.Fatalf("a revoke of %s, which a nested grant shares, applied", refused.path)
		}
	}
	for _, e := range m.Grants {
		if e.Access == Attributes {
			if _, err := RevokeLive(r.manifest, e.Path, e.ID); err == nil {
				t.Fatalf("a revoke of the ancestor entry %s applied", e.Path)
			}
			break
		}
	}
	after, err := ReadManifest(r.manifest)
	if err != nil || after.Phase != PhaseReady || len(after.Grants) != len(m.Grants) {
		t.Fatalf("a refused revoke changed the manifest: %+v %v", after, err)
	}
	removal, err := RevokeLive(r.manifest, r.outside, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(removal.Changed) != 0 || len(removal.Revoked) != 1 {
		t.Fatalf("revoke %+v", removal)
	}
	if now, err := snapshot(r.outside); err != nil || now != before {
		t.Fatalf("the revoked path's access list differs from its snapshot (%v):\n%s\n%s", err, before, now)
	}
	if holders, err := Holders(r.outside, m.SID); err != nil || len(holders) != 0 {
		t.Fatalf("paths still naming the container after the revoke: %v %v", holders, err)
	}
	if m, err = ReadManifest(r.manifest); err != nil || m.Phase != PhaseReady {
		t.Fatalf("manifest after a revoke: %+v %v", m, err)
	}
	for _, e := range m.Grants {
		if e.ID == id {
			t.Fatalf("the revoked grant is still recorded: %+v", e)
		}
	}
	if ok, err := reaches(filepath.Join(r.engine, "a.txt"), m.SID, ReadExecute); err != nil || !ok {
		t.Fatalf("another grant was lost with the revoke: %v %v", ok, err)
	}
	if _, err := Begin(r.manifest, r.profile); !errors.Is(err, ErrInUse) {
		t.Fatalf("Setup during a launch: %v", err)
	}
	l.Close()
	r.removeAll(t, m.SID)
}

// TestAStoppedLiveRevokeIsRestored: a live revoke that stops after its
// phase, or after its access lists changed, refuses launches until Remove
// restores every access list from the manifest's snapshots (KIT-S8, KIT-S4).
func TestAStoppedLiveRevokeIsRestored(t *testing.T) {
	crash := errors.New("the live revoke stopped here")
	for _, at := range []string{"revoking", "tree captured", "revoked"} {
		t.Run(at, func(t *testing.T) {
			r := newRig(t)
			before, err := snapshot(r.state)
			if err != nil {
				t.Fatal(err)
			}
			r.install(t)
			m, err := ReadManifest(r.manifest)
			if err != nil {
				t.Fatal(err)
			}
			id, err := identity.FileKey(r.state)
			if err != nil {
				t.Fatal(err)
			}
			afterStep = func(step string) error {
				if step == at {
					return crash
				}
				return nil
			}
			_, err = RevokeLive(r.manifest, r.state, id)
			afterStep = nil
			if !errors.Is(err, crash) {
				t.Fatalf("the live revoke did not stop: %v", err)
			}
			l, err := Prepare(r.manifest, nil)
			l.Close()
			if !errors.Is(err, ErrBusy) {
				t.Fatalf("a launch after a live revoke stopped at %s: %v", at, err)
			}
			r.removeAll(t, m.SID)
			if after, err := snapshot(r.state); err != nil || after != before {
				t.Fatalf("the access list after removal differs (%v):\n%s\n%s", err, before, after)
			}
		})
	}
}

// ancestorRaceChild names the variable that runs
// TestConcurrentLiveGrantsKeepEachOthersAncestorEntries as one of its two
// processes: "<shared folder>|<index>|<rounds>".
const ancestorRaceChild = "OA_SANDBOX_ANCESTOR_RACE"

// TestConcurrentLiveGrantsKeepEachOthersAncestorEntries: two processes
// install, grant live and remove sandboxes under one shared folder at once,
// so both edit that folder's access list and every one above it. Each
// process's Attributes entry stays on the shared folder from its live grant
// until its removal, neither grant nor removal fails its read-back, and the
// shared folder ends with the access list it started with (KIT-S7, KIT-S8).
func TestConcurrentLiveGrantsKeepEachOthersAncestorEntries(t *testing.T) {
	if spec := os.Getenv(ancestorRaceChild); spec != "" {
		ancestorRaceRounds(t, spec)
		return
	}
	shared, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	before, err := snapshot(shared)
	if err != nil {
		t.Fatal(err)
	}
	const children, rounds = 2, 25
	cmds := make([]*exec.Cmd, children)
	outs := make([]*bytes.Buffer, children)
	for i := range cmds {
		outs[i] = &bytes.Buffer{}
		cmds[i] = exec.Command(os.Args[0], "-test.run=^TestConcurrentLiveGrantsKeepEachOthersAncestorEntries$", "-test.count=1", "-test.v")
		cmds[i].Env = append(os.Environ(), fmt.Sprintf("%s=%s|%d|%d", ancestorRaceChild, shared, i, rounds))
		cmds[i].Stdout, cmds[i].Stderr = outs[i], outs[i]
		if err := cmds[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	failed := false
	for i, c := range cmds {
		if err := c.Wait(); err != nil {
			failed = true
			t.Errorf("process %d: %v\n%s", i, err, outs[i])
		}
	}
	if failed {
		t.FailNow()
	}
	after, err := snapshot(shared)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the shared folder's access list changed:\n%s\n%s", before, after)
	}
}

// ancestorRaceRounds is one process of the concurrent test: rounds of
// install, live grant and removal of a sandbox under the shared folder, with
// one profile throughout, checking its own entry on the shared folder.
func ancestorRaceRounds(t *testing.T, spec string) {
	parts := strings.Split(spec, "|")
	if len(parts) != 3 {
		t.Fatalf("%s=%q", ancestorRaceChild, spec)
	}
	shared := parts[0]
	rounds, err := strconv.Atoi(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	profile := testProfile(t)
	holds := func(m *Manifest, when string) {
		t.Helper()
		_, _, list, err := readSecurity(shared, "")
		if err != nil {
			t.Fatal(err)
		}
		if !hasAttributeEntry(list, m.SID) {
			t.Fatalf("%s the shared folder lost this sandbox's Attributes entry", when)
		}
	}
	for round := 0; round < rounds; round++ {
		dir := filepath.Join(shared, fmt.Sprintf("p%s-%d", parts[1], round))
		manifest, engine, outside := filepath.Join(dir, "sandbox.json"), filepath.Join(dir, "engine"), filepath.Join(dir, "outside")
		write(t, filepath.Join(engine, "a.txt"), "x")
		write(t, filepath.Join(outside, "d.txt"), "x")
		s, err := Begin(manifest, profile)
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if err := s.Grant(Grant{Path: engine, Access: ReadExecute}); err != nil {
			s.Close()
			t.Fatalf("round %d: %v", round, err)
		}
		if err := s.Commit(); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		id, err := identity.FileKey(outside)
		if err != nil {
			t.Fatal(err)
		}
		if err := GrantLive(manifest, Grant{Path: outside, Access: ReadExecute}, id); err != nil {
			t.Fatalf("round %d: the live grant: %v", round, err)
		}
		m, err := ReadManifest(manifest)
		if err != nil {
			t.Fatal(err)
		}
		holds(m, fmt.Sprintf("round %d, after the live grant:", round))
		time.Sleep(time.Duration(round%4) * time.Millisecond)
		holds(m, fmt.Sprintf("round %d, before removal:", round))
		if _, err := Remove(manifest, true); err != nil {
			t.Fatalf("round %d: the removal: %v", round, err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
}
