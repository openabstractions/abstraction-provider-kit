// Package engineproc starts and supervises one engine process a provider
// owns: a Windows job with kill-on-close and a per-process memory limit, a
// clean environment the caller built, the engine's output read for its
// device-lost line and written as the provider's records, one exit record per end, and a
// holder.Owned for the resource kit's holder (CONTRACT.md KIT-P1..KIT-P6).
package engineproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/enginehttp"
)

// StopWithin is the one bound of an engine's stop: how long it waits for the
// tree to exit after asking before it ends the tree, and how long it waits
// for the tree's end to be confirmed. A stop serves an unload, a yield or the
// provider's exit, none of which carries a caller deadline.
const StopWithin = 20 * time.Second

// DeviceLostConfirm bounds how long an engine that printed a device-lost
// line has to exit or fail its readiness twice before the line is set aside;
// DeviceLostPoll is how often it is checked (KIT-P4).
const (
	DeviceLostConfirm = 15 * time.Second
	DeviceLostPoll    = time.Second
)

// readyPoll is how often an engine's readiness is asked while it loads.
const readyPoll = 250 * time.Millisecond

var errExitedBeforeReady = errors.New("the engine exited before it was ready")

// A Process is one running engine owned by a provider. Exited is closed only
// after its contained Windows tree or its direct child is confirmed gone.
type Process struct {
	id        int
	exited    chan struct{}
	stopOwned func(time.Duration)
	// directWaitFailed signals a terminal failure to confirm the direct
	// child's exit. It leaves exited open and is nil for a Windows job.
	// directWaitMu orders a direct-child observation with requests to signal.
	directWaitFailed chan struct{}
	directWaitErr    error
	directWaitMu     sync.Mutex
	directExitSeen   bool
	// contains answers whether a process is in this engine's contained
	// tree; the Windows job sets it. Without it no socket counts as the
	// engine's, and a socket check refuses.
	contains identity.TreeContains
	// lend duplicates a handle into the running engine (KIT-S6); nil where
	// the platform supervises no job.
	lend func(h uintptr, access uint32, pid int) (uintptr, error)
	// denied is an engine the kernel refuses every network socket
	// (KIT-P7): started in an AppContainer on Windows, in its own network
	// namespace on Linux or under a sandbox profile denying network* on
	// macOS.
	denied bool
}

// NetworkDenied reports whether the kernel refuses this engine every
// network socket (KIT-P7). A provider samples the socket rule only for an
// engine it reports false for, and records why that engine runs without
// the deny.
func (p *Process) NetworkDenied() bool { return p != nil && p.denied }

// fileReadAccess is what a lent file's handle may do in the engine:
// FILE_GENERIC_READ, read its bytes and attributes and wait on it.
const fileReadAccess = 0x120089

// Lend gives the running engine a read-only handle to f and returns the
// handle's value in the engine, which reads a file its sandbox may not open
// by path through it and cannot write it (KIT-S6, facade FAC-P4). The
// engine closes its copy once read; its exit closes it at the latest. The
// caller keeps f.
func (p *Process) Lend(f *os.File) (uintptr, error) {
	return p.LendTo(f, p.id)
}

// LendTo lends to a process in this engine's owned tree, such as the base
// Python interpreter spawned by a venv launcher. The supervisor proves job
// membership from a live process handle before duplicating the file handle.
func (p *Process) LendTo(f *os.File, pid int) (uintptr, error) {
	if p == nil || p.lend == nil {
		return 0, fmt.Errorf("engineproc: this platform lends no handle to an engine")
	}
	if p.Gone() {
		return 0, fmt.Errorf("engineproc: the engine has ended")
	}
	if f == nil {
		return 0, fmt.Errorf("engineproc: lend needs a file")
	}
	return p.lend(f.Fd(), fileReadAccess, pid)
}

