package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	"golang.org/x/sys/windows"
)

// machineRig replaces the machine sandbox folder and the two roots with
// folders of this test, and puts them back when it ends.
type machineRig struct {
	machine string
	roots   []string
}

func newMachineRig(t *testing.T) *machineRig {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &machineRig{machine: filepath.Join(dir, "machine", "sandbox"), roots: []string{filepath.Join(dir, "drive"), filepath.Join(dir, "Users")}}
	mkdirs(t, filepath.Join(m.machine, accountsName), m.roots[0], m.roots[1])
	saved, savedTrusted := rootOps, trustedOwner
	rootOps.machine = func() (string, error) { return m.machine, nil }
	rootOps.roots = func() ([]string, error) { return slices.Clone(m.roots), nil }
	rootOps.prepare = func(string) ([]string, error) { return nil, nil }
	user := userSID(t)
	trustedOwner = func(owner string) bool { return owner == user }
	rootOps.elevated = func() bool { return true }
	t.Cleanup(func() { rootOps, trustedOwner = saved, savedTrusted })
	return m
}

func (m *machineRig) record(t *testing.T) []string {
	t.Helper()
	r, err := readRootRecord(m.machine)
	if err != nil {
		t.Fatal(err)
	}
	return r.Granted
}

func (m *machineRig) present(t *testing.T, sid string) []bool {
	t.Helper()
	var out []bool
	for _, root := range m.roots {
		ok, err := rootEntryPresent(root, sid)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ok)
	}
	return out
}

