package enginehttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/peerclose"
)

// NewInheritedClient returns an HTTP client confined to one http-inherited
// engine: the engine serves HTTP on the listener its launcher created at
// socket and handed to it as oa-endpoint:<N> (provider kit KIT-PK4). Each
// request dials socket and binds the connection's server with identity
// BindInheritedUnixServer against job, the engine's contained tree, before
// its first byte, as enginelaunch.EndpointClient does; the binding is asked
// again before every read and write. Requests go to base "http://engine"
// (UnixHost). The client uses no proxy and keeps no idle connection.
func NewInheritedClient(socket string, job identity.TreeContains) (*http.Client, error) {
	if socket == "" || job == nil {
		return nil, fmt.Errorf("%w: missing endpoint path or engine job", ErrEnginePeer)
	}
	transport := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if host, _, err := net.SplitHostPort(addr); err != nil || host != UnixHost {
				return nil, fmt.Errorf("%w: no engine endpoint for %s", ErrEnginePeer, addr)
			}
			return dialInherited(ctx, socket, job)
		},
	}
	resolve := func(host string) (UnixEndpoint, bool) {
		return UnixEndpoint{Path: socket, Verify: func(identity.Process) (bool, error) { return true, nil }}, host == UnixHost
	}
	return &http.Client{
		Transport:     &unixHosts{resolve: resolve, next: transport},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

func dialInherited(ctx context.Context, socket string, job identity.TreeContains) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, dialFailure(err)
	}
	binding, err := identity.BindInheritedUnixServer(conn, job)
	if err != nil {
		//unchecked: the bind failure is the error returned
		conn.Close()
		return nil, fmt.Errorf("%w: %w", ErrEnginePeer, err)
	}
	// Windows AF_UNIX can lose the engine's close; the watch lets reads see
	// it, as for a socket engine (dialUnix).
	return &inheritedConn{Conn: peerclose.Watch(conn), binding: binding, firstWrite: firstWrite{ctx: requestContext(ctx)}}, nil
}

// inheritedConn rechecks its binding before every read and write.
type inheritedConn struct {
	net.Conn
	binding    *identity.Binding
	firstWrite firstWrite
	once       sync.Once
}

func (c *inheritedConn) check() error {
	if _, err := c.binding.Peer(); err != nil {
		return fmt.Errorf("%w: %w", ErrEnginePeer, err)
	}
	return nil
}

func (c *inheritedConn) Read(p []byte) (int, error) {
	if err := c.check(); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

func (c *inheritedConn) Write(p []byte) (int, error) {
	if err := c.check(); err != nil {
		return 0, err
	}
	if err := c.firstWrite.check(); err != nil {
		return 0, errors.Join(err, c.Close())
	}
	return c.Conn.Write(p)
}

func (c *inheritedConn) Close() error {
	var err error
	c.once.Do(func() { err = errors.Join(c.binding.Close(), c.Conn.Close()) })
	return err
}
