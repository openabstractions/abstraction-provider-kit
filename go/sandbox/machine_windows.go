//go:build windows

package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"

	cas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

// The machine sandbox folder, %ProgramData%\abstraction\sandbox, holds the
// machine-level records of OA's sandboxes (KIT-S9, ruling 49 item 1):
//
//   - roots.json, the capability SIDs whose root entries the install wrote
//     (roots_windows.go), written by an administrator alone;
//   - accounts\<account SID>\manifests.json, the manifests of every sandbox
//     that account set up, written by that account alone (accounts\<account
//     SID>.<n> when another account made the first name).
//
// An elevated removal reads the second to take back every account's grants
// (SweepAccounts). Only a per-machine install creates the folder; under a
// per-user install there is none and nothing is recorded. A successful
// machine removal deletes it at commit (RemoveMachineRecords).

const (
	// machineSDDL: Administrators and SYSTEM control; Users read and
	// traverse.
	machineSDDL = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)"
	// accountsSDDL: Administrators and SYSTEM control; Users traverse and
	// create a folder, which its creator owns and controls alone. Users
	// cannot list the folder or open another account's folder.
	accountsSDDL = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;0x1200a4;;;BU)(A;OICIIO;FA;;;CO)"
	// accountRecordLimit bounds manifests.json.
	accountRecordLimit = 1 << 20
	// maxAccountFolders bounds the names an account tries after its own.
	maxAccountFolders = 8
	// maxSweepManifests bounds the manifests a sweep reads for one account,
	// and maxSweepTargets the paths it narrows for one manifest.
	maxSweepManifests = 4096
	maxSweepTargets   = 4096
	accountsName      = "accounts"
	accountRecordName = "manifests.json"
)

// prepareMachineFolders creates the machine sandbox folder, its parent and
// the accounts folder with their access lists. The parent, which the
// installer's upgrade records share, is refused when something other than
// SYSTEM or Administrators owns it or it is a link
// (requireAdministrativeFolder). A sandbox or accounts
// folder another account made, or a link in its place, is moved aside to
// <name>.untrusted-<time> and made again: OA repairs its own folders.
// notes holds a line for each entry of accounts that stays
// (moveAsideForeignAccounts).
func prepareMachineFolders(dir string) (notes []string, err error) {
	for i, d := range []struct{ path, sddl string }{{filepath.Dir(dir), machineSDDL}, {dir, machineSDDL}, {filepath.Join(dir, accountsName), accountsSDDL}} {
		if i > 0 {
			if owner, err := folderOwner(d.path); err == nil && !trustedOwner(owner) || err != nil && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(err, os.ErrNotExist) {
				aside := fmt.Sprintf("%s.untrusted-%d", d.path, time.Now().UnixNano())
				if err := os.Rename(d.path, aside); err != nil {
					return nil, fmt.Errorf("sandbox: move %s, which another account made, aside: %w", d.path, err)
				}
			}
		}
		sd, err := windows.SecurityDescriptorFromString(d.sddl)
		if err != nil {
			return nil, err
		}
		sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
		sa.Length = uint32(unsafe.Sizeof(*sa))
		p, err := windows.UTF16PtrFromString(d.path)
		if err != nil {
			return nil, err
		}
		if err := windows.CreateDirectory(p, sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return nil, fmt.Errorf("sandbox: create %s: %w", d.path, err)
		}
		if err := requireAdministrativeFolder(d.path); err != nil {
			return nil, err
		}
	}
	return moveAsideForeignAccounts(filepath.Join(dir, accountsName))
}

// requireAdministrativeFolder refuses path unless it is a plain folder that
// SYSTEM or Administrators own.
func requireAdministrativeFolder(path string) error {
	owner, err := folderOwner(path)
	if err != nil {
		return fmt.Errorf("sandbox: %s: %w", path, err)
	}
	if !trustedOwner(owner) {
		return fmt.Errorf("sandbox: %s is owned by %s, not SYSTEM or Administrators", path, owner)
	}
	return nil
}

