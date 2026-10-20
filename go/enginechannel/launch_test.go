package enginechannel_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine/base"
	"github.com/openabstractions/abstraction-provider-kit/go/enginechannel"
	"github.com/openabstractions/abstraction-provider-kit/go/engineproc"
)

// TestLaunchServesBase starts a C++ engine built on the SDK with its channel
// handed at start, and runs base calls: readiness, a result with a fault
// beside it, and a failure whose sentence is cleaned.
func TestLaunchServesBase(t *testing.T) {
	program := BuildEngine(t, "testdata/engine.cpp")
	h, err := enginechannel.NewHandoff()
	if err != nil {
		t.Fatal(err)
	}
	p, err := engineproc.Start(engineproc.Spec{Program: program, Env: append(os.Environ(), h.Environment()...), Inherit: h.Inherit(), Files: h.Files(), Engine: "test"})
	if herr := h.Handed(); err != nil || herr != nil {
		t.Fatal(err, herr)
	}
	faults := make(chan *base.Fault, 1)
	ch := h.Channel(enginechannel.Options{Fault: func(f *base.Fault) { faults <- f }})
	t.Cleanup(func() {
		//unchecked: the engine's exit below is the check
		_ = ch.Close()
		<-p.Exited()
	})
	ctx := t.Context()
	services, err := ch.Ready(ctx)
	if err != nil || len(services) != 1 || services[0].Contract != base.EngineService || services[0].Readiness != base.ServiceReadinessReady {
		t.Fatalf("ready: %v %v", services, err)
	}
	client := base.BaseClient{Channel: ch}
	m, err := client.Memory(ctx)
	if err != nil || len(m.Devices) != 1 || m.Devices[0].Used != 42 {
		t.Fatalf("memory: %+v %v", m, err)
	}
	if f := <-faults; f.Kind != base.FaultKindDeviceLost || f.Device == nil || *f.Device != 1 {
		t.Fatalf("fault: %+v", f)
	}
	var ended *enginechannel.Ended
	if err := client.Unload(ctx, "m"); !errors.As(err, &ended) || ended.Reason != base.DoneReasonFailed || ended.Detail != "no model" {
		t.Fatalf("unload: %v", err)
	}
}

// BuildEngine compiles an engine source against the generated SDK headers.
func BuildEngine(t *testing.T, source string) string {
	t.Helper()
	cxx := os.Getenv("CXX")
	if cxx == "" {
		cxx, _ = exec.LookPath("g++")
	}
	if cxx == "" {
		t.Skip("C++ unavailable")
	}
	flat := besideRepository(t)
	exe := filepath.Join(t.TempDir(), "engine")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	args := []string{"-std=c++17", "-O1", "-Wall", "-Wextra", "-pthread", "-o", exe, source}
	if runtime.GOOS == "windows" {
		// MinGW's runtime libraries are not on an engine's path.
		args = append(args, "-static")
	}
	for _, dir := range []string{"abstraction-provider-kit/cpp", "abstraction-identity/cpp", "abstraction-inference/cpp", "abstraction-storage/cpp", "abstraction-rights/cpp", "abstraction-provider-kit/go/modelbytes"} {
		args = append(args, "-I", filepath.Join(flat, dir))
	}
	if out, err := exec.Command(cxx, args...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return exe
}

// besideRepository is the folder that holds this repository's checkout and
// its siblings: the private workspace's flat folder, or the folder CI checks
// the required siblings out into beside a published repository. It is the
// parent of the repository that holds this module's go.mod.
func besideRepository(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatalf("go env GOMOD: %v", err)
	}
	gomod := strings.TrimSpace(string(out))
	if gomod == "" || gomod == os.DevNull {
		t.Fatal("this package is outside a module")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(gomod)))
}