// LendHandle duplicates h, a handle of this process, into pid, a live
// member of the engine's owned tree, with exactly access, and returns its
// value there (facade FAC-P4): a sealed model section with map-read and
// query access, or a lease pipe's write end (provider kit KIT-MB1). The
// caller keeps h.
func (p *Process) LendHandle(h uintptr, access uint32, pid int) (uintptr, error) {
	if p == nil || p.lend == nil {
		return 0, fmt.Errorf("engineproc: this platform lends no handle to an engine")
	}
	if p.Gone() {
		return 0, fmt.Errorf("engineproc: the engine has ended")
	}
	return p.lend(h, access, pid)
}

// PID is the process id the provider started.
func (p *Process) PID() int {
	if p == nil {
		return 0
	}
	return p.id
}

// Exited is closed once the engine's tree is confirmed gone.
func (p *Process) Exited() <-chan struct{} { return p.exited }

// Gone reports whether Exited is closed.
func (p *Process) Gone() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

func (p *Process) directChildWaitError() error {
	select {
	case <-p.directWaitFailed:
		return p.directWaitErr
	default:
		return nil
	}
}

func (p *Process) directChildReadinessError() error {
	if p.directWaitFailed == nil {
		return nil
	}
	p.directWaitMu.Lock()
	defer p.directWaitMu.Unlock()
	if err := p.directChildWaitError(); err != nil {
		return err
	}
	if p.directExitSeen {
		return errExitedBeforeReady
	}
	return nil
}

// Contains answers whether a process is in this engine's contained tree;
// nil outside a supervised job.
func (p *Process) Contains() identity.TreeContains { return p.contains }

// Verify proves the server end of a connection to this engine is the
// engine: a member of its contained tree by process id and creation time
// where the platform supervises one, else the process the provider started,
// which stays its unreaped child while it runs.
func (p *Process) Verify(server identity.Process) (bool, error) {
	if server.PID <= 0 || server.Recycled {
		return false, nil
	}
	if p.contains != nil {
		return p.contains(server.PID, server.StartTime)
	}
	p.directWaitMu.Lock()
	defer p.directWaitMu.Unlock()
	if err := p.directChildWaitError(); err != nil {
		return false, err
	}
	return !p.directExitSeen && server.PID == p.id, nil
}

// Stop ends only the engine this provider started. The platform
// implementation bounds its confirmation; a holder keeps the lease while
// Exited stays open.
func (p *Process) Stop(within time.Duration) {
	if p == nil || p.stopOwned == nil {
		return
	}
	p.stopOwned(within)
}

// Spec is one engine start: the program, its arguments and clean
// environment, where its output goes and its job's per-process memory
// limit. Dir is the working folder, empty for the program's own folder.
// Stdin and Stdout, when set, are the child's ends of an engine's protocol
// pipes; the caller closes its copies once the start returns. Output and
// Log then receive the engine's stderr alone.
type Spec struct {
	Program       string
	Args, Env     []string
	Dir           string
	Stdin, Stdout *os.File
	Output        io.Writer
	// Log, when set, makes each line the engine writes one record of the
	// provider (KIT-P2) and keeps the tail its exit record carries. The
	// engine's stdout and stderr then each have their own pipe, and Output,
	// when also set, receives every byte the engine writes.
	Log         *Log
	MemoryLimit uint64
	// Inherit forwards additional Windows handles to supervision.Options.Inherit
	// under FAC-P1: the caller selects, holds and marks each handle inheritable,
	// retains ownership, and may close it after Start. The child receives only
	// these handles and its standard streams. Other platforms refuse a nonempty
	// list; no descriptor remapping or model-supplied handle selection occurs.
	Inherit []uintptr
	// Files are descriptors the engine receives from 3 up outside Windows,
	// such as the engine channel's two pipe ends (enginechannel.Handoff).
	// Windows refuses them; it passes Inherit instead.
	Files []*os.File
	// Engine and Model name the start in its exit record; Exited, when
	// set, receives that record once the engine's tree has ended
	// (KIT-P3). Provider names the provider in the record and its log line.
	Engine, Model, Provider string
	Exited                  func(Exit)
	// Container, when set, is the SID of the AppContainer the engine starts
	// in, from a sandbox.Launch its caller prepared (KIT-S3). The start
	// fails rather than run the engine uncontained, and a platform without
	// AppContainers refuses it. The container is the engine's network deny
	// on Windows (KIT-P7).
	Container string
	// DenyNetwork starts the engine where the kernel refuses it every
	// network socket, AF_UNIX path sockets and inherited handles excepted
	// (KIT-P7): on Linux in its own user and network namespace, on macOS
	// under a sandbox profile denying network*. On Windows the deny is the
	// AppContainer, and DenyNetwork without Container is refused. A kernel
	// that refuses the deny fails the start with ErrNetworkDeny; the engine
	// never starts without it instead.
	DenyNetwork bool
}

