//go:build windows

package residency

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
	"golang.org/x/sys/windows"
)

// idleChild set makes this test binary wait for its standard input to end
// and exit: a running process at a program path, for the image binding.
const idleChild = "OA_RESIDENCY_TEST_IDLE"

func init() {
	if os.Getenv(idleChild) != "" {
		//unchecked: the idle child only waits for its input to end
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
}

// selfBuild is one build of a fixture program: this test binary's bytes and
// a tail naming the build, so each build has its own hash and file.
func selfBuild(t *testing.T, tag string) []byte {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	return append(data, []byte("\x00oa-residency-test-build:"+tag)...)
}

// installBuild puts data at path as an updater does: a new file renamed over
// the old name.
func installBuild(t *testing.T, path string, data []byte) {
	t.Helper()
	staged := path + ".new"
	if err := os.WriteFile(staged, data, 0o700); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for os.Rename(staged, path) != nil {
		if time.Now().After(deadline) {
			t.Fatalf("install %s", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// startIdle runs program as an idle child and opens it as the Host opens a
// borrower.
func startIdle(t *testing.T, program string) *borrower {
	t.Helper()
	cmd := exec.Command(program)
	cmd.Env = append(os.Environ(), idleChild+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	b := &borrower{h: h}
	t.Cleanup(func() {
		b.Close()
		stdin.Close()
		//unchecked: the child exits at its stdin's end; a failed wait leaves nothing to undo
		cmd.Wait()
	})
	return b
}

// startBorrowerAt is startBorrower for the borrower child at program.
func startBorrowerAt(t *testing.T, program, endpoint, model string) *child {
	t.Helper()
	cmd := exec.Command(program)
	cmd.Env = append(os.Environ(), childEndpoint+"="+endpoint, childModel+"="+model)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &child{cmd: cmd, stdin: stdin, out: bufio.NewScanner(stdout)}
	t.Cleanup(func() {
		c.stdin.Close()
		//unchecked: the child exits at its stdin's end; a failed wait leaves nothing to undo
		c.cmd.Wait()
	})
	if !c.out.Scan() {
		t.Fatalf("the borrower child reported nothing: %v", c.out.Err())
	}
	if err := json.Unmarshal(c.out.Bytes(), &c.report); err != nil {
		t.Fatalf("the borrower child's report %q: %v", c.out.Text(), err)
	}
	return c
}

// The held image is the file the borrowing process runs: heldImage holds
// the program's file, and refuses once the program was renamed away and
// another file put at its name, or renamed away with nothing put there.
func TestHeldImageIsTheFileTheBorrowerRuns(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "modelhostd.exe")
	installBuild(t, program, selfBuild(t, "first"))
	b := startIdle(t, program)
	f, err := b.heldImage()
	if err != nil {
		t.Fatalf("heldImage of a running program: %v", err)
	}
	if same, err := identity.SameFile(f.Name(), program); err != nil || !same {
		t.Fatalf("held %s, want %s: %v", f.Name(), program, err)
	}
	f.Close()

	if err := os.Rename(program, program+".old"); err != nil {
		t.Fatal(err)
	}
	if f, err := b.heldImage(); err == nil {
		f.Close()
		t.Fatal("a program renamed away with nothing at its name was held")
	}
	installBuild(t, program, selfBuild(t, "replacement"))
	f, err = b.heldImage()
	if err == nil {
		f.Close()
		t.Fatal("a program renamed away and replaced was held")
	}
	if !strings.Contains(err.Error(), "not the file it was started from") {
		t.Fatalf("the replaced program's refusal: %v", err)
	}
}

// An unsigned lender (this test binary) admits its borrower program by
// path over the transport and writes one record naming the path rule for
// it, however often it borrows.
func TestAnUnsignedLenderAdmitsByPathAndLogsOnce(t *testing.T) {
	dir := t.TempDir()
	weights := writeModel(t, dir, "weights", 4096)
	model := digestOf([]byte("test manifest"))
	program := filepath.Join(dir, "modelhostd.exe")
	installBuild(t, program, selfBuild(t, "unsigned"))
	authorize, err := EngineProviders(program)
	if err != nil {
		t.Fatal(err)
	}
	var log logLines
	l := New(Options{Resolver: staticModels{model: {weights}}, Authorize: authorize, Logf: log.logf})
	defer l.Close()
	endpoint := serve(t, l)
	for range 2 {
		c := startBorrowerAt(t, program, endpoint, model)
		if c.report.Outcome != loan.BorrowOutcomeLent.String() {
			t.Fatalf("an unsigned lender's borrow by path: %+v", c.report)
		}
		c.exit(t)
	}
	if n := log.count("KIT-MR12 path rule"); n != 1 || log.count("modelhostd.exe is admitted by its path") != 1 {
		t.Fatalf("%d path-rule records in %q, want one naming %s", n, log.lines, program)
	}
}
