package residency

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"testing"

	storage "github.com/openabstractions/abstraction-storage/go"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
)

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// staticModels is a Resolver over a fixed map, counting its answers.
type staticModels map[string][]Part

func (s staticModels) Parts(_ context.Context, model string) ([]Part, error) {
	parts, ok := s[model]
	if !ok {
		return nil, ErrUnknownModel
	}
	return parts, nil
}

func permitAll(context.Context, string, string, string) error { return nil }

// noProcess stands in for a borrower that is never reached: a refusal
// answers before any handle is duplicated.
type noProcess struct{}

func (noProcess) Duplicate(uintptr, uint32) (uintptr, error) {
	return 0, errors.New("no borrower process in this test")
}
func (noProcess) DuplicateSame(uintptr) (uintptr, error) {
	return 0, errors.New("no borrower process in this test")
}
func (noProcess) Revoke(uintptr) {}

// Every refusal loan.thrift names before a fill is answered with its
// outcome and no loan: a malformed request, a caller without the borrow
// right, a borrower that accepts no mapping, a model no store holds and a
// borrower process the lender cannot reach.
func TestBorrowRefusals(t *testing.T) {
	model := digestOf([]byte("manifest"))
	unknown := digestOf([]byte("other manifest"))
	refuseAll := func(context.Context, string, string, string) error { return errors.New("no") }
	var asked []string
	recordRights := func(_ context.Context, program, action, resource string) error {
		asked = append(asked, program+" "+action+" "+resource)
		return nil
	}
	mapping := []loan.Delivery{loan.DeliveryMapping}
	for _, tc := range []struct {
		name      string
		authorize Authorizer
		process   Process
		model     string
		launch    string
		accepts   []loan.Delivery
		want      loan.BorrowOutcome
	}{
		{"model not a manifest id", permitAll, noProcess{}, "llama3", "engine", mapping, loan.BorrowOutcomeInvalid},
		{"upper-case manifest id", permitAll, noProcess{}, "sha256:" + "AB" + model[9:], "engine", mapping, loan.BorrowOutcomeInvalid},
		{"empty launch", permitAll, noProcess{}, model, "", mapping, loan.BorrowOutcomeInvalid},
		{"control character in launch", permitAll, noProcess{}, model, "a\nb", mapping, loan.BorrowOutcomeInvalid},
		{"no delivery accepted", permitAll, noProcess{}, model, "engine", nil, loan.BorrowOutcomeInvalid},
		{"no right", refuseAll, noProcess{}, model, "engine", mapping, loan.BorrowOutcomeNotPermitted},
		{"no authorizer", nil, noProcess{}, model, "engine", mapping, loan.BorrowOutcomeNotPermitted},
		{"bytes and device only", permitAll, noProcess{}, model, "engine", []loan.Delivery{loan.DeliveryBytes, loan.DeliveryDevice}, loan.BorrowOutcomeNoAcceptableDelivery},
		{"unknown model", permitAll, noProcess{}, unknown, "engine", mapping, loan.BorrowOutcomeUnknownModel},
		{"no borrower process", recordRights, nil, model, "engine", mapping, loan.BorrowOutcomeUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := New(Options{Resolver: staticModels{model: {{Role: "weights", Digest: model, Length: 1}}}, Authorize: tc.authorize})
			defer l.Close()
			got := l.Borrow(context.Background(), Caller{Program: `C:\oa\modelhostd.exe`, Process: tc.process}, tc.model, tc.launch, tc.accepts, nil, "")
			if got.Outcome != tc.want || got.Loan != nil || got.Detail == "" {
				t.Fatalf("Borrow = %+v, want %s with a detail and no loan", got, tc.want)
			}
		})
	}
	if len(asked) != 1 || asked[0] != `C:\oa\modelhostd.exe abstraction.storage/borrow model:`+model {
		t.Fatalf("rights asked %q, want the borrow action on model:<manifest id>", asked)
	}
}

