// Package enginehttp connects a native provider to its own HTTP engine, on
// the engine's Unix socket (NewUnixTransport, NewUnixClient) or, for an
// engine that serves TCP only, on loopback (NewClient). It proves the
// server end belongs to the expected child before sending a request and
// rechecks that binding while reading the reply (inference CONTRACT.md
// INF-EL2).
package enginehttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
)

var ErrEnginePeer = errors.New("enginehttp: unexpected engine peer")

// NewClient returns an HTTP client confined to base and expected process.
// expected.StartTime distinguishes the selected process from a reused PID.
// Selection may be owned by this provider or explicitly attached by an operator;
// this client does not authorize stopping a process.
// Each request gets a fresh bound connection. macOS refuses with the existing
// loopback identity error until a stronger local transport is available.
func NewClient(base string, expected identity.Process) (*http.Client, error) {
	if expected.PID <= 0 || expected.StartTime.IsZero() || expected.Recycled {
		return nil, fmt.Errorf("%w: child generation", ErrEnginePeer)
	}
	return NewClientWithVerifier(base, func(process identity.Process) (bool, error) {
		return process.PID == expected.PID && process.StartTime.Equal(expected.StartTime) && !process.Recycled, nil
	})
}

// NewClientWithVerifier also supports an engine listener started by a child of
// the provider-owned process. verify must prove both process generation and
// membership in the provider's contained process group before each request.
func NewClientWithVerifier(base string, verify func(identity.Process) (bool, error)) (*http.Client, error) {
	return newLoopbackClient(base, verify, identity.BindLoopbackServer)
}

func newLoopbackClient(base string, verify func(identity.Process) (bool, error), bind func(net.Conn, *identity.Options) (*identity.Binding, error)) (*http.Client, error) {
	return newAdmittedLoopbackClient(base, verify, nil, bind)
}

// NewClientWithPeerVerifier prepares admission against the actual bound
// socket peer. The preparation supplies a final check immediately before
// the first write, and a release function for any evidence held through
// that write. verify still runs before each read and write.
func NewClientWithPeerVerifier(base string, verify func(identity.Process) (bool, error), admit func(context.Context, *identity.Peer) (func() error, func(), error)) (*http.Client, error) {
	if admit == nil {
		return nil, fmt.Errorf("%w: missing peer verifier", ErrEnginePeer)
	}
	return newAdmittedLoopbackClient(base, verify, admit, identity.BindLoopbackServer)
}

func newAdmittedLoopbackClient(base string, verify func(identity.Process) (bool, error), admit func(context.Context, *identity.Peer) (func() error, func(), error), bind func(net.Conn, *identity.Options) (*identity.Binding, error)) (*http.Client, error) {
	address, err := loopbackAddress(base)
	if err != nil {
		return nil, err
	}
	if verify == nil {
		return nil, fmt.Errorf("%w: missing process verifier", ErrEnginePeer)
	}
	transport := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if addr != address {
				return nil, ErrEnginePeer
			}
			requestCtx := requestContext(ctx)
			call, cancel := context.WithCancel(requestCtx)
			stop := context.AfterFunc(ctx, cancel)
			defer stop()
			defer cancel()
			conn, binding, err := dialLoopback(call, address, bind)
			if err != nil {
				return nil, err
			}
			guarded := &boundConn{Conn: conn, binding: binding, verify: verify, firstWrite: firstWrite{ctx: requestCtx}}
			if admit != nil {
				guarded.admit = func(peer *identity.Peer) (func() error, func(), error) { return admit(requestCtx, peer) }
			}
			if err := guarded.check(); err != nil {
				guarded.Close()
				return nil, err
			}
			if err := call.Err(); err != nil {
				guarded.Close()
				return nil, err
			}
			return guarded, nil
		},
	}
	return &http.Client{
		Transport:     &fixedHost{address: address, next: transport},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

type fixedHost struct {
	address string
	next    http.RoundTripper
}

type requestContextKey struct{}

// net/http detaches cancellation from the dial context but retains its values.
// Keep the original request's cancellation and deadline for the socket writer.
func withRequestContext(req *http.Request) *http.Request {
	ctx := context.WithValue(req.Context(), requestContextKey{}, req.Context())
	return req.Clone(ctx)
}

func requestContext(dialCtx context.Context) context.Context {
	if ctx, ok := dialCtx.Value(requestContextKey{}).(context.Context); ok {
		return ctx
	}
	return dialCtx
}

type firstWriteCheckKey struct{}

// WithFirstWriteCheck attaches a check that an enginehttp connection runs once,
// after its peer checks and the request context check, just before its first
// write. An error prevents the write. The check must not wait, do I/O or call
// back into the client. HTTP clients outside enginehttp ignore it.
func WithFirstWriteCheck(ctx context.Context, check func() error) context.Context {
	return context.WithValue(ctx, firstWriteCheckKey{}, check)
}

// net/http's single write loop owns this state until the request's first write.
// Reads and closes do not use it.
type firstWrite struct {
	ctx context.Context
}

func (w *firstWrite) check() error {
	ctx := w.ctx
	if ctx == nil {
		return nil
	}
	w.ctx = nil
	check, _ := ctx.Value(firstWriteCheckKey{}).(func() error)
	if err := ctx.Err(); err != nil {
		return err
	}
	if check != nil {
		return check()
	}
	return nil
}

func (f *fixedHost) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "http" || req.URL.Host != f.address || req.URL.User != nil {
		return nil, ErrEnginePeer
	}
	return f.next.RoundTrip(withRequestContext(req))
}