// moveAsideForeignAccounts moves every entry of accounts whose owner is not
// the account its name starts with aside to <name>.untrusted-<time>, opened
// without following a link: another account made it to take that account's
// record names (KIT-S9). An entry already moved aside stays. An entry the
// other account keeps from being renamed stays too, with one line in
// notes: it costs that account's machine record, as a taken name
// does, and fails no install. Only an accounts folder that cannot be read is
// an error.
func moveAsideForeignAccounts(accounts string) (notes []string, err error) {
	entries, err := os.ReadDir(accounts)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if strings.Contains(name, ".untrusted-") {
			continue
		}
		account, _, _ := strings.Cut(name, ".")
		path := filepath.Join(accounts, name)
		if owner, err := folderOwner(path); err == nil && owner == account {
			continue
		}
		aside := fmt.Sprintf("%s.untrusted-%d", path, time.Now().UnixNano())
		if err := os.Rename(path, aside); err != nil {
			// The entry stays, as a taken name does.
			notes = append(notes, fmt.Sprintf("sandbox: %s, which another account made, could not be moved aside: %v", path, err))
		}
	}
	return notes, nil
}

// trustedOwner reports whether owner may own the machine folders; tests
// replace it.
var trustedOwner = administrativeOwner

// administrativeOwner reports whether owner is SYSTEM or Administrators.
func administrativeOwner(owner string) bool { return owner == "S-1-5-18" || owner == "S-1-5-32-544" }

// folderOwner is the owner SID of the plain folder at path, read through a
// handle that follows no link.
func folderOwner(path string) (string, error) {
	f, err := openPlain(path, false)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("it is not a folder")
	}
	owner, _, err := handleSecurity{f}.Read()
	return owner, err
}

// openPlain opens path itself, never what a link names, and refuses a link.
func openPlain(path string, write bool) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(literalPath(path))
	if err != nil {
		return nil, err
	}
	access := uint32(windows.READ_CONTROL | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE)
	if write {
		access |= windows.WRITE_DAC
	}
	h, err := windows.CreateFile(p, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	if link, err := handleIsLink(h); err != nil || link {
		f.Close()
		return nil, fmt.Errorf("%s is a link or could not be judged (%v)", path, err)
	}
	return f, nil
}

// accountRecord is one account's manifests.json.
type accountRecord struct {
	Format    int      `json:"format"`
	Manifests []string `json:"manifests"`
}

// registerManifest lists manifest in this account's record in the machine
// sandbox folder before Begin changes anything, so an elevated removal
// finds it (SweepAccounts). With no machine sandbox folder, a per-user
// install's case, it records nothing; nor does it when that folder, its
// accounts folder or the folder above it is not SYSTEM's or
// Administrators': another account made it, and only an install makes the
// real one. Manifests that no longer exist leave the record. A record folder
// this account does not own is refused: another account made it first.
func registerManifest(manifest string) error {
	dir, err := rootOps.machine()
	if err != nil {
		return fmt.Errorf("sandbox: the machine sandbox folder: %w", err)
	}
	accounts := filepath.Join(dir, accountsName)
	if _, err := os.Lstat(accounts); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("sandbox: %s: %w", accounts, err)
	}
	for _, folder := range []string{filepath.Dir(dir), dir, accounts} {
		if owner, err := folderOwner(folder); err != nil || !trustedOwner(owner) {
			return nil
		}
	}
	token, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	user := token.User.Sid.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + user + "D:P(A;OICI;FA;;;" + user + ")(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	// Another account can make a folder of this account's name first; the
	// record then lives under the next name this account owns.
	own := ""
	for n := 0; n <= maxAccountFolders && own == ""; n++ {
		name := user
		if n > 0 {
			name = fmt.Sprintf("%s.%d", user, n)
		}
		candidate := filepath.Join(accounts, name)
		p, err := windows.UTF16PtrFromString(candidate)
		if err != nil {
			return err
		}
		if err := windows.CreateDirectory(p, sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return fmt.Errorf("sandbox: the machine record folder %s: %w", candidate, err)
		}
		if owner, err := folderOwner(candidate); err == nil && owner == user {
			own = candidate
		}
	}
	if own == "" {
		// Another account took every name. The machine removal will not reach
		// this sandbox; the account's own removal still does, and the next
		// install moves the other account's folders aside.
		//unchecked: a diagnostic line; the sandbox goes on unrecorded
		fmt.Fprintf(os.Stderr, "sandbox: every machine record folder name of %s in %s is another account's; this sandbox is not recorded for the machine's removal\n", user, accounts)
		return nil
	}
	manifest = filepath.Clean(manifest)
	return cas.ChangeLimit(filepath.Join(own, accountRecordName), accountRecordLimit, func(cur []byte) ([]byte, error) {
		var r accountRecord
		if len(cur) > 0 && (json.Unmarshal(cur, &r) != nil || r.Format != 1) {
			r = accountRecord{}
		}
		next := accountRecord{Format: 1, Manifests: []string{}}
		for _, m := range append(r.Manifests, manifest) {
			if !filepath.IsAbs(m) || slices.ContainsFunc(next.Manifests, func(x string) bool { return identity.SamePathName(x, m) }) {
				continue
			}
			if _, err := os.Lstat(m); errors.Is(err, os.ErrNotExist) && !identity.SamePathName(m, manifest) {
				continue
			}
			next.Manifests = append(next.Manifests, m)
		}
		data, err := json.MarshalIndent(next, "", "  ")
		return append(data, '\n'), err
	})
}

