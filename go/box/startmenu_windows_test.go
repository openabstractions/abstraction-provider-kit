//go:build windows

package box

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-storage/go/layout"
)

// TestAChangingGrantNeverHoldsTheStartMenu: Windows runs every program in
// the account's Startup folder at sign-in, outside every box, and the Start
// menu's shortcuts start programs the person opens there (KIT-B2). A
// changing grant of the Start menu, of a folder in it or of a folder that
// holds it is refused, as a folder on the program search path is; a read
// grant of it is given. Every folder is only judged.
func TestAChangingGrantNeverHoldsTheStartMenu(t *testing.T) {
	roaming, err := layout.AccountRoamingAppData()
	if err != nil {
		t.Fatal(err)
	}
	startMenu := filepath.Join(roaming, "Microsoft", "Windows", "Start Menu")
	startup := filepath.Join(startMenu, "Programs", "Startup")
	for _, folder := range []string{startup, startMenu, filepath.Join(roaming, "Microsoft", "Windows")} {
		if err := checkGrantable(folder, nil, true); !errors.Is(err, ErrWorkspace) {
			t.Errorf("a changing grant of %s: %v, want a refusal", folder, err)
		}
	}
	if err := checkGrantable(startup, nil, false); err != nil {
		t.Errorf("a read grant of %s was refused: %v", startup, err)
	}
}
