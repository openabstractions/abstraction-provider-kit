package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

type heldTree struct {
	plan  *treeEdit
	files []*os.File
}

func (h *heldTree) close() {
	for _, f := range h.files {
		f.Close()
	}
}

// editManifestTree records the captured tree edit in the manifest, applies
// it and clears it. Its waits for edit locks end at deadline (apply).
func editManifestTree(path string, disk *manifestDisk, sid *windows.SID, mode string, held *heldTree, deadline time.Time) ([]string, error) {
	var err error
	if held == nil {
		held, err = pinTree(disk.TreeEdit)
		if err != nil {
			return nil, err
		}
	}
	defer held.close()
	previousFormat, previousLegacy, previousMode := disk.Format, disk.Legacy, held.plan.Mode
	if disk.Format == 2 && len(disk.Grants) != 0 {
		disk.Legacy = true
	}
	disk.Format = manifestFormat
	held.plan.Mode = mode
	disk.TreeEdit = held.plan
	if err := writeManifestDisk(path, disk); err != nil {
		disk.Format, disk.Legacy, held.plan.Mode = previousFormat, previousLegacy, previousMode
		return nil, err
	}
	if err := step("tree captured"); err != nil {
		return nil, err
	}
	changed, err := held.apply(sid, mode, deadline)
	if err != nil {
		return changed, err
	}
	disk.TreeEdit = nil
	if err := writeManifestDisk(path, disk); err != nil {
		disk.TreeEdit = held.plan
		return changed, err
	}
	return changed, nil
}

func snapshotFile(f *os.File) (string, error) {
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	return sd.String(), nil
}

// captureTree pins every selected name and captures every original descriptor
// before a parent write can change inheritance on its children.
func captureTree(path, expectedID string, access Access, tree bool, mode string) (_ *heldTree, err error) {
	h := &heldTree{plan: &treeEdit{Root: path, Access: access, Mode: mode}}
	defer func() {
		if err != nil {
			h.close()
		}
	}()
	capture := func(p string, directory bool) error {
		// The identity comes from the handle on the object itself: a folder
		// carrying a reparse point that is no link may refuse a plain open.
		f, err := openACL(p, true, "")
		if err != nil {
			return err
		}
		h.files = append(h.files, f)
		id, err := identity.FileKeyOf(f)
		if err != nil {
			return err
		}
		if p == path && expectedID != "" && id != expectedID {
			return errors.New("sandbox: grant root changed identity")
		}
		before, err := snapshotFile(f)
		if err != nil {
			return err
		}
		h.plan.Objects = append(h.plan.Objects, treeObject{Path: p, ID: id, Directory: directory, Before: before})
		return nil
	}
	// A link or junction below the grant, one the person made (a pnpm
	// project's node_modules) or one the container made, is edited as itself
	// and never followed: a grant never reaches what it names, and a revoke
	// never stops at it (KIT-S2, KIT-S4).
	captureLink := func(p string) error {
		f, id, err := openLinkACL(p, true, "")
		if err != nil {
			return err
		}
		h.files = append(h.files, f)
		before, err := snapshotFile(f)
		if err != nil {
			return err
		}
		h.plan.Objects = append(h.plan.Objects, treeObject{Path: p, ID: id, Link: true, Before: before})
		return nil
	}
	if !tree {
		err = capture(path, false)
	} else {
		// walkTree never enters a link and enters a folder carrying any
		// other reparse point through a handle on the folder itself.
		err = walkTree(path, func(p string, directory, link bool) error {
			if link {
				return captureLink(p)
			}
			return capture(p, directory)
		})
	}
	if err != nil {
		return nil, err
	}
	return h, nil
}

func pinTree(plan *treeEdit) (_ *heldTree, err error) {
	h := &heldTree{plan: plan}
	defer func() {
		if err != nil {
			h.close()
		}
	}()
	for _, object := range plan.Objects {
		if object.Link {
			// openLinkACL checks it is still that link, by its own identity.
			f, _, err := openLinkACL(object.Path, true, object.ID)
			if err != nil {
				return nil, err
			}
			h.files = append(h.files, f)
			continue
		}
		f, err := openACL(object.Path, true, object.ID)
		if err != nil {
			return nil, err
		}
		h.files = append(h.files, f)
		info, err := f.Stat()
		if err != nil || info.IsDir() != object.Directory {
			return nil, fmt.Errorf("sandbox: captured tree object changed kind: %s (%v)", object.Path, err)
		}
	}
	return h, nil
}

