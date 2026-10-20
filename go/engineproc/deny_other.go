//go:build !windows && !linux && !darwin

package engineproc

import (
	"fmt"
	"os/exec"
	"runtime"
)

// denyNetwork refuses: this platform has no network deny the kit applies
// (KIT-P7).
func denyNetwork(*exec.Cmd) error {
	return fmt.Errorf("%w: no network deny on %s", ErrNetworkDeny, runtime.GOOS)
}

func deniedStart(err error) error { return err }
