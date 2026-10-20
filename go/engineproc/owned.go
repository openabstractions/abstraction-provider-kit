package engineproc

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/enginehttp"
	"github.com/openabstractions/abstraction-provider-kit/go/enginelaunch"
	"github.com/openabstractions/abstraction-provider-kit/go/refusal"
)

// ErrPeer is a readiness that met a server on the engine's socket other than
// the engine; Owned refuses it with refusal.EnginePeer.
var ErrPeer = errors.New("a process other than the engine serves its socket")

// Owned is one started engine as the resource kit's holder owns it
// (holder.Owned, KIT-P5): its readiness, its socket rule, whether it lives,
// and a stop of this process alone.
type Owned struct {
	Name    string
	Process *Process
	// ReadyWithin bounds the readiness Probe answers.
	ReadyWithin time.Duration
	Probe       func(context.Context) (bool, error)
	// Progress is a monotonic count of genuine readiness progress. When set,
	// ReadyWithin bounds a stall; unchanged probes and heartbeats extend nothing.
	Progress func() uint64
	// Sockets is the engine's socket rule (inference INF-EL2); nil checks
	// none. SocketWord is its refusal word. For an engine the kernel denies
	// the network (Process.NetworkDenied, KIT-P7) it is read once at
	// readiness, a diagnostic: tables it could not read
	// (enginelaunch.ErrSocketsUnread) go to Report, and a socket it found
	// refuses. Any other engine is sampled: the rule refuses at readiness and
	// is read again every Watch while the engine runs, and Sampled is the
	// recorded reason it runs without the deny.
	Sockets    func() error
	SocketWord string
	Watch      time.Duration
	Sampled    string
	// Resident reports whether this launch is still the holder's resident
	// for Name, so a late socket report names the engine that broke the
	// rule; nil reads true.
	Resident func() bool
	Report   func(error)
	// OnStop runs once a stop is confirmed.
	OnStop func()
	// AfterFailedCheck, set by tests only, runs between a failed running
	// socket check and the stop it leads to.
	AfterFailedCheck func()
}

func (o *Owned) PID() int { return o.Process.PID() }

// Ready waits for the engine's readiness, then confirms its socket rule. A
// refusal here is a failed readiness: the holder stops the engine and
// releases the lease before the caller is told.
func (o *Owned) Ready(ctx context.Context) error {
	if err := waitReadiness(ctx, o.Process, o.ReadyWithin, o.Probe, o.Progress); err != nil {
		if errors.Is(err, ErrPeer) {
			return refusal.New(refusal.EnginePeer, "%v", err)
		}
		if errors.Is(err, enginehttp.ErrEngineUnreachable) {
			return refusal.New(refusal.EngineUnreachable, "%v", err)
		}
		return err
	}
	if waitErr := o.Process.directChildReadinessError(); waitErr != nil || o.Sockets == nil {
		return waitErr
	}
	err := o.Sockets()
	if waitErr := o.Process.directChildReadinessError(); waitErr != nil {
		return waitErr
	}
	if o.Process.NetworkDenied() {
		if errors.Is(err, enginelaunch.ErrSocketsUnread) {
			if o.Report != nil {
				o.Report(fmt.Errorf("%s: the kernel denies the engine the network; its socket diagnostic read nothing: %w", o.Name, err))
			}
			return o.Process.directChildReadinessError()
		}
		if err != nil {
			return refusal.New(o.SocketWord, "%s: a socket despite the kernel's network deny: %v", o.Name, err)
		}
		return nil
	}
	if err != nil {
		return refusal.New(o.SocketWord, "%v", err)
	}
	go o.watch()
	return o.Process.directChildReadinessError()
}

// watch checks the sockets of an engine without the kernel's deny again
// every Watch while it runs (Sampled names why it has no deny). A
// socket the rule refuses stops this engine by its own process, never
// another engine loaded for the same name since; the holder sees it exit and
// gives its lease back. The word is reported while this engine is still the
// resident.
func (o *Owned) watch() {
	if o.Watch <= 0 {
		return
	}
	ticker := time.NewTicker(o.Watch)
	defer ticker.Stop()
	for {
		select {
		case <-o.Process.exited:
			return
		case <-o.Process.directWaitFailed:
			return
		case <-ticker.C:
		}
		if o.Process.directChildReadinessError() != nil {
			return
		}
		if err := o.Sockets(); err != nil {
			select {
			case <-o.Process.exited:
				return
			case <-o.Process.directWaitFailed:
				return
			default:
			}
			if o.Process.directChildReadinessError() != nil {
				return
			}
			if o.AfterFailedCheck != nil {
				o.AfterFailedCheck()
			}
			if o.Process.directChildReadinessError() != nil {
				return
			}
			resident := o.Resident == nil || o.Resident()
			if o.Process.directChildReadinessError() != nil {
				return
			}
			if resident && o.Report != nil {
				o.Report(refusal.New(o.SocketWord, "%s: %v; the engine runs without the kernel's network deny: %s", o.Name, err, o.sampled()))
			}
			o.Process.Stop(StopWithin)
			return
		}
	}
}

// sampled is the recorded reason this engine runs without the deny.
func (o *Owned) sampled() string {
	if o.Sampled == "" {
		return "no reason recorded"
	}
	return o.Sampled
}

func (o *Owned) Alive() bool { return !o.Process.Gone() }

// Exited closes once the engine's tree is confirmed gone, when Alive turns
// false (holder.Exiter).
func (o *Owned) Exited() <-chan struct{} { return o.Process.Exited() }

// Stop stops this process and reports true once its tree is gone.
func (o *Owned) Stop() bool {
	o.Process.Stop(StopWithin)
	if o.Alive() {
		return false
	}
	if o.OnStop != nil {
		o.OnStop()
	}
	return true
}
