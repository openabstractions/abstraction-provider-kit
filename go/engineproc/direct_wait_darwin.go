//go:build darwin && cgo

package engineproc

/*
#include <errno.h>
#include <sys/wait.h>

static int observe_child_exit(pid_t pid, pid_t *reported_pid, int *code) {
	siginfo_t info = {0};
	int result;
	do {
		result = waitid(P_PID, (id_t)pid, &info, WEXITED | WNOWAIT);
	} while (result == -1 && errno == EINTR);
	if (result == -1) {
		return errno;
	}
	*reported_pid = info.si_pid;
	*code = info.si_code;
	return 0;
}
*/
import "C"

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

const directChildWaitAvailable = true

const (
	darwinChildExited    = int(C.CLD_EXITED)
	darwinChildKilled    = int(C.CLD_KILLED)
	darwinChildDumped    = int(C.CLD_DUMPED)
	darwinChildStopped   = int(C.CLD_STOPPED)
	darwinChildTrapped   = int(C.CLD_TRAPPED)
	darwinChildContinued = int(C.CLD_CONTINUED)
	// Some Darwin versions return a stopped child even with WEXITED.
	// WNOWAIT can return it again immediately. Keep stop eligible and
	// pause before looking for actual termination.
	darwinChildRecheck = 25 * time.Millisecond
)

func observeDirectChild(process *os.Process) (bool, error) {
	for {
		var reported C.pid_t
		var code C.int
		if errno := C.observe_child_exit(C.pid_t(process.Pid), &reported, &code); errno != 0 {
			return false, os.NewSyscallError("waitid", syscall.Errno(errno))
		}
		if ended, err := darwinChildEnded(process.Pid, int(reported), int(code)); ended || err != nil {
			return ended, os.NewSyscallError("waitid", err)
		}
		time.Sleep(darwinChildRecheck)
	}
}

func darwinChildEnded(pid, reported, code int) (bool, error) {
	if reported != pid {
		return false, syscall.ECHILD
	}
	switch code {
	case darwinChildExited, darwinChildKilled, darwinChildDumped:
		return true, nil
	case darwinChildStopped, darwinChildTrapped, darwinChildContinued:
		return false, nil
	default:
		return false, fmt.Errorf("unexpected child status %d: %w", code, syscall.EPROTO)
	}
}
