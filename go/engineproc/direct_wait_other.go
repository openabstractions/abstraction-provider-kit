//go:build !windows && !linux && (!darwin || !cgo)

package engineproc

import (
	"os"
	"runtime"
)

// The Darwin cross-checks build without cgo. A shipped native Mac build
// uses the libc observer. Other non-release targets keep their direct wait.
const directChildWaitAvailable = runtime.GOOS != "darwin"

func observeDirectChild(*os.Process) (bool, error) { return false, nil }
