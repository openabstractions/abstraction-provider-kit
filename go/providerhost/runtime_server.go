package providerhost

import (
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// RuntimeServer is the serving runtime as the launch names it to a
// provider: this account, the runtime's program
// (rightsclient.ServerProgramVariable), and the starting runtime's process,
// the parent that handed this provider its runtime leaf
// (identity.StartingRuntime). A client of a service the runtime serves
// itself, such as resource leases or config, verifies its server with it,
// and a verified server can keep sessions that park waits (IPC-A5). It is
// nil when the launch names either one not.
func RuntimeServer(getenv func(string) string) *listen.ServerExpectation {
	program := getenv(rightsclient.ServerProgramVariable)
	parent, err := identity.StartingRuntime()
	if err != nil || !filepath.IsAbs(program) {
		return nil
	}
	principal, err := identity.Self()
	if err != nil {
		return nil
	}
	return &listen.ServerExpectation{Principal: principal, Program: program, Process: &parent}
}
