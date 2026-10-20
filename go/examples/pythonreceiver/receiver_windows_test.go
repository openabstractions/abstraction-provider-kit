//go:build windows

package pythonreceiver

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// startProbe launches testdata/probe.py and checks the launcher it read at
// start is this process (ruling 47.16).
func startProbe(t *testing.T, args ...string) *launched {
	t.Helper()
	e := launch(t, append([]string{script(t, "probe.py"), "{endpoint}"}, args...)...)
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
	if got := e.exchange(t, "count"); got != "0" {
		t.Fatalf("handler calls before the launcher's count: %s, want 0", got)
	}
	if !strings.Contains(e.stderr.String(), "refused peer "+strconv.Itoa(cmd.Process.Pid)) {
		t.Errorf("the probe noted no refusal of the stranger %d: %q", cmd.Process.Pid, e.stderr.String())
	}
}

// Stranger connections never take the launcher's connection slots: a
// stranger holding more idle connections than there are slots leaves the
// launcher's call answered (security review of 47.25, finding 2).
func TestIdleStrangersDoNotLockOutTheLauncher(t *testing.T) {
	e := startProbe(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), floodEnv+"="+e.path)
	hold, err := cmd.StdinPipe()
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
	t.Cleanup(func() { hold.Close(); cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "held "+strconv.Itoa(floodConnections) {
		t.Fatalf("the stranger opened %q (%v), want %d connections", line, err, floodConnections)
	}
	start := time.Now()
	if got := e.exchange(t, "hello"); got != "echo:hello" {
		t.Fatalf("the launcher's call answered %q", got)
	}
	if waited := time.Since(start); waited > 3*time.Second {
		t.Fatalf("the launcher's call waited %v behind the stranger", waited)
	}
	if got := e.exchange(t, "count"); got != "1" {
		t.Fatalf("handler calls before count: %s, want 1", got)
	}
}

// An oversize request header is refused after its four bytes and before
// any body byte: the connection ends with no answer (IPC-F2). The probe's
// call budget outlasts the test, and an engine that waited for the body
// would hold the connection past the test's deadline. The engine keeps
// serving.
func TestAnOversizeHeaderIsRefusedBeforeTheBody(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		deadline = time.Now().Add(10 * time.Minute)
	}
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
	program, probe := python(t), script(t, "probe.py")
	for _, argument := range []string{"oa-endpoint:", "oa-endpoint:007", "oa-endpoint:12x", "endpoint:12", "oa-endpoint:-1", "oa-endpoint:4"} {
		out, err := exec.Command(program, "-I", "-B", probe, argument).CombinedOutput()
		var code int
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		}
		if code != 3 {
			t.Errorf("%s: exit %d (%v), output %q", argument, code, err, out)
		}
	}
}

// serve_provider serves a handler of the generated speech@1 class through
// the generated SpeechDispatcher (44.13): endpoint@1 Describe names the
// manifest's program and the one contract as ready (IPC-L3), and speech@1
// Start, Observe and Cancel answer through OA's generated Go client, with the
// handler's own ServiceError carried as the reply's code. The engine holds no
// TCP or UDP socket.
func TestServeProviderAnswersDescribeAndSpeech(t *testing.T) {
	e := launch(t, script(t, "engine.py"), "--endpoint", "{endpoint}")
	d, err := facade.NewEndpointClient(e.client()).Describe()
	if err != nil {
		t.Fatalf("Describe: %v; stderr %q", err, e.stderr.String())
	}
	if d.Outcome != facade.DescriptionOutcomeDescribed || d.Program != "python-engine" || d.Version != "0.1.0" || len(d.Services) != 1 {
		t.Fatalf("Describe: %+v", d)
	}
	if s := d.Services[0]; s.Contract != "abstraction.inference/speech@1" || s.Readiness != facade.ServiceReadinessReady {
		t.Fatalf("service: %+v", s)
	}

	speech := wire.NewSpeechClient(e.client())
	admission, err := speech.Start(wire.SpeechRequest{Model: "any-voice-model", Voice: "af_sky", Text: "Hello.", Format: wire.SpeechFormatWav})
	if err != nil || admission.Outcome != wire.StartOutcomeAccepted || admission.Operation != "speech-1" || admission.Model != "any-voice-model" {
		t.Fatalf("Start: %+v, %v; stderr %q", admission, err, e.stderr.String())
	}
	refused, err := speech.Start(wire.SpeechRequest{Model: "m", Voice: "v", Text: "x", Format: wire.SpeechFormatMp3})
	if err != nil || refused.Outcome != wire.StartOutcomeUnsupportedFeature {
		t.Fatalf("an mp3 request: %+v, %v", refused, err)
	}
	if c, err := speech.Cancel(admission.Operation); err != nil || c.Outcome != wire.CancelOutcomeEnded {
		t.Fatalf("Cancel: %+v, %v", c, err)
	}
	var service *wire.ServiceError
	if _, err := speech.Observe(admission.Operation, 0, 8, 65536, 0); !errors.As(err, &service) || service.Code != "unsupported" {
		t.Fatalf("Observe answered %v, want the handler's unsupported", err)
	}
	e.noInternetSockets(t)
}
