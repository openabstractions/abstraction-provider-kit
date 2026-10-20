//go:build windows

package residency

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/internal/personfolders"
	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
	"golang.org/x/sys/windows"
)

// pipeNames numbers this process's pipe names. A wall-clock reading repeats
// within one Windows timer tick, and Listen then answers that the name is taken.
var pipeNames atomic.Uint64

// The borrower child is this test binary started with childEndpoint and
// childModel set: it borrows the model over the transport, maps every part
// it received, reports what it found as one JSON line and then follows
// commands on its standard input until it ends.
const (
	childEndpoint = "OA_RESIDENCY_TEST_ENDPOINT"
	childModel    = "OA_RESIDENCY_TEST_MODEL"
)

// TestMain runs the borrower child when asked, and the tests otherwise with
// per-user folders in a temporary directory.
func TestMain(m *testing.M) {
	if os.Getenv(childEndpoint) != "" {
		os.Exit(borrowerChild())
	}
	os.Exit(personfolders.Main(m))
}

// partCheck is what the borrower found of one part through its handle.
type partCheck struct {
	Role string
	// Read: a read-only view of the whole part hashes to its digest.
	Read bool
	// WriteRefused: a writable view of the section is refused.
	WriteRefused bool
	// RaiseRefused: a duplicate raised to SECTION_MAP_WRITE is refused.
	RaiseRefused bool
}

type childReport struct {
	Err     string
	Outcome string
	Detail  string
	Loan    *loan.Loan
	Parts   []partCheck
}

func borrowerChild() int {
	client := loan.NewBorrowingClient(listen.FrameClient{Endpoint: os.Getenv(childEndpoint)}.WithDefaults(2*time.Minute, MaxFrameBytes))
	var report childReport
	result, err := client.Borrow(os.Getenv(childModel), "test engine", []loan.Delivery{loan.DeliveryMapping}, nil, "")
	if err != nil {
		report.Err = err.Error()
	} else {
		report.Outcome, report.Detail, report.Loan = result.Outcome.String(), result.Detail, result.Loan
	}
	if report.Loan != nil {
		for _, p := range report.Loan.Parts {
			report.Parts = append(report.Parts, checkPart(p))
		}
	}
	line, err := json.Marshal(report)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Println(string(line))
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		if in.Text() == "close-lease" && report.Loan != nil {
			windows.CloseHandle(windows.Handle(report.Loan.Lease))
			fmt.Println("closed")
		}
	}
	return 0
}

// checkPart maps p read-only and hashes it, then tries to write.
func checkPart(p loan.Part) partCheck {
	c := partCheck{Role: p.Role}
	h := windows.Handle(p.Handle)
	if addr, err := windows.MapViewOfFile(h, windows.FILE_MAP_READ, 0, 0, uintptr(p.Length)); err == nil {
		view := *(*unsafe.Pointer)(unsafe.Pointer(&addr))
		sum := sha256.Sum256(unsafe.Slice((*byte)(view), p.Length))
		c.Read = "sha256:"+hex.EncodeToString(sum[:]) == p.Digest
		windows.UnmapViewOfFile(addr)
	}
	if addr, err := windows.MapViewOfFile(h, windows.FILE_MAP_WRITE, 0, 0, uintptr(p.Length)); err != nil {
		c.WriteRefused = true
	} else {
		windows.UnmapViewOfFile(addr)
	}
	var raised windows.Handle
	const sectionMapWrite = 0x0002
	if err := windows.DuplicateHandle(windows.CurrentProcess(), h, windows.CurrentProcess(), &raised, sectionMapWrite, false, 0); err != nil {
		c.RaiseRefused = true
	} else {
		windows.CloseHandle(raised)
	}
	return c
}

// child is one running borrower.
type child struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    *bufio.Scanner
	report childReport
}