// SweepAccounts takes back, as an elevated removal of OA, the grants of
// every sandbox each account recorded in the machine sandbox folder
// (registerManifest): from every path a manifest names, and from everything
// below a folder grant, it removes each entry, explicit or inherited, that
// names that sandbox's container SID. The container SID is the one Windows
// derives from the manifest's profile name, which must be an OA profile's.
// The records and manifests are the accounts' data: the sweep adds no
// entry, restores no snapshot, propagates nothing, follows no link and
// changes no entry of any other SID, so a forged record or manifest can only
// take access away from an OA sandbox. Input an account controls that the
// sweep cannot use, such as a folder another account owns, a record or
// manifest that cannot be read, a path that is not local or a folder grant
// on a drive root or the profiles folder, is skipped and named in skipped,
// as is an object the sweep cannot find, open or read: none of it can stop
// the removal. A path that is gone is passed over. The returned error names
// each object whose list named the container and could not be written, or
// still names it after the write. Each account's
// AppContainer profiles stay in that account's own registry and profile
// folder.
func SweepAccounts() (removals []Removal, skipped []string, err error) {
	dir, err := rootOps.machine()
	if err != nil {
		return nil, nil, err
	}
	accounts := filepath.Join(dir, accountsName)
	entries, err := os.ReadDir(accounts)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	roots, err := rootOps.roots()
	if err != nil {
		return nil, nil, err
	}
	enableBackupRestore()
	var problems []error
	skip := func(format string, args ...any) { skipped = append(skipped, fmt.Sprintf(format, args...)) }
	for _, e := range entries {
		name := e.Name()
		account, _, _ := strings.Cut(name, ".")
		sid, err := windows.StringToSid(account)
		if err != nil || sid.String() != account {
			continue
		}
		folder := filepath.Join(accounts, name)
		if owner, err := folderOwner(folder); err != nil || owner != account {
			skip("%s: not that account's folder (owner %s, %v)", folder, owner, err)
			continue
		}
		record := filepath.Join(folder, accountRecordName)
		// The record lies in the machine folder: no link may lie on its way.
		if _, err := pathInfo(record); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				skip("%s: %v", record, err)
			}
			continue
		}
		data, err := readPlain(record, accountRecordLimit)
		if err != nil {
			skip("%s: %v", record, err)
			continue
		}
		var r accountRecord
		if err := json.Unmarshal(data, &r); err != nil {
			skip("%s: not a manifest list", record)
			continue
		}
		if len(r.Manifests) > maxSweepManifests {
			skip("%s: %d manifests, more than %d; the first %d are swept", record, len(r.Manifests), maxSweepManifests, maxSweepManifests)
			r.Manifests = r.Manifests[:maxSweepManifests]
		}
		for _, manifest := range r.Manifests {
			removal, notes, err := sweepManifest(manifest, roots)
			for _, note := range notes {
				skip("%s: %s", manifest, note)
			}
			if err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", manifest, err))
			}
			if removal != nil {
				removals = append(removals, *removal)
			}
		}
	}
	return removals, skipped, errors.Join(problems...)
}