// TestRootEntriesFollowTheDeclarationsAndRepairAFailedRevoke: an install
// grants the root entry to each declaring app's capability alone and takes
// back the entry every container carried before 0.9.0 and that of an app
// its record lists and no declaration names. A revoke made to fail on one
// root returns an error naming that root, and the record keeps the SID; the
// next install removes the entry; a revoke that succeeds deletes the record
// (KIT-S7, KIT-S9).
func TestRootEntriesFollowTheDeclarationsAndRepairAFailedRevoke(t *testing.T) {
	m := newMachineRig(t)
	rootOps.elevated = func() bool { return false }
	if _, _, err := GrantRootAttributes(nil); !errors.Is(err, errAdministrator) {
		t.Fatalf("an unelevated grant: %v", err)
	}
	if _, _, err := RevokeRootAttributes(nil); !errors.Is(err, errAdministrator) {
		t.Fatalf("an unelevated revoke: %v", err)
	}
	rootOps.elevated = func() bool { return true }
	declared, err := supervision.AppCapabilitySID("kit-test-declared")
	if err != nil {
		t.Fatal(err)
	}
	gone, err := supervision.AppCapabilitySID("kit-test-gone")
	if err != nil {
		t.Fatal(err)
	}
	if declared == gone || !isDerivedCapability(declared) {
		t.Fatalf("capabilities %s %s", declared, gone)
	}
	for _, root := range m.roots {
		for _, sid := range []string{legacyRootCapabilitySID, gone} {
			if _, err := grantRootEntry(root, sid); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writeRootRecord(m.machine, []string{gone}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := GrantRootAttributes([]string{declared}); err != nil {
		t.Fatal(err)
	}
	if got := m.record(t); !slices.Equal(got, []string{declared}) {
		t.Fatalf("record %v", got)
	}
	for sid, want := range map[string]bool{declared: true, gone: false, legacyRootCapabilitySID: false} {
		if got := m.present(t, sid); !slices.Equal(got, []bool{want, want}) {
			t.Fatalf("%s present %v, want %v", sid, got, want)
		}
	}
	if _, _, err := GrantRootAttributes([]string{"S-1-5-18"}); err == nil {
		t.Fatal("a grant to an account SID was accepted")
	}

	// The revoke fails on the second root.
	revoke := rootOps.revoke
	rootOps.revoke = func(path, sid string) (bool, error) {
		if path == m.roots[1] {
			return false, errors.New("access denied")
		}
		return revoke(path, sid)
	}
	_, _, err = RevokeRootAttributes([]string{declared})
	rootOps.revoke = revoke
	if err == nil || !strings.Contains(err.Error(), m.roots[1]) || !strings.Contains(err.Error(), declared) {
		t.Fatalf("a failed revoke: %v", err)
	}
	if got := m.present(t, declared); !slices.Equal(got, []bool{false, true}) {
		t.Fatalf("after the failed revoke %v", got)
	}
	if got := m.record(t); !slices.Equal(got, []string{declared}) {
		t.Fatalf("the record after the failed revoke %v", got)
	}

	// The next install declares nothing; it repairs the failed revoke.
	if _, _, err := GrantRootAttributes(nil); err != nil {
		t.Fatal(err)
	}
	if got := m.present(t, declared); !slices.Equal(got, []bool{false, false}) {
		t.Fatalf("after the repair %v", got)
	}
	if got := m.record(t); len(got) != 0 {
		t.Fatalf("the record after the repair %v", got)
	}
	if _, _, err := GrantRootAttributes([]string{declared}); err != nil {
		t.Fatal(err)
	}
	report, _, err := RevokeRootAttributes(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(report, func(e RootEntry) bool { return e.SID == declared && e.Changed }) {
		t.Fatalf("the revoke reported %+v", report)
	}
	if _, err := os.Stat(filepath.Join(m.machine, rootRecordName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record after a whole revoke: %v", err)
	}
	present, err := RootAttributesPresent([]string{declared})
	if err != nil || len(present) != 2 || present[0].Present || present[1].Present {
		t.Fatalf("present %+v, %v", present, err)
	}

	// An unreadable record: the next install takes back every exact root
	// entry of a capability no declaration names.
	if _, _, err := GrantRootAttributes([]string{declared, gone}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.machine, rootRecordName), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := GrantRootAttributes([]string{declared}); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("an unreadable record is not reported: %v", err)
	}
	if got := m.present(t, gone); !slices.Equal(got, []bool{false, false}) {
		t.Fatalf("an unrecorded capability's entry after an unreadable record: %v", got)
	}
	if got := m.record(t); !slices.Equal(got, []string{declared}) {
		t.Fatalf("the rewritten record %v", got)
	}
	if _, _, err := RevokeRootAttributes(nil); err != nil {
		t.Fatal(err)
	}
}

// rootAttributesChild opens each folder OA_ROOTS names for its attributes
// alone and prints one word per folder.
func rootAttributesChild() {
	var out []string
	for _, p := range strings.Split(os.Getenv("OA_ROOTS"), ";") {
		name, _ := windows.UTF16PtrFromString(p)
		h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			out = append(out, "denied")
			continue
		}
		windows.CloseHandle(h)
		out = append(out, "read")
	}
	fmt.Println(strings.Join(out, " "))
}

// TestABoxReadsARootOnlyThroughItsDeclaredCapability: a contained start
// reads the attributes of a folder whose root entry names its capability.
// The same start without the capability, or with a fresh capability no entry
// names, cannot; neither can read the system drive's root or the profiles
// folder (KIT-S7, FAC-P3).
func TestABoxReadsARootOnlyThroughItsDeclaredCapability(t *testing.T) {
	r := newRig(t)
	exe := childBinary(t, r)
	r.install(t)
	l, err := Prepare(r.manifest, []Grant{{Path: exe, Access: ReadExecute}})
	if err != nil {
		t.Fatal(err)
	}
	sid := l.SID
	l.Close()
	defer r.removeAll(t, sid)
	declared, err := supervision.AppCapabilitySID("kit-test-reader")
	if err != nil {
		t.Fatal(err)
	}
	fresh := fmt.Sprintf("kit-test-fresh-%d", os.Getpid())
	stand := filepath.Join(r.outside, "root")
	mkdirs(t, stand)
	if _, err := grantRootEntry(stand, declared); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := revokeRootEntry(stand, declared); err != nil {
			t.Error(err)
		}
	}()
	real, err := AttributeRoots()
	if err != nil {
		t.Fatal(err)
	}
	roots := append([]string{stand}, real...)
	for _, c := range []struct {
		name, app, want string
	}{
		{"declared", "kit-test-reader", "read denied denied"},
		{"none", "", "denied denied denied"},
		{"fresh", fresh, "denied denied denied"},
	} {
		var out bytes.Buffer
		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		p, err := supervision.Start(ctx, supervision.Options{Executable: exe, Dir: filepath.Dir(exe),
			Env:    append(os.Environ(), "OA_SANDBOX_CHILD=root-attributes", "OA_ROOTS="+strings.Join(roots, ";")),
			Stdout: outW, ForceTimeout: 5 * time.Second, Container: sid, AppCapability: c.app})
		outW.Close()
		if err != nil {
			outR.Close()
			cancel()
			t.Fatalf("%s: %v", c.name, err)
		}
		_, _ = out.ReadFrom(outR)
		outR.Close()
		code, err := p.Wait()
		cancel()
		if err != nil || code != 0 {
			t.Fatalf("%s: exit %d, %v (%s)", c.name, code, err, out.String())
		}
		if got := strings.TrimSpace(out.String()); got != c.want {
			t.Fatalf("%s: the box read %q, want %q", c.name, got, c.want)
		}
	}
}

// TestSweepTakesBackEveryRecordedSandbox: a sandbox set up while the
// machine sandbox folder exists is listed in the account's record. A sweep,
// as an elevated removal runs it, removes every entry naming that
// container, on the granted folders, inside them, on a file created inside
// a folder grant after the grant and on a granted ancestor, and changes no
// other entry (KIT-S9).
func TestSweepTakesBackEveryRecordedSandbox(t *testing.T) {
	m := newMachineRig(t)
	r := newRig(t)
	ancestorBefore, err := snapshot(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	outsideBefore, err := snapshot(r.outside)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Begin(r.manifest, r.profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Grant(r.grants()...); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if _, err := s.grantAncestors(r.dir); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	sid := s.SID()
	late := filepath.Join(r.state, "cache", "late", "late.txt")
	write(t, late, "x")
	user := userSID(t)
	data, err := os.ReadFile(filepath.Join(m.machine, accountsName, user, accountRecordName))
	if err != nil {
		t.Fatal(err)
	}
	var record accountRecord
	if err := json.Unmarshal(data, &record); err != nil || !slices.Contains(record.Manifests, r.manifest) {
		t.Fatalf("the account record %s (%v)", data, err)
	}
	holders, err := Holders(r.dir, sid)
	if err != nil || len(holders) == 0 {
		t.Fatalf("holders before the sweep %v, %v", holders, err)
	}
	removals, skipped, err := SweepAccounts()
	if err != nil || len(skipped) != 0 {
		t.Fatalf("the sweep: %v, skipped %v", err, skipped)
	}
	if len(removals) != 1 || removals[0].Profile != r.profile || len(removals[0].Revoked) == 0 {
		t.Fatalf("removals %+v", removals)
	}
	if holders, err := Holders(r.dir, sid); err != nil || len(holders) > 0 {
		t.Fatalf("paths still naming the container after the sweep: %v, %v", holders, err)
	}
	for _, p := range []string{late, filepath.Dir(late), r.dir} {
		sddl, err := snapshot(p)
		if err != nil || strings.Contains(sddl, sid) {
			t.Fatalf("%s after the sweep: %q (%v)", p, sddl, err)
		}
	}
	if after, err := snapshot(r.dir); err != nil || after != ancestorBefore {
		t.Fatalf("the ancestor after the sweep %q, was %q (%v)", after, ancestorBefore, err)
	}
	if after, err := snapshot(r.outside); err != nil || after != outsideBefore {
		t.Fatalf("a folder outside the grants changed: %q (%v)", after, err)
	}
	// The account's own removal still finds its manifest and deletes the
	// profile.
	if _, err := Remove(r.manifest, false); err != nil {
		t.Fatal(err)
	}
	if ProfileExists(sid) {
		t.Fatal("the profile is still there")
	}
}

// TestSweepSkipsWhatAnAccountForged: input an account controls cannot stop
// the removal. A manifest whose SID is not its profile's, a manifest that is
// not one, a non-local path and a folder named for one account and owned by
// another are skipped and named; a manifest that is gone is passed over;
// nothing outside the narrowing changes (KIT-S9).
func TestSweepSkipsWhatAnAccountForged(t *testing.T) {
	m := newMachineRig(t)
	r := newRig(t)
	forged := filepath.Join(r.dir, "forged.json")
	data, _ := json.Marshal(Manifest{Format: manifestFormat, Profile: r.profile, SID: "S-1-15-2-1-2-3-4-5-6-7", Phase: PhaseReady,
		Grants: []Entry{{Path: r.outside, ID: "x", Access: Modify, Tree: true, Before: "D:"}}})
	write(t, forged, string(data))
	garbage := filepath.Join(r.dir, "garbage.json")
	write(t, garbage, "secret text, not JSON")
	before, err := snapshot(r.outside)
	if err != nil {
		t.Fatal(err)
	}
	user := userSID(t)
	own := filepath.Join(m.machine, accountsName, user)
	mkdirs(t, own)
	// A valid profile's manifest naming a path no lookup accepts.
	wild := filepath.Join(r.dir, "wild.json")
	data, _ = json.Marshal(Manifest{Format: manifestFormat, Profile: r.profile, Phase: PhaseReady,
		Grants: []Entry{{Path: `C:\a*b`, ID: "x", Access: Modify, Tree: true, Before: "D:"}}})
	write(t, wild, string(data))
	list, _ := json.Marshal(accountRecord{Format: 1, Manifests: []string{forged, garbage, wild, `\\server\share\sandbox.json`, filepath.Join(r.dir, "gone.json")}})
	write(t, filepath.Join(own, accountRecordName), string(list))
	// A folder named for SYSTEM and owned by this account.
	mkdirs(t, filepath.Join(m.machine, accountsName, "S-1-5-18"))
	removals, skipped, err := SweepAccounts()
	if err != nil {
		t.Fatalf("the sweep failed on forged input: %v", err)
	}
	all := strings.Join(skipped, "\n")
	for _, want := range []string{forged, garbage, "server", "S-1-5-18", `C:\a*b`} {
		if !strings.Contains(all, want) {
			t.Fatalf("skipped %q names no %s", all, want)
		}
	}
	if strings.Contains(all, "gone.json") || strings.Contains(all, "secret") || len(removals) != 1 || len(removals[0].Revoked) != 0 {
		t.Fatalf("skipped %q, removals %+v", all, removals)
	}
	if after, err := snapshot(r.outside); err != nil || after != before {
		t.Fatalf("a forged manifest changed %s: %q (%v)", r.outside, after, err)
	}
}

// TestAnAccountWhoseNameIsTakenRecordsUnderAnother: when the account's own
// name in the accounts folder is taken, the record lives under the next
// name the account owns, and the sweep reads it there (KIT-S9).
func TestAnAccountWhoseNameIsTakenRecordsUnderAnother(t *testing.T) {
	m := newMachineRig(t)
	user := userSID(t)
	write(t, filepath.Join(m.machine, accountsName, user), "taken")
	r := newRig(t)
	r.install(t)
	if _, err := os.Stat(filepath.Join(m.machine, accountsName, user+".1", accountRecordName)); err != nil {
		t.Fatalf("the record under the next name: %v", err)
	}
	removals, _, err := SweepAccounts()
	if err != nil || len(removals) != 1 || removals[0].Profile != r.profile {
		t.Fatalf("the sweep: %+v %v", removals, err)
	}
	m2, err := ReadManifest(r.manifest)
	if err != nil {
		t.Fatal(err)
	}
	r.removeAll(t, m2.SID)
}

// TestAForeignAccountFolderIsMovedAsideAtInstall: every name of an account
// another account took is moved aside by the install's folder preparation,
// and with every name taken a sandbox still starts, unrecorded (KIT-S9).
func TestAForeignAccountFolderIsMovedAsideAtInstall(t *testing.T) {
	m := newMachineRig(t)
	user := userSID(t)
	accounts := filepath.Join(m.machine, accountsName)
	for n := 0; n <= maxAccountFolders; n++ {
		name := user
		if n > 0 {
			name = fmt.Sprintf("%s.%d", user, n)
		}
		write(t, filepath.Join(accounts, name), "taken")
	}
	r := newRig(t)
	r.install(t)
	m2, err := ReadManifest(r.manifest)
	if err != nil {
		t.Fatal(err)
	}
	r.removeAll(t, m2.SID)
	// A folder named for SYSTEM and owned by this account goes aside; this
	// account's own folder stays.
	mkdirs(t, filepath.Join(accounts, "S-1-5-18"), filepath.Join(accounts, user+".9"))
	if _, err := moveAsideForeignAccounts(accounts); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(accounts)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != user+".9" && !strings.Contains(e.Name(), ".untrusted-") {
			t.Fatalf("%s stayed", e.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(accounts, user+".9")); err != nil {
		t.Fatalf("this account's own folder: %v", err)
	}
}

// TestNoMachineFolderRecordsNothing: under a per-user install, with no
// accounts folder, Begin records nothing and creates no machine folder.
func TestNoMachineFolderRecordsNothing(t *testing.T) {
	m := newMachineRig(t)
	if err := os.RemoveAll(filepath.Join(m.machine, accountsName)); err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	r.install(t)
	m2, err := ReadManifest(r.manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(m.machine, accountsName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the accounts folder: %v", err)
	}
	r.removeAll(t, m2.SID)
}

// TestAMachineFolderAnotherAccountMadeRecordsNothing: an accounts folder
// that is not SYSTEM's or Administrators', as another account could make on
// a machine with no per-machine install, receives no record (KIT-S9).
func TestAMachineFolderAnotherAccountMadeRecordsNothing(t *testing.T) {
	m := newMachineRig(t)
	trustedOwner = administrativeOwner
	r := newRig(t)
	r.install(t)
	if _, err := os.Lstat(filepath.Join(m.machine, accountsName, userSID(t))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a record folder in an untrusted accounts folder: %v", err)
	}
	m2, err := ReadManifest(r.manifest)
	if err != nil {
		t.Fatal(err)
	}
	r.removeAll(t, m2.SID)
}

// holdWithoutDelete opens path, a folder or a file, without
// FILE_SHARE_DELETE until the test ends, as another account's program can:
// no one renames or deletes it meanwhile.
func holdWithoutDelete(t *testing.T, path string) {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(h) })
}

// TestAHeldForeignAccountFolderStaysAndFailsNoInstall: an entry of accounts
// named for another account that is held open without FILE_SHARE_DELETE
// cannot be moved aside. The install's folder preparation returns nil,
// leaves the entry in place and returns one note naming it,
// and the machine removal's sweep names it as skipped (ruling 2026-11-26
// item 4). Without a second account, the entry is named for SYSTEM.
func TestAHeldForeignAccountFolderStaysAndFailsNoInstall(t *testing.T) {
	m := newMachineRig(t)
	held := filepath.Join(m.machine, accountsName, "S-1-5-18")
	mkdirs(t, held)
	holdWithoutDelete(t, held)
	notes, err := prepareMachineFolders(m.machine)
	if err != nil {
		t.Fatalf("the install's folder preparation failed: %v", err)
	}
	if info, err := os.Lstat(held); err != nil || !info.IsDir() {
		t.Fatalf("the held entry: %v", err)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], held) || !strings.Contains(notes[0], "could not be moved aside") {
		t.Fatalf("notes %q", notes)
	}
	_, skipped, err := SweepAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(skipped, func(s string) bool { return strings.HasPrefix(s, held+": not that account's folder") }) {
		t.Fatalf("skipped %v names no %s", skipped, held)
	}
}

// TestRemoveMachineRecordsDeletesTheFolderAndNoLinkTarget: a successful
// machine removal deletes the machine sandbox folder with every account's
// folder in it, a read-only record included; it deletes a junction inside
// as itself and leaves what the junction names; the folder above stays
// (ruling 2026-11-26 item 3, KIT-S9).
func TestRemoveMachineRecordsDeletesTheFolderAndNoLinkTarget(t *testing.T) {
	m := newMachineRig(t)
	accounts := filepath.Join(m.machine, accountsName)
	user := userSID(t)
	foreign := filepath.Join(accounts, "S-1-5-18")
	write(t, filepath.Join(foreign, accountRecordName), `{"format":1,"manifests":[]}`)
	write(t, filepath.Join(accounts, user, accountRecordName), `{"format":1,"manifests":[]}`)
	write(t, filepath.Join(m.machine, "roots.json"), `{"format":1,"granted":[]}`)
	readOnly := filepath.Join(accounts, user, "read-only.txt")
	write(t, readOnly, "x")
	if err := os.Chmod(readOnly, 0o400); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(filepath.Dir(m.machine)), "outside")
	keep := filepath.Join(outside, "keep.txt")
	write(t, keep, "kept")
	junction(t, filepath.Join(accounts, user, "link"), outside)
	left, err := RemoveMachineRecords()
	if err != nil || len(left) != 0 {
		t.Fatalf("the removal: %v, left %v", err, left)
	}
	if _, err := os.Lstat(m.machine); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the machine sandbox folder: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(m.machine)); err != nil {
		t.Fatalf("the folder above: %v", err)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "kept" {
		t.Fatalf("the junction's target: %q %v", data, err)
	}
	if left, err := RemoveMachineRecords(); err != nil || len(left) != 0 {
		t.Fatalf("a second removal: %v, left %v", err, left)
	}
}

// TestRemoveMachineRecordsRefusesAForeignParentAndNamesWhatStays: the
// removal refuses before it deletes anything when the folder above the
// machine sandbox folder is not SYSTEM's or Administrators' or is a link;
// an object it cannot delete is named, one line each with the folders that
// still hold it, and everything else goes (ruling 2026-11-26 item 3).
func TestRemoveMachineRecordsRefusesAForeignParentAndNamesWhatStays(t *testing.T) {
	m := newMachineRig(t)
	record := filepath.Join(m.machine, accountsName, userSID(t), accountRecordName)
	write(t, record, `{"format":1,"manifests":[]}`)
	roots := filepath.Join(m.machine, "roots.json")
	write(t, roots, `{"format":1,"granted":[]}`)
	trustedOwner = administrativeOwner
	if _, err := RemoveMachineRecords(); err == nil || !strings.Contains(err.Error(), "not SYSTEM or Administrators") {
		t.Fatalf("a foreign parent: %v", err)
	}
	user := userSID(t)
	trustedOwner = func(owner string) bool { return owner == user }
	linked := filepath.Join(filepath.Dir(filepath.Dir(m.machine)), "linked")
	junction(t, linked, filepath.Dir(m.machine))
	rootOps.machine = func() (string, error) { return filepath.Join(linked, "sandbox"), nil }
	if _, err := RemoveMachineRecords(); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("a linked parent: %v", err)
	}
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("a refused removal deleted %s: %v", record, err)
	}
	rootOps.machine = func() (string, error) { return m.machine, nil }
	holdWithoutDelete(t, record)
	left, err := RemoveMachineRecords()
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 4 || !strings.HasPrefix(left[0], record+": ") || !strings.HasPrefix(left[3], m.machine+": ") {
		t.Fatalf("left %q", left)
	}
	if _, err := os.Lstat(roots); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: %v", roots, err)
	}
}