// ErrNetworkDeny is a start whose network deny the platform refused or
// does not have (KIT-P7).
var ErrNetworkDeny = errors.New("engineproc: the kernel did not deny the engine the network")

// ErrEnvironment is a start whose environment is empty: an engine never
// inherits the provider's (KIT-P1).
var ErrEnvironment = fmt.Errorf("engineproc: an engine starts only from a clean environment")

// Wait asks ready until it reports the engine ready, the engine exits, ctx
// ends or budget passes. An error from ready ends the wait at once, except
// enginehttp.ErrEngineUnreachable, a connect a starting engine never fails with,
// which ends it once every answer for enginehttp.UnreachableFor was that
// error (enginehttp.UnreachableRun, KIT-P5).
func Wait(ctx context.Context, p *Process, budget time.Duration, ready func(context.Context) (bool, error)) error {
	return waitReadiness(ctx, p, budget, ready, nil)
}

// waitReadiness gives each observed progress advance a fresh stall budget.
// A probe or heartbeat alone never advances progress. Nil retains Wait's
// fixed budget for consumers that declare no progress source.
func waitReadiness(ctx context.Context, p *Process, budget time.Duration, ready func(context.Context) (bool, error), progress func() uint64) error {
	return waitReadinessAt(ctx, p, budget, ready, progress, time.Now)
}

func waitReadinessAt(ctx context.Context, p *Process, budget time.Duration, ready func(context.Context) (bool, error), progress func() uint64, now func() time.Time) error {
	deadline := now().Add(budget)
	var last uint64
	if progress != nil {
		last = progress()
	}
	var run enginehttp.UnreachableRun
	for {
		select {
		case <-p.exited:
			return errExitedBeforeReady
		case <-p.directWaitFailed:
			return p.directWaitErr
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if waitErr := p.directChildReadinessError(); waitErr != nil {
			return waitErr
		}
		healthy, err := ready(ctx)
		if waitErr := p.directChildReadinessError(); waitErr != nil {
			return waitErr
		}
		if end := run.Note(err); end != nil {
			return end
		}
		if err != nil && !errors.Is(err, enginehttp.ErrEngineUnreachable) {
			return err
		}
		if healthy {
			return nil
		}
		if progress != nil {
			if next := progress(); next > last {
				last = next
				deadline = now().Add(budget)
			}
		}
		if !now().Before(deadline) {
			if progress != nil {
				return fmt.Errorf("engine readiness stalled for %s", budget)
			}
			return fmt.Errorf("the engine was not ready within %s", budget)
		}
		timer := time.NewTimer(readyPoll)
		select {
		case <-timer.C:
		case <-p.exited:
			timer.Stop()
			return errExitedBeforeReady
		case <-p.directWaitFailed:
			timer.Stop()
			return p.directWaitErr
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

// FreePort is a loopback port nothing holds right now, for an engine that
// serves TCP only.
func FreePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
