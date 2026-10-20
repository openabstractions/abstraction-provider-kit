//go:build windows

package box

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"golang.org/x/sys/windows"
)

func TestSessionCloseReportsJobHandleFailureAlongsideMissingManifest(t *testing.T) {
	b := Box{Dir: t.TempDir()}
	lock, err := openSessionLock(b)
	if err != nil {
		t.Fatal(err)
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(errors.Join(err, windows.CloseHandle(lock)))
	}
	withdrew := false
	s := Session{
		box: b, lock: lock, jobs: []windows.Handle{0, job},
		releaseMembers: func() { withdrew = true },
	}
	_, err = s.Close()
	if !errors.Is(err, windows.ERROR_INVALID_HANDLE) || !errors.Is(err, sandbox.ErrNotInstalled) {
		t.Fatalf("close error must retain both the invalid job handle and the absent manifest: %v", err)
	}
	if !withdrew || len(s.jobs) != 0 {
		t.Fatal("close did not release the remaining job state")
	}
	for _, h := range []windows.Handle{job, lock} {
		var copy windows.Handle
		self := windows.CurrentProcess()
		err := windows.DuplicateHandle(self, h, self, &copy, 0, false, windows.DUPLICATE_SAME_ACCESS)
		if err == nil {
			t.Errorf("handle %v still open: duplicate close error %v", h, windows.CloseHandle(copy))
		} else if !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
			t.Errorf("checking handle %v: %v", h, err)
		}
	}
	if _, err := s.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

// TestBoxJobRecordReplacementKeepsHeldReader uses the exact session stop
// writer with an empty job record, so there is no process to open or stop.
func TestBoxJobRecordReplacementKeepsHeldReader(t *testing.T) {
	b := Box{Dir: t.TempDir()}
	path := jobRecordPath(b)
	before, err := json.Marshal(jobRecord{Format: jobRecordFormat})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := openBoxRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if stopErr, closeErr := stopSession(b, nativeSessionStopOps()); stopErr != nil || closeErr != nil {
		t.Fatalf("mark session stopped with a held job record reader: %v", errors.Join(stopErr, closeErr))
	}
	old, err := io.ReadAll(held)
	if err != nil || string(old) != string(before) {
		t.Fatalf("the held reader lost its original job record: %q, %v", old, err)
	}
	current, err := readBoxRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	var record jobRecord
	if err := json.Unmarshal(current, &record); err != nil {
		t.Fatal(err)
	}
	if record.Format != jobRecordFormat || !record.Stopped || record.PID != 0 || len(record.Jobs) != 0 {
		t.Fatalf("fresh job record did not show an empty stopped session: %+v", record)
	}
}

// TestStopSessionEndsTheSessionsJob: a job record names this process as the
// launcher and a job holding a waiting program. StopSession ends that
// program. A box with no job record has nothing to stop.
func TestStopSessionEndsTheSessionsJob(t *testing.T) {
	root := filepath.Join(t.TempDir(), "boxes")
	ws := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := Locate(root, "stop-test", ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	entry := Entry{Subject: b.Subject}
	if err := StopSession(root, entry); err != nil {
		t.Fatalf("a box with no session: %v", err)
	}

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(job)
	// findstr waits on its standard input, which this test never writes.
	cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "findstr.exe"), "never")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	var created, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &created, &exit, &kernel, &user); err != nil {
		t.Fatal(err)
	}
	// The record names a query-only handle, as a session's start keeps.
	var query windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), job, windows.CurrentProcess(), &query, jobObjectQuery, false, 0); err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(query)
	raw, err := json.Marshal(jobRecord{Format: jobRecordFormat, PID: windows.GetCurrentProcessId(), Created: filetime(created), Jobs: []uint64{uint64(query)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jobRecordPath(b), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := StopSession(root, entry); err != nil {
		t.Fatal(err)
	}
	wait := 30 * time.Second
	if deadline, ok := t.Deadline(); ok {
		wait = time.Until(deadline) / 2
	}
	select {
	case <-exited:
	case <-time.After(wait):
		t.Fatal("the session's program still runs")
	}
}
