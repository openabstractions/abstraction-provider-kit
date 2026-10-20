//go:build windows

package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"
)

// This file is the one writer of the root entry (KIT-S7, ruling 49 item 1):
// one non-inherited Attributes entry on the system drive's root and on the
// profiles folder for the capability of each app whose box declaration
// carries the ancestor-attributes widening. serve's `host sandbox-roots`
// and the per-machine installer reach it through GrantRootAttributes,
// GrantRootAttributesKeeping and RevokeRootAttributes alone.

// legacyRootCapabilitySID is the capability every OA container carried
// before 0.9.0, supervision.ContainerCapabilitySID, derived from the name
// openabstractions.sandbox. Installs before 0.9.0 named it on both roots
// for every box; GrantRootAttributes and RevokeRootAttributes take that
// entry back. No container carries it now.
const legacyRootCapabilitySID = "S-1-15-3-1024-2690631898-1187214994-1895821874-1646876578-2465084366-4249851427-1120737608-701649861"

// isDerivedCapability reports whether sid is a capability SID derived from
// a name: S-1-15-3-1024- and eight numbers.
func isDerivedCapability(sid string) bool {
	parts := strings.Split(sid, "-")
	return len(parts) == 13 && strings.HasPrefix(sid, "S-1-15-3-1024-")
}

