//go:build windows

package pythonreceiver

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"golang.org/x/sys/windows"

	"github.com/openabstractions/abstraction-provider-kit/go/internal/personfolders"
)

// strangerEnv makes this test binary a stranger process of the same account
// that calls the endpoint it names and prints what it read.
const strangerEnv = "OA_RECEIVER_STRANGER"

// floodEnv makes this test binary a stranger that opens floodConnections
// connections to the endpoint it names, sends nothing on them, prints how
// many it opened, and holds them until its standard input closes.
const floodEnv = "OA_RECEIVER_FLOOD"

// floodConnections exceeds the receiver's 128 connection slots.
const floodConnections = 140

func TestMain(m *testing.M) {
	if path := os.Getenv(strangerEnv); path != "" {
		fmt.Print(stranger(path))
		os.Exit(0)
	}
	if path := os.Getenv(floodEnv); path != "" {
		flood(path)
		os.Exit(0)
	}
	os.Exit(personfolders.Main(m))
}

// stranger calls the endpoint three ways and reports each outcome on one
// line: a framed exchange through listen.FrameClient, and the raw bytes
// answered to a plain request and to a session opening.
func stranger(path string) string {
	client := listen.FrameClient{Endpoint: path, Timeout: 10 * time.Second, Dialer: dialUnix}
	_, err := client.ExchangeFrame([]byte("hello"))
	single := "answered"
	if errors.Is(err, listen.ErrCallerProofUnmet) {
		single = "refused"
	} else if err != nil {
		single = "error:" + strings.ReplaceAll(err.Error(), " ", "_")
	}
	return fmt.Sprintf("single=%s raw=%s session=%s\n", single,
		rawAnswer(path, frame(5, []byte("hello"))), rawAnswer(path, word(0x80000005)))
}

// flood holds idle connections, retrying a dial the listener's backlog
// turns away.
func flood(path string) {
	var held []net.Conn
	for attempts := 0; len(held) < floodConnections && attempts < 20*floodConnections; attempts++ {
		c, err := net.DialTimeout("unix", path, 10*time.Second)
		if err != nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		held = append(held, c)
	}
	fmt.Printf("held %d\n", len(held))
	io.Copy(io.Discard, os.Stdin)
	for _, c := range held {
		c.Close()
	}
}

// rawAnswer sends request bytes on a new connection and reads everything
// the endpoint answers until it closes, in hexadecimal.
func rawAnswer(path string, request []byte) string {
	c, err := net.DialTimeout("unix", path, 10*time.Second)
	if err != nil {
		return "dial:" + err.Error()
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write(request); err != nil {
		return "write:" + err.Error()
	}
	answer, failure := drain(c, time.Now().Add(10*time.Second))
	if failure != "" && len(answer) == 0 {
		return "read:" + strings.ReplaceAll(failure, " ", "_")
	}
	return hex.EncodeToString(answer)
}

func dialUnix(ctx context.Context, path string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}

func word(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }

func frame(header uint32, body []byte) []byte { return append(word(header), body...) }

var interpreter struct {
	once sync.Once
	path string
	err  error
}

// python is the real python.exe of Python 3.12, which the stand-ins run on.
// The py launcher would start it as a child of its own, so the stand-in's
// parent would be py.exe; the tests start python.exe directly. Without py
// -3.12 the tests skip.
func python(t *testing.T) string {
	t.Helper()
	interpreter.once.Do(func() {
		var out []byte
		if out, interpreter.err = exec.Command("py", "-3.12", "-c", "import sys; print(sys.executable)").Output(); interpreter.err == nil {
			interpreter.path = strings.TrimSpace(string(out))
		}
	})
	if interpreter.err != nil || interpreter.path == "" {
		t.Skipf("the Python stand-ins need py -3.12: %v", interpreter.err)
	}
	return interpreter.path
}

// script is a stand-in under testdata, by absolute path.
func script(t *testing.T, name string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// launched is one engine started with an inherited endpoint.
type launched struct {
	path   string
	cmd    *exec.Cmd
	stdout *bufio.Reader
	stderr *lockedBuilder
	waited chan error
}

// lockedBuilder is a strings.Builder the engine's stderr copier and the test
// can share.
type lockedBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

// launch creates, binds and listens on an AF_UNIX socket in a new folder,
// and starts the Python stand-in with that one handle in its handle list.
// Each argument holding {endpoint} receives oa-endpoint:<N>. The launcher
// closes its own copy of the listener once the engine holds it (ruling 47,
// addendum 1).
func launch(t *testing.T, args ...string) *launched {
	t.Helper()
	program := python(t)
	dir, err := os.MkdirTemp("", "oap")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "e.sock")

	var data windows.WSAData
	if err := windows.WSAStartup(uint32(0x0202), &data); err != nil {
		t.Fatal(err)
	}
	s, err := windows.WSASocket(windows.AF_UNIX, windows.SOCK_STREAM, 0, nil, 0, windows.WSA_FLAG_NO_HANDLE_INHERIT)
	if err != nil {
		t.Fatalf("socket: %v", err)
	}
	defer windows.Closesocket(s)
	if err := windows.Bind(s, &windows.SockaddrUnix{Name: path}); err != nil {
		t.Fatalf("bind %s: %v", path, err)
	}
	if err := windows.Listen(s, 16); err != nil {
		t.Fatalf("listen: %v", err)
	}
	if err := windows.SetHandleInformation(s, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		t.Fatalf("mark the listener inheritable: %v", err)
	}
	endpoint := fmt.Sprintf("oa-endpoint:%d", uintptr(s))
	expanded := []string{"-I", "-B"}
	for _, a := range args {
		expanded = append(expanded, strings.ReplaceAll(a, "{endpoint}", endpoint))
	}
	cmd := exec.Command(program, expanded...)
	// The engine names its launcher by a handle to this process (KIT-PK4).
	launcher := launcherHandle(t)
	defer windows.CloseHandle(launcher)
	cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), launcherVariable(launcher)}
	e := &launched{path: path, cmd: cmd, stderr: &lockedBuilder{}, waited: make(chan error, 1)}
	cmd.Stderr = e.stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	e.stdout = bufio.NewReader(out)
	cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(s), syscall.Handle(launcher)}}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", program, err)
	}
	go func() { e.waited <- cmd.Wait() }()
	t.Cleanup(func() {
		select {
		case <-e.waited:
		default:
			cmd.Process.Kill()
			<-e.waited
		}
		if t.Failed() {
			t.Logf("engine stderr:\n%s", e.stderr.String())
		}
	})
	return e
}

