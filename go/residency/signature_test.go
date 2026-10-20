package residency

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// logLines collects a Logf's records.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logLines) count(substr string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, substr) {
			n++
		}
	}
	return n
}

var testPublisher = identity.Code{Trusted: true, Status: "valid", Organization: "OpenAbstractions Test", CommonName: "OpenAbstractions Test",
	Country: "LV", SerialNumber: "40000000001", Jurisdiction: "LV", Product: "OpenAbstractions", OriginalName: "residencyd.exe"}

// KIT-MR12's decision with injected verdicts: a borrowing image is
// admitted when an embedded signature Windows accepted names residencyd's
// publisher (O, CN, C, serialNumber, jurisdiction) and its signed
// OriginalFilename is the borrower program's file name.
func TestSignatureAdmitsOnlyResidencydsPublisherAsTheBorrowerProgram(t *testing.T) {
	program := filepath.Join(t.TempDir(), "modelhostd.exe")
	signed := testPublisher
	signed.OriginalName, signed.Product = "modelhostd.exe", "OpenAbstractions model host"
	with := func(change func(*identity.Code)) identity.Code {
		c := signed
		change(&c)
		return c
	}
	for _, tc := range []struct {
		name  string
		image identity.Code
		proof identity.Proof
		want  bool
	}{
		{"signed by residencyd's publisher", signed, identity.ProofBound, true},
		{"no signature", identity.Code{Status: "no signature"}, identity.ProofUnsigned, false},
		{"a refused signature", with(func(c *identity.Code) { c.Trusted = false }), identity.ProofInvalid, false},
		{"another organization", with(func(c *identity.Code) { c.Organization = "Other Ltd" }), identity.ProofBound, false},
		{"another common name", with(func(c *identity.Code) { c.CommonName = "Other Ltd" }), identity.ProofBound, false},
		{"another country", with(func(c *identity.Code) { c.Country = "EE" }), identity.ProofBound, false},
		{"another serial number", with(func(c *identity.Code) { c.SerialNumber = "40000000002" }), identity.ProofBound, false},
		{"another jurisdiction", with(func(c *identity.Code) { c.Jurisdiction = "" }), identity.ProofBound, false},
		{"a catalog signature", with(func(c *identity.Code) { c.Catalog = true }), identity.ProofBound, false},
		{"another program's original name", with(func(c *identity.Code) { c.OriginalName = "pytorchd.exe" }), identity.ProofBound, false},
		{"no original name", with(func(c *identity.Code) { c.OriginalName = "" }), identity.ProofBound, false},
		{"no signer name", identity.Code{Trusted: true, OriginalName: "modelhostd.exe"}, identity.ProofBound, false},
	} {
		if got := signatureAdmits(testPublisher, tc.image, tc.proof, program); got != tc.want {
			t.Errorf("%s: admitted %v, want %v", tc.name, got, tc.want)
		}
	}
	if runtime.GOOS == "windows" {
		// Windows compares file names without case.
		if !signatureAdmits(testPublisher, with(func(c *identity.Code) { c.OriginalName = "ModelHostD.EXE" }), identity.ProofBound, program) {
			t.Error("the original name compares as Windows compares file names")
		}
	}
}

// The lender's own image decides the rule: no signature (or a platform
// without Authenticode) is the path rule, a trusted embedded signature is
// the publisher rule, and anything else admits no borrower.
func TestTheLendersOwnSignatureChoosesTheRule(t *testing.T) {
	for _, tc := range []struct {
		name           string
		code           identity.Code
		proof          identity.Proof
		err            error
		signed, byPath bool
	}{
		{"unsigned", identity.Code{Status: "no signature"}, identity.ProofUnsigned, nil, false, true},
		{"no Authenticode here", identity.Code{}, identity.ProofNone, identity.ErrUnimplemented, false, true},
		{"signed", testPublisher, identity.ProofBound, nil, true, false},
		{"refused", identity.Code{Status: "signed by an expired certificate"}, identity.ProofInvalid, nil, false, false},
		{"catalog", func() identity.Code { c := testPublisher; c.Catalog = true; return c }(), identity.ProofBound, nil, false, false},
		{"unreadable", identity.Code{}, identity.ProofNone, errors.New("sharing violation"), false, false},
	} {
		own := ownSignerOf(tc.code, tc.proof, tc.err)
		if own.signed != tc.signed || own.byPath != tc.byPath || (!own.signed && own.why == "") {
			t.Errorf("%s: %+v", tc.name, own)
		}
	}
}

// A signed lender refuses a call whose borrowing process it cannot reach
// and records the refusal for the "borrower signature" detail; a lender
// that admits no borrower refuses as well. The path rule admits and
// writes one record per program per start.
func TestTheSignatureRuleRefusesWhatItCannotVerifyAndLogsThePathRuleOnce(t *testing.T) {
	program := filepath.Join(t.TempDir(), "modelhostd.exe")
	other := filepath.Join(t.TempDir(), "pytorchd.exe")
	for _, own := range []ownSigner{{signer: testPublisher, signed: true}, {why: "residencyd's own signature is not trusted"}} {
		rule := &signatureRule{own: own}
		ctx, image := withBorrowerImage(context.Background(), nil, nil)
		if err := rule.admit(ctx, program); err == nil || !image.refused.Load() {
			t.Fatalf("%+v admitted a borrower it could not verify", own)
		}
		if err := rule.admit(context.Background(), program); err == nil {
			t.Fatalf("%+v admitted a call with no borrowing process", own)
		}
	}
	var log logLines
	rule := &signatureRule{own: ownSigner{byPath: true, why: "residencyd's own image carries no signature"}}
	for range 3 {
		for _, p := range []string{program, other} {
			ctx, image := withBorrowerImage(context.Background(), nil, log.logf)
			if err := rule.admit(ctx, p); err != nil || image.refused.Load() {
				t.Fatalf("the path rule refused %s: %v", p, err)
			}
		}
	}
	if log.count("KIT-MR12 path rule") != 2 || log.count(program) != 1 || log.count(other) != 1 {
		t.Fatalf("path-rule records %q, want one per program", log.lines)
	}
}
