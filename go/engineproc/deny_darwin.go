//go:build darwin

package engineproc

import (
	"fmt"
	"os"
	"os/exec"
)

// sandboxExec is macOS's Seatbelt launcher. It applies the profile to
// itself and then executes the engine in its place, which keeps the
// process id the provider started.
const sandboxExec = "/usr/bin/sandbox-exec"

// networkProfile denies every network operation but AF_UNIX path sockets
// and leaves the rest of the engine's rights as the account's: files, the
// GPU through Metal, and its children, which inherit the profile (KIT-P7).
const networkProfile = `(version 1)
(allow default)
(deny network*)
(allow network* (local unix-socket))
(allow network* (remote unix-socket))
`

// denyNetwork starts cmd under sandbox-exec with networkProfile (KIT-P7).
func denyNetwork(cmd *exec.Cmd) error {
	if info, err := os.Stat(sandboxExec); err != nil || info.IsDir() {
		return fmt.Errorf("%w: %s is missing", ErrNetworkDeny, sandboxExec)
	}
	program := cmd.Path
	cmd.Path = sandboxExec
	cmd.Args = append([]string{sandboxExec, "-p", networkProfile, program}, cmd.Args[1:]...)
	return nil
}

// deniedStart is err: sandbox-exec reports a profile it could not apply
// on the engine's output and exits, which the provider sees as the
// engine's exit.
func deniedStart(err error) error { return err }
