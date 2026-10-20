package providerhost

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	"github.com/openabstractions/abstraction-identity/listen"
	router "github.com/openabstractions/abstraction-router/go"
)

var bindingEndpointSequence atomic.Int64

// Architect ruling 2026-11-28 B, amendment: an image provider composed with
// NewImage states its engine's binding and reason on every service its
// endpoint describes, whether the engine runs or not.
func TestDescribeStatesEachEngineBinding(t *testing.T) {
	if err := identity.CanEver(listen.Program); err != nil {
		t.Skip(err)
	}
	host, err := router.NewImageEngine("fixture", []string{"stability/sdxl"})
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := filepath.Join(privatetest.Dir(t), "provider.sock")
	if runtime.GOOS == "windows" {
		endpoint = fmt.Sprintf(`\\.\pipe\providerhost-binding-%d-%d`, os.Getpid(), bindingEndpointSequence.Add(1))
	}
	stated := router.Engine{ID: "thenoise", Binding: "loopback", BindingReason: "the engine serves loopback TCP until stage E7 moves it"}
	useTestLeaf(t, endpoint)
	provider, err := NewImage(ImageConfig{Endpoint: endpoint, RuntimePrograms: []string{exe}, Host: host, Engine: exampleImageEngine{},
		StoreRoot: privatetest.Dir(t), RecordPath: filepath.Join(privatetest.Dir(t), "uploads.json"),
		EngineBindings: func() []router.Engine { return []router.Engine{stated} }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- provider.Serve(ctx) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	description, err := facade.NewEndpointClient(listen.FrameClient{Endpoint: endpoint, Timeout: 5 * time.Second, MaxFrame: 1 << 20}).Describe()
	if err != nil {
		t.Fatal(err)
	}
	served := 0
	for _, service := range description.Services {
		if service.Contract != "abstraction.inference/image@1" && service.Contract != "abstraction.inference/image@2" {
			continue
		}
		served++
		if got := router.ParseEngineBindingCapabilities(service.Capabilities); len(got) != 1 || got[0] != stated {
			t.Fatalf("%s states %+v", service.Contract, got)
		}
	}
	if served == 0 {
		t.Fatalf("no image service described: %+v", description.Services)
	}
}