func startBorrower(t *testing.T, endpoint, model string) *child {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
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

// exit ends the child and waits for it.
func (c *child) exit(t *testing.T) {
	t.Helper()
	c.stdin.Close()
	if err := c.cmd.Wait(); err != nil {
		t.Fatalf("the borrower child: %v", err)
	}
}

// writeModel writes n random bytes to a file under dir and answers the
// part it is.
func writeModel(t *testing.T, dir, role string, n int) Part {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, role+".bin")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return Part{Role: role, Digest: digestOf(b), Length: int64(n), Extent: modelfiles.Extent{Path: path, Packed: int64(n), Length: int64(n)}}
}

// countedHold is a Hold that counts takes and releases and lets a test end
// a holding as the resource service would.
type countedHold struct {
	mu        sync.Mutex
	taken     []int64
	resources []string
	labels    []string
	released  int
	lost      []chan struct{}
}

func (h *countedHold) hold(_ context.Context, resource string, n int64, label string) (HoldingLease, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.taken = append(h.taken, n)
	h.resources = append(h.resources, resource)
	h.labels = append(h.labels, label)
	lost := make(chan struct{})
	h.lost = append(h.lost, lost)
	var once sync.Once
	return HoldingLease{Lease: fmt.Sprintf("lease-%d", len(h.taken)), Lost: lost, Release: func() {
		once.Do(func() {
			h.mu.Lock()
			h.released++
			h.mu.Unlock()
		})
	}}, nil
}

func (h *countedHold) counts() (int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.taken), h.released
}

func testEndpoint() string {
	return fmt.Sprintf(`\\.\pipe\residency-test-%d-%d`, os.Getpid(), pipeNames.Add(1))
}

// serve starts a Host for l on a fresh endpoint and stops it at cleanup.
func serve(t *testing.T, l *Lender) string {
	return serveWithOwner(t, l, "")
}

