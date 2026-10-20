//go:build windows

package box

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-storage/go/layout"
)

// TestAChangingGrantNeverHoldsAPowerShellProfile: PowerShell runs the
// profile scripts in Documents\WindowsPowerShell and Documents\PowerShell as
// the person at every start, outside every box (KIT-B2, box files ruling
// 2026-11-23). A changing grant of either folder, of a folder in it or of
// the Documents folder holding it is refused; a read grant is given, and a
// project folder in Documents is given. The Documents folder is the test
// person's (layout's person folders stand-in); every folder is only judged.
func TestAChangingGrantNeverHoldsAPowerShellProfile(t *testing.T) {
	documents, err := layout.ResolvePerson(layout.Current(), layout.Documents)
	if err != nil {
		t.Fatal(err)
	}
	windowsProfile, modules, project := filepath.Join(documents, "WindowsPowerShell"), filepath.Join(documents, "PowerShell", "Modules"),
		filepath.Join(documents, "Projects", "site")
	for _, folder := range []string{windowsProfile, modules, project} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, folder := range []string{windowsProfile, modules, filepath.Dir(modules), documents} {
		if err := checkGrantable(folder, nil, true); !errors.Is(err, ErrWorkspace) {
			t.Errorf("a changing grant of %s: %v, want a refusal", folder, err)
		}
	}
	if err := checkGrantable(windowsProfile, nil, false); err != nil {
		t.Errorf("a read grant of %s was refused: %v", windowsProfile, err)
	}
	if err := checkGrantable(project, nil, true); err != nil {
		t.Errorf("a changing grant of the project %s was refused: %v", project, err)
	}
}

// TestAChangingGrantOfDocumentsUnderAnotherSpellingIsRefused: with no profile
// folder yet, the Documents folder that would hold one is judged by file
// identity, so a junction reaching it under another spelling is refused
// (security review L1, box files ruling 2026-11-23).
func TestAChangingGrantOfDocumentsUnderAnotherSpellingIsRefused(t *testing.T) {
	documents, err := layout.ResolvePerson(layout.Current(), layout.Documents)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(documents, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"WindowsPowerShell", "PowerShell"} {
		if _, err := os.Stat(filepath.Join(documents, name)); err == nil {
			t.Skip("the test person already has a profile folder")
		}
	}
	link := filepath.Join(t.TempDir(), "docs-link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, documents).CombinedOutput(); err != nil {
		t.Skipf("no junction: %v %s", err, out)
	}
	t.Cleanup(func() {
		//unchecked: the junction is removed before its folder; a failure leaves the link for TempDir's cleanup
		os.Remove(link)
	})
	if err := checkGrantable(link, nil, true); !errors.Is(err, ErrWorkspace) {
		t.Errorf("a changing grant of Documents through %s: %v, want a refusal", link, err)
	}
}
