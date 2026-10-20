//go:build windows || linux

package enginehttp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

func TestEngineHTTPHelperProcess(t *testing.T) {
	marker := os.Getenv("OA_ENGINEHTTP_TEST_MARKER")
	if marker == "" {
		return
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		os.Exit(2)
	}
	fmt.Println(l.Addr().String())
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = os.WriteFile(marker, []byte("request"), 0600)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})}
	_ = server.Serve(l)
}

func childServer(t *testing.T) (string, identity.Process, string) {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "request-seen")
	child := exec.Command(os.Args[0], "-test.run=^TestEngineHTTPHelperProcess$")
	child.Env = append(os.Environ(), "OA_ENGINEHTTP_TEST_MARKER="+marker)
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	address, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	address = strings.TrimSpace(address)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	peer, err := InspectListener(ctx, "http://"+address)
	if err != nil {
		t.Fatal(err)
	}
	process, proof := peer.Process.Get()
	if proof < identity.ProofBound || process.PID != child.Process.Pid || process.StartTime.IsZero() {
		t.Fatalf("unexpected child generation: %+v", process)
	}
	return "http://" + address, process, marker
}

func TestClientBindsExpectedServerBeforeHTTP(t *testing.T) {
	base, expected, marker := childServer(t)
	client, err := NewClient(base, expected)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, base+"/api/v1/health", nil)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || string(data) != `{"status":"ok"}` {
		t.Fatalf("bound body read: %q, %v", data, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status %d", response.StatusCode)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("expected child saw no request: %v", err)
	}
}

func TestClientFirstWriteCheck(t *testing.T) {
	base, expected, marker := childServer(t)
	client, err := NewClient(base, expected)
	if err != nil {
		t.Fatal(err)
	}
	checkLocalFirstWrite(t, client, base+"/health", marker)
}

func checkLocalFirstWrite(t *testing.T, client *http.Client, address, marker string) {
	t.Helper()
	refused := errors.New("fixture first write refused")
	for _, want := range []error{refused, nil} {
		var calls atomic.Int32
		ctx := WithFirstWriteCheck(t.Context(), func() error {
			calls.Add(1)
			return want
		})
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if want != nil {
			if response != nil {
				response.Body.Close()
			}
			if !errors.Is(err, want) || calls.Load() != 1 {
				t.Fatalf("first write refusal: %v after %d checks", err, calls.Load())
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused request reached the engine: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || string(data) != `{"status":"ok"}` || calls.Load() != 1 {
			t.Fatalf("permitted first write: body %q, error %v, checks %d", data, err, calls.Load())
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("permitted request did not reach the engine: %v", err)
		}
	}
}

func TestClientFirstWriteChecksOriginalCancellationAfterPeerProof(t *testing.T) {
	base, expected, marker := childServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checks := 0
	client, err := NewClientWithVerifier(base, func(process identity.Process) (bool, error) {
		checks++
		if checks == 2 {
			cancel()
		}
		return sameProcess(expected)(process)
	})
	if err != nil {
		t.Fatal(err)
	}
	hookCalled := false
	requestCtx := WithFirstWriteCheck(ctx, func() error { hookCalled = true; return nil })
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, base+"/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	host := client.Transport.(*fixedHost)
	// Give the transport the same detached context net/http uses. The
	// real peer verifier cancels the original request on its write check.
	conn, err := host.next.(*http.Transport).DialContext(context.WithoutCancel(withRequestContext(request).Context()), "tcp", host.address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if n, err := conn.Write([]byte("GET /health HTTP/1.1\r\nHost: engine\r\n\r\n")); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled first write: %d bytes, %v", n, err)
	}
	if checks != 2 || hookCalled {
		t.Fatalf("cancelled first write ran %d peer checks and hook=%t", checks, hookCalled)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled request reached the engine: %v", err)
	}
}

func TestClientVerifiesTheBoundPeerAtFirstWrite(t *testing.T) {
	base, expected, marker := childServer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var checks, releases atomic.Int32
	releaseDone := make(chan struct{}, 2)
	var permit atomic.Bool
	revoked := errors.New("app registration was withdrawn")
	client, err := NewClientWithPeerVerifier(base, func(process identity.Process) (bool, error) {
		return process.PID == expected.PID && process.StartTime.Equal(expected.StartTime), nil
	}, func(call context.Context, peer *identity.Peer) (func() error, func(), error) {
		process, err := peer.Process.AtLeast(identity.ProofBound)
		got, gotDeadline := call.Deadline()
		want, _ := ctx.Deadline()
		if err != nil || process.PID != expected.PID || !process.StartTime.Equal(expected.StartTime) || !gotDeadline || !got.Equal(want) {
			return nil, nil, fmt.Errorf("the verifier lost the bound process or request deadline: %v, %v", process, err)
		}
		return func() error {
				if checks.Add(1)-releases.Load() != 1 {
					return errors.New("the final guard ran after its evidence was released")
				}
				if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("the first bytes reached the engine before proof: %v", err)
				}
				if !permit.Load() {
					return revoked
				}
				return nil
			}, func() {
				releases.Add(1)
				releaseDone <- struct{}{}
			}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ask := func() (*http.Response, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		return client.Do(request)
	}
	if _, err := ask(); !errors.Is(err, revoked) || !errors.Is(err, ErrEnginePeer) {
		t.Fatalf("a refused first-write proof dispatched HTTP: %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refusal reached the engine: %v", err)
	}
	waitForRelease := func() {
		t.Helper()
		select {
		case <-releaseDone:
		case <-ctx.Done():
			t.Fatal("the connection did not release its admission evidence")
		}
	}
	waitForRelease()
	permit.Store(true)
	response, err := ask()
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	waitForRelease()
	if response.StatusCode != http.StatusOK || checks.Load() != 2 || releases.Load() != 2 {
		t.Fatalf("first-write proof was not checked and released once per connection: %d, %d, %d", response.StatusCode, checks.Load(), releases.Load())
	}
}

func TestClientRefusesWrongGenerationBeforeHTTP(t *testing.T) {
	base, expected, marker := childServer(t)
	expected.StartTime = expected.StartTime.Add(time.Second)
	client, err := NewClient(base, expected)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodGet, base+"/api/v1/health", nil)
	if _, err := client.Do(request); !errors.Is(err, ErrEnginePeer) {
		t.Fatalf("wrong generation accepted: %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("request reached unapproved listener: %v", err)
	}
}

func TestClientConfinesURLs(t *testing.T) {
	base, expected, marker := childServer(t)
	client, err := NewClient(base, expected)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:1/api/v1/health", nil)
	if _, err := client.Do(request); !errors.Is(err, ErrEnginePeer) {
		t.Fatalf("foreign address accepted: %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected request: %v", err)
	}
}

func TestClientVerifierRefusesUncontainedListener(t *testing.T) {
	base, expected, marker := childServer(t)
	var called atomic.Bool
	client, err := NewClientWithVerifier(base, func(process identity.Process) (bool, error) {
		called.Store(true)
		if process.PID != expected.PID || !process.StartTime.Equal(expected.StartTime) {
			return false, fmt.Errorf("unexpected process: %+v", process)
		}
		return false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodGet, base+"/api/v1/health", nil)
	if _, err := client.Do(request); !errors.Is(err, ErrEnginePeer) || !called.Load() {
		t.Fatalf("uncontained listener accepted: %v, verifier called: %v", err, called.Load())
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("request reached uncontained listener: %v", err)
	}
}
