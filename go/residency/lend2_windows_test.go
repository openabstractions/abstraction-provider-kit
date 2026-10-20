//go:build windows

package residency

import (
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/listen"
	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
)

// TestLendV2OverTheTransport: the residency host answers
// abstraction.storage/lend@2 on its production endpoint from the same ledger
// as loan@1. A manifest lent with accepts=[mapping] is one read-only section
// part per role, in lend@2's words (object, store, program); Loans lists it
// and Return ends it. accepts=[link] reads no_acceptable_delivery until the
// lender places links.
func TestLendV2OverTheTransport(t *testing.T) {
	dir := t.TempDir()
	weights := writeModel(t, dir, "weights", 1<<20+7)
	model := digestOf([]byte("lend@2 manifest"))
	authorize, err := EngineProviders(selfProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	l := New(Options{Resolver: staticModels{model: {weights}}, Hold: (&countedHold{}).hold, Memory: "memory", Authorize: authorize, Logf: t.Logf})
	defer l.Close()
	endpoint := serve(t, l)
	c := lend2.NewLendingClient(listen.FrameClient{Endpoint: endpoint}.WithDefaults(time.Minute, MaxFrameBytes))

	r, err := c.Lend("", model, "sd-oa-engine.exe", []lend2.Delivery{lend2.DeliveryMapping}, nil, "")
	if err != nil || r.Outcome != lend2.LendOutcomeLent || r.Loan == nil {
		t.Fatalf("Lend = %+v, %v", r, err)
	}
	v := r.Loan
	if v.Object != model || v.Store != "" || v.Program != "sd-oa-engine.exe" || v.Lease == 0 || len(v.Parts) != 1 {
		t.Fatalf("the loan %+v", v)
	}
	p := v.Parts[0]
	if p.Role != "weights" || p.Digest != weights.Digest || p.Length != weights.Length || p.Delivery != lend2.DeliveryMapping ||
		p.Backing == nil || *p.Backing != lend2.BackingSection || p.Writable || p.Handle == 0 || p.Path != "" {
		t.Fatalf("the part %+v, want a read-only section mapping", p)
	}
	page, err := c.Loans("", 64)
	if err != nil || len(page.Loans) != 1 || page.Loans[0].ID != v.ID || page.Loans[0].Program != "sd-oa-engine.exe" {
		t.Fatalf("Loans = %+v, %v", page, err)
	}
	if got, err := c.Lend("", model, "sd-oa-engine.exe", []lend2.Delivery{lend2.DeliveryLink}, nil, ""); err != nil || got.Outcome != lend2.LendOutcomeNoAcceptableDelivery {
		t.Fatalf("a link loan = %+v, %v", got, err)
	}
	if got, err := c.Return(v.ID); err != nil || got.Outcome != lend2.ReturnOutcomeReturned {
		t.Fatalf("Return = %+v, %v", got, err)
	}
	if page, err := c.Loans("", 64); err != nil || len(page.Loans) != 0 {
		t.Fatalf("Loans after Return = %+v, %v", page, err)
	}
}

// TestLendV2ListsALoanAtOneLoan: a loan made through loan@1 is listed by
// lend@2's Loans with its launch as its program, so the page encodes.
func TestLendV2ListsALoanAtOneLoan(t *testing.T) {
	dir := t.TempDir()
	weights := writeModel(t, dir, "weights", 1<<20+3)
	model := digestOf([]byte("loan@1 manifest listed by lend@2"))
	authorize, err := EngineProviders(selfProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	l := New(Options{Resolver: staticModels{model: {weights}}, Hold: (&countedHold{}).hold, Memory: "memory", Authorize: authorize, Logf: t.Logf})
	defer l.Close()
	endpoint := serve(t, l)
	r, err := client(endpoint).Borrow(model, "llama-server weights", []loan.Delivery{loan.DeliveryMapping}, nil, "")
	if err != nil || r.Outcome != loan.BorrowOutcomeLent || r.Loan == nil {
		t.Fatalf("Borrow = %+v, %v", r, err)
	}
	c := lend2.NewLendingClient(listen.FrameClient{Endpoint: endpoint}.WithDefaults(time.Minute, MaxFrameBytes))
	page, err := c.Loans("", 64)
	if err != nil || len(page.Loans) != 1 || page.Loans[0].ID != r.Loan.ID || page.Loans[0].Program != "llama-server weights" || page.Loans[0].Object != model {
		t.Fatalf("lend@2 Loans = %+v, %v", page, err)
	}
}
