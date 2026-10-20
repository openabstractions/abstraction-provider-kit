//go:build linux

package engineproc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// denyNetwork starts cmd in its own user and network namespace (KIT-P7).
// The network namespace holds a loopback interface that is down and no
// other: every TCP, UDP and raw socket the engine or a child opens reaches
// nothing, and nothing outside reaches a listener it opens. AF_UNIX path
// sockets live in the file system and still connect. The user namespace
// maps this account's user and group ids onto themselves alone, so files
// keep their owner and the engine gains no privilege outside; it is what
// lets an unprivileged provider make the network namespace. The engine
// keeps its supplementary groups, the ones /dev/dri and /dev/kfd admit.
func denyNetwork(cmd *exec.Cmd) error {
	uid, gid := os.Getuid(), os.Getgid()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	return nil
}

// deniedStart names a start the kernel refused for its namespaces: user
// namespaces disabled or restricted (an AppArmor rule, a zero
// user.max_user_namespaces) or the namespace limit reached.
func deniedStart(err error) error {
	for _, errno := range []syscall.Errno{syscall.EPERM, syscall.EACCES, syscall.EINVAL, syscall.ENOSPC, syscall.EUSERS} {
		if errors.Is(err, errno) {
			return fmt.Errorf("%w: the engine's user and network namespace: %w", ErrNetworkDeny, err)
		}
	}
	return err
}
