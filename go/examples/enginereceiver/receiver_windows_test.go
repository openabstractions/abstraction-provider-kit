//go:build windows

package enginereceiver

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// startProbe launches the probe engine and checks the launcher it read at
// start is this process (ruling 47.16).
func startProbe(t *testing.T, args ...string) *launched {
	t.Helper()
	e := launch(t, probe(t), append([]string{"{endpoint}"}, args...)...)
	line, err := e.stdout.ReadString('\n')
	if err != nil {
		t.Fatalf("the probe wrote no launcher line: %v; stderr %q", err, e.stderr.String())
	}
	if want := "launcher " + strconv.Itoa(os.Getpid()); strings.TrimSpace(line) != want {
		t.Fatalf("the probe read %q, want %q", strings.TrimSpace(line), want)
	}
	return e
}

func (e *launched) exchange(t *testing.T, request string) string {
	t.Helper()
	reply, err := e.client().ExchangeFrame([]byte(request))
	if err != nil {
		t.Fatalf("exchange %q: %v; stderr %q", request, err, e.stderr.String())
	}
	return string(reply)
}

// The launcher's connections are served: a single exchange through
// listen.FrameClient, then a session carrying two sequential calls and a
// one-way frame on one connection (IPC-F3, IPC-S1, IPC-S2). A stop request
// ends serving with exit code 0. The engine holds no TCP or UDP socket.
func TestTheLauncherIsServed(t *testing.T) {
	e := startProbe(t)
	if got := e.exchange(t, "hello"); got != "echo:hello" {
		t.Fatalf("single exchange answered %q", got)
	}

	c := e.dial(t)
	if _, err := c.Write(word(0x80000000 | 5)); err != nil {
		t.Fatal(err)
	}
	if answer := readWord(t, c); answer != 0x80000000 {
		t.Fatalf("session opening answered %#x", answer)
	}
	if _, err := c.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	header := readWord(t, c)
	if header&0x80000000 == 0 {
		t.Fatalf("the first session response %#x does not continue the session", header)
	}
	if got := readBody(t, c, header&0x3FFFFFFF); got != "echo:first" {
		t.Fatalf("first session call answered %q", got)
	}
	if _, err := c.Write(frame(0x80000000|6, []byte("second"))); err != nil {
		t.Fatal(err)
	}
	header = readWord(t, c)
	if got := readBody(t, c, header&0x3FFFFFFF); header&0x80000000 == 0 || got != "echo:second" {
		t.Fatalf("second session call answered %#x %q", header, got)
	}
	if _, err := c.Write(frame(0xC0000000|3, []byte("one"))); err != nil {
		t.Fatal(err)
	}
	if done := readWord(t, c); done != 0x80000000 {
		t.Fatalf("a one-way session call completed with %#x", done)
	}
	if _, err := c.Write(frame(0x80000000|5, []byte("count"))); err != nil {
		t.Fatal(err)
	}
	header = readWord(t, c)
	if got := readBody(t, c, header&0x3FFFFFFF); got != "4" {
		t.Fatalf("the probe counted %q handler calls before count, want 4", got)
	}
	c.Close()

	e.noInternetSockets(t)
	if got := e.exchange(t, "stop"); got != "stopping" {
		t.Fatalf("stop answered %q", got)
	}
	if code := e.exit(t); code != 0 {
		t.Fatalf("the probe exited with %d; stderr %q", code, e.stderr.String())
	}
}