func validateTreeEdit(disk *manifestDisk) error {
	plan := disk.TreeEdit
	if plan == nil {
		return nil
	}
	if disk.Format != manifestFormat || plan.Mode != "grant" && plan.Mode != "revoke" || len(plan.Objects) == 0 {
		return errors.New("sandbox: invalid captured tree edit")
	}
	var root *Entry
	for i := range disk.Grants {
		if disk.Grants[i].Path == plan.Root {
			root = &disk.Grants[i]
			break
		}
	}
	if root == nil || root.Access == Attributes || root.Access != plan.Access || plan.Objects[0].Path != root.Path || plan.Objects[0].ID != root.ID {
		return errors.New("sandbox: captured tree edit is not its recorded grant")
	}
	seen := map[string]bool{}
	for _, object := range plan.Objects {
		// Containment by spelling: pinTree opens each object through
		// pathInfo, which refuses a link in any folder above it, so the
		// spelling is where the object lies.
		inside := lexicallyBelow(object.Path, root.Path)
		if !filepath.IsAbs(object.Path) || object.ID == "" || seen[object.Path] || object.Path != root.Path && (!root.Tree || !inside) ||
			object.Link && (object.Directory || object.Path == root.Path) {
			return fmt.Errorf("sandbox: captured object is outside its grant: %s", object.Path)
		}
		if _, err := windows.SecurityDescriptorFromString(object.Before); err != nil {
			return fmt.Errorf("sandbox: captured object has no valid security descriptor: %s", object.Path)
		}
		seen[object.Path] = true
	}
	h, err := pinTree(plan)
	if err == nil {
		h.close()
	}
	return err
}

// protectedExplicit is the exact inheritance rewrite observed when Windows
// changes a legacy parent's inheritable ACL. It changes no SID or right. This
// recognizes an operation's own rewrite; final comparisons stay byte-exact.
func protectedExplicit(dacl string) (string, error) {
	spans, err := aceSpans(dacl)
	if err != nil || !strings.HasPrefix(dacl, "D:") || strings.Contains(dacl, "NO_ACCESS_CONTROL") {
		return "", errors.New("sandbox: cannot recognize captured inheritance")
	}
	at := len(dacl)
	if len(spans) != 0 {
		at = spans[0][0]
	}
	prefix := dacl[:at]
	if !strings.Contains(prefix, "P") {
		prefix = "D:P" + prefix[2:]
	}
	var out strings.Builder
	out.WriteString(prefix)
	for _, span := range spans {
		fields := aceFields(dacl[span[0]:span[1]])
		if len(fields) < 6 {
			return "", errors.New("sandbox: malformed captured entry")
		}
		fields[1] = strings.ReplaceAll(fields[1], "ID", "")
		out.WriteString("(" + strings.Join(fields, ";") + ")")
	}
	sd, err := windows.SecurityDescriptorFromString(out.String())
	if err != nil {
		return "", err
	}
	return sd.String(), nil
}

func grantDACL(dacl string, sid *windows.SID, access windows.ACCESS_MASK, directory bool) (string, error) {
	list, err := aclEntries(dacl)
	if err != nil {
		return "", err
	}
	wanted := uint32(access)
	for _, a := range list {
		if a.sid == sid.String() && a.kind == windows.ACCESS_ALLOWED_ACE_TYPE && a.flags&windows.INHERIT_ONLY_ACE == 0 {
			wanted |= a.mask
		}
	}
	kept, err := withoutExplicit(dacl, sid.String(), false)
	if err != nil {
		return "", err
	}
	flags := ""
	if directory {
		flags = "OICI"
	}
	return withAllowedACE(kept, fmt.Sprintf("(A;%s;0x%x;;;%s)", flags, wanted, sid.String()))
}

