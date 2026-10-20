package engineproc

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

// TestEngineOutputChild is the engine of the test below: it writes 300
// numbered lines and waits to be killed.
func TestEngineOutputChild(t *testing.T) {
	if os.Getenv("OA_TEST_ENGINE_CHILD") == "" {
		t.Skip("child of TestKilledEngineRecordsItsExitCodeAndLastLines")
	}
	for i := 0; i < 300; i++ {
		fmt.Fprintf(os.Stderr, "engine line %03d\n", i)
	}
	time.Sleep(time.Minute)
	os.Exit(0)
}

// A killed engine's exit record carries its exit code; the provider keeps
// its last output lines, at most TailLines, in the process for L6. Every
// line is a record of the provider with the line in output.private alone.
func TestKilledEngineRecordsItsExitCodeAndLastLines(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	buf := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(buf, nil))
	log := NewLog(logger, self)
	exited := make(chan Exit, 1)
	p, err := Start(Spec{Program: self, Args: []string{"-test.run=^TestEngineOutputChild$"},
		Env: []string{"OA_TEST_ENGINE_CHILD=1", "SystemRoot=" + os.Getenv("SystemRoot"), "TEMP=" + os.TempDir()},
		Log: log, Engine: "llama-server", Model: "tiny", Provider: "modelhost", Exited: func(x Exit) { exited <- x }})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); !strings.Contains(log.Tail(), "engine line 299"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the engine wrote no output: %q", log.Tail())
		}
	}
	victim, err := os.FindProcess(p.PID())
	if err != nil {
		t.Fatal(err)
	}
	if err := victim.Kill(); err != nil {
		t.Fatal(err)
	}
	var x Exit
	select {
	case x = <-exited:
	case <-time.After(30 * time.Second):
		t.Fatal("no exit record")
	}
	lines := strings.Split(x.Output, "\n")
	if !x.Notable() || x.Code == 0 || len(lines) != TailLines || lines[len(lines)-1] != "engine line 299" || lines[0] != "engine line 100" {
		t.Fatalf("exit %+v, %d tail lines from %q to %q", x.Exit, len(lines), lines[0], lines[len(lines)-1])
	}
	// The exit record carries the code and the last lines, as a private
	// value only the provider and the person read (KIT-P2, logging LOG-P12).
	x.Log(logger)
	all := records(t, buf.String())
	exits, outputs := 0, 0
	for _, record := range all {
		switch record["msg"] {
		case "engine exit":
			exits++
			if record["code"] != float64(x.Code) || record["crash.output.private"] != x.Output {
				t.Fatalf("exit record %v", record)
			}
		case engineOutputMsg:
			outputs++
		default:
			t.Fatalf("unexpected record %v", record)
		}
		for k, v := range record {
			if s, ok := v.(string); ok && k != "crash.output.private" && k != attrOutputPrivate && strings.Contains(s, "engine line") {
				t.Fatalf("engine output outside the private value: %s", k)
			}
		}
	}
	if exits != 1 || outputs != 300 {
		t.Fatalf("%d exit and %d output records", exits, outputs)
	}
}
