//go:build !windows

package engineproc

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

// Outside Windows a start that asks for a memory limit or an AppContainer
// is refused before anything runs (CQ-15a).
func TestCharacterizeStartRefusesWindowsOnlyContainment(t *testing.T) {
	if _, err := Start(Spec{Program: program(t), Env: childEnv("exit:0"), MemoryLimit: 1}); err == nil ||
		!strings.Contains(err.Error(), "memory limit") {
		t.Fatalf("memory limit: %v", err)
	}
	if _, err := Start(Spec{Program: program(t), Env: childEnv("exit:0"), Container: "S-1-15-2-1"}); err == nil ||
		!strings.Contains(err.Error(), "AppContainer") {
		t.Fatalf("container: %v", err)
	}
}

// A stop's kill reads as the provider's stop with the "killed" signal.
func TestCharacterizeStopSignal(t *testing.T) {
	p, exits := startFake(t, Spec{Env: childEnv("sleep")})
	p.Stop(StopWithin)
	x := waitExit(t, exits)
	if !x.Stopped || x.Signal != "killed" {
		t.Fatalf("stop record %+v", x)
	}
}

func TestDirectChildUnknownExitRetainsCustody(t *testing.T) {
	cause := errors.New("fixture child wait failed")
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{name: "wait error", err: cause, want: cause.Error()},
		{name: "missing observation", want: "wait returned no process state"},
	} {
		t.Run(test.name, func(t *testing.T) {
			output := &syncBuffer{}
			p := &Process{id: 1, exited: make(chan struct{}), directWaitFailed: make(chan struct{})}
			var exits, stops, probes, cleanups int
			spec := Spec{Engine: "fixture", Log: &Log{logger: slog.New(slog.NewTextHandler(output, nil))},
				Exited: func(Exit) { exits++ }}
			p.stopOwned = func(time.Duration) {
				stopDirectChild(p, spec, 0, func() error { stops++; return nil })
			}
			owned := &Owned{Process: p, Probe: func(context.Context) (bool, error) { probes++; return true, nil },
				OnStop: func() { cleanups++ }}

			if p.directChildExitConfirmed(spec, nil, test.err) {
				t.Fatal("an absent process state confirmed an exit")
			}
			if owned.Stop() || !owned.Alive() || p.Gone() || exits != 0 || stops != 0 || cleanups != 0 {
				t.Fatalf("unconfirmed exit changed custody: gone %t, exits %d, signals %d, cleanups %d", p.Gone(), exits, stops, cleanups)
			}
			readyErr := owned.Ready(t.Context())
			peer, peerErr := p.Verify(identity.Process{PID: p.PID()})
			for _, err := range []error{readyErr, peerErr} {
				if err == nil || !strings.Contains(err.Error(), test.want) || (test.err != nil && !errors.Is(err, test.err)) {
					t.Fatalf("unconfirmed cause %v, want %q", err, test.want)
				}
			}
			if peer || probes != 0 {
				t.Fatalf("unconfirmed child reused: peer %t, probes %d", peer, probes)
			}
			if log := output.String(); !strings.Contains(log, "engine exit unconfirmed") || !strings.Contains(log, test.want) {
				t.Fatalf("unconfirmed exit log %q lacks %q", log, test.want)
			}
		})
	}
}

func TestDirectChildStopReportsUnconfirmedSignalFailure(t *testing.T) {
	output := &syncBuffer{}
	p := &Process{id: 1, exited: make(chan struct{}), directWaitFailed: make(chan struct{})}
	spec := Spec{Engine: "fixture", Log: &Log{logger: slog.New(slog.NewTextHandler(output, nil))}}
	cause := errors.New("fixture child could not be signaled")
	stopDirectChild(p, spec, 0, func() error { return cause })
	if log := output.String(); p.Gone() || !strings.Contains(log, "engine stop unconfirmed") ||
		!strings.Contains(log, context.DeadlineExceeded.Error()) || !strings.Contains(log, cause.Error()) {
		t.Fatalf("stop confirmation: gone %t, log %q", p.Gone(), log)
	}
}

func TestDirectChildWaitFailureInvalidatesInFlightReadiness(t *testing.T) {
	cause := errors.New("fixture child wait failed")
	for _, test := range []struct {
		name     string
		probeErr error
		sockets  bool
		exitSeen bool
	}{
		{name: "healthy probe"},
		{name: "refused probe", probeErr: ErrPeer},
		{name: "socket sample", sockets: true},
		{name: "exit observed during probe", exitSeen: true},
		{name: "exit observed during socket sample", sockets: true, exitSeen: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := &Process{exited: make(chan struct{}), directWaitFailed: make(chan struct{})}
			spec := Spec{Log: &Log{logger: slog.New(slog.NewTextHandler(&syncBuffer{}, nil))}}
			wantErr := cause
			if test.exitSeen {
				wantErr = errExitedBeforeReady
			}
			publish := func() {
				if test.exitSeen {
					p.markDirectChildExit()
				} else {
					p.directChildExitConfirmed(spec, nil, cause)
				}
			}
			var samples int
			o := &Owned{Process: p, ReadyWithin: StopWithin, Probe: func(context.Context) (bool, error) {
				if !test.sockets {
					publish()
				}
				return test.probeErr == nil, test.probeErr
			}, Sockets: func() error {
				samples++
				if test.sockets {
					publish()
				}
				return nil
			}}
			if err := o.Ready(t.Context()); !errors.Is(err, wantErr) {
				t.Fatalf("readiness result %v, want %v", err, wantErr)
			}
			wantSamples := 0
			if test.sockets {
				wantSamples = 1
			}
			if samples != wantSamples || p.Gone() {
				t.Fatalf("sampled %d times, want %d, confirmed exit %t", samples, wantSamples, p.Gone())
			}
		})
	}
}

