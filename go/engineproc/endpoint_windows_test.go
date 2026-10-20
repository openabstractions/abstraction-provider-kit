package engineproc

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/enginelaunch"
)

// endpointEngine serves framed exchanges on the listener named by its
// oa-endpoint:<N> argument, answering each request with "engine:" before it.
func endpointEngine(argument string) {
	n, err := strconv.ParseUint(strings.TrimPrefix(argument, enginelaunch.EndpointPrefix), 10, 64)
	if err != nil || !strings.HasPrefix(argument, enginelaunch.EndpointPrefix) {
		os.Exit(3)
	}
	file := os.NewFile(uintptr(n), "inherited-endpoint")
	listener, err := net.FileListener(file)
	file.Close()
	if err != nil {
		os.Exit(4)
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			os.Exit(0)
		}
		go func() {
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(10 * time.Second))
			request, err := listen.ReadFrameFrom(conn, 0)
			if err != nil {
				return
			}
			if listen.WriteFrameTo(conn, append([]byte("engine:"), request...), 0) == nil {
				// IPC-F3: the responder waits for the client to close.
				_, _ = io.Copy(io.Discard, conn)
			}
		}()
	}
}

// TestEndpointEngineHelper is the engine and the stranger the endpoint test
// starts.
func TestEndpointEngineHelper(t *testing.T) {
	if argument := os.Getenv("OA_KIT_ENDPOINT_ENGINE"); argument != "" {
		endpointEngine(argument)
	}
	if path := os.Getenv("OA_KIT_ENDPOINT_STRANGER"); path != "" {
		l, err := net.Listen("unix", path)
		if err != nil {
			os.Exit(2)
		}
		os.Stdout.WriteString("listening\n")
		for {
			c, err := l.Accept()
			if err != nil {
				os.Exit(0)
			}
			defer c.Close()
		}
	}
}

// INF-EL2 and ID-T8 on an inherited endpoint (ruling 47's addendum): the
// launcher creates the listener in its launch directory, hands only that
// handle to the engine's job, closes its copy, and reaches the engine
// through a client that binds the server before each call. A stranger of
// the same account that puts its own listener at the path is refused before
// a byte is sent.
func TestAnEngineServesItsInheritedEndpointAndAStrangerIsRefused(t *testing.T) {
	root, err := os.MkdirTemp("", "oa-ep-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	dir, err := enginelaunch.NewSocketDir(filepath.Join(root, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Remove()
	endpoint, err := enginelaunch.NewInheritedEndpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	var output syncBuffer
	p, err := Start(Spec{Program: program(t), Args: []string{"-test.run=^TestEndpointEngineHelper$"},
		Env: childEnv("", "OA_KIT_ENDPOINT_ENGINE="+endpoint.Argument()), Inherit: endpoint.Inherit(), Output: &output})
	if handedErr := endpoint.Handed(); handedErr != nil {
		t.Fatal(handedErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Stop(StopWithin) })

	client := enginelaunch.EndpointClient(endpoint.Socket, p.Contains(), 10*time.Second, 0)
	reply, err := client.ExchangeFrame([]byte("ping"))
	if err != nil || string(reply) != "engine:ping" {
		t.Fatalf("the engine answered %q, %v; %s", reply, err, output.String())
	}
	if err := enginelaunch.CheckSocketOnly(nil, p.Contains()); err != nil {
		t.Fatal(err)
	}

	// The socket file is held without delete sharing: no other listener's
	// file can take its place while the launch runs.
	if err := os.Remove(endpoint.Socket); err == nil {
		t.Fatal("the endpoint's socket file could be removed while the launch runs")
	}
	if err := os.Rename(endpoint.Socket, endpoint.Socket+".moved"); err == nil {
		t.Fatal("the endpoint's socket file could be renamed while the launch runs")
	}
	// A stranger of the same account listening on a path of its own is
	// refused when the launcher dials it as this engine's endpoint.
	strangerPath := filepath.Join(filepath.Dir(dir.Dir), "x.sock")
	stranger := exec.Command(program(t), "-test.run=^TestEndpointEngineHelper$")
	stranger.Env = append(os.Environ(), "OA_KIT_ENDPOINT_STRANGER="+strangerPath)
	stdout, err := stranger.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := stranger.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stranger.Process.Kill(); _ = stranger.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || strings.TrimSpace(line) != "listening" {
		t.Fatalf("the stranger: %q %v", line, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := enginelaunch.DialEndpoint(ctx, strangerPath, p.Contains())
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(err, enginelaunch.ErrEndpoint) || !errors.Is(err, identity.ErrPeerMoved) {
		t.Fatalf("a stranger's listener dialed as the endpoint: %v; wanted ErrEndpoint and ErrPeerMoved", err)
	}
	strangerClient := enginelaunch.EndpointClient(strangerPath, p.Contains(), 10*time.Second, 0)
	if _, err := strangerClient.ExchangeFrame([]byte("ping")); err == nil {
		t.Fatal("a call reached the stranger's listener")
	}
	if reply, err := client.ExchangeFrame([]byte("again")); err != nil || string(reply) != "engine:again" {
		t.Fatalf("the engine after the stranger: %q, %v", reply, err)
	}
	p.Stop(StopWithin)
	if err := endpoint.Close(); err != nil {
		t.Fatalf("releasing the endpoint: %v", err)
	}
}
