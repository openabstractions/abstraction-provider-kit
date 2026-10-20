package enginelaunch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// EndpointPrefix begins the argument that names an engine's inherited
// endpoint, oa-endpoint:<N> (identity.EndpointPrefix).
const EndpointPrefix = identity.EndpointPrefix

// LauncherVariable names the engine's launcher in its environment on
// Windows (identity.LauncherVariable).
const LauncherVariable = identity.LauncherVariable

// LauncherPrefix begins LauncherVariable's value (identity.LauncherPrefix).
const LauncherPrefix = identity.LauncherPrefix

// ErrEndpoint reports an inherited endpoint the kit could not create, or a
// connection to one whose server is not the engine's (INF-EL2, ID-T8).
var ErrEndpoint = errors.New("enginelaunch: engine endpoint refused")

// An InheritedEndpoint is one launch's inherited endpoint: the AF_UNIX listener the
// launcher creates at its launch directory's socket path and hands to the
// engine, which accepts on it and creates no endpoint of its own (ruling 47,
// choice 16, and its addendum). The listener is created not inheritable and
// marked inheritable only for the handle list of the engine's start; the
// launcher closes its copy with Handed as soon as the engine's process
// exists, so from then on only the engine's job holds it. On Windows the
// launch also hands the engine a handle to the launcher's own process, with
// SYNCHRONIZE and PROCESS_QUERY_LIMITED_INFORMATION alone, named by
// Environment: the engine names its launcher by it, holds it for its
// lifetime and reads no other process by id (KIT-PK4).
type InheritedEndpoint struct {
	// Socket is the listener's path, the launch directory's SocketName.
	Socket string
	mu     sync.Mutex
	handle uintptr
	// launcher is the handle to this process the engine inherits; zero
	// outside Windows.
	launcher uintptr
	open     bool
	// pin holds the socket file open without delete sharing where the
	// platform has it, so no other listener's file can be moved onto the
	// path while the launch runs; Close releases it.
	pin uintptr
}

// NewInheritedEndpoint creates, binds and listens on dir's socket path.
func NewInheritedEndpoint(dir *SocketDir) (*InheritedEndpoint, error) {
	if dir == nil || dir.Socket == "" {
		return nil, fmt.Errorf("%w: no launch directory", ErrEndpoint)
	}
	handle, pin, err := listenInherited(dir.Socket)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrEndpoint, dir.Socket, err)
	}
	launcher, err := launcherHandle()
	if err != nil {
		//unchecked: the setup failure is the error returned
		closeListener(handle)
		//unchecked: the setup failure is the error returned
		unpinSocket(pin)
		return nil, fmt.Errorf("%w: the launcher handle: %v", ErrEndpoint, err)
	}
	return &InheritedEndpoint{Socket: dir.Socket, handle: handle, launcher: launcher, open: true, pin: pin}, nil
}

// Argument is the engine's {endpoint} word, oa-endpoint:<N>.
func (e *InheritedEndpoint) Argument() string {
	return EndpointPrefix + strconv.FormatUint(uint64(e.handle), 10)
}

// Inherit is the handle list the engine's start passes (FAC-P1): the
// listener and, on Windows, the launcher handle.
func (e *InheritedEndpoint) Inherit() []uintptr {
	if e.launcher == 0 {
		return []uintptr{e.handle}
	}
	return []uintptr{e.handle, e.launcher}
}

// Environment is what the engine's environment adds for this launch:
// ABSTRACTION_LAUNCHER=oa-launcher:<H> on Windows, nothing elsewhere.
func (e *InheritedEndpoint) Environment() []string {
	if e.launcher == 0 {
		return nil
	}
	return []string{LauncherVariable + "=" + LauncherPrefix + strconv.FormatUint(uint64(e.launcher), 10)}
}

// Handed closes the launcher's copies of the listener and of the launcher
// handle. Call it as soon as the engine's start returns, before the first
// dial, whether or not the start succeeded. It is idempotent.
func (e *InheritedEndpoint) Handed() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.open {
		return nil
	}
	e.open = false
	err := closeListener(e.handle)
	if e.launcher != 0 {
		err = errors.Join(err, closeLauncher(e.launcher))
	}
	return err
}

// Close closes the launcher's copy if it is still open and releases the
// socket file. Call it once the engine has exited, before the launch
// directory is removed. It is idempotent.
func (e *InheritedEndpoint) Close() error {
	err := e.Handed()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pin != 0 {
		err = errors.Join(err, unpinSocket(e.pin))
		e.pin = 0
	}
	return err
}

// DialEndpoint connects to the inherited endpoint at socket and binds its
// server before a byte is sent (identity BindInheritedUnixServer): the
// kernel must name this launcher, which created the listener, or a member of
// job, the engine's contained tree. The returned connection asks again
// before every read and write, and refuses with ErrEndpoint once the answer
// changes.
func DialEndpoint(ctx context.Context, socket string, job identity.TreeContains) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	// Linux keeps the listener's bound path as the server's name: a
	// listener whose file was moved onto socket names its own path.
	if runtime.GOOS == "linux" {
		if addr, ok := conn.RemoteAddr().(*net.UnixAddr); !ok || addr.Name != socket {
			//unchecked: the refusal is the error returned
			conn.Close()
			return nil, fmt.Errorf("%w: the server at %s is bound at another path", ErrEndpoint, socket)
		}
	}
	binding, err := identity.BindInheritedUnixServer(conn, job)
	if err != nil {
		//unchecked: the bind failure is the error returned
		conn.Close()
		return nil, fmt.Errorf("%w: %w", ErrEndpoint, err)
	}
	return &endpointConn{Conn: conn, binding: binding}, nil
}

// EndpointClient is a framed client of the engine at socket (IPC-F1..F4):
// each call dials, binds the server with DialEndpoint and exchanges one
// frame. timeout bounds each call and maxFrame each frame; zero reads the
// transport's defaults.
func EndpointClient(socket string, job identity.TreeContains, timeout time.Duration, maxFrame uint32) listen.FrameClient {
	return listen.FrameClient{Endpoint: socket, Timeout: timeout, MaxFrame: maxFrame,
		Dialer: func(ctx context.Context, path string) (net.Conn, error) { return DialEndpoint(ctx, path, job) }}
}

// endpointConn rechecks its binding before every read and write.
type endpointConn struct {
	net.Conn
	binding *identity.Binding
	once    sync.Once
}

func (c *endpointConn) check() error {
	if _, err := c.binding.Peer(); err != nil {
		return fmt.Errorf("%w: %w", ErrEndpoint, err)
	}
	return nil
}

func (c *endpointConn) Read(p []byte) (int, error) {
	if err := c.check(); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

func (c *endpointConn) Write(p []byte) (int, error) {
	if err := c.check(); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

// SyscallConn reaches the socket, where listen's Windows reader waits for
// bytes or the engine's close before each read.
func (c *endpointConn) SyscallConn() (syscall.RawConn, error) {
	sc, ok := c.Conn.(syscall.Conn)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	return sc.SyscallConn()
}

func (c *endpointConn) Close() error {
	var err error
	c.once.Do(func() { err = errors.Join(c.binding.Close(), c.Conn.Close()) })
	return err
}
