//go:build darwin && cgo

package engineproc

import (
	"errors"
	"syscall"
	"testing"
)

func TestDarwinChildObservationRequiresTerminalStatus(t *testing.T) {
	const pid = 1
	for _, test := range []struct {
		name     string
		reported int
		code     int
		ended    bool
		err      error
	}{
		{name: "exited", reported: pid, code: darwinChildExited, ended: true},
		{name: "killed", reported: pid, code: darwinChildKilled, ended: true},
		{name: "dumped", reported: pid, code: darwinChildDumped, ended: true},
		{name: "stopped", reported: pid, code: darwinChildStopped},
		{name: "trapped", reported: pid, code: darwinChildTrapped},
		{name: "continued", reported: pid, code: darwinChildContinued},
		{name: "different pid", reported: pid + 1, code: darwinChildExited, err: syscall.ECHILD},
		{name: "unexpected code", reported: pid, code: -1, err: syscall.EPROTO},
	} {
		t.Run(test.name, func(t *testing.T) {
			ended, err := darwinChildEnded(pid, test.reported, test.code)
			if ended != test.ended || !errors.Is(err, test.err) {
				t.Fatalf("reported ended %t, %v; want %t, %v", ended, err, test.ended, test.err)
			}
		})
	}
}