// TestRemoveMachineRecordsDeletesAFolderAnotherAccountOwns: run elevated, as
// the removal runs, it deletes an account folder and its record that SYSTEM
// owns and whose access list grants no one anything, through the backup and
// restore privileges (ruling 2026-11-26 item 3). Unelevated, no other owner
// can be set and the test is skipped.
func TestRemoveMachineRecordsDeletesAFolderAnotherAccountOwns(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("setting another owner needs an elevated token")
	}
	m := newMachineRig(t)
	foreign := filepath.Join(m.machine, accountsName, "S-1-5-18")
	record := filepath.Join(foreign, accountRecordName)
	write(t, record, `{"format":1,"manifests":[]}`)
	enableBackupRestore()
	sd, err := windows.SecurityDescriptorFromString("O:SYD:P")
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{record, foreign} {
		if err := windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, owner, nil, dacl, nil); err != nil {
			t.Fatal(err)
		}
	}
	left, err := RemoveMachineRecords()
	if err != nil || len(left) != 0 {
		t.Fatalf("the removal: %v, left %v", err, left)
	}
	if _, err := os.Lstat(m.machine); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the machine sandbox folder: %v", err)
	}
}

// TestAKeptCapabilityStaysOnlyOnTheRootsThatHoldIt: a capability the record
// lists, whose app's declaration did not read, keeps its entry on the one
// root that holds it, gains none on the other root and stays in the record.
// The report names where it is present after the grant.
func TestAKeptCapabilityStaysOnlyOnTheRootsThatHoldIt(t *testing.T) {
	m := newMachineRig(t)
	declared, err := supervision.AppCapabilitySID("kit-test-declared")
	if err != nil {
		t.Fatal(err)
	}
	unread, err := supervision.AppCapabilitySID("kit-test-unread")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := grantRootEntry(m.roots[0], unread); err != nil {
		t.Fatal(err)
	}
	if err := writeRootRecord(m.machine, []string{unread}); err != nil {
		t.Fatal(err)
	}
	entries, _, err := GrantRootAttributesKeeping([]string{declared}, []string{unread})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.present(t, unread); !slices.Equal(got, []bool{true, false}) {
		t.Fatalf("the kept entry after the grant: %v, want only on the first root", got)
	}
	if got := m.present(t, declared); !slices.Equal(got, []bool{true, true}) {
		t.Fatalf("the declared entry after the grant: %v", got)
	}
	if got := m.record(t); !slices.Contains(got, unread) || !slices.Contains(got, declared) {
		t.Fatalf("record %v", got)
	}
	var reported []RootEntry
	for _, e := range entries {
		if e.SID == unread {
			reported = append(reported, e)
		}
	}
	if !slices.Equal(reported, []RootEntry{{Path: m.roots[0], SID: unread, Present: true}}) {
		t.Fatalf("the kept capability's report: %+v", reported)
	}
}