func TestSingleExchangeRefusesUnavailableLauncherBeforeReadingBody(t *testing.T) {
	const hello, helloAnswered = 0xBFFFFFFF, 0x20000000
	const bodySize = 13                 // The probe records any attempt to read this many bytes.
	const refusalWait = 5 * time.Second // Allows the refusal's one-second closing drain and Windows scheduling.
	for _, test := range []struct {
		name    string
		header  uint32
		decline uint32
	}{
		{name: "plain", header: bodySize},
		{name: "declined hello", header: hello, decline: helloAnswered},
		{name: "declined one-way", header: 0xC0000000 | bodySize},
	} {
		t.Run(test.name, func(t *testing.T) {
			e := startProbe(t, "0", "0", "unavailable-proof")
			if test.header&0x80000000 != 0 {
				holder := e.dial(t)
				defer holder.Close()
				if _, err := holder.Write(word(hello)); err != nil {
					t.Fatal(err)
				}
				if got := readWord(t, holder); got != 0x80000000|helloAnswered {
					t.Fatalf("holder hello answered %#x", got)
				}
			}
			c := e.dial(t)
			defer c.Close()
			if _, err := c.Write(word(test.header)); err != nil {
				t.Fatal(err)
			}
			if test.header&0x80000000 != 0 {
				if got := readWord(t, c); got != test.decline {
					t.Fatalf("declined opening answered %#x, want %#x", got, test.decline)
				}
				if test.header == hello {
					if _, err := c.Write(word(bodySize)); err != nil {
						t.Fatal(err)
					}
				}
			}
			// No body bytes are supplied. The control precedes the closing drain.
			answer, failure := drain(c, time.Now().Add(refusalWait))
			if failure != "" || !bytes.Equal(answer, []byte{0xff, 0xff, 0xff, 0xfe, 0, 0}) {
				t.Fatalf("unavailable launcher answered %x (%s); stderr %q", answer, failure, e.stderr.String())
			}
			if strings.Contains(e.stderr.String(), "attempted request body read") || e.exchange(t, "count") != "0" {
				t.Fatalf("the refused request reached the body reader or handler; stderr %q", e.stderr.String())
			}
		})
	}
}

// A stranger process of the same account is refused with the IPC-P3
// control (0xFFFFFFFE, 0, 0) on a single exchange and on a session opening,
// and reaches no handler. listen.FrameClient reads the control as
// ErrCallerProofUnmet.
func TestAStrangerIsRefusedBeforeTheHandler(t *testing.T) {
	e := startProbe(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), strangerEnv+"="+e.path)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the stranger: %v", err)
	}
	if got, want := strings.TrimSpace(string(out)), "single=refused raw=fffffffe0000 session=fffffffe0000"; got != want {
		t.Fatalf("the stranger read %q, want %q", got, want)
	}
	if !strings.Contains(e.stderr.String(), "refused peer "+strconv.Itoa(cmd.Process.Pid)) {
		t.Errorf("the probe noted no refusal of the stranger %d: %q", cmd.Process.Pid, e.stderr.String())
	}
	if got := e.exchange(t, "count"); got != "0" {
		t.Fatalf("handler calls before the launcher's count: %s, want 0", got)
	}
}

// Idle connections from another process take none of the launcher's
// connection slots: with more of them held open than the 128 slots, the
// launcher's call is answered at once. The receiver closes those past its
// four refusals in progress.
func TestIdleStrangersLeaveTheLauncherServed(t *testing.T) {
	e := startProbe(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), holdEnv+"="+e.path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stdin.Close(); cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if want := "held " + strconv.Itoa(holdCount); err != nil || strings.TrimSpace(line) != want {
		t.Fatalf("the stranger answered %q (%v), want %q", line, err, want)
	}
	start := time.Now()
	client := e.client()
	client.Timeout = 3 * time.Second
	reply, err := client.ExchangeFrame([]byte("hello"))
	if err != nil || string(reply) != "echo:hello" {
		t.Fatalf("with %d idle stranger connections the launcher's call read %q, %v; stderr %q", holdCount, reply, err, e.stderr.String())
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Fatalf("the launcher's call waited %v", waited)
	}
	if !strings.Contains(e.stderr.String(), "at the refusal bound") {
		t.Errorf("the probe closed no stranger at the refusal bound: %q", e.stderr.String())
	}
}

