//go:build !windows

package engineproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
)

// Start starts spec's program as a direct child outside Windows, which has
// no contained descendant supervision here (KIT-P1).
func Start(spec Spec) (*Process, error) {
	if len(spec.Env) == 0 {
		return nil, ErrEnvironment
	}
	if len(spec.Inherit) != 0 {
		return nil, supervision.ErrUnsupported
	}
	if spec.MemoryLimit > 0 {
		return nil, errors.New("a process memory limit needs the Windows job; this platform sets none")
	}
	if spec.Container != "" {
		return nil, errors.New("an AppContainer exists only on Windows; the engine does not start uncontained instead")
	}
	if !directChildWaitAvailable {
		return nil, fmt.Errorf("engineproc: the direct-child observer requires the native macOS build: %w", errors.ErrUnsupported)
	}
	cmd := exec.Command(spec.Program, spec.Args...)
	if spec.DenyNetwork {
		if err := denyNetwork(cmd); err != nil {
			return nil, err
		}
	}
	// A non-nil Env replaces the inherited environment entirely.
	cmd.Env = spec.Env
	// The engine runs in its own proven folder unless the kind names a
	// working folder: llama.cpp's backend loader also loads backend libraries
	// from the working directory.
	cmd.Dir = spec.Dir
	cmd.ExtraFiles = spec.Files
	if cmd.Dir == "" {
		cmd.Dir = filepath.Dir(spec.Program)
	}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	var streams *logStreams
	if spec.Log != nil {
		// Each stream has its own pipe, read once the process id is known,
		// so every record names its stream and process (KIT-P2).
		var err error
		if streams, err = openLogStreams(spec.Stdout == nil); err != nil {
			return nil, err
		}
		cmd.Stderr = streams.stderr
		if streams.stdout != nil {
			cmd.Stdout = streams.stdout
		}
	} else if spec.Output != nil {
		cmd.Stdout, cmd.Stderr = spec.Output, spec.Output
	}
	if spec.Stdout != nil {
		cmd.Stdout = spec.Stdout
	}
	if spec.Stdin != nil {
		cmd.Stdin = spec.Stdin
	}
	err := cmd.Start()
	if streams != nil {
		streams.closeChild()
	}
	if err != nil {
		if streams != nil {
			streams.closeRead()
		}
		if spec.DenyNetwork {
			return nil, deniedStart(err)
		}
		return nil, err
	}
	started := time.Now()
	p := &Process{id: cmd.Process.Pid, exited: make(chan struct{}), directWaitFailed: make(chan struct{}), denied: spec.DenyNetwork}
	var drained <-chan struct{}
	if streams != nil {
		drained = streams.drain(spec.Log, p.id, spec.Output)
	}
	var stopped bool // guarded by p.directWaitMu
	go func() {
		state := p.waitDirectChild(spec, func() (bool, error) {
			return observeDirectChild(cmd.Process)
		}, func() (*os.ProcessState, error) {
			waitErr := cmd.Wait()
			return cmd.ProcessState, waitErr
		})
		if state == nil {
			return
		}
		// The exit record follows the child's output. A nonzero exit still
		// gives a confirmed process state (KIT-P3).
		exit, signal := processExit(state, time.Since(started))
		// Only the stop's own kill is a stop. A child that ended first keeps
		// its code or signal.
		p.directWaitMu.Lock()
		exit.Stopped = stopped && signal == "killed"
		p.directWaitMu.Unlock()
		x := Exit{Engine: spec.Engine, Model: spec.Model, PID: p.id, Exit: exit, Signal: signal}
		if spec.Log != nil {
			select {
			case <-drained:
			case <-time.After(exitLineWait):
			}
			x.Output = spec.Log.Tail()
			reportExit(spec, x, nil)
		} else {
			// The caller owns a file output, which the exit hook writes to.
			log := spec.Output
			if _, file := log.(*os.File); file {
				log = nil
			}
			reportExit(spec, x, log)
		}
		close(p.exited)
	}()
	p.stopOwned = func(within time.Duration) {
		stopDirectChild(p, spec, within, func() error {
			err := cmd.Process.Kill()
			if err == nil {
				stopped = true
			}
			return err
		})
	}
	return p, nil
}

// waitDirectChild marks a non-reaping observation before Cmd.Wait can free
// the child's PID. The mark also stops comparisons against that PID.
func (p *Process) waitDirectChild(spec Spec, observe func() (bool, error), reap func() (*os.ProcessState, error)) *os.ProcessState {
	observed, err := observe()
	if err != nil {
		p.directChildExitConfirmed(spec, nil, err)
		return nil
	}
	if observed {
		p.markDirectChildExit()
	}
	state, err := reap()
	if !p.directChildExitConfirmed(spec, state, err) {
		return nil
	}
	return state
}

func (p *Process) markDirectChildExit() {
	p.directWaitMu.Lock()
	p.directExitSeen = true
	p.directWaitMu.Unlock()
}

func (p *Process) directChildExitConfirmed(spec Spec, state *os.ProcessState, waitErr error) bool {
	if state != nil {
		p.markDirectChildExit()
		return true
	}
	if waitErr == nil {
		waitErr = errors.New("the engine's wait returned no process state")
	}
	p.directWaitMu.Lock()
	p.directWaitErr = fmt.Errorf("engine exit unconfirmed: %w", waitErr)
	close(p.directWaitFailed)
	p.directWaitMu.Unlock()
	reportDirectChildFailure(p, spec, "engine exit unconfirmed", waitErr)
	return false
}

func stopDirectChild(p *Process, spec Spec, within time.Duration, signal func() error) {
	p.directWaitMu.Lock()
	if p.Gone() || p.directChildWaitError() != nil {
		p.directWaitMu.Unlock()
		return
	}
	var stopErr error
	if !p.directExitSeen {
		stopErr = signal()
	}
	p.directWaitMu.Unlock()

	timer := time.NewTimer(within)
	defer timer.Stop()
	select {
	case <-p.exited:
		return
	case <-p.directWaitFailed:
	case <-timer.C:
		if p.Gone() {
			return
		}
	}
	if waitErr := p.directChildWaitError(); waitErr != nil {
		if stopErr != nil {
			reportDirectChildFailure(p, spec, "engine stop unconfirmed", errors.Join(stopErr, waitErr))
		}
		return
	}
	reportDirectChildFailure(p, spec, "engine stop unconfirmed", errors.Join(context.DeadlineExceeded, stopErr))
}

func reportDirectChildFailure(p *Process, spec Spec, message string, err error) {
	logger := slog.Default()
	if spec.Log != nil && spec.Log.logger != nil {
		logger = spec.Log.logger
	}
	logger.Warn(message, "engine", spec.Engine, "model", spec.Model, "pid", p.id, "provider", spec.Provider, "error", err)
}
