//go:build windows

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/windows"
)

// junction makes link a junction to target with cmd's mklink, as a person's
// package manager or a boxed program makes one.
func junction(t *testing.T, link, target string) {
	t.Helper()
	cmd := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	if out, err := exec.Command(cmd, "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %s: %v %s", link, err, out)
	}
}

// linkNames reports whether the link at p names sid in its own access list.
func linkNames(t *testing.T, p, sid string) bool {
	t.Helper()
	f, _, err := openLinkACL(p, false, "")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sddl, err := snapshotFile(f)
	if err != nil {
		t.Fatal(err)
	}
	stripped, err := withoutSIDString(sddl, sid)
	if err != nil {
		t.Fatal(err)
	}
	return stripped != sddl
}

func withoutSIDString(sddl, sid string) (string, error) {
	s, err := windows.StringToSid(sid)
	if err != nil {
		return "", err
	}
	return withoutSID(sddl, s)
}

// TestAGrantTreeNeverFollowsALink: a junction or symbolic link below a
// folder grant, made before the grant (a pnpm project) or after it (by the
// container), is granted and revoked as itself; what it names is never
// touched; removal restores every list and a second install starts clean
// (KIT-S2, KIT-S4).
func TestAGrantTreeNeverFollowsALink(t *testing.T) {
	r := newRig(t)
	before, err := snapshot(r.outside)
	if err != nil {
		t.Fatal(err)
	}
	fileBefore, err := snapshot(filepath.Join(r.outside, "d.txt"))
	if err != nil {
		t.Fatal(err)
	}
	links := []string{filepath.Join(r.state, "cache", "pkg")}
	junction(t, links[0], r.outside)
	if err := os.Symlink(filepath.Join(r.outside, "d.txt"), filepath.Join(r.state, "d.lnk")); err == nil {
		links = append(links, filepath.Join(r.state, "d.lnk"))
	} else {
		t.Logf("no symbolic link here (%v); the junction alone is checked", err)
	}
	if err := os.Symlink(filepath.Join(r.dir, "nowhere"), filepath.Join(r.state, "dangling.lnk")); err == nil {
		links = append(links, filepath.Join(r.state, "dangling.lnk"))
	}
	r.install(t)
	m, err := ReadManifest(r.manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if !linkNames(t, link, m.SID) {
			t.Errorf("the link %s did not receive its folder's grant", link)
		}
	}
	// A link the container makes after the grant inherits the grant.
	made := filepath.Join(r.state, "made")
	junction(t, made, r.outside)
	links = append(links, made)
	if !linkNames(t, made, m.SID) {
		t.Fatal("a junction made in the grant did not inherit its entry")
	}
	if holders, err := Holders(r.outside, m.SID); err != nil || len(holders) > 0 {
		t.Fatalf("the grant followed a link: %v %v", holders, err)
	}
	if after, err := snapshot(r.outside); err != nil || after != before {
		t.Fatalf("the link's target access list changed: %v\n%s\n%s", err, before, after)
	}
	held, err := Holders(r.state, m.SID)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if !slices.Contains(held, link) {
			t.Errorf("Holders did not judge the link %s by its own list: %v", link, held)
		}
	}
	// The pin: a link in the grant once stopped every later removal and
	// install. Removal and a fresh install both pass now.
	r.removeAll(t, m.SID)
	r.install(t)
	again, err := ReadManifest(r.manifest)
	if err != nil {
		t.Fatal(err)
	}
	r.removeAll(t, again.SID)
	for _, link := range links {
		if linkNames(t, link, m.SID) {
			t.Errorf("the link %s still names the container", link)
		}
	}
	if after, err := snapshot(r.outside); err != nil || after != before {
		t.Fatalf("the link's target access list changed: %v", err)
	}
	if after, err := snapshot(filepath.Join(r.outside, "d.txt")); err != nil || after != fileBefore {
		t.Fatalf("the symbolic link's target access list changed: %v", err)
	}
	for _, link := range links {
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
}

// TestALinkSwappedIntoACapturedTreeIsRefused: a captured object replaced by
// a link before its edit applies is refused, and the link's target is left
// alone (KIT-S2).
func TestALinkSwappedIntoACapturedTreeIsRefused(t *testing.T) {
	r := newRig(t)
	sub := filepath.Join(r.engine, "sub")
	held, err := captureTree(r.engine, "", ReadExecute, true, "grant")
	if err != nil {
		t.Fatal(err)
	}
	plan := held.plan
	held.close()
	moved := sub + "-moved"
	if err := os.Rename(sub, moved); err != nil {
		t.Fatal(err)
	}
	junction(t, sub, r.outside)
	if h, err := pinTree(plan); err == nil {
		h.close()
		t.Fatal("a folder swapped for a junction was pinned")
	}
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, sub); err != nil {
		t.Fatal(err)
	}
	// And a link swapped for a folder.
	link := filepath.Join(r.engine, "link")
	junction(t, link, r.outside)
	held, err = captureTree(r.engine, "", ReadExecute, true, "grant")
	if err != nil {
		t.Fatal(err)
	}
	plan = held.plan
	held.close()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(link, 0o700); err != nil {
		t.Fatal(err)
	}
	if h, err := pinTree(plan); err == nil {
		h.close()
		t.Fatal("a junction swapped for a folder was pinned")
	}
}