// An oversize request header is refused after its four bytes and before
// any body byte: the connection ends with no answer (IPC-F2). The probe's
// call budget outlasts the test, and an engine that waited for the body
// would hold the connection past the test's deadline. The engine keeps
// serving.
func TestAnOversizeHeaderIsRefusedBeforeTheBody(t *testing.T) {
	deadline := probeDeadline(t)
	e := startProbe(t, "0", strconv.FormatInt(time.Until(deadline).Milliseconds()+60000, 10))
	for _, header := range []uint32{1<<20 + 1, 0x80000000 | (1<<20 + 1)} {
		c := e.dial(t)
		if _, err := c.Write(word(header)); err != nil {
			t.Fatal(err)
		}
		if header&0x80000000 != 0 {
			// A session opening is accepted, then ends unread, as listen's does.
			if answer := readWord(t, c); answer != 0x80000000 {
				t.Fatalf("an oversize session opening read %#x", answer)
			}
		}
		ended(t, c, deadline)
	}
	if got := e.exchange(t, "count"); got != "0" {
		t.Fatalf("handler calls after the oversize headers: %s, want 0", got)
	}
}

// An idle session ends with the closing marker 0xFFFFFFFF (IPC-S4).
func TestAnIdleSessionEndsWithTheClosingMarker(t *testing.T) {
	e := startProbe(t, "300")
	c := e.dial(t)
	if _, err := c.Write(word(0x80000000 | 2)); err != nil {
		t.Fatal(err)
	}
	if answer := readWord(t, c); answer != 0x80000000 {
		t.Fatalf("session opening answered %#x", answer)
	}
	if _, err := c.Write([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	header := readWord(t, c)
	readBody(t, c, header&0x3FFFFFFF)
	if marker := readWord(t, c); marker != 0xFFFFFFFF {
		t.Fatalf("an idle session ended with %#x", marker)
	}
}

// The endpoint argument is oa-endpoint:<N> with N a listening AF_UNIX
// socket; every other form is refused before serving.
func TestOnlyAnInheritedListenerIsServed(t *testing.T) {
	program := probe(t)
	for _, argument := range []string{"oa-endpoint:", "oa-endpoint:007", "oa-endpoint:12x", "endpoint:12", "oa-endpoint:-1", "oa-endpoint:4"} {
		out, err := exec.Command(program, argument).CombinedOutput()
		var code int
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		}
		if code != 3 {
			t.Errorf("%s: exit %d (%v), output %q", argument, code, err, out)
		}
	}
}

// The C++ receiver ends a request only after its stalled-I/O limit
// passes without a byte. A request whose bytes keep arriving outlives that
// limit several times over and is answered; a request that stops sending
// ends with the connection and reaches no handler.
func TestASlowRequestIsReadAndAStalledOneEnds(t *testing.T) {
	// The probe's stalled-I/O limit, set by its third argument.
	const ioIdle = 400 * time.Millisecond
	e := startProbe(t, "0", strconv.FormatInt(ioIdle.Milliseconds(), 10))
	body := []byte("slow request")
	c := e.dial(t)
	if _, err := c.Write(word(uint32(len(body)))); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	for _, b := range body {
		if _, err := c.Write([]byte{b}); err != nil {
			t.Fatalf("the receiver stopped reading a request that kept moving: %v", err)
		}
		time.Sleep(ioIdle / 3)
	}
	header := readWord(t, c)
	if got := readBody(t, c, header&0x3FFFFFFF); got != "echo:slow request" {
		t.Fatalf("the slow request was answered %q", got)
	}
	if took := time.Since(started); took < 3*ioIdle {
		t.Fatalf("the slow request took %v, under three stalled-I/O limits", took)
	}
	stalled := e.dial(t)
	if _, err := stalled.Write(append(word(uint32(len(body))), body[:2]...)); err != nil {
		t.Fatal(err)
	}
	ended(t, stalled, probeDeadline(t))
	if got := e.exchange(t, "count"); got != "1" {
		t.Fatalf("handler calls after the stalled request: %s, want 1", got)
	}
}

// noTestDeadline is the limit a probe test takes when go test runs without
// -timeout: go test's own default of 10 minutes.
const noTestDeadline = 10 * time.Minute

// probeDeadline is the test's deadline, or go test's default limit from now.
func probeDeadline(t *testing.T) time.Time {
	if deadline, ok := t.Deadline(); ok {
		return deadline
	}
	return time.Now().Add(noTestDeadline)
}