// apply edits each captured object's access list for sid. Other sandboxes
// of the account edit the same objects: two boxes given one folder, a box
// whose grant lies in another's, two launches granted one store file
// (KIT-S7, KIT-S8). Each object is edited under its edit lock, one lock at
// a time: the list is read again under the lock, only sid's entries change,
// and the list is written and read back before the lock is let go. A wait
// for a lock that ends (lockEdit) returns ErrBusy with that object
// unwritten; the captured edit stays in the manifest and is finished by the
// next Setup or Remove.
func (h *heldTree) apply(sid *windows.SID, mode string, deadline time.Time) ([]string, error) {
	if mode != "grant" && mode != "revoke" {
		return nil, errors.New("sandbox: unsupported captured edit")
	}
	var changed []string
	wants := make([]string, len(h.files))
	for i, object := range h.plan.Objects {
		key, err := (handleSecurity{h.files[i]}).Key()
		if err != nil {
			return changed, fmt.Errorf("sandbox: the identity of %s: %w", object.Path, err)
		}
		release, err := lockEdit(key, deadline)
		if err != nil {
			return changed, fmt.Errorf("sandbox: %s: %w", object.Path, err)
		}
		want, foreign, err := func() (string, bool, error) {
			defer release()
			return h.applyHeld(i, sid, mode)
		}()
		if foreign {
			changed = append(changed, object.Path)
		}
		if err != nil {
			return changed, err
		}
		wants[i] = want
		if mode == "grant" {
			if err := step("tree object applied"); err != nil {
				return changed, err
			}
		}
	}
	// No later write of this edit changed an earlier object's entries for
	// sid; another sandbox's edits change only its own entries.
	for i, f := range h.files {
		_, actual, err := (handleSecurity{f}).Read()
		if err != nil {
			return changed, fmt.Errorf("sandbox: captured tree readback %s: %w", h.plan.Objects[i].Path, err)
		}
		got, err := entriesNaming(actual, sid.String())
		if err != nil {
			return changed, err
		}
		want, err := entriesNaming(wants[i], sid.String())
		if err != nil {
			return changed, err
		}
		if got != want {
			return changed, fmt.Errorf("sandbox: captured tree readback %s: this container's entries are %q, want %q", h.plan.Objects[i].Path, got, want)
		}
	}
	return changed, nil
}

// applyHeld edits object i while its edit lock is held: it reads the list,
// builds the next one, writes it and reads it back. It returns the list
// written and whether someone else changed the list since the capture.
func (h *heldTree) applyHeld(i int, sid *windows.SID, mode string) (string, bool, error) {
	object := h.plan.Objects[i]
	f := handleSecurity{h.files[i]}
	saved, err := windows.SecurityDescriptorFromString(object.Before)
	if err != nil {
		return "", false, err
	}
	before, err := daclSDDL(saved)
	if err != nil {
		return "", false, err
	}
	_, current, err := f.Read()
	if err != nil {
		return "", false, err
	}
	// Tests act here, between the read and the write.
	if err := step("tree object read"); err != nil {
		return "", false, err
	}
	a, err := withoutSID(before, sid)
	if err != nil {
		return "", false, err
	}
	b, err := withoutSID(current, sid)
	if err != nil {
		return "", false, err
	}
	normalized, err := protectedExplicit(a)
	if err != nil {
		return "", false, err
	}
	// The captured list is the base while every entry of everyone else is
	// as captured. A list Windows rewrote in the protected explicit form
	// (protectedExplicit) after an inheritable change to its legacy parent
	// gets its captured form back.
	base, foreign := before, false
	if b != a && b != normalized {
		// Someone else changed the list since the capture: the edit starts
		// from the list as it is now, so their change stays.
		base, foreign = current, true
		ca, err := withoutContainers(a)
		if err != nil {
			return "", foreign, err
		}
		cb, err := withoutContainers(b)
		if err != nil {
			return "", foreign, err
		}
		pa, err := protectedExplicit(ca)
		if err != nil {
			return "", foreign, err
		}
		pb, err := protectedExplicit(cb)
		if err != nil {
			return "", foreign, err
		}
		switch {
		case ca == cb:
			// Other sandboxes' entries changed, and nothing else.
		case cb == pa:
			// Other sandboxes' entries changed, and an edit of the parent
			// rewrote the list: their entries go into the captured form.
			if base, err = reshaped(before, current); err != nil {
				return "", foreign, err
			}
		case ca == pb:
			// Other sandboxes' entries changed, and the capture read the
			// list while an edit of the parent had it rewritten.
		case mode == "grant":
			// Any other change refuses a grant.
			return "", foreign, fmt.Errorf("sandbox: %s changed after its tree was captured: it holds %q, captured %q", object.Path, current, before)
		}
	}
	var next string
	if mode == "revoke" {
		next, err = withoutSID(base, sid)
	} else {
		access := h.plan.Access
		if !object.Directory && access != ReadExecute {
			// A file with another name shares this access list with a
			// place outside the grant, such as a package cache or OA's
			// job store: it is given read-execute alone (KIT-S2).
			var info windows.ByHandleFileInformation
			if err := windows.GetFileInformationByHandle(windows.Handle(h.files[i].Fd()), &info); err != nil {
				return "", foreign, err
			}
			if info.NumberOfLinks > 1 {
				// Its entries for this container are replaced, never
				// widened, so an older Modify entry does not stay.
				access = ReadExecute
				if base, err = withoutSID(base, sid); err != nil {
					return "", foreign, err
				}
			}
		}
		next, err = grantDACL(base, sid, mask(access), object.Directory)
	}
	if err != nil {
		return "", foreign, err
	}
	sd, err := windows.SecurityDescriptorFromString(next)
	if err != nil {
		return "", foreign, err
	}
	want := sd.String()
	if err := f.WriteDACL(next); err != nil {
		return "", foreign, err
	}
	_, got, err := f.Read()
	if err == nil && got != want {
		// An inheritable change another process made to the legacy parent
		// since the write rewrote the list in the protected explicit form,
		// every entry kept; that process's tree edit restores its form.
		if rewritten, rerr := protectedExplicit(want); rerr == nil && got == rewritten {
			return want, foreign, nil
		}
	}
	if err != nil || got != want {
		return "", foreign, fmt.Errorf("sandbox: captured tree readback %s: got %q, want %q (%v)", object.Path, got, want, err)
	}
	return want, foreign, nil
}

