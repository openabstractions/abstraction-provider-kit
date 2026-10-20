package enginehttp

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

// Over 2,000 requests, an engine that reads the request and closes without
// answering fails each request well before its deadline: the unix transport
// sees the close that Windows AF_UNIX can lose.
func TestUnixClientSeesEngineCloseWithoutAnswer(t *testing.T) {
	const runs = 2000
	const budget = 10 * time.Second
	dir, err := os.MkdirTemp("", "oa-ehc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "engine.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(time.Minute))
				_, _ = http.ReadRequest(bufio.NewReader(c))
			}()
		}
	}()
	self := os.Getpid()
	client, err := NewUnixClient(path, func(p identity.Process) (bool, error) { return p.PID == self, nil })
	if err != nil {
		t.Fatal(err)
	}
	slow, succeeded := 0, 0
	for i := 0; i < runs; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+UnixHost+"/health", nil)
		start := time.Now()
		resp, err := client.Do(req)
		took := time.Since(start)
		cancel()
		if err == nil {
			resp.Body.Close()
			succeeded++
		} else if took > budget/2 {
			slow++
		}
	}
	if slow != 0 || succeeded != 0 {
		t.Fatalf("of %d requests to a closing engine, %d waited for their deadline and %d succeeded", runs, slow, succeeded)
	}
}
