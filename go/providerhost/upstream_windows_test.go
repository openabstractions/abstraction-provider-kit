package providerhost

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
)

// A record whose process is not the port's listener gets no connection: the
// request answers engine:none and the listener sees nothing. The record's
// own process is reached.
func TestUpstreamRefusesAnotherListener(t *testing.T) {
	var reached atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached.Add(1) }))
	defer server.Close()
	for _, test := range []struct {
		pid  int64
		want error
	}{{int64(os.Getpid()) + 4, ErrNoUpstream}, {int64(os.Getpid()), nil}} {
		ctx, cancel := context.WithCancel(t.Context())
		read := make(chan struct{})
		u := &Upstream{Application: "fixture", Observe: func(call context.Context, _, cursor string, _ int64) (applications.LocalHostObservation, error) {
			if cursor != "" {
				<-call.Done()
				return applications.LocalHostObservation{}, call.Err()
			}
			defer close(read)
			return applications.LocalHostObservation{Outcome: applications.OutcomePage, Cursor: "e.1",
				Host: &applications.LocalHost{Base: server.URL, Profiles: []string{"image"}, PID: test.pid}}, nil
		}}
		followed := make(chan error, 1)
		go func() { followed <- u.Follow(ctx) }()
		<-read
		before := reached.Load()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.Base()+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := u.Client().Do(request)
		if response != nil {
			response.Body.Close()
		}
		if test.want != nil && (!errors.Is(err, test.want) || reached.Load() != before) {
			t.Fatalf("pid %d: a listener of another process was reached: %v", test.pid, err)
		}
		if test.want == nil && (err != nil || reached.Load() != before+1) {
			t.Fatalf("the record's own listener was not reached: %v", err)
		}
		cancel()
		<-followed
	}
}

// A withdrawn record closes the kept connections: the next request dials
// again and is refused.
func TestUpstreamWithdrawalClosesKeptConnections(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pages := make(chan applications.LocalHostObservation)
	u := &Upstream{Application: "fixture", Observe: func(call context.Context, _, _ string, _ int64) (applications.LocalHostObservation, error) {
		select {
		case page := <-pages:
			return page, nil
		case <-call.Done():
			return applications.LocalHostObservation{}, call.Err()
		}
	}}
	followed := make(chan error, 1)
	go func() { followed <- u.Follow(ctx) }()
	pages <- applications.LocalHostObservation{Outcome: applications.OutcomePage, Cursor: "e.1",
		Host: &applications.LocalHost{Base: server.URL, Profiles: []string{"image"}, PID: int64(os.Getpid())}}
	client := u.Client()
	get := func() error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if response != nil {
			response.Body.Close()
		}
		return err
	}
	for u.Base() == "" {
		runtime.Gosched()
	}
	if err := get(); err != nil {
		t.Fatalf("the record's listener was not reached: %v", err)
	}
	pages <- applications.LocalHostObservation{Outcome: applications.OutcomePage, Cursor: "e.2"}
	pages <- applications.LocalHostObservation{Outcome: applications.OutcomePage, Cursor: "e.2"}
	if err := get(); !errors.Is(err, ErrNoUpstream) {
		t.Fatalf("a kept connection outlived the withdrawn record: %v", err)
	}
	cancel()
	<-followed
}

// A process that binds the server's exact loopback address over the
// server's wildcard listener takes its connections; the dial is refused
// while any listener that can accept it belongs to another process.
func TestUpstreamRefusesAListenerBoundOverTheServers(t *testing.T) {
	var reached atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer server.Close()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(target.Port())
	if err != nil {
		t.Fatal(err)
	}
	self := os.Getpid()
	row := func(addr string, pid int) identity.Socket {
		return identity.Socket{Proto: "tcp", Addr: netip.MustParseAddr(addr), Port: port, PID: pid}
	}
	for _, test := range []struct {
		table []identity.Socket
		want  error
	}{
		{[]identity.Socket{row("0.0.0.0", self), row("127.0.0.1", self+4)}, ErrNoUpstream},
		{[]identity.Socket{row("0.0.0.0", self), row("127.0.0.2", self+4), row("::1", self+4)}, nil},
	} {
		u := &Upstream{Application: "fixture", Sockets: func() ([]identity.Socket, error) { return test.table, nil }}
		u.set(&applications.LocalHost{Base: server.URL, Profiles: []string{"image"}, PID: int64(self)})
		before := reached.Load()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := u.Client().Do(request)
		if response != nil {
			response.Body.Close()
		}
		if test.want != nil && (!errors.Is(err, test.want) || reached.Load() != before) {
			t.Fatalf("%v: a listener bound over the server's was reached: %v", test.table, err)
		}
		if test.want == nil && (err != nil || reached.Load() != before+1) {
			t.Fatalf("%v: the server was not reached past listeners on other addresses: %v", test.table, err)
		}
	}
}

// A connection busy when the record changes closes when its response ends;
// it never returns to reuse.
func TestUpstreamBusyConnectionClosesAfterTheRecordChanges(t *testing.T) {
	release := make(chan struct{})
	closed := make(chan struct{}, 1)
	arrived := make(chan struct{}, 1)
	old := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { arrived <- struct{}{}; <-release }))
	old.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	old.Start()
	defer old.Close()
	next := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer next.Close()
	u := &Upstream{Application: "fixture"}
	record := func(base string) *applications.LocalHost {
		return &applications.LocalHost{Base: base, Profiles: []string{"image"}, PID: int64(os.Getpid())}
	}
	u.set(record(old.URL))
	client := u.Client()
	busy := make(chan error, 1)
	go func() {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, old.URL+"/", nil)
		if err != nil {
			busy <- err
			return
		}
		response, err := client.Do(request)
		if err == nil {
			_, err = io.Copy(io.Discard, response.Body)
			response.Body.Close()
		}
		busy <- err
	}()
	<-arrived
	u.set(record(next.URL))
	close(release)
	if err := <-busy; err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-t.Context().Done():
		t.Fatal("the earlier record's busy connection was kept for reuse")
	}
}