// AttributeRoots are the two folders above every account's files whose
// access lists only an administrator changes: the system drive's root and
// the profiles folder.
func AttributeRoots() ([]string, error) {
	windowsDir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return nil, err
	}
	root := filepath.VolumeName(windowsDir) + `\`
	profiles, err := windows.KnownFolderPath(windows.FOLDERID_UserProfiles, 0)
	if err != nil {
		return nil, err
	}
	out := []string{root, filepath.Clean(profiles)}
	for _, p := range out {
		if err := identity.LocalPath(p); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// A RootEntry is one capability's entry on one AttributeRoots folder: Changed
// when the call wrote it or took it back, Present when the folder holds it
// after the call.
type RootEntry struct {
	Path, SID        string
	Changed, Present bool
}

// rootRecord is the machine-level record of the capability SIDs whose root
// entries an install wrote: roots.json in the machine sandbox folder. The
// next install revokes a SID it lists and no longer grants, so a removal
// whose revoke failed is repaired.
type rootRecord struct {
	Format  int      `json:"format"`
	Granted []string `json:"granted"`
}

const rootRecordFormat = 1

// rootOps are the folder and entry writers; tests replace them.
var rootOps = struct {
	roots    func() ([]string, error)
	machine  func() (string, error)
	prepare  func(dir string) ([]string, error)
	elevated func() bool
	grant    func(path, sid string) (bool, error)
	revoke   func(path, sid string) (bool, error)
	present  func(path, sid string) (bool, error)
}{roots: AttributeRoots, machine: machineSandboxDir, prepare: prepareMachineFolders,
	elevated: func() bool { return windows.GetCurrentProcessToken().IsElevated() }, grant: grantRootEntry, revoke: revokeRootEntry, present: rootEntryPresent}

// GrantRootAttributes makes the AttributeRoots hold the root entry for each
// of sids and no other OA capability's, as the per-machine install does
// (KIT-S7). It first takes back the entry of every capability the machine
// record lists and sids omits, and of the capability every container
// carried before 0.9.0. It records sids before it writes any entry. It
// creates the machine sandbox folder and the folder each account records
// its sandboxes in (registerManifest). notes holds a line for each thing
// an administrator should know that fails no step. It needs an
// administrator. Each
// failure names its folder and SID; the record keeps every SID whose entry
// may remain.
func GrantRootAttributes(sids []string) (entries []RootEntry, notes []string, err error) {
	return GrantRootAttributesKeeping(sids, nil)
}

// GrantRootAttributesKeeping is GrantRootAttributes for sids, and leaves the
// entries of kept as they are: each stays on the roots that hold it, is
// written on no other root, and stays in the machine record so a later
// install can take it back. entries reports where each of kept is present
// after the call.
func GrantRootAttributesKeeping(sids, kept []string) (entries []RootEntry, notes []string, err error) {
	if !rootOps.elevated() {
		return nil, nil, errAdministrator
	}
	kept = slices.DeleteFunc(slices.Clone(kept), func(sid string) bool { return slices.Contains(sids, sid) })
	for _, sid := range append(slices.Clone(sids), kept...) {
		if !isDerivedCapability(sid) {
			return nil, nil, fmt.Errorf("sandbox: %q is no app capability SID", sid)
		}
	}
	dir, err := rootOps.machine()
	if err != nil {
		return nil, nil, err
	}
	notes, err = rootOps.prepare(dir)
	if err != nil {
		return nil, notes, err
	}
	roots, err := rootOps.roots()
	if err != nil {
		return nil, nil, err
	}
	record, recordErr := readRootRecord(dir)
	if recordErr != nil {
		// The record cannot say which capabilities an install named: every
		// exact root entry of a derived capability is taken as recorded.
		record.Granted = rootCapabilitiesOn(roots)
	}
	stale := []string{legacyRootCapabilitySID}
	for _, sid := range record.Granted {
		if !slices.Contains(sids, sid) && !slices.Contains(kept, sid) && !slices.Contains(stale, sid) {
			stale = append(stale, sid)
		}
	}
	keep := append(slices.Clone(sids), kept...)
	for _, sid := range stale {
		if sid != legacyRootCapabilitySID {
			keep = append(keep, sid)
		}
	}
	if err := writeRootRecord(dir, keep); err != nil {
		return nil, notes, errors.Join(recordErr, err)
	}
	var out []RootEntry
	var problems []error
	var remaining []string
	for _, sid := range stale {
		failed := false
		for _, root := range roots {
			changed, err := rootOps.revoke(root, sid)
			if err != nil {
				problems = append(problems, fmt.Errorf("revoke %s on %s: %w", sid, root, err))
				failed = true
				continue
			}
			if changed {
				out = append(out, RootEntry{Path: root, SID: sid, Changed: true})
			}
		}
		if failed {
			remaining = append(remaining, sid)
		}
	}
	for _, sid := range sids {
		for _, root := range roots {
			changed, err := rootOps.grant(root, sid)
			if err != nil {
				problems = append(problems, fmt.Errorf("grant %s on %s: %w", sid, root, err))
				continue
			}
			out = append(out, RootEntry{Path: root, SID: sid, Changed: changed, Present: true})
		}
	}
	for _, sid := range kept {
		for _, root := range roots {
			present, err := rootOps.present(root, sid)
			if err != nil {
				problems = append(problems, fmt.Errorf("read %s on %s: %w", sid, root, err))
				continue
			}
			if present {
				out = append(out, RootEntry{Path: root, SID: sid, Present: true})
			}
		}
	}
	final := append(slices.Clone(sids), kept...)
	for _, sid := range remaining {
		if sid != legacyRootCapabilitySID && !slices.Contains(final, sid) {
			final = append(final, sid)
		}
	}
	if err := writeRootRecord(dir, final); err != nil {
		problems = append(problems, err)
	}
	if recordErr != nil {
		problems = append([]error{recordErr}, problems...)
	}
	return out, notes, errors.Join(problems...)
}

// RevokeRootAttributes takes back, from both AttributeRoots, the root entry
// of each of sids, of every capability the machine record lists and of the
// capability every container carried before 0.9.0: exactly the entry
// GrantRootAttributes writes, by SID, rights and flags, without
// propagation. The record keeps each SID whose revoke failed, for the next
// install to repair; it is deleted when none remains. Each failure names its
// folder and SID. It needs an administrator.
func RevokeRootAttributes(sids []string) (entries []RootEntry, notes []string, err error) {
	if !rootOps.elevated() {
		return nil, nil, errAdministrator
	}
	dir, err := rootOps.machine()
	if err != nil {
		return nil, nil, err
	}
	roots, err := rootOps.roots()
	if err != nil {
		return nil, nil, err
	}
	record, recordErr := readRootRecord(dir)
	if recordErr != nil {
		record.Granted = rootCapabilitiesOn(roots)
	}
	all := []string{legacyRootCapabilitySID}
	for _, sid := range append(slices.Clone(sids), record.Granted...) {
		if !slices.Contains(all, sid) {
			all = append(all, sid)
		}
	}
	var out []RootEntry
	var problems []error
	var remaining []string
	for _, sid := range all {
		failed := false
		for _, root := range roots {
			changed, err := rootOps.revoke(root, sid)
			if err != nil {
				problems = append(problems, fmt.Errorf("revoke %s on %s: %w", sid, root, err))
				failed = true
				continue
			}
			out = append(out, RootEntry{Path: root, SID: sid, Changed: changed})
		}
		if failed && sid != legacyRootCapabilitySID {
			remaining = append(remaining, sid)
		}
	}
	if len(remaining) == 0 {
		if err := os.Remove(filepath.Join(dir, rootRecordName)); err != nil && !errors.Is(err, os.ErrNotExist) {
			problems = append(problems, err)
		}
	} else if notes, err = rootOps.prepare(dir); err != nil {
		problems = append(problems, err)
	} else if err := writeRootRecord(dir, remaining); err != nil {
		problems = append(problems, err)
	}
	if recordErr != nil {
		problems = append([]error{recordErr}, problems...)
	}
	return out, notes, errors.Join(problems...)
}

// RootAttributesPresent reports, for each AttributeRoots folder and each of
// sids and the capability every container carried before 0.9.0, whether
// the folder holds the root entry. It needs no administrator.
func RootAttributesPresent(sids []string) ([]RootEntry, error) {
	roots, err := rootOps.roots()
	if err != nil {
		return nil, err
	}
	var out []RootEntry
	var problems []error
	for _, sid := range append(slices.Clone(sids), legacyRootCapabilitySID) {
		for _, root := range roots {
			present, err := rootOps.present(root, sid)
			if err != nil {
				problems = append(problems, fmt.Errorf("%s on %s: %w", sid, root, err))
				continue
			}
			if present || sid != legacyRootCapabilitySID {
				out = append(out, RootEntry{Path: root, SID: sid, Present: present})
			}
		}
	}
	return out, errors.Join(problems...)
}

// errAdministrator refuses a root write without an administrator token,
// before anything is made: an unelevated run would make the machine folder
// its own.
var errAdministrator = errors.New("sandbox: the root entries need an administrator token")

// rootCapabilitiesOn is every derived capability SID that holds the exact
// root entry on one of roots: what an unreadable record would have listed.
func rootCapabilitiesOn(roots []string) []string {
	var out []string
	for _, root := range roots {
		_, _, list, err := readSecurity(root, "")
		if err != nil {
			continue
		}
		for _, a := range list {
			if a.kind == windows.ACCESS_ALLOWED_ACE_TYPE && a.flags == 0 && a.mask == maskAttributes && isDerivedCapability(a.sid) && !slices.Contains(out, a.sid) {
				out = append(out, a.sid)
			}
		}
	}
	return out
}

// grantRootEntry adds one non-inherited Attributes entry for sid to path's
// access list without propagation. An entry already there is no change.
func grantRootEntry(path, sid string) (bool, error) {
	return rewriteDACL(path, "", time.Now().Add(editLockWait), func(dacl string) (string, error) {
		list, err := aclEntries(dacl)
		if err != nil || hasAttributeEntry(list, sid) {
			return dacl, err
		}
		return withAttributeACE(dacl, sid)
	})
}

// revokeRootEntry removes exactly the entry grantRootEntry writes, by SID,
// rights and flags, without propagation; any other entry for sid stays.
func revokeRootEntry(path, sid string) (bool, error) {
	return rewriteDACL(path, "", time.Now().Add(editLockWait), func(dacl string) (string, error) {
		return withoutExplicit(dacl, sid, true)
	})
}

func rootEntryPresent(path, sid string) (bool, error) {
	_, _, list, err := readSecurity(path, "")
	if err != nil {
		return false, err
	}
	return hasAttributeEntry(list, sid), nil
}

const rootRecordName = "roots.json"

// readRootRecord reads the machine record. An absent one lists nothing; an
// unreadable one lists nothing and returns why, and the caller rewrites it
// (OA repairs its own records).
func readRootRecord(dir string) (rootRecord, error) {
	data, err := os.ReadFile(filepath.Join(dir, rootRecordName))
	if errors.Is(err, os.ErrNotExist) {
		return rootRecord{Format: rootRecordFormat}, nil
	}
	if err != nil {
		return rootRecord{Format: rootRecordFormat}, fmt.Errorf("sandbox: the root record: %w", err)
	}
	var r rootRecord
	if err := json.Unmarshal(data, &r); err != nil || r.Format != rootRecordFormat {
		return rootRecord{Format: rootRecordFormat}, fmt.Errorf("sandbox: the root record %s is unreadable (%v); it is rewritten", filepath.Join(dir, rootRecordName), err)
	}
	var valid []string
	for _, sid := range r.Granted {
		if isDerivedCapability(sid) && !slices.Contains(valid, sid) {
			valid = append(valid, sid)
		}
	}
	r.Granted = valid
	return r, nil
}

// writeRootRecord replaces the machine record whole.
func writeRootRecord(dir string, sids []string) error {
	if sids == nil {
		sids = []string{}
	}
	data, err := json.MarshalIndent(rootRecord{Format: rootRecordFormat, Granted: sids}, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(dir, rootRecordName), append(data, '\n'))
}

// replaceFile writes path whole through a temporary file beside it.
func replaceFile(path string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.part")
	if err != nil {
		return err
	}
	_, werr := temp.Write(data)
	serr := temp.Sync()
	cerr := temp.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		//unchecked: the write failure is the error returned
		os.Remove(temp.Name())
		return err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		//unchecked: the rename failure is the error returned
		os.Remove(temp.Name())
		return err
	}
	return nil
}

// machineSandboxDir is %ProgramData%\abstraction\sandbox, as the machine's
// registry records ProgramData; tests replace it through rootOps.
func machineSandboxDir() (string, error) {
	data, err := layout.ProgramData()
	if err != nil {
		return "", err
	}
	return filepath.Join(data, "abstraction", "sandbox"), nil
}
