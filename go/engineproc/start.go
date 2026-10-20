package engineproc

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
)

// Start starts spec's program under supervision: on Windows in a
// job with kill-on-close, assigned atomically before its code runs; on
// Linux and macOS in a process group whose keeper ends it when the
// provider ends. The engine's stdin and protocol
// stdout, when spec names them, are the child's ends of two pipes; the
// provider keeps the other ends. Once the tree has ended, its exit record
// goes to the engine's log and to spec.Exited before Exited closes
// (KIT-P3). Exited closes only after Wait confirms the parent and every
// contained descendant ended; a failed proof leaves the lease held.
func Start(spec Spec) (*Process, error) {
	if len(spec.Env) == 0 {
		return nil, ErrEnvironment
	}
	if spec.Log != nil {
		return startLogged(spec)
	}
	var stream *os.File
	var reader *os.File
	copied := make(chan struct{})
	if file, ok := spec.Output.(*os.File); ok {
		stream = file
		close(copied)
	} else if spec.Output != nil {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		reader, stream = r, w
		go func() { _, _ = io.Copy(spec.Output, r); _ = r.Close(); close(copied) }()
	} else {
		close(copied)
	}
	stdout := stream
	if spec.Stdout != nil {
		stdout = spec.Stdout
	}
	// The engine runs in its own proven folder unless the kind names a
	// working folder: llama.cpp's backend loader also loads ggml-*.dll from
	// the working directory.
	dir := spec.Dir
	if dir == "" {
		dir = filepath.Dir(spec.Program)
	}
	child, err := supervision.Start(context.Background(), supervision.Options{
		Executable: spec.Program, Args: spec.Args, Env: spec.Env, Stdin: spec.Stdin, Stdout: stdout, Stderr: stream, Dir: dir,
		ForceTimeout: StopWithin, ProcessMemoryLimit: spec.MemoryLimit, Container: spec.Container,
		Inherit: spec.Inherit, DenyNetwork: spec.DenyNetwork,
	})
	if reader != nil {
		_ = stream.Close()
	}
	if err != nil {
		if reader != nil {
			_ = reader.Close()
		}
		return nil, err
	}
	p := &Process{id: child.PID(), exited: make(chan struct{}), contains: child.Contains, lend: child.LendTo, denied: spec.Container != "" || spec.DenyNetwork}
	go func() {
		_, waitErr := child.Wait()
		finishWindowsWait(p, spec, waitErr, child.Exit, func(exit supervision.Exit) {
			// The tree is gone, so its output ends; the record follows the
			// engine's last line in a log this provider writes. A copy
			// still running after the wait leaves the log alone.
			var log io.Writer
			select {
			case <-copied:
				if reader != nil {
					log = spec.Output
				}
			case <-time.After(exitLineWait):
			}
			reportExit(spec, Exit{Engine: spec.Engine, Model: spec.Model, PID: p.id, Exit: exit, Signal: signalWords(exit)}, log)
		})
		if reader != nil {
			_ = reader.Close()
		}
	}()
	p.stopOwned = stopChild(p, child.Stop, spec)
	return p, nil
}

// startLogged starts an engine whose output becomes the provider's records
// through spec.Log, each stream through its own pipe (KIT-P2). The readers
// start once the process id is known, so every record names it.
func startLogged(spec Spec) (*Process, error) {
	streams, err := openLogStreams(spec.Stdout == nil)
	if err != nil {
		return nil, err
	}
	stdout := streams.stdout
	if spec.Stdout != nil {
		stdout = spec.Stdout
	}
	dir := spec.Dir
	if dir == "" {
		dir = filepath.Dir(spec.Program)
	}
	child, err := supervision.Start(context.Background(), supervision.Options{
		Executable: spec.Program, Args: spec.Args, Env: spec.Env, Stdin: spec.Stdin, Stdout: stdout, Stderr: streams.stderr, Dir: dir,
		ForceTimeout: StopWithin, ProcessMemoryLimit: spec.MemoryLimit, Container: spec.Container,
		Inherit: spec.Inherit, DenyNetwork: spec.DenyNetwork,
	})
	streams.closeChild()
	if err != nil {
		streams.closeRead()
		return nil, err
	}
	p := &Process{id: child.PID(), exited: make(chan struct{}), contains: child.Contains, lend: child.LendTo, denied: spec.Container != "" || spec.DenyNetwork}
	drained := streams.drain(spec.Log, p.id, spec.Output)
	go func() {
		_, waitErr := child.Wait()
		finishWindowsWait(p, spec, waitErr, child.Exit, func(exit supervision.Exit) {
			// The tree is gone, so its output ends; the exit record follows
			// the engine's last line record. A reader still running after
			// the wait leaves the tail as it stands.
			select {
			case <-drained:
			case <-time.After(exitLineWait):
			}
			reportExit(spec, Exit{Engine: spec.Engine, Model: spec.Model, PID: p.id, Exit: exit, Signal: signalWords(exit), Output: spec.Log.Tail()}, nil)
		})
	}()
	p.stopOwned = stopChild(p, child.Stop, spec)
	return p, nil
}

// signalWords names the signal that ended the engine in the system's words,
// such as "killed" or "segmentation fault"; empty for an exit by code.
func signalWords(exit supervision.Exit) string {
	if exit.Signal == "" || exit.Code <= 128 {
		return ""
	}
	return syscall.Signal(exit.Code - 128).String()
}

// The supervisor can record the root's exit even when it could not confirm
// that every descendant exited. Only a successful Wait completes the engine.
func finishWindowsWait(p *Process, spec Spec, waitErr error, readExit func() (supervision.Exit, bool), record func(supervision.Exit)) {
	if waitErr != nil {
		reportWindowsEngineFailure(spec, p.id, "engine exit unconfirmed", waitErr)
		return
	}
	if exit, ok := readExit(); ok {
		record(exit)
	}
	close(p.exited)
}

// stopChild is a stop of the engine's job that waits within its bound for
// the tree's end.
func stopChild(p *Process, stop func() error, spec Spec) func(time.Duration) {
	return func(within time.Duration) {
		stopErr := stop()
		timer := time.NewTimer(within)
		defer timer.Stop()
		select {
		case <-p.exited:
		case <-timer.C:
			if !p.Gone() {
				reportWindowsEngineFailure(spec, p.id, "engine stop unconfirmed", errors.Join(context.DeadlineExceeded, stopErr))
			}
		}
	}
}

func reportWindowsEngineFailure(spec Spec, pid int, message string, err error) {
	logger := slog.Default()
	if spec.Log != nil && spec.Log.logger != nil {
		logger = spec.Log.logger
	}
	logger.Warn(message, "engine", spec.Engine, "model", spec.Model, "pid", pid, "provider", spec.Provider, "error", err)
}