// SweepManifest is SweepAccounts for one manifest of this account: the
// narrowing an account's own removal falls back to when its manifest's
// snapshots cannot be restored (KIT-S9). skipped names what it could not
// use, such as a manifest a crash left unreadable, whose grants nothing
// records; the error names each object whose list named the container and
// could not be narrowed.
func SweepManifest(manifest string) (removal *Removal, skipped []string, err error) {
	roots, err := rootOps.roots()
	if err != nil {
		return nil, nil, err
	}
	return sweepManifest(manifest, roots)
}

// RemoveMachineRecords deletes the machine sandbox folder and everything in
// it, as a successful machine removal of OA does at commit, when it can no
// longer roll back (KIT-S9). Each account's AppContainer profiles stay with
// that account until its own removal. It refuses to run when the folder
// above the machine sandbox folder is a link or is not SYSTEM's or
// Administrators', so no other account chose what it deletes. It follows no
// link: it opens each object relative to the handle of the folder that holds
// it, deletes a link itself and never what the link names. It enables the
// backup and restore privileges its token holds. left names each object it
// could not delete, one line each, and stops nothing; a machine sandbox
// folder, or the folder above it, that is gone leaves nothing to do.
func RemoveMachineRecords() (left []string, err error) {
	dir, err := rootOps.machine()
	if err != nil {
		return nil, err
	}
	if err := requireAdministrativeFolder(filepath.Dir(dir)); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	enableBackupRestore()
	p, err := windows.UTF16PtrFromString(literalPath(dir))
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.DELETE|windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return nil, nil
	}
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", dir, err)}, nil
	}
	return removeHeld(h, dir), nil
}