type boundConn struct {
	net.Conn
	binding    *identity.Binding
	verify     func(identity.Process) (bool, error)
	admit      func(*identity.Peer) (func() error, func(), error)
	firstWrite firstWrite
	mu         sync.Mutex
	// refused is the reason the first write was refused; c.mu guards it.
	// The refusal closes the socket, and net/http's read loop, woken by the
	// close, reports this reason in place of the closed socket's error.
	refused error
}

func (c *boundConn) check() error {
	_, err := c.checkPeer(false)
	return err
}

func (c *boundConn) checkPeer(writing bool) (func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var final func() error
	var release func()
	peer, err := c.binding.Peer()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrEnginePeer, err)
	}
	if writing && c.admit != nil {
		final, release, err = c.admit(peer)
		if err != nil || final == nil {
			return release, errors.Join(ErrEnginePeer, err)
		}
		peer, err = c.binding.Peer()
		if err != nil {
			return release, fmt.Errorf("%w: %w", ErrEnginePeer, err)
		}
	}
	process, proof := peer.Process.Get()
	if proof < identity.ProofBound || process.PID <= 0 || process.StartTime.IsZero() || process.Recycled {
		return release, ErrEnginePeer
	}
	alive, err := c.binding.Alive()
	if err != nil || !alive {
		return release, ErrEnginePeer
	}
	allowed, err := c.verify(process)
	if err != nil {
		return release, fmt.Errorf("%w: process membership: %w", ErrEnginePeer, err)
	}
	if !allowed {
		return release, ErrEnginePeer
	}
	if final != nil {
		if err := final(); err != nil {
			return release, errors.Join(ErrEnginePeer, err)
		}
		c.admit = nil
	}
	return release, nil
}

func (c *boundConn) Write(p []byte) (int, error) {
	release, err := c.checkPeer(true)
	if release != nil {
		defer release()
	}
	if err == nil {
		err = c.firstWrite.check()
	}
	if err != nil {
		c.mu.Lock()
		c.refused = err
		c.mu.Unlock()
		return 0, errors.Join(err, c.Close())
	}
	return c.Conn.Write(p)
}

func (c *boundConn) Read(p []byte) (int, error) {
	if err := c.check(); err != nil {
		return 0, c.refusal(err)
	}
	n, err := c.Conn.Read(p)
	if checkErr := c.check(); checkErr != nil {
		return 0, c.refusal(checkErr)
	}
	if err != nil {
		return n, c.refusal(err)
	}
	return n, nil
}

// refusal returns the first write's refusal when there was one, and err
// otherwise.
func (c *boundConn) refusal(err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refused != nil {
		return c.refused
	}
	return err
}

func (c *boundConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.binding.Close()
	return c.Conn.Close()
}