// A part the resolver names with no valid digest leaves no holding: the
// borrow reads unavailable, and the next borrow asks the resolver again.
func TestAFailedFillLeavesNoHolding(t *testing.T) {
	model := digestOf([]byte("manifest"))
	l := New(Options{Resolver: staticModels{model: {{Role: "weights", Digest: "sha256:short", Length: 4}}}, Authorize: permitAll})
	defer l.Close()
	for range 2 {
		got := l.Borrow(context.Background(), Caller{Program: "p", Process: noProcess{}}, model, "engine", []loan.Delivery{loan.DeliveryMapping}, nil, "")
		if got.Outcome != loan.BorrowOutcomeUnavailable {
			t.Fatalf("Borrow = %+v, want unavailable", got)
		}
		l.mu.Lock()
		n := len(l.holdings)
		l.mu.Unlock()
		if n != 0 {
			t.Fatalf("%d holdings stay after a failed fill", n)
		}
	}
}

// Return and Loans refuse malformed arguments and answer unknown for a loan
// no ledger row names.
func TestReturnAndLoansRefusals(t *testing.T) {
	l := New(Options{Resolver: staticModels{}})
	defer l.Close()
	c := Caller{Program: "p"}
	if got := l.Return(c, ""); got.Outcome != loan.ReturnOutcomeInvalid {
		t.Fatalf("Return of an empty id = %+v", got)
	}
	if got := l.Return(c, "loan/1"); got.Outcome != loan.ReturnOutcomeInvalid {
		t.Fatalf("Return of a malformed id = %+v", got)
	}
	if got := l.Return(c, "loan-0123456789abcdef"); got.Outcome != loan.ReturnOutcomeUnknown {
		t.Fatalf("Return of an unknown loan = %+v", got)
	}
	for _, limit := range []int64{0, -1, 257} {
		if got := l.Loans(c, "", limit); got.Outcome != loan.LoansOutcomeInvalid || len(got.Loans) != 0 || got.Complete {
			t.Fatalf("Loans limit %d = %+v", limit, got)
		}
	}
	if got := l.Loans(c, "page-9", 10); got.Outcome != loan.LoansOutcomeInvalid {
		t.Fatalf("Loans from an unknown continuation = %+v", got)
	}
	if got := l.Loans(c, "", 64); got.Outcome != loan.LoansOutcomePage || !got.Complete || len(got.Loans) != 0 || got.Continuation != "" {
		t.Fatalf("Loans of an empty ledger = %+v", got)
	}
}