// reshaped is current's app container entries in before's form: before
// without any app container's entry, then each app container entry current
// holds, after before's explicit entries. current is the protected explicit
// form Windows rewrote before into, with other sandboxes' entries changed
// since, so its other entries are before's. An app container entry other
// than an allowed one leaves current as it is.
func reshaped(before, current string) (string, error) {
	out, err := withoutContainers(before)
	if err != nil {
		return "", err
	}
	spans, err := aceSpans(current)
	if err != nil {
		return "", err
	}
	for _, s := range spans {
		entry := current[s[0]:s[1]]
		f := aceFields(entry)
		if len(f) < 6 || !isPackageSID(f[5]) {
			continue
		}
		if f[0] != "A" {
			return current, nil
		}
		if out, err = withAllowedACE(out, entry); err != nil {
			return "", err
		}
	}
	return out, nil
}

// isPackageSID reports whether an SDDL SID field is an app container's
// package SID, S-1-15-2- and seven sub-authorities: the SID of an OA
// sandbox. ALL APPLICATION PACKAGES (S-1-15-2-1, "AC") is none.
func isPackageSID(sid string) bool {
	return strings.HasPrefix(sid, "S-1-15-2-") && strings.Count(sid, "-") == 10
}

// withoutContainers leaves out of an access list every entry that names an
// app container's package SID.
func withoutContainers(dacl string) (string, error) {
	spans, err := aceSpans(dacl)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	last := 0
	for _, s := range spans {
		if f := aceFields(dacl[s[0]:s[1]]); len(f) >= 6 && isPackageSID(f[5]) {
			out.WriteString(dacl[last:s[0]])
			last = s[1]
		}
	}
	out.WriteString(dacl[last:])
	return out.String(), nil
}

// entriesNaming is the entries of an access list that name sid, in order,
// each without its inherited mark, which the protected explicit rewrite
// drops.
func entriesNaming(dacl, sid string) (string, error) {
	spans, err := aceSpans(dacl)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, s := range spans {
		if f := aceFields(dacl[s[0]:s[1]]); len(f) >= 6 && f[5] == sid {
			f[1] = strings.ReplaceAll(f[1], "ID", "")
			out.WriteString("(" + strings.Join(f, ";") + ")")
		}
	}
	return out.String(), nil
}

// lexicallyBelow reports whether path lies strictly below folder by their
// clean spelling, ignoring case as Windows names do.
func lexicallyBelow(path, folder string) bool {
	p, f := strings.ToLower(filepath.Clean(path)), strings.ToLower(filepath.Clean(folder))
	return strings.HasPrefix(p, strings.TrimSuffix(f, string(filepath.Separator))+string(filepath.Separator))
}