func (b *lockedBuilder) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuilder) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// client is a FrameClient for the launcher's single exchanges.
func (e *launched) client() listen.FrameClient {
	return listen.FrameClient{Endpoint: e.path, Timeout: 10 * time.Second, Dialer: dialUnix}
}

func (e *launched) dial(t *testing.T) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("unix", e.path, 10*time.Second)
	if err != nil {
		t.Fatalf("dial the engine: %v", err)
	}
	c.SetDeadline(time.Now().Add(20 * time.Second))
	t.Cleanup(func() { c.Close() })
	return c
}

// ended waits until the engine ends c or deadline passes, and fails on any
// byte the engine sends first.
func ended(t *testing.T, c net.Conn, deadline time.Time) {
	t.Helper()
	answer, failure := drain(c, deadline)
	if failure == "" && len(answer) != 0 {
		failure = fmt.Sprintf("the engine sent %x before ending the connection", answer)
	}
	if failure != "" {
		t.Fatal(failure)
	}
}

// drain reads c until the engine ends it or deadline passes, and returns
// the bytes read and why it stopped early. It waits with WSAPoll and
// receives only what the poll reports: Go's net.Conn on Windows AF_UNIX,
// and a blocking recv, can miss a close that arrives as the receive is
// posted, while the poll reports every hang-up (listen peerclose_windows.go).
func drain(c net.Conn, deadline time.Time) ([]byte, string) {
	raw, err := c.(*net.UnixConn).SyscallConn()
	if err != nil {
		return nil, err.Error()
	}
	const pollHup, pollErr, pollReadNormal = 0x0002, 0x0001, 0x0100
	var answer []byte
	var failure string
	err = raw.Control(func(fd uintptr) {
		for {
			wait := time.Until(deadline).Milliseconds()
			if wait <= 0 {
				failure = "the engine held the connection open"
				return
			}
			p := struct {
				fd              uintptr
				events, revents int16
			}{fd: fd, events: pollReadNormal}
			if r, _, e := wsaPoll.Call(uintptr(unsafe.Pointer(&p)), 1, uintptr(wait)); int32(r) < 0 {
				failure = "WSAPoll: " + e.Error()
				return
			} else if r == 0 {
				continue
			}
			if p.revents&pollReadNormal == 0 && p.revents&(pollHup|pollErr) != 0 {
				return
			}
			var b [4096]byte
			n, _, e := wsaRecv.Call(fd, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0)
			switch int32(n) {
			case 0:
				return
			case -1:
				failure = "recv: " + e.Error()
				return
			}
			answer = append(answer, b[:n]...)
		}
	})
	if err != nil {
		return answer, err.Error()
	}
	return answer, failure
}

var (
	winsock = windows.NewLazySystemDLL("ws2_32.dll")
	wsaPoll = winsock.NewProc("WSAPoll")
	wsaRecv = winsock.NewProc("recv")
)

// exit waits for the engine to end and returns its exit code.
func (e *launched) exit(t *testing.T) int {
	t.Helper()
	select {
	case err := <-e.waited:
		e.waited <- err
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0
	case <-time.After(20 * time.Second):
		t.Fatalf("the engine did not end; stderr %q", e.stderr.String())
		return -1
	}
}

// noInternetSockets fails when the engine holds a TCP socket in any state
// or a bound UDP socket (INF-EL2's socket check, ruling 47.14).
func (e *launched) noInternetSockets(t *testing.T) {
	t.Helper()
	all, err := identity.AllSockets()
	if err != nil {
		t.Fatalf("read the socket owner tables: %v", err)
	}
	for _, s := range all {
		if s.PID == e.cmd.Process.Pid {
			t.Errorf("the engine holds %s %s:%d", s.Proto, s.Addr, s.Port)
		}
	}
}

func readWord(t *testing.T, r io.Reader) uint32 {
	t.Helper()
	var b [4]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		t.Fatalf("read a header: %v", err)
	}
	return binary.BigEndian.Uint32(b[:])
}

func readBody(t *testing.T, r io.Reader, n uint32) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		t.Fatalf("read a body of %d bytes: %v", n, err)
	}
	return string(b)
}
