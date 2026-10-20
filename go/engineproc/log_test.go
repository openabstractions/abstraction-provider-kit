package engineproc

import (
	"bufio"
	"encoding/json"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// fixturePrompt is the caller text the stand-in engine quotes.
const fixturePrompt = "my secret prompt about the 7th of May"

// records parses the JSON records a slog JSON handler wrote.
func records(t *testing.T, text string) []map[string]any {
	t.Helper()
	var out []map[string]any
	scan := bufio.NewScanner(strings.NewReader(text))
	scan.Buffer(make([]byte, 1<<20), 1<<20)
	for scan.Scan() {
		var r map[string]any
		if err := json.Unmarshal(scan.Bytes(), &r); err != nil {
			t.Fatalf("record %q: %v", scan.Text(), err)
		}
		out = append(out, r)
	}
	return out
}

// An engine's lines become the provider's records: one INFO record per
// line, message "engine output", the line under output.private alone, with
// the stream, program, pid and launch keys. No file is written, every byte
// still reaches Output, and the tail keeps the last lines (KIT-P2, ruling
// 2026-11-24 engine output records).
func TestEngineLinesArePrivateRecordsOfTheProvider(t *testing.T) {
	buf := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	state := t.TempDir()
	log := NewLog(logger, program(t))
	taps := &syncBuffer{}
	p, exits := startFake(t, Spec{Env: childEnv("prompt"), Dir: state, Output: taps, Log: log,
		Engine: "llama-server", Model: "tiny", Provider: "modelhost"})
	x := waitExit(t, exits)
	waitGone(t, p)

	var engine []map[string]any
	for _, r := range records(t, buf.String()) {
		for k, v := range r {
			if s, ok := v.(string); ok && k != attrOutputPrivate && strings.Contains(s, "secret prompt") {
				t.Fatalf("the prompt is under %q of %v", k, r)
			}
		}
		if r["msg"] == engineOutputMsg {
			engine = append(engine, r)
		}
	}
	if len(engine) != 4 {
		t.Fatalf("%d engine records, want 4: %s", len(engine), buf.String())
	}
	streams := map[string]int{}
	launch := engine[0][attrOutputLaunch]
	for _, r := range engine {
		if r["level"] != "INFO" || r[attrOutputProgram] != program(t) || r[attrOutputPID] != strconv.Itoa(p.PID()) ||
			r[attrOutputLaunch] != launch || len(launch.(string)) != 16 {
			t.Fatalf("record %v", r)
		}
		line := r[attrOutputPrivate].(string)
		stream := r[attrOutputStream].(string)
		streams[stream]++
		switch {
		case strings.HasPrefix(line, "prompt: "):
			if want := "prompt: " + fixturePrompt + " (" + stream + ")"; line != want {
				t.Fatalf("line %q, want %q", line, want)
			}
		case strings.HasPrefix(line, "xxx"):
			// The long line is cut at lineBytes and its rest is dropped.
			if len(line) != lineBytes || strings.Contains(line, "secret") || stream != "stderr" {
				t.Fatalf("long line of %d bytes on %s", len(line), stream)
			}
		case line != "after the long line":
			t.Fatalf("unexpected line %q", line)
		}
	}
	if streams["stdout"] != 1 || streams["stderr"] != 3 {
		t.Fatalf("streams %v", streams)
	}
	for _, want := range []string{"prompt: " + fixturePrompt + " (stdout)", "prompt: " + fixturePrompt + " (stderr)", "after the long line"} {
		if !strings.Contains(taps.String(), want) {
			t.Fatalf("Output lacks %q", want)
		}
	}
	// stdout and stderr drain through their own pipes, so the tail keeps
	// each stream's lines in order and interleaves the two streams in the
	// order their readers ran.
	var stderrTail []string
	stdoutTail := 0
	for _, line := range strings.Split(log.Tail(), "\n") {
		if line == "prompt: "+fixturePrompt+" (stdout)" {
			stdoutTail++
			continue
		}
		stderrTail = append(stderrTail, line)
	}
	if stdoutTail != 1 || len(stderrTail) != 3 || stderrTail[0] != "prompt: "+fixturePrompt+" (stderr)" ||
		stderrTail[1] != strings.Repeat("x", lineBytes) || stderrTail[2] != "after the long line" {
		t.Fatalf("tail %q", log.Tail())
	}
	if x.Output != log.Tail() {
		t.Fatalf("exit output %q, tail %q", x.Output, log.Tail())
	}
	entries, err := os.ReadDir(state)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the engine's folder holds %v (%v)", entries, err)
	}
}

// A Log with no logger keeps the tail alone, and each Log names its own
// launch.
func TestNewLogWithoutLogger(t *testing.T) {
	a, b := NewLog(nil, "engine"), NewLog(nil, "engine")
	if a.launch == b.launch || len(a.launch) != 16 {
		t.Fatalf("launches %q %q", a.launch, b.launch)
	}
	a.line("stderr", "one")
	a.line("stderr", "  ")
	a.line("stdout", "two")
	if a.Tail() != "one\ntwo" {
		t.Fatalf("tail %q", a.Tail())
	}
}

// A cut never splits a character, as the reader meets the line.
func TestCutLineKeepsWholeCharacters(t *testing.T) {
	buf := &syncBuffer{}
	log := NewLog(slog.New(slog.NewJSONHandler(buf, nil)), "engine")
	var mu sync.Mutex
	log.drain(strings.NewReader(strings.Repeat("a", lineBytes-1)+"é tail\nshort\r\n"), "stderr", nil, &mu)
	got := records(t, buf.String())
	if len(got) != 2 {
		t.Fatalf("records %v", got)
	}
	if line := got[0][attrOutputPrivate].(string); !utf8.ValidString(line) || line != strings.Repeat("a", lineBytes-1) {
		t.Fatalf("cut %d bytes ending %q", len(line), line[len(line)-2:])
	}
	if got[1][attrOutputPrivate] != "short" {
		t.Fatalf("short %v", got[1])
	}
}
