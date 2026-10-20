//go:build !windows

package engineproc

import (
	"errors"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/supervision"
)

// Outside Windows a start that asks for a memory limit or an AppContainer
// is refused by name before anything runs.
func TestCharacterizeStartRefusesWindowsOnlyContainment(t *testing.T) {
	if _, err := Start(Spec{Program: program(t), Env: childEnv("exit:0"), MemoryLimit: 1}); !errors.Is(err, supervision.ErrUnsupported) ||
		!strings.Contains(err.Error(), "ProcessMemoryLimit") {
		t.Fatalf("memory limit: %v", err)
	}
	if _, err := Start(Spec{Program: program(t), Env: childEnv("exit:0"), Container: "S-1-15-2-1"}); !errors.Is(err, supervision.ErrUnsupported) ||
		!strings.Contains(err.Error(), "Container") {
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
