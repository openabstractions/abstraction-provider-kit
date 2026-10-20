//go:build windows

package enginereceiver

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

// holdEnv makes this test binary a stranger that opens holdCount
// connections to the endpoint it names, sends nothing, prints how many it
// opened and holds them until its standard input ends.
const holdEnv = "OA_RECEIVER_HOLD"

const holdCount = 140

var built struct {
	once sync.Once
	dir  string
	err  error
}

func TestMain(m *testing.M) {
	if path := os.Getenv(strangerEnv); path != "" {
		fmt.Print(stranger(path))
		os.Exit(0)
	}
	if path := os.Getenv(holdEnv); path != "" {
		var held []net.Conn
		for range holdCount {
			if c, err := net.DialTimeout("unix", path, 10*time.Second); err == nil {
				held = append(held, c)
			}
		}
		fmt.Printf("held %d\n", len(held))
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	code := personfolders.Main(m)
	if built.dir != "" {
		os.RemoveAll(built.dir)
	}
	os.Exit(code)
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

// buildDir is one temporary folder for the engines this run builds.
func buildDir(t *testing.T) string {
	built.once.Do(func() { built.dir, built.err = os.MkdirTemp("", "oa-engine-build") })
	if built.err != nil {
		t.Fatal(built.err)
	}
	return built.dir
}

// vcvars is OA_ENDPOINT_VCVARS, vcvars64.bat, or the test skips.
func vcvars(t *testing.T, prebuilt string) string {
	v := os.Getenv("OA_ENDPOINT_VCVARS")
	if v == "" {
		t.Skipf("set %s to a built engine, or OA_ENDPOINT_VCVARS to vcvars64.bat", prebuilt)
	}
	return v
}

func runBat(t *testing.T, dir, name, script string) {
	t.Helper()
	bat := filepath.Join(dir, name)
	if err := os.WriteFile(bat, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "cmd", "/c", bat).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, out)
	}
}

var buildMu sync.Mutex

// probe is the built testdata/probe.cpp: OA_ENDPOINT_CHILD names one, or
// the test compiles it with OA_ENDPOINT_VCVARS.
func probe(t *testing.T) string {
	if p := os.Getenv("OA_ENDPOINT_CHILD"); p != "" {
		return p
	}
	v := vcvars(t, "OA_ENDPOINT_CHILD")
	buildMu.Lock()
	defer buildMu.Unlock()
	dir := buildDir(t)
	exe := filepath.Join(dir, "probe.exe")
	if _, err := os.Stat(exe); err == nil {
		return exe
	}
	source, err := filepath.Abs(filepath.Join("testdata", "probe.cpp"))
	if err != nil {
		t.Fatal(err)
	}
	flat, err := filepath.Abs(filepath.Dir(privateInput(t, "..", "..", "..", "..", "abstraction-identity")))
	if err != nil {
		t.Fatal(err)
	}
	include := filepath.Join(flat, "abstraction-identity", "cpp")
	runBat(t, dir, "probe.bat", fmt.Sprintf("@echo off\r\ncd /d \"%s\"\r\ncall \"%s\" >nul || exit /b 1\r\n"+
		"cl /nologo /std:c++17 /EHsc /W4 /WX /I \"%s\" /I \"%s\" /Fe:probe.exe \"%s\" || exit /b 1\r\n",
		dir, v, filepath.Join(include, "include"), include, source))
	return exe
}

// templateEngine is the built testdata/engine: OA_ENGINE_TEMPLATE names a
// built engine-template.exe, or the test runs the template's build.bat with
// OA_ENDPOINT_VCVARS.
func templateEngine(t *testing.T) string {
	if p := os.Getenv("OA_ENGINE_TEMPLATE"); p != "" {
		return p
	}
	v := vcvars(t, "OA_ENGINE_TEMPLATE")
	buildMu.Lock()
	defer buildMu.Unlock()
	dir := filepath.Join(buildDir(t), "template")
	exe := filepath.Join(dir, "engine-template.exe")
	if _, err := os.Stat(exe); err == nil {
		return exe
	}
	script, err := filepath.Abs(filepath.Join(templateFolder(t), "build.bat"))
	if err != nil {
		t.Fatal(err)
	}
	flat, err := filepath.Abs(filepath.Dir(privateInput(t, "..", "..", "..", "..", "abstraction-identity")))
	if err != nil {
		t.Fatal(err)
	}
	runBat(t, buildDir(t), "template.bat", fmt.Sprintf("@echo off\r\ncall \"%s\" \"%s\" \"%s\" \"%s\" || exit /b 1\r\n", script, v, dir, flat))
	return exe
}

// templateFolder is the module's own engine fixture; a missing one fails.
func templateFolder(t *testing.T) string {
	dir, err := filepath.Abs(filepath.Join("testdata", "engine"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "build.bat")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// output is an engine's standard error, read while the engine writes it.
type output struct {
	mu   sync.Mutex
	text strings.Builder
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

// launched is one engine started with an inherited endpoint.
type launched struct {
	path   string
	cmd    *exec.Cmd
	stdout *bufio.Reader
	stderr *output
	waited chan error
}

// launch creates, binds and listens on an AF_UNIX socket in a new folder,
// and starts program with that one handle in its handle list. Each argument
// holding {endpoint} receives oa-endpoint:<N>. The launcher closes its own
// copy of the listener once the engine holds it (ruling 47, addendum 1).
func launch(t *testing.T, program string, args ...string) *launched {
	t.Helper()
	dir, err := os.MkdirTemp("", "oae")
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
	expanded := make([]string, len(args))
	for i, a := range args {
		expanded[i] = strings.ReplaceAll(a, "{endpoint}", endpoint)
	}
	cmd := exec.Command(program, expanded...)
	// The engine names its launcher by a handle to this process (KIT-PK4).
	launcher := launcherHandle(t)
	defer windows.CloseHandle(launcher)
	cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), launcherVariable(launcher)}
	e := &launched{path: path, cmd: cmd, stderr: &output{}, waited: make(chan error, 1)}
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
