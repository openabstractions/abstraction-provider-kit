package providerhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-inference/go/service"
	storageService "github.com/openabstractions/abstraction-storage/go/service"
)

// selfContent serves the content component on the provider's own endpoint
// to this process alone. The designated leaf admits only the runtime, and
// the provider's output writer uploads its generated outputs here.
type selfContent struct {
	listener  listen.Listener
	component *storageService.Component
	self      string
	process   identity.Process
	slots     listen.CallAdmission
	workers   sync.WaitGroup
	once      sync.Once
}

func listenSelfContent(endpoint string, component *storageService.Component) (*selfContent, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	process, err := identity.SelfProcess()
	if err != nil {
		return nil, err
	}
	l, err := listen.Listen(endpoint)
	if err != nil {
		return nil, err
	}
	return &selfContent{listener: l, component: component, self: identity.CanonicalProgramPath(self), process: process, slots: listen.NewCallAdmission(32)}, nil
}

// serve answers calls until ctx ends or the listener closes. A failed
// accept ends serving and closes the endpoint, and an upload then fails at
// once instead of waiting out its call budget.
func (s *selfContent) serve(ctx context.Context) {
	stop := context.AfterFunc(ctx, func() { s.close() })
	defer stop()
	defer s.close()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if ctx.Err() == nil && s.component.OnError != nil {
				s.component.OnError(fmt.Errorf("providerhost: own content endpoint stopped: %w", err))
			}
			s.workers.Wait()
			return
		}
		release, admitted := s.slots.Take(conn)
		if !admitted {
			continue
		}
		s.workers.Add(1)
		go func() {
			defer s.workers.Done()
			defer release()
			defer conn.Close()
			call, err := listen.ReceiveFramed(ctx, conn, listen.Program, service.MaxFrameBytes)
			if call != nil {
				defer call.Close()
			}
			if err != nil || s.admit(call) != nil {
				return
			}
			callCtx, done := wire.CallContext(ctx, call.Frame)
			defer done()
			var services []wire.ServedService
			for _, served := range s.component.Services(call, callCtx) {
				services = append(services, served)
			}
			reply, err := wire.ServeEndpointContext(listen.CallContext(call), call.Frame, "openabstractions", "", services...)
			if err == nil {
				call.Reply(reply)
			}
		}()
	}
}

// admit accepts only a call from this process's own program and process.
func (s *selfContent) admit(call *listen.FramedCall) error {
	peer, err := call.Peer()
	if err != nil {
		return err
	}
	program, err := identity.SubjectProgram(peer, listen.Program.Path)
	if err != nil || !identity.SameSubjectProgram(program, s.self) {
		return errors.New("providerhost: content caller is not this provider")
	}
	process, proof := peer.Process.Get()
	if proof <= identity.ProofNone || identity.SameProcessInstance(process, s.process) != nil {
		return errors.New("providerhost: content caller is not this process")
	}
	return nil
}

func (s *selfContent) close() {
	s.once.Do(func() { _ = s.listener.Close() })
}
