//go:build windows

package pythonreceiver

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// captured keeps the frame a generated client builds and sends nothing.
type captured struct{ frame []byte }

func (c *captured) ExchangeFrame(frame []byte) ([]byte, error) {
	c.frame = frame
	return nil, errors.New("captured")
}
func (c *captured) WriteFrame(frame []byte) error { c.frame = frame; return nil }

// IPC-S6, IPC-A1 in the engine profile: serve_provider answers the session
// hello with capability bit 0, and its generated dispatcher hands the frame's
// timeout_ms to the handler as call_context().remaining().
func TestServeProviderReadsTheCallersRemainingTime(t *testing.T) {
	e := launch(t, script(t, "engine.py"), "--endpoint", "{endpoint}")
	var request captured
	//unchecked: the capture refuses every exchange; the frame it kept is what this test sends
	_, _ = wire.NewSpeechClient(&request).Start(wire.SpeechRequest{Model: "deadline-probe", Voice: "v", Text: "x", Format: wire.SpeechFormatWav})
	if request.frame == nil {
		t.Fatal("the generated client built no frame")
	}
	ms := int64(3000)
	frame, err := wire.RetimedFrame(request.frame, &ms)
	if err != nil {
		t.Fatal(err)
	}
	c := e.dial(t)
	if _, err := c.Write(word(0xBFFFFFFF)); err != nil {
		t.Fatal(err)
	}
	if answer := readWord(t, c); answer != 0xA0000001 {
		t.Fatalf("the hello was answered %#x, want an accept naming timeout_ms", answer)
	}
	if _, err := c.Write(append(word(0x80000000|uint32(len(frame))), frame...)); err != nil {
		t.Fatal(err)
	}
	header := readWord(t, c)
	reply := readBody(t, c, header&0x3FFFFFFF)
	_, text, found := strings.Cut(reply, "remaining:")
	if !found {
		t.Fatalf("the reply names no remaining time: %s; stderr %q", reply, e.stderr.String())
	}
	digits := strings.TrimFunc(text[:strings.IndexAny(text, "\"")], func(r rune) bool { return r < '0' || r > '9' })
	left, err := strconv.Atoi(digits)
	if err != nil || left <= 0 || left > 3000 {
		t.Fatalf("the handler read %q of the caller's 3000 ms", text)
	}
}
