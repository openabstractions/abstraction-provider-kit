//go:build !windows

package enginelaunch

import (
	"fmt"
	"runtime"

	"github.com/openabstractions/abstraction-facade/go/supervision"
)

// listenInherited refuses outside Windows: the engine's start passes handles
// only through the Windows job (engineproc, KIT-P1).
func listenInherited(string) (uintptr, uintptr, error) {
	return 0, 0, fmt.Errorf("%w: an inherited engine endpoint on %s", supervision.ErrUnsupported, runtime.GOOS)
}

func closeListener(uintptr) error { return nil }

func unpinSocket(uintptr) error { return nil }

// launcherHandle hands no handle outside Windows: the engine reads its
// launcher with getppid (KIT-P1).
func launcherHandle() (uintptr, error) { return 0, nil }

func closeLauncher(uintptr) error { return nil }
