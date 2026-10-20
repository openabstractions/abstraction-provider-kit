//go:build windows

package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// oddNames are names Win32 rewrites on a plain path and a box can still make
// through the \\?\ form: a trailing dot or space, a run of dots, a device name.
var oddNames = []string{"x.", "x ", "...", ". y", "NUL", "con.txt", "AUX."}

// TestOddNamesBelowAGrantAreRestored: files and folders with names Win32
// rewrites, and a path past the old 260-character limit, below a folder grant
// are granted and revoked as themselves, made before the grant or after it
// as a boxed program makes them; removal restores every list and a second
// install starts clean (KIT-S2, KIT-S4).
func TestOddNamesBelowAGrantAreRestored(t *testing.T) {
	r := newRig(t)
	var made []string
	mk := func(dir string, name string, folder bool) {
		t.Helper()
		p := literalPath(dir + `\` + name)
		var err error
		if folder {
			err = os.Mkdir(p, 0o700)
		} else {
			err = os.WriteFile(p, []byte("odd"), 0o600)
		}
		if err != nil {
			t.Fatalf("make %q: %v", name, err)
		}
		made = append(made, p)
	}
	t.Cleanup(func() {
		for i := len(made) - 1; i >= 0; i-- {
			//unchecked: the rig's own cleanup reports what is left
			os.Remove(made[i])
		}
	})
	mk(r.state, "before.", false)
	deep := r.state
	for len(deep) < 300 {
		mk(deep, strings.Repeat("d", 40), true)
		deep += `\` + strings.Repeat("d", 40)
	}
	mk(deep, "deep.txt", false)
	r.install(t)
	m, err := ReadManifest(r.manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range oddNames {
		mk(r.state, name, !strings.Contains(name, "."))
		mk(filepath.Join(r.state, "cache"), name, false)
	}
	r.removeAll(t, m.SID)
	r.install(t)
	again, err := ReadManifest(r.manifest)
	if err != nil {
		t.Fatal(err)
	}
	r.removeAll(t, again.SID)
	for _, p := range made {
		f, err := openACL(strings.TrimPrefix(p, `\\?\`), false, "")
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		sddl, err := snapshotFile(f)
		f.Close()
		if err != nil || strings.Contains(sddl, m.SID) || strings.Contains(sddl, again.SID) {
			t.Fatalf("%s still names the container: %s %v", p, sddl, err)
		}
	}
}