// removeHeld deletes the object h is open on, opened as itself with DELETE,
// and closes h. A plain folder's entries go first, each opened relative to
// h; a link is deleted as itself. It returns one line per object it could
// not delete.
func removeHeld(h windows.Handle, path string) (left []string) {
	defer windows.CloseHandle(h)
	var tag fileAttributeTag
	if err := windows.GetFileInformationByHandleEx(h, fileAttributeTagInfo, (*byte)(unsafe.Pointer(&tag)), uint32(unsafe.Sizeof(tag))); err != nil {
		return []string{fmt.Sprintf("%s: %v", path, err)}
	}
	if tag.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 && !isNameSurrogate(tag.FileAttributes, tag.ReparseTag) {
		entries, err := listHandle(h, path)
		if err != nil {
			return []string{fmt.Sprintf("%s: %v", path, err)}
		}
		for _, e := range entries {
			// The listed name is joined as it is: filepath.Join would clean it.
			child := strings.TrimSuffix(path, `\`) + `\` + e.name
			ch, err := openChild(h, e.name)
			if err != nil {
				left = append(left, fmt.Sprintf("%s: %v", child, err))
				continue
			}
			left = append(left, removeHeld(ch, child)...)
		}
		if len(left) > 0 {
			// The folder is not empty; it stays.
			return append(left, fmt.Sprintf("%s: it still holds what could not be deleted", path))
		}
	}
	if err := deleteHeld(h); err != nil {
		left = append(left, fmt.Sprintf("%s: %v", path, err))
	}
	return left
}

// openChild opens the entry name of the folder parent is open on, as
// itself, for deletion and, for a folder, listing.
func openChild(parent windows.Handle, name string) (windows.Handle, error) {
	object, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	attributes := windows.OBJECT_ATTRIBUTES{Length: uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})), RootDirectory: parent, ObjectName: object}
	options := uint32(windows.FILE_OPEN_REPARSE_POINT | windows.FILE_SYNCHRONOUS_IO_NONALERT | windows.FILE_OPEN_FOR_BACKUP_INTENT)
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	var h windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&h, windows.DELETE|windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, &attributes, &status, nil, 0,
		share, windows.FILE_OPEN, options, 0, 0)
	if errors.Is(err, windows.STATUS_ACCESS_DENIED) {
		// A file or link whose list refuses reading its data is deleted as
		// it is.
		err = windows.NtCreateFile(&h, windows.DELETE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, &attributes, &status, nil, 0,
			share, windows.FILE_OPEN, options, 0, 0)
	}
	return h, err
}

// deleteHeld deletes the object h is open on: its name goes at once, and a
// read-only file goes too. A file system without that form takes the
// ordinary deletion, which a read-only file refuses.
func deleteHeld(h windows.Handle) error {
	const fileDispositionDelete = 0x1
	flags := uint32(fileDispositionDelete | windows.FILE_DISPOSITION_POSIX_SEMANTICS | windows.FILE_DISPOSITION_IGNORE_READONLY_ATTRIBUTE)
	err := windows.SetFileInformationByHandle(h, windows.FileDispositionInfoEx, (*byte)(unsafe.Pointer(&flags)), uint32(unsafe.Sizeof(flags)))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) || errors.Is(err, windows.ERROR_INVALID_FUNCTION) {
		one := byte(1)
		err = windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &one, 1)
	}
	return err
}

// readPlain reads the regular file at path, never through a link, up to
// limit bytes.
func readPlain(path string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(path) || identity.LocalPath(path) != nil {
		return nil, fmt.Errorf("sandbox: %q is no absolute local path", path)
	}
	info, err := os.Lstat(literalPath(path))
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("sandbox: %s is not a regular file", path)
	}
	p, err := windows.UTF16PtrFromString(literalPath(path))
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	if link, err := handleIsLink(h); err != nil || link {
		return nil, fmt.Errorf("sandbox: %s is a link (%v)", path, err)
	}
	if got, err := f.Stat(); err != nil || !got.Mode().IsRegular() || got.Size() > limit {
		return nil, fmt.Errorf("sandbox: %s is no regular file of at most %d bytes (%v)", path, limit, err)
	}
	buf := make([]byte, limit+1)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return nil, err
	}
	if int64(n) > limit {
		return nil, fmt.Errorf("sandbox: %s is longer than %d bytes", path, limit)
	}
	return buf[:n], nil
}

// sweepManifest is SweepAccounts for one manifest. A manifest that is gone
// returns nothing. notes name the input it skipped; the error names each
// object it could not narrow.
func sweepManifest(manifest string, roots []string) (*Removal, []string, error) {
	if !filepath.IsAbs(manifest) || identity.LocalPath(manifest) != nil {
		return nil, []string{"not an absolute local path"}, nil
	}
	data, err := readPlain(manifest, 64<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, []string{err.Error()}, nil
	}
	// The manifest is the account's data, read with administrator rights:
	// a refusal says nothing of what it holds.
	var disk manifestDisk
	if err := json.Unmarshal(data, &disk); err != nil {
		return nil, []string{"not a sandbox manifest"}, nil
	}
	if err := validateProfileName(disk.Profile); err != nil {
		return nil, []string{"not an OA profile's manifest"}, nil
	}
	sid, err := deriveSID(disk.Profile)
	if err != nil {
		return nil, nil, err
	}
	if disk.SID != "" && disk.SID != sid.String() {
		return nil, []string{fmt.Sprintf("names %s, not the SID of %s", disk.SID, disk.Profile)}, nil
	}
	type target struct {
		path string
		tree bool
	}
	var targets []target
	for _, e := range disk.Grants {
		targets = append(targets, target{e.Path, e.Tree})
	}
	if disk.TreeEdit != nil {
		for _, o := range disk.TreeEdit.Objects {
			targets = append(targets, target{o.Path, false})
		}
	}
	var notes []string
	if len(targets) > maxSweepTargets {
		notes = append(notes, fmt.Sprintf("%d paths, more than %d; the first %d are swept", len(targets), maxSweepTargets, maxSweepTargets))
		targets = targets[:maxSweepTargets]
	}
	removal := &Removal{Profile: disk.Profile}
	var problems []error
	for _, t := range targets {
		if !filepath.IsAbs(t.path) || identity.LocalPath(t.path) != nil {
			notes = append(notes, fmt.Sprintf("%q is not an absolute local path", t.path))
			continue
		}
		clean := filepath.Clean(t.path)
		if t.tree && (filepath.Dir(clean) == clean || slices.ContainsFunc(roots, func(r string) bool { return identity.SamePathName(filepath.Clean(r), clean) })) {
			// No sandbox is given a drive root or the profiles folder
			// (KIT-B2): only the folder's own list is narrowed.
			notes = append(notes, fmt.Sprintf("%s is a drive root or the profiles folder; only its own list is narrowed", clean))
			t.tree = false
		}
		changed, skipped, err := narrowPath(clean, sid, t.tree)
		removal.Revoked = append(removal.Revoked, changed...)
		notes = append(notes, skipped...)
		if err != nil {
			problems = append(problems, err)
		}
	}
	return removal, notes, errors.Join(problems...)
}

// narrowPath removes sid's entries from path's own access list and, for a
// folder grant, from everything below it, following no link. It returns
// each path whose list changed, a note for each object it could not find,
// open or read (input it cannot use), and an error for each object whose
// list named sid and could not be written or still named it after the write.
func narrowPath(path string, sid *windows.SID, tree bool) (changed, notes []string, err error) {
	info, err := os.Lstat(literalPath(path))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, []string{fmt.Sprintf("%s: %v", path, err)}, nil
	}
	var problems []error
	one := func(p string) {
		ok, note, err := narrowObject(p, sid)
		if note != "" {
			notes = append(notes, p+": "+note)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", p, err))
		}
		if ok {
			changed = append(changed, p)
		}
	}
	one(path)
	if link, lerr := pathIsLink(path, info); lerr != nil || link || !tree || !info.IsDir() {
		if lerr != nil {
			notes = append(notes, fmt.Sprintf("%s: %v", path, lerr))
		}
		return changed, notes, errors.Join(problems...)
	}
	walkErr := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s: %v", p, err))
			return nil
		}
		if p == path {
			return nil
		}
		one(p)
		if d.IsDir() {
			info, err := d.Info()
			if err != nil {
				notes = append(notes, fmt.Sprintf("%s: %v", p, err))
				return fs.SkipDir
			}
			if link, err := pathIsLink(p, info); err != nil || link {
				return fs.SkipDir
			}
		}
		return nil
	})
	if walkErr != nil {
		notes = append(notes, fmt.Sprintf("%s: %v", path, walkErr))
	}
	return changed, notes, errors.Join(problems...)
}

// narrowObject removes every entry naming sid from one object's access
// list, through a handle on the object itself, without propagation, and
// reads the list back. It reports whether the list changed. An object it
// cannot open or whose list it cannot read is a note; a list that named sid
// and could not be written, or still names it, is an error.
func narrowObject(path string, sid *windows.SID) (changed bool, note string, err error) {
	f, err := openPlainOrLink(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return false, "", nil
		}
		return false, err.Error(), nil
	}
	defer f.Close()
	h := handleSecurity{f}
	_, dacl, err := h.Read()
	if err != nil {
		return false, err.Error(), nil
	}
	next, err := withoutSID(dacl, sid)
	if err != nil {
		return false, err.Error(), nil
	}
	if next == dacl {
		return false, "", nil
	}
	if err := h.WriteDACL(next); err != nil {
		return false, "", err
	}
	_, got, err := h.Read()
	if err != nil {
		return true, "", err
	}
	if left, err := entriesNaming(got, sid.String()); err != nil || left != "" {
		return true, "", fmt.Errorf("sandbox: %s still names %s after the sweep: %q (%v)", path, sid, left, err)
	}
	return true, "", nil
}

// openPlainOrLink opens path itself, a link included, for its own access
// list.
func openPlainOrLink(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(literalPath(path))
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// enableBackupRestore enables SeBackupPrivilege and SeRestorePrivilege in
// this process's token where it holds them, so an administrator's sweep
// opens a folder whose list grants Administrators nothing. A token without
// them keeps its rights.
func enableBackupRestore() {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		return
	}
	defer token.Close()
	for _, name := range []string{"SeBackupPrivilege", "SeRestorePrivilege"} {
		var luid windows.LUID
		n, err := windows.UTF16PtrFromString(name)
		if err != nil || windows.LookupPrivilegeValue(nil, n, &luid) != nil {
			continue
		}
		privileges := windows.Tokenprivileges{PrivilegeCount: 1}
		privileges.Privileges[0] = windows.LUIDAndAttributes{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}
		//unchecked: a token that lacks the privilege keeps the rights it has; the sweep reports each object it cannot open
		windows.AdjustTokenPrivileges(token, false, &privileges, 0, nil, nil)
	}
}
