//go:build windows

package inheritedendpoint

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/openabstractions/abstraction-provider-kit/go/internal/personfolders"
)

// sioAFUnixGetPeerPID is SIO_AF_UNIX_GETPEERPID, _WSAIOR(IOC_VENDOR, 256).
const sioAFUnixGetPeerPID = 0x40000000 | 0x18000000 | 256

// strangerEnv makes this test binary a stranger process that dials the
// endpoint and prints the line it reads.
const strangerEnv = "OA_ENDPOINT_STRANGER"

func TestMain(m *testing.M) {
	if path := os.Getenv(strangerEnv); path != "" {
		line, err := dial(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Print(line)
		os.Exit(0)
	}
	os.Exit(personfolders.Main(m))
}

func dial(path string) (string, error) {
	c, err := net.DialTimeout("unix", path, 10*time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return "", err
	}
	return bufio.NewReader(c).ReadString('\n')
}

// child is the built testdata/child.cpp: OA_ENDPOINT_CHILD names a built one, or
// OA_ENDPOINT_VCVARS names vcvars64.bat and the test compiles it.
func child(t *testing.T) string {
	if built := os.Getenv("OA_ENDPOINT_CHILD"); built != "" {
		return built
	}
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_CHILD to a built child.exe, or OA_ENDPOINT_VCVARS to vcvars64.bat")
	}
	source, err := filepath.Abs(filepath.Join("testdata", "child.cpp"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bat := filepath.Join(dir, "build.bat")
	script := fmt.Sprintf("@echo off\r\ncd /d \"%s\"\r\ncall \"%s\" >nul || exit /b 1\r\ncl /nologo /EHsc /W4 /Fe:child.exe \"%s\" ws2_32.lib || exit /b 1\r\n", dir, vcvars, source)
	if err := os.WriteFile(bat, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "cmd", "/c", bat).CombinedOutput(); err != nil {
		t.Fatalf("building testdata/child.cpp: %v\n%s", err, out)
	}
	return filepath.Join(dir, "child.exe")
}

// peerLine is one line the child wrote.
type peerLine struct {
	family, parent, peer, admit, error int
}

func parse(t *testing.T, line string) peerLine {
	t.Helper()
	var p peerLine
	fields := map[string]*int{"family": &p.family, "parent": &p.parent, "peer": &p.peer, "admit": &p.admit, "error": &p.error}
	for _, word := range strings.Fields(line) {
		key, value, ok := strings.Cut(word, "=")
		n, err := strconv.Atoi(value)
		if !ok || err != nil || fields[key] == nil {
			t.Fatalf("the child wrote %q", line)
		}
		*fields[key] = n
	}
	return p
}

// TestInheritedUnixListenerReachesTheChild creates, binds and listens on an
// AF_UNIX socket, passes only that handle to the C++ child in its handle
// list as oa-endpoint:<N>, and connects twice: from this process, its
// launcher, and from a stranger process. The child accepts both on the
// inherited listener and reports each peer's kernel process id. The
// launcher's own reading of the server end's process id is logged beside.
// No TCP or UDP socket is opened.
func TestInheritedUnixListenerReachesTheChild(t *testing.T) {
	program := child(t)
	dir, err := os.MkdirTemp("", "oae")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "e.sock")
	if len(path) >= 108 {
		t.Fatalf("socket path %s is %d bytes", path, len(path))
	}

	var data windows.WSAData
	if err := windows.WSAStartup(uint32(0x0202), &data); err != nil {
		t.Fatal(err)
	}
	s, err := windows.WSASocket(windows.AF_UNIX, windows.SOCK_STREAM, 0, nil, 0, windows.WSA_FLAG_NO_HANDLE_INHERIT)
	if err != nil {
		t.Fatalf("socket: %v", err)
	}
	listening := true
	defer func() {
		if listening {
			windows.Closesocket(s)
		}
	}()
	if err := windows.Bind(s, &windows.SockaddrUnix{Name: path}); err != nil {
		t.Fatalf("bind %s: %v", path, err)
	}
	if err := windows.Listen(s, 2); err != nil {
		t.Fatalf("listen: %v", err)
	}
	// The handle list makes exactly this handle inheritable in the child;
	// it must carry the inherit flag for CreateProcess to accept it.
	if err := windows.SetHandleInformation(s, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		t.Fatalf("mark the listener inheritable: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, fmt.Sprintf("oa-endpoint:%d", uintptr(s)))
	cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot")}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(s)}}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the child: %v", err)
	}
	// The launcher keeps no listener once the child holds it.
	windows.Closesocket(s)
	listening = false

	// The launcher's connection: what the kernel names for the server end,
	// and what the child names for this end.
	c, err := net.DialTimeout("unix", path, 10*time.Second)
	if err != nil {
		t.Fatalf("dial the child: %v", err)
	}
	var server uint32
	var serverErr error
	raw, err := c.(*net.UnixConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Control(func(fd uintptr) {
		var returned uint32
		serverErr = windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0, (*byte)(unsafe.Pointer(&server)), uint32(unsafe.Sizeof(server)), &returned, nil, 0)
	}); err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(10 * time.Second))
	line, err := bufio.NewReader(c).ReadString('\n')
	c.Close()
	if err != nil {
		t.Fatalf("read the child's line: %v; child stderr %q", err, stderr.String())
	}
	launcher := parse(t, line)

	// A stranger: another process of this account dials the same endpoint.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stranger := exec.CommandContext(ctx, self)
	stranger.Env = append(os.Environ(), strangerEnv+"="+path)
	out, err := stranger.Output()
	if err != nil {
		t.Fatalf("the stranger: %v", err)
	}
	strange := parse(t, string(out))
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the child: %v; stderr %q", err, stderr.String())
	}

	report := fmt.Sprintf("launcher pid %d, child pid %d, stranger pid %d\nchild, launcher's connection: %s\nchild, stranger's connection: %s\nlauncher reads the server end's process id: %d (error %v)\n",
		os.Getpid(), cmd.Process.Pid, stranger.Process.Pid, strings.TrimSpace(line), strings.TrimSpace(string(out)), server, serverErr)
	t.Log(report)
	// OA_ENDPOINT_OUT, when set, names a file that receives the report.
	if file := os.Getenv("OA_ENDPOINT_OUT"); file != "" {
		if err := os.WriteFile(file, []byte(report), 0o644); err != nil {
			t.Error(err)
		}
	}

	if launcher.family != windows.AF_UNIX || launcher.error != 0 {
		t.Fatalf("the child's first connection: %+v", launcher)
	}
	if launcher.parent != os.Getpid() || launcher.peer != os.Getpid() || launcher.admit != 1 {
		t.Fatalf("the child did not read its launcher %d as its peer: %+v", os.Getpid(), launcher)
	}
	if strange.peer != stranger.Process.Pid || strange.admit != 0 {
		t.Fatalf("the child admitted a stranger: %+v", strange)
	}
}
