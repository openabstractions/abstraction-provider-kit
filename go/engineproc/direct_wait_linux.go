//go:build linux

package engineproc

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

const directChildWaitAvailable = true

func observeDirectChild(process *os.Process) (bool, error) {
	var observationErr error
	err := process.WithHandle(func(handle uintptr) {
		observationErr = waitLinuxDirectChild(unix.P_PIDFD, int(handle))
	})
	if err == nil {
		return observationErr == nil, observationErr
	}
	if !errors.Is(err, os.ErrNoHandle) {
		return false, err
	}
	err = waitLinuxDirectChild(unix.P_PID, process.Pid)
	return err == nil, err
}

func waitLinuxDirectChild(idType, id int) error {
	for {
		var info unix.Siginfo
		err := unix.Waitid(idType, id, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return os.NewSyscallError("waitid", err)
		}
	}
}
