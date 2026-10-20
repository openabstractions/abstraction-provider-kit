//go:build !windows

package box

import (
	"context"
	"io"
	"os"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// Options is one box session; boxes run on Windows alone in this release
// (sandboxing design stage 7 brings macOS and Linux).
type Options struct {
	Root, App, Workspace, Program string
	Keep, Revision                string
	ReadExecute, Protected        []string
	ReadExecuteAttributes         []string
	Widenings                     []Widening
	Diagnostics                   io.Writer
}

// Session is one run of a box; none exists here.
//
// TODO(ruling 40, second addendum; sandboxing design stage 7): when boxes
// ship on Linux and macOS, a box peer counts as the box only when it is bound
// to the runtime's own launch of that box, as a Windows box peer counts only
// as a member of the job object the launch created (jobs_windows.go,
// identity.AdmitBoxMembers). Linux binds the peer to the box's cgroup, and
// macOS to the lineage of the audit token of the process the launch spawned.
// The pid with start time is not used: it binds the first process and misses
// its children.
type Session struct{}

func Open(Options) (*Session, error) { return nil, sandbox.ErrUnsupported }
func (*Session) Box() Box            { return Box{} }
func (*Session) SID() string         { return "" }
func (*Session) Home() string        { return "" }
func (*Session) Start(context.Context, string, []string, []string, string, *os.File, *os.File, *os.File, bool) (*supervision.Process, error) {
	return nil, sandbox.ErrUnsupported
}
func (*Session) Grant(string, sandbox.Access) error { return sandbox.ErrUnsupported }
func (*Session) CheckGrant(string, sandbox.Access) error {
	return sandbox.ErrUnsupported
}
func (*Session) ReleaseConsole()                  {}
func (*Session) Close() (*sandbox.Removal, error) { return nil, sandbox.ErrUnsupported }
func GrantFolder(string, string, string, string, sandbox.Access, []string) error {
	return sandbox.ErrUnsupported
}
func CheckRequestedFolder(string, string, string, string, sandbox.Access, []string) error {
	return sandbox.ErrUnsupported
}
func GrantRequestedFolder(string, string, string, string, sandbox.Access, []string, string) error {
	return sandbox.ErrUnsupported
}
func RemoveFolder(context.Context, string, string, string, string) error {
	return sandbox.ErrUnsupported
}
func Remove(string, string, string) error { return sandbox.ErrUnsupported }

// Entry is one box recorded under a root; none exists here.
type Entry struct{ Subject, Profile, SID string }

// AdmissionHold admits boxes on Windows alone.
type AdmissionHold struct{}

func Boxes(string) ([]Entry, error) { return nil, sandbox.ErrUnsupported }
func WithJobRoot(string, Entry, identity.Process, func(JobRoot) error) error {
	return ErrJobRootUnavailable
}
func WaitForRoot(context.Context, string) bool                    { return false }
func HoldAdmission(string) (*AdmissionHold, error)                { return nil, sandbox.ErrUnsupported }
func (*AdmissionHold) Publish([]string, []string, []string) error { return sandbox.ErrUnsupported }
func (*AdmissionHold) Watch(func())                               {}
func (*AdmissionHold) Close()                                     {}
func (*AdmissionHold) Release()                                   {}
func WaitForAdmission(context.Context, string, string, RuntimeWatch) (bool, error) {
	return false, nil
}

// ConsoleGuard holds this process's console with the state it had before a
// boxed program shared it. macOS and Linux will record the terminal's
// attributes with tcgetattr, and Release will discard queued input with
// tcflush(TCIFLUSH) and restore them with tcsetattr; until then
// GuardConsole returns nil here.
type ConsoleGuard struct{}

func GuardConsole() *ConsoleGuard { return nil }
func (*ConsoleGuard) Release()    {}