func serveWithOwner(t *testing.T, l *Lender, owner string) string {
	t.Helper()
	if err := identity.CanEver(listen.Program); err != nil {
		t.Skip("Program proof unavailable")
	}
	endpoint := testEndpoint()
	h, err := Listen(endpoint, l)
	if err != nil {
		t.Fatal(err)
	}
	if owner != "" {
		h.owner = owner
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return endpoint
}

func selfProgram(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return identity.CanonicalProgramPath(filepath.Clean(self))
}

func client(endpoint string) *loan.BorrowingClient {
	return loan.NewBorrowingClient(listen.FrameClient{Endpoint: endpoint}.WithDefaults(time.Minute, MaxFrameBytes))
}

// waitLoans waits until the caller's loans in force number want.
func waitLoans(t *testing.T, c *loan.BorrowingClient, want int) loan.LoanPage {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		page, err := c.Loans("", 64)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Loans) == want {
			return page
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d loans in force, want %d", len(page.Loans), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// KIT-MR1..KIT-MR6 on the production path: a borrower process borrows over
// the identity-bound transport and receives, in its own handle table, a
// read-only section per part and a lease end. It maps each part, the bytes
// hash to the part's digest, and a writable view and a raised duplicate are
// refused. A second borrower reuses the holding, filled once. A loan ends
// when its borrower exits and when it closes its lease end; Return ends one
// at once. The holding stays resident after its last loan ends, and a
// later borrow is lent from it with no fill.
func TestBorrowersReceiveReadOnlySectionsOfOneHolding(t *testing.T) {
	dir := t.TempDir()
	weights := writeModel(t, dir, "weights", 40<<20+12345)
	projector := writeModel(t, dir, "projector", 1<<20)
	model := digestOf([]byte("test manifest"))
	held := &countedHold{}
	authorize, err := EngineProviders(selfProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	l := New(Options{Resolver: staticModels{model: {weights, projector}}, Hold: held.hold, Memory: "memory", Authorize: authorize, Logf: t.Logf})
	defer l.Close()
	endpoint := serve(t, l)
	ours := client(endpoint)

	first := startBorrower(t, endpoint, model)
	r := first.report
	if r.Err != "" || r.Outcome != "lent" || r.Loan == nil {
		t.Fatalf("the first borrow: %+v", r)
	}
	if r.Loan.Model != model || r.Loan.Residence != loan.ResidenceMemory || !r.Loan.Proven || r.Loan.Lease == 0 || len(r.Loan.Parts) != 2 {
		t.Fatalf("the loan %+v", r.Loan)
	}
	for i, want := range []Part{weights, projector} {
		p := r.Loan.Parts[i]
		if p.Role != want.Role || p.Digest != want.Digest || p.Length != want.Length || p.Delivery != loan.DeliveryMapping ||
			p.Backing == nil || *p.Backing != loan.BackingSection || p.Device != nil || p.Offset != 0 || p.Writable || p.Handle == 0 {
			t.Fatalf("part %d = %+v, want a read-only section mapping of %s", i, p, want.Role)
		}
		if c := r.Parts[i]; !c.Read || !c.WriteRefused || !c.RaiseRefused {
			t.Fatalf("the borrower's checks of %s: %+v", want.Role, c)
		}
	}
	// One memory lease counts both sections, labelled for the person's
	// Memory record (KIT-MR14).
	if taken, released := held.counts(); taken != 1 || released != 0 || held.taken[0] != weights.Length+projector.Length ||
		held.resources[0] != "memory" || held.labels[0] != "residency: "+model {
		t.Fatalf("memory taken %d times (%v on %v as %v), released %d, want one lease for both parts", taken, held.taken, held.resources, held.labels, released)
	}

	second := startBorrower(t, endpoint, model)
	if second.report.Outcome != "lent" || second.report.Loan.ID == r.Loan.ID || !second.report.Parts[0].Read {
		t.Fatalf("the second borrow: %+v", second.report)
	}
	l.mu.Lock()
	fills := l.filled
	l.mu.Unlock()
	if taken, _ := held.counts(); fills != 1 || taken != 1 {
		t.Fatalf("%d fills and %d holds for two borrowers of one model, want one fill", fills, taken)
	}
	page := waitLoans(t, ours, 2)
	if page.Loans[0].ID != r.Loan.ID || page.Loans[1].ID != second.report.Loan.ID || !page.Complete {
		t.Fatalf("Loans = %+v, want both loans oldest first", page)
	}

	// The first borrower exits: its lease ends and so does its loan.
	first.exit(t)
	page = waitLoans(t, ours, 1)
	if page.Loans[0].ID != second.report.Loan.ID {
		t.Fatalf("the loan in force after the first exit is %s", page.Loans[0].ID)
	}
	// The second closes its lease end and keeps running.
	fmt.Fprintln(second.stdin, "close-lease")
	if !second.out.Scan() || second.out.Text() != "closed" {
		t.Fatalf("the second borrower did not close its lease: %q", second.out.Text())
	}
	waitLoans(t, ours, 0)
	if _, released := held.counts(); released != 0 {
		t.Fatalf("%d parts left memory after the last loan ended; the holding stays resident", released)
	}

	// A third borrower is lent from the resident holding, and Return ends
	// its loan before it releases.
	third := startBorrower(t, endpoint, model)
	if third.report.Outcome != "lent" || !third.report.Parts[0].Read {
		t.Fatalf("the third borrow: %+v", third.report)
	}
	l.mu.Lock()
	fills = l.filled
	l.mu.Unlock()
	if fills != 1 {
		t.Fatalf("a borrow after the last loan ended filled again: %d fills", fills)
	}
	waitLoans(t, ours, 1)
	if got, err := ours.Return(third.report.Loan.ID); err != nil || got.Outcome != loan.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v, %v", got, err)
	}
	waitLoans(t, ours, 0)
	if got, err := ours.Return(third.report.Loan.ID); err != nil || got.Outcome != loan.ReturnOutcomeUnknown {
		t.Fatalf("a second Return = %+v, %v; want unknown", got, err)
	}
	third.exit(t)
	second.exit(t)

	// Closing the lender frees every section and its memory holding.
	l.Close()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, released := held.counts(); released == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the closed lender's sections still hold memory")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A program without abstraction.storage/borrow on the model is refused
// over the transport, and a model no store holds reads unknown_model.
func TestTransportRefusesABorrowerWithoutTheRight(t *testing.T) {
	dir := t.TempDir()
	weights := writeModel(t, dir, "weights", 4096)
	model := digestOf([]byte("test manifest"))
	authorize, err := EngineProviders(filepath.Join(dir, "modelhostd.exe"))
	if err != nil {
		t.Fatal(err)
	}
	l := New(Options{Resolver: staticModels{model: {weights}}, Authorize: authorize})
	defer l.Close()
	endpoint := serve(t, l)
	got, err := client(endpoint).Borrow(model, "test engine", []loan.Delivery{loan.DeliveryMapping}, nil, "")
	if err != nil || got.Outcome != loan.BorrowOutcomeNotPermitted || got.Loan != nil {
		t.Fatalf("Borrow by a program without the right = %+v, %v", got, err)
	}
	l.mu.Lock()
	n := len(l.holdings)
	l.mu.Unlock()
	if n != 0 {
		t.Fatal("a refused borrow filled the model")
	}

	l2 := New(Options{Resolver: staticModels{}, Authorize: permitAll})
	defer l2.Close()
	got, err = client(serve(t, l2)).Borrow(model, "test engine", []loan.Delivery{loan.DeliveryMapping}, nil, "")
	if err != nil || got.Outcome != loan.BorrowOutcomeUnknownModel {
		t.Fatalf("Borrow of a model no store holds = %+v, %v", got, err)
	}
}

// selfProcess lends into this process, for ledger tests that need lent
// loans without a child.
type selfProcess struct {
	mu     sync.Mutex
	values []uintptr
}

func (s *selfProcess) Duplicate(h uintptr, access uint32) (uintptr, error) {
	var out windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(h), windows.CurrentProcess(), &out, access, false, 0); err != nil {
		return 0, err
	}
	s.mu.Lock()
	s.values = append(s.values, uintptr(out))
	s.mu.Unlock()
	return uintptr(out), nil
}

func (s *selfProcess) DuplicateSame(h uintptr) (uintptr, error) {
	var out windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(h), windows.CurrentProcess(), &out, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return 0, err
	}
	s.mu.Lock()
	s.values = append(s.values, uintptr(out))
	s.mu.Unlock()
	return uintptr(out), nil
}

// Revoke closes v and forgets it, so close never closes a value the
// process has since reused.
func (s *selfProcess) Revoke(v uintptr) {
	s.mu.Lock()
	s.values = slices.DeleteFunc(s.values, func(x uintptr) bool { return x == v })
	s.mu.Unlock()
	windows.CloseHandle(windows.Handle(v))
}

// take hands lent value v to the test, which closes it: close then leaves
// it alone, since the process may give its number to another handle.
func (s *selfProcess) take(v int64, name string) *os.File {
	s.handOver(v)
	return os.NewFile(uintptr(v), name)
}

// handOver forgets values a receiver in the test closes itself.
func (s *selfProcess) handOver(vs ...int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range vs {
		s.values = slices.DeleteFunc(s.values, func(x uintptr) bool { return x == uintptr(v) })
	}
}

// close closes every value still lent to this process. A value that is no
// longer an open handle was closed by someone else, and its number may by now
// name another handle of the process: the test fails.
func (s *selfProcess) close(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.values {
		cur := windows.CurrentProcess()
		var probe windows.Handle
		if err := windows.DuplicateHandle(cur, windows.Handle(v), cur, &probe, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
			t.Errorf("lent value %#x was closed before the borrower's end: %v", v, err)
			continue
		}
		windows.CloseHandle(probe)
		windows.CloseHandle(windows.Handle(v))
	}
	s.values = nil
}

// Loans pages a program's own loans oldest first through continuations,
// and Return refuses a loan of another program.
func TestLoansPagesAndReturnBelongToTheBorrowingProgram(t *testing.T) {
	dir := t.TempDir()
	weights := writeModel(t, dir, "weights", 8192)
	model := digestOf([]byte("test manifest"))
	l := New(Options{Resolver: staticModels{model: {weights}}, Authorize: permitAll})
	defer l.Close()
	proc := &selfProcess{}
	defer proc.close(t)
	a, b := Caller{Program: `C:\oa\modelhostd.exe`, Process: proc}, Caller{Program: `C:\oa\pytorchd.exe`, Process: proc}
	var ids []string
	for _, c := range []Caller{a, b, a, a} {
		got := l.Borrow(context.Background(), c, model, "engine", []loan.Delivery{loan.DeliveryBytes, loan.DeliveryMapping}, nil, "")
		if got.Outcome != loan.BorrowOutcomeLent {
			t.Fatalf("Borrow = %+v", got)
		}
		ids = append(ids, got.Loan.ID)
	}
	page := l.Loans(a, "", 2)
	if page.Outcome != loan.LoansOutcomePage || page.Complete || page.Continuation == "" || len(page.Loans) != 2 ||
		page.Loans[0].ID != ids[0] || page.Loans[1].ID != ids[2] {
		t.Fatalf("the first page = %+v", page)
	}
	if got := l.Loans(b, page.Continuation, 2); got.Outcome != loan.LoansOutcomeInvalid {
		t.Fatalf("another program's continuation = %+v", got)
	}
	next := l.Loans(a, page.Continuation, 2)
	if next.Outcome != loan.LoansOutcomePage || !next.Complete || next.Continuation != "" || len(next.Loans) != 1 || next.Loans[0].ID != ids[3] {
		t.Fatalf("the second page = %+v", next)
	}
	if got := l.Return(b, ids[0]); got.Outcome != loan.ReturnOutcomeNotPermitted {
		t.Fatalf("Return of another program's loan = %+v", got)
	}
	if got := l.Return(a, ids[0]); got.Outcome != loan.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v", got)
	}
	if got := l.Loans(a, "", 64); len(got.Loans) != 2 || !got.Complete {
		t.Fatalf("Loans after Return = %+v", got)
	}
}

