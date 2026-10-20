package providerhost

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"sync"
	"syscall"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// ErrNoUpstream is the answer while the fronted app has no verified server.
// A provider answers its request unavailable with reason engine:none.
var ErrNoUpstream = errors.New("engine:none")

// Upstream follows the verified server of the app a provider fronts, read
// through applications@3 ObserveLocalHost. Its client reaches loopback only,
// uses no proxy and, before each connection, checks that the listener on the
// dialed port belongs to the server's recorded process.
type Upstream struct {
	// Application is the app whose server the provider fronts.
	Application string
	// Observe reads the app's server; nil reads it from the local runtime.
	Observe func(ctx context.Context, application, cursor string, waitMs int64) (applications.LocalHostObservation, error)
	// Sockets reads the TCP listeners and their owners; nil reads the
	// system's table.
	Sockets func() ([]identity.Socket, error)

	mu        sync.Mutex
	current   *applications.LocalHost
	transport *http.Transport
}

// Base is the server's current address, or "" while it has none.
func (u *Upstream) Base() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.current == nil {
		return ""
	}
	return u.current.Base
}

// set keeps host current. A withdrawn or changed server starts a new
// connection generation: a kept connection skips the listener check at
// reuse. Closing the earlier generation's idle connections also closes its
// busy ones when their response ends, since that transport keeps none after.
func (u *Upstream) set(host *applications.LocalHost) {
	u.mu.Lock()
	previous, transport := u.current, u.transport
	u.current = host
	same := previous != nil && host != nil && previous.Base == host.Base && previous.PID == host.PID
	retired := !same && previous != nil && transport != nil
	if retired {
		u.transport = nil
	}
	u.mu.Unlock()
	if retired {
		transport.CloseIdleConnections()
	}
}

// generation returns the transport of the current record's connections.
func (u *Upstream) generation() *http.Transport {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.transport == nil {
		dialer := &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
			return u.checkDial(address)
		}}
		u.transport = http.DefaultTransport.(*http.Transport).Clone()
		u.transport.Proxy = nil
		u.transport.DialContext = dialer.DialContext
	}
	return u.transport
}

type upstreamTrip struct{ u *Upstream }

// RoundTrip sends req on the current record's connections.
func (t upstreamTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.u.generation().RoundTrip(req)
}

// Follow reads the server and keeps it current until ctx ends. A refusal
// or a failed read leaves the provider with no server until the next read.
func (u *Upstream) Follow(ctx context.Context) error {
	observe := u.Observe
	if observe == nil {
		var err error
		if observe, err = runtimeObserver(ctx); err != nil {
			return err
		}
	}
	cursor := ""
	for ctx.Err() == nil {
		wait := int64(30000)
		if cursor == "" {
			wait = 0
		}
		out, err := observe(ctx, u.Application, cursor, wait)
		if err != nil {
			u.set(nil)
			return err
		}
		switch out.Outcome {
		case applications.OutcomePage:
			u.set(out.Host)
			cursor = out.Cursor
		case applications.OutcomeStale:
			cursor = ""
		default:
			u.set(nil)
			return fmt.Errorf("upstream %s: %s %s", u.Application, out.Outcome.String(), out.Reason)
		}
	}
	return ctx.Err()
}

func runtimeObserver(ctx context.Context) (func(context.Context, string, string, int64) (applications.LocalHostObservation, error), error) {
	binding, err := client.Discover().ResolveService(ctx, client.ApplicationsV3Contract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, err
	}
	session, err := binding.Transport().OpenSession(ctx)
	if err != nil {
		return nil, err
	}
	context.AfterFunc(ctx, func() { session.Close() })
	return parkedObserver(func(call context.Context) *applications.ApplicationsClient {
		return applications.NewApplicationsClient(upstreamExchange{ctx: call, session: session})
	}), nil
}

// parkedObserver sends each full wait from the page that gave its cursor as
// a parked wait, which answers only on a change. Other reads go as
// they are asked.
func parkedObserver(calls func(context.Context) *applications.ApplicationsClient) func(context.Context, string, string, int64) (applications.LocalHostObservation, error) {
	var last applications.LocalHostObservation
	return func(call context.Context, application, cursor string, waitMs int64) (out applications.LocalHostObservation, err error) {
		c := calls(call)
		if waitMs == 30000 && cursor != "" && cursor == last.Cursor && last.Outcome == applications.OutcomePage && last.Reason == "" {
			out, err = c.ObserveLocalHostWithPrevious(application, last)
		} else {
			out, err = c.ObserveLocalHost(application, cursor, waitMs)
		}
		if err == nil {
			last = out
		}
		return out, err
	}
}

type upstreamExchange struct {
	ctx     context.Context
	session *listen.FrameSession
}

func (s upstreamExchange) ExchangeFrame(frame []byte) ([]byte, error) {
	return s.session.ExchangeFrameContext(s.ctx, frame)
}

// ExchangeFrameTimed carries the caller's remaining time to a server that
// reads timeout_ms.
func (s upstreamExchange) ExchangeFrameTimed(frame []byte, timed func(int64) ([]byte, error)) ([]byte, error) {
	return s.session.ExchangeFrameTimedContext(s.ctx, frame, timed)
}

// ExchangeFrameParked parks an eligible wait on a session that offers it.
func (s upstreamExchange) ExchangeFrameParked(frame []byte, timed func(int64) ([]byte, error), parked func(*int64) ([]byte, error)) ([]byte, bool, error) {
	return s.session.ExchangeFrameParkedContext(s.ctx, frame, timed, parked)
}

// Client reaches the current server only. Each connection is refused with
// ErrNoUpstream while there is no server, and refused when the listener on
// the dialed port is another process than the server's.
func (u *Upstream) Client() *http.Client {
	return &http.Client{Transport: upstreamTrip{u}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (u *Upstream) checkDial(address string) error {
	host, port, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || !ip.IsLoopback() {
		return errors.New("upstream: the address is not on loopback")
	}
	u.mu.Lock()
	current := u.current
	u.mu.Unlock()
	if current == nil {
		return ErrNoUpstream
	}
	target, err := url.Parse(current.Base)
	if err != nil || target.Port() != port {
		return ErrNoUpstream
	}
	number, err := strconv.Atoi(port)
	if err != nil {
		return ErrNoUpstream
	}
	sockets := u.Sockets
	if sockets == nil {
		sockets = identity.Sockets
	}
	table, err := sockets()
	if err != nil {
		return fmt.Errorf("upstream: the listener owners are unreadable: %w", err)
	}
	// Every listener that can accept this connection must be the server's:
	// one bound to the dialed address and one bound to every address. A
	// process may bind the exact address over another's wildcard listener
	// and take its connections.
	dialed, _ := netip.AddrFromSlice(ip)
	dialed = dialed.Unmap()
	found := false
	for _, s := range table {
		addr := s.Addr.Unmap()
		if s.Proto != "tcp" || s.Port != number || addr != dialed && !addr.IsUnspecified() {
			continue
		}
		if int64(s.PID) != current.PID {
			return ErrNoUpstream
		}
		found = true
	}
	if !found {
		return ErrNoUpstream
	}
	return nil
}