func TestDirectChildWaitFailureEndsSocketWatch(t *testing.T) {
	for _, duringSample := range []bool{false, true} {
		p := &Process{exited: make(chan struct{}), directWaitFailed: make(chan struct{})}
		spec := Spec{Log: &Log{logger: slog.New(slog.NewTextHandler(&syncBuffer{}, nil))}}
		cause := errors.New("fixture child wait failed")
		if !duringSample {
			p.directChildExitConfirmed(spec, nil, cause)
		}
		var samples, reports, stops int
		p.stopOwned = func(time.Duration) { stops++ }
		o := &Owned{Process: p, Watch: time.Nanosecond, Report: func(error) { reports++ }, Sockets: func() error {
			samples++
			if duringSample && samples == 1 {
				p.directChildExitConfirmed(spec, nil, cause)
			}
			return errors.New("stale socket sample")
		}}
		o.watch()
		wantSamples := 0
		if duringSample {
			wantSamples = 1
		}
		if samples != wantSamples || reports != 0 || stops != 0 || p.Gone() {
			t.Fatalf("sampled %d times, want %d, reports %d, stops %d, confirmed exit %t", samples, wantSamples, reports, stops, p.Gone())
		}
	}
}

func TestDirectChildStopReportsBothSignalAndWaitFailures(t *testing.T) {
	output := &syncBuffer{}
	p := &Process{id: 1, exited: make(chan struct{}), directWaitFailed: make(chan struct{})}
	spec := Spec{Engine: "fixture", Log: &Log{logger: slog.New(slog.NewTextHandler(output, nil))}}
	signalErr := errors.New("fixture child could not be signaled")
	waitErr := errors.New("fixture child wait failed")
	signaled, observed := make(chan struct{}), make(chan struct{})
	go func() {
		<-signaled
		p.directChildExitConfirmed(spec, nil, waitErr)
		close(observed)
	}()
	stopDirectChild(p, spec, StopWithin, func() error {
		close(signaled)
		return signalErr
	})
	select {
	case <-observed:
	case <-t.Context().Done():
		t.Fatal("the wait observation did not finish")
	}
	for _, line := range strings.Split(output.String(), "\n") {
		if strings.Contains(line, "engine stop unconfirmed") && strings.Contains(line, signalErr.Error()) && strings.Contains(line, waitErr.Error()) {
			if p.Gone() {
				t.Fatal("the stop confirmed an unobserved exit")
			}
			return
		}
	}
	t.Fatalf("the stop failed to preserve both causes: %s", output.String())
}

func TestDirectChildExitObservationFencesSignalBeforeReap(t *testing.T) {
	output := &syncBuffer{}
	p := &Process{id: 1, exited: make(chan struct{}), directWaitFailed: make(chan struct{})}
	spec := Spec{Engine: "fixture", Log: &Log{logger: slog.New(slog.NewTextHandler(output, nil))}}
	var signals, reaps int
	signal := func() error { signals++; return nil }
	cause := errors.New("fixture reap returned no state")
	state := p.waitDirectChild(spec, func() (bool, error) {
		// A stop while the child is still owned and unreaped can signal it.
		stopDirectChild(p, spec, 0, signal)
		return true, nil
	}, func() (*os.ProcessState, error) {
		reaps++
		// Once reap can release the PID, the same Stop can only wait.
		stopDirectChild(p, spec, 0, signal)
		peer, err := p.Verify(identity.Process{PID: p.PID()})
		if signals != 1 || p.Gone() || peer || err != nil {
			t.Fatalf("before reap: signals %d, confirmed %t, peer %t, error %v", signals, p.Gone(), peer, err)
		}
		if err := Wait(t.Context(), p, StopWithin, func(context.Context) (bool, error) {
			t.Fatal("an exit observation reached a readiness probe")
			return false, nil
		}); !errors.Is(err, errExitedBeforeReady) {
			t.Fatalf("before reap: readiness %v", err)
		}
		return nil, cause
	})
	if state != nil || reaps != 1 || p.Gone() || !errors.Is(p.directChildWaitError(), cause) {
		t.Fatalf("after missing reap state: state %v, reaps %d, confirmed %t, wait %v", state, reaps, p.Gone(), p.directChildWaitError())
	}
}

func TestDirectChildObservationFailureDoesNotReap(t *testing.T) {
	output := &syncBuffer{}
	p := &Process{exited: make(chan struct{}), directWaitFailed: make(chan struct{})}
	spec := Spec{Engine: "fixture", Log: &Log{logger: slog.New(slog.NewTextHandler(output, nil))}}
	cause := errors.New("fixture child could not be observed")
	state := p.waitDirectChild(spec, func() (bool, error) {
		return false, cause
	}, func() (*os.ProcessState, error) {
		t.Fatal("an unconfirmed observation reached reap")
		return nil, nil
	})
	stopDirectChild(p, spec, 0, func() error {
		t.Fatal("a stop signaled after an unconfirmed observation")
		return nil
	})
	if state != nil || p.Gone() || !errors.Is(p.directChildWaitError(), cause) {
		t.Fatalf("failed observation: state %v, confirmed %t, wait %v", state, p.Gone(), p.directChildWaitError())
	}
}