// EngineProviders grants the borrow action to its programs alone.
func TestEngineProvidersGrantsBorrowToItsProgramsAlone(t *testing.T) {
	if _, err := EngineProviders("modelhostd"); err == nil {
		t.Fatal("a relative program path was accepted")
	}
	interpreter := `/usr/bin/python3`
	if runtime.GOOS == "windows" {
		interpreter = `C:\Program Files\Python312\python.exe`
	}
	if _, err := EngineProviders(interpreter); err == nil {
		t.Fatal("a shared interpreter was accepted as an engine provider")
	}
	program := `/opt/oa/modelhostd`
	if runtime.GOOS == "windows" {
		program = `C:\Program Files\OpenAbstractions\modelhostd.exe`
	}
	authorize, err := EngineProviders(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := authorize(context.Background(), program, storage.BorrowAction, "model:x"); err != nil {
		t.Fatalf("the engine provider was refused: %v", err)
	}
	if err := authorize(context.Background(), program+"x", storage.BorrowAction, "model:x"); err == nil {
		t.Fatal("another program was granted the borrow")
	}
	if err := authorize(context.Background(), program, "abstraction.storage/lend", "model:x"); err == nil {
		t.Fatal("another action was granted")
	}
}

// KIT-MR6: Loans cuts a page so its encoded reply stays inside one frame.
// 64 loans of 128 parts each are past MaxFrameBytes; the first page carries
// fewer than the limit, is not complete and names its continuation, and the
// pages together list every loan once, oldest first.
func TestLoansPagesStayInsideOneFrame(t *testing.T) {
	l := New(Options{Resolver: staticModels{}, Authorize: permitAll})
	defer l.Close()
	// Loans lists only the caller's loans, and a caller names its program by
	// an absolute path on this platform.
	program := `/opt/oa/modelhostd`
	if runtime.GOOS == "windows" {
		program = `C:\oa\modelhostd.exe`
	}
	model := digestOf([]byte("manifest"))
	b := loan.BackingSection
	vk := loan.DeviceHandleVkNt
	for i := 0; i < maxPage; i++ {
		parts := []loan.Part{{Role: "weights", Digest: model, Length: 1 << 40, Delivery: loan.DeliveryMapping, Backing: &b, Handle: 1 << 40, Offset: 1 << 40}}
		for k := 1; k < maxParts; k++ {
			parts = append(parts, loan.Part{Role: "weights", Digest: model, Length: 1 << 30, Delivery: loan.DeliveryDevice,
				Device: &vk, Handle: 1<<40 + int64(k), Offset: int64(k) << 30})
		}
		id := fmt.Sprintf("loan-%016x", i)
		l.seq++
		l.ledger[id] = &lent{seq: l.seq, program: program, loan: loan.Loan{ID: id, Model: model, Parts: parts, Lease: 1 << 40, Residence: loan.ResidenceDevice, Proven: true}}
	}
	// Each page travels through the generated dispatcher and client, and the
	// reply frame the dispatcher writes is measured.
	wire := &measuredExchange{d: &loan.BorrowingDispatcher{Handler: pageLender{l: l, c: Caller{Program: program}}}}
	client := loan.NewBorrowingClient(wire)
	var seen []string
	continuation := ""
	for pages := 0; ; pages++ {
		page, err := client.Loans(continuation, maxPage)
		if err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		if page.Outcome != loan.LoansOutcomePage || len(page.Loans) == 0 {
			t.Fatalf("page %d = %d loans, %s", pages, len(page.Loans), page.Outcome)
		}
		if wire.last > MaxFrameBytes {
			t.Fatalf("page %d's reply frame is %d bytes, past %d", pages, wire.last, MaxFrameBytes)
		}
		for _, v := range page.Loans {
			seen = append(seen, v.ID)
		}
		if page.Complete {
			break
		}
		if pages == 0 && len(page.Loans) == maxPage {
			t.Fatal("the first page carried every loan past the frame")
		}
		continuation = page.Continuation
	}
	if len(seen) != maxPage {
		t.Fatalf("%d loans listed, want %d", len(seen), maxPage)
	}
	for i, id := range seen {
		if id != fmt.Sprintf("loan-%016x", i) {
			t.Fatalf("loan %d is %s, out of order", i, id)
		}
	}
}

// pageLender serves one caller's Loans from a Lender through the generated
// loan@1 dispatcher.
type pageLender struct {
	l *Lender
	c Caller
}

func (p pageLender) Borrow(string, string, []loan.Delivery, []loan.DeviceHandle, string) (loan.BorrowResult, error) {
	return loan.BorrowResult{}, errors.ErrUnsupported
}

func (p pageLender) Return(string) (loan.ReturnResult, error) {
	return loan.ReturnResult{}, errors.ErrUnsupported
}

func (p pageLender) Loans(continuation string, limit int64) (loan.LoanPage, error) {
	return p.l.Loans(p.c, continuation, limit), nil
}

// measuredExchange hands a frame to the dispatcher in process and records the
// size of the reply frame it writes.
type measuredExchange struct {
	d    *loan.BorrowingDispatcher
	last int
}

func (m *measuredExchange) ExchangeFrame(frame []byte) ([]byte, error) {
	reply, err := m.d.ExchangeFrame(frame)
	m.last = len(reply)
	return reply, err
}