// A holding whose memory holding ends leaves memory once its loans end, and
// the next borrow fills it again.
func TestAHoldingAskedBackIsFilledAgain(t *testing.T) {
	dir := t.TempDir()
	weights := writeModel(t, dir, "weights", 8192)
	model := digestOf([]byte("test manifest"))
	held := &countedHold{}
	l := New(Options{Resolver: staticModels{model: {weights}}, Hold: held.hold, Memory: "memory", Authorize: permitAll})
	defer l.Close()
	proc := &selfProcess{}
	defer proc.close(t)
	c := Caller{Program: "p", Process: proc}
	if got := l.Borrow(context.Background(), c, model, "engine", []loan.Delivery{loan.DeliveryMapping}, nil, ""); got.Outcome != loan.BorrowOutcomeLent {
		t.Fatalf("Borrow = %+v", got)
	}
	held.mu.Lock()
	close(held.lost[0])
	held.mu.Unlock()
	deadline := time.Now().Add(10 * time.Second)
	for {
		l.mu.Lock()
		n := len(l.holdings)
		l.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the holding stayed after its memory holding ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, released := held.counts(); released != 0 {
		t.Fatal("the section left memory while a loan of it was in force")
	}
	// The loan's lease end is in this process: closing it ends the loan and
	// frees the section.
	proc.close(t)
	for {
		if _, released := held.counts(); released == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the given-up section was not freed at its last loan's end")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := l.Borrow(context.Background(), c, model, "engine", []loan.Delivery{loan.DeliveryMapping}, nil, ""); got.Outcome != loan.BorrowOutcomeLent {
		t.Fatalf("Borrow after the holding left = %+v", got)
	}
	l.mu.Lock()
	fills := l.filled
	l.mu.Unlock()
	if fills != 2 {
		t.Fatalf("%d fills, want the holding filled again", fills)
	}
}

// slowModels blocks Parts until release closes.
type slowModels struct {
	staticModels
	release chan struct{}
}

func (s slowModels) Parts(ctx context.Context, model string) ([]Part, error) {
	select {
	case <-s.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.staticModels.Parts(ctx, model)
}

// A borrower whose deadline passes while the holding fills reads busy, and
// the fill it alone waited for stops: no fill runs for nobody while the
// engine reads the file itself. The next borrow fills the model again and
// is lent.
func TestABorrowPastItsDeadlineDuringAFillIsBusyAndTheFillStops(t *testing.T) {
	dir := t.TempDir()
	weights := writeModel(t, dir, "weights", 8192)
	model := digestOf([]byte("test manifest"))
	release := make(chan struct{})
	l := New(Options{Resolver: slowModels{staticModels{model: {weights}}, release}, Authorize: permitAll})
	defer l.Close()
	proc := &selfProcess{}
	defer proc.close(t)
	c := Caller{Program: "p", Process: proc}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if got := l.Borrow(ctx, c, model, "engine", []loan.Delivery{loan.DeliveryMapping}, nil, ""); got.Outcome != loan.BorrowOutcomeBusy {
		t.Fatalf("Borrow during the fill = %+v, want busy", got)
	}
	// The stopped fill leaves the lender: its Resolver call ended with the
	// fill's context, before release.
	for {
		l.mu.Lock()
		h := l.holdings[model]
		l.mu.Unlock()
		if h == nil {
			break
		}
		<-h.ready
	}
	close(release)
	if got := l.Borrow(context.Background(), c, model, "engine", []loan.Delivery{loan.DeliveryMapping}, nil, ""); got.Outcome != loan.BorrowOutcomeLent {
		t.Fatalf("Borrow after the fill = %+v", got)
	}
	l.mu.Lock()
	fills := l.filled
	l.mu.Unlock()
	if fills != 1 {
		t.Fatalf("%d fills", fills)
	}
}

// KIT-MR13: one borrower program holds at most MaxLoansPerModel loans of one
// model and MaxLoansPerProgram in all. The next borrow reads unavailable with
// the limit's detail, another program is not counted against it, and a
// Return makes room again.
func TestALoanPastTheBorrowersLimitIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	models := staticModels{}
	var ids []string
	for i := 0; i <= MaxLoansPerProgram/MaxLoansPerModel; i++ {
		id := digestOf([]byte(fmt.Sprintf("manifest %d", i)))
		models[id] = []Part{writeModel(t, dir, fmt.Sprintf("weights-%d", i), 4096)}
		ids = append(ids, id)
	}
	l := New(Options{Resolver: models, Authorize: permitAll})
	defer l.Close()
	proc := &selfProcess{}
	defer proc.close(t)
	a, b := Caller{Program: `C:\oa\modelhostd.exe`, Process: proc}, Caller{Program: `C:\oa\pytorchd.exe`, Process: proc}
	borrow := func(c Caller, model string) loan.BorrowResult {
		return l.Borrow(context.Background(), c, model, "engine", []loan.Delivery{loan.DeliveryMapping}, nil, "")
	}
	var first string
	for i := 0; i < MaxLoansPerModel; i++ {
		got := borrow(a, ids[0])
		if got.Outcome != loan.BorrowOutcomeLent {
			t.Fatalf("loan %d = %+v", i+1, got)
		}
		if first == "" {
			first = got.Loan.ID
		}
	}
	if got := borrow(a, ids[0]); got.Outcome != loan.BorrowOutcomeUnavailable || got.Detail != "loan limit: 8 loans of this model in force" {
		t.Fatalf("the ninth loan of one model = %+v", got)
	}
	if got := borrow(b, ids[0]); got.Outcome != loan.BorrowOutcomeLent {
		t.Fatalf("another program's loan of the model = %+v", got)
	}
	if got := l.Return(a, first); got.Outcome != loan.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v", got)
	}
	if got := borrow(a, ids[0]); got.Outcome != loan.BorrowOutcomeLent {
		t.Fatalf("a loan after a Return = %+v", got)
	}
	for _, model := range ids[1 : MaxLoansPerProgram/MaxLoansPerModel] {
		for i := 0; i < MaxLoansPerModel; i++ {
			if got := borrow(a, model); got.Outcome != loan.BorrowOutcomeLent {
				t.Fatalf("loan of %s = %+v", model, got)
			}
		}
	}
	if got := borrow(a, ids[len(ids)-1]); got.Outcome != loan.BorrowOutcomeUnavailable || got.Detail != "loan limit: 64 loans in force" {
		t.Fatalf("the 65th loan = %+v", got)
	}
}
