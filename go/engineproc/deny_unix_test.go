//go:build linux || darwin

package engineproc

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// An engine started with DenyNetwork is refused by the kernel inside the
// call when it connects to a loopback listener, still serves its AF_UNIX
// path socket, and opens no TCP listener anyone outside reaches (KIT-P7):
// macOS's sandbox profile refuses the listen itself; Linux's network
// namespace lets it bind a loopback that is down and that no other
// namespace shares.
func TestTheKernelDeniesAnEngineTheNetwork(t *testing.T) {
	provider, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	dir, err := os.MkdirTemp("", "oa-deny")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "e.sock")
	out := &listenWatch{listening: make(chan struct{})}
	exits := make(chan Exit, 1)
	p, err := Start(Spec{Program: program(t), Env: childEnv("network", "OA_KIT_DIAL="+provider.Addr().String(), "OA_KIT_UNIX="+socket),
		Output: out, DenyNetwork: true, Exited: func(x Exit) { exits <- x }})
	if errors.Is(err, ErrNetworkDeny) {
		t.Skipf("this kernel refuses the deny: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(StopWithin)
	if !p.NetworkDenied() {
		t.Fatal("a started deny is not reported")
	}
	select {
	case <-out.listening:
	case x := <-exits:
		t.Fatalf("the engine ended before it served: %+v\n%s", x, out.String())
	case <-time.After(30 * time.Second):
		t.Fatalf("the engine did not listen:\n%s", out.String())
	}
	text := out.String()
	if !strings.Contains(text, "dial=refused") {
		t.Fatalf("the engine reached the provider's loopback listener:\n%s", text)
	}
	opened := regexp.MustCompile(`listen=opened (\S+)`).FindStringSubmatch(text)
	switch {
	case runtime.GOOS == "darwin" && opened != nil:
		t.Fatalf("the sandbox profile let the engine open a TCP listener:\n%s", text)
	case opened != nil:
		if c, err := net.DialTimeout("tcp", opened[1], time.Second); err == nil {
			c.Close()
			t.Fatalf("the provider reached the engine's TCP listener %s from outside its namespace", opened[1])
		}
	case !strings.Contains(text, "listen=refused"):
		t.Fatalf("no listen answer:\n%s", text)
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatalf("the engine's AF_UNIX socket: %v\n%s", err, out.String())
	}
	got, err := io.ReadAll(conn)
	conn.Close()
	if err != nil || string(got) != "served over AF_UNIX\n" {
		t.Fatalf("AF_UNIX: %q %v", got, err)
	}
	if x := waitExit(t, exits); x.Exit.Code != 0 {
		t.Fatalf("exit %+v\n%s", x, out.String())
	}
	provider.(*net.TCPListener).SetDeadline(time.Now())
	if c, err := provider.Accept(); err == nil {
		c.Close()
		t.Fatal("the provider's listener accepted a connection from the denied engine")
	}
	t.Logf("%s", text)
}

// listenWatch is the fake engine's output; listening closes once it has
// written its AF_UNIX line.
type listenWatch struct {
	syncBuffer
	listening chan struct{}
	once      sync.Once
}

func (w *listenWatch) Write(p []byte) (int, error) {
	n, err := w.syncBuffer.Write(p)
	if strings.Contains(w.syncBuffer.String(), "unix=") {
		w.once.Do(func() { close(w.listening) })
	}
	return n, err
}
