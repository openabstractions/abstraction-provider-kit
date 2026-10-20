//go:build oa_identitytest && windows

package residency

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	storage "github.com/openabstractions/abstraction-storage/go"
)

// These tests sign their fixtures as the signer-grants tests do
// (abstraction-rights publisher_subjects_windows_test.go): Windows' trust
// anchor is identity.IdentityTestTrust for the test's own builds, because a
// test certificate would have to be added to the machine's trusted roots.
// This test binary is residencyd's image; each borrower build is this
// binary with a tail, at its program path. The held image, its binding to
// the process, the verification read and the decision are the production
// code.

func buildHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// signedBuilds installs the trust anchor: this binary as residencyd, and
// each listed build with its Code.
func signedBuilds(t *testing.T, builds map[string]identity.Code) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	trust := map[string]identity.Code{buildHash(data): testPublisher}
	for hash, code := range builds {
		trust[hash] = code
	}
	identity.IdentityTestTrust(t, trust)
}

func publishedAs(originalName string) identity.Code {
	c := testPublisher
	c.Product, c.OriginalName = "OpenAbstractions model host", originalName
	return c
}

// KIT-MR12 over the transport: a borrower signed by residencyd's publisher
// as the borrower program's file name is lent; an unsigned copy at the same
// path, a build of another publisher and a build signed as another program
// read not_permitted with the detail "borrower signature".
func TestASignedBorrowerIsLentAndAnUnsignedCopyIsRefused(t *testing.T) {
	dir := t.TempDir()
	weights := writeModel(t, dir, "weights", 4096)
	model := digestOf([]byte("test manifest"))
	program := filepath.Join(dir, "modelhostd.exe")
	other := publishedAs("modelhostd.exe")
	other.Organization, other.CommonName = "Other Publisher Inc", "Other Publisher Inc"
	builds := map[string][]byte{}
	codes := map[string]identity.Code{}
	for tag, code := range map[string]*identity.Code{
		"signed": ptr(publishedAs("modelhostd.exe")), "unsigned": nil, "other publisher": &other, "other program": ptr(publishedAs("pytorchd.exe")),
	} {
		builds[tag] = selfBuild(t, tag)
		if code != nil {
			codes[buildHash(builds[tag])] = *code
		}
	}
	signedBuilds(t, codes)

	authorize, err := EngineProviders(program)
	if err != nil {
		t.Fatal(err)
	}
	rights := liveBorrowRights(t, program, model)
	authorize = RequireBorrowRights(authorize, rights.client)
	var log logLines
	l := New(Options{Resolver: staticModels{model: {weights}}, Authorize: authorize, Logf: log.logf})
	defer l.Close()
	endpoint := serve(t, l)
	for _, tc := range []struct{ tag, outcome, detail string }{
		{"signed", "lent", ""},
		{"unsigned", "not_permitted", borrowerSignatureDetail},
		{"other publisher", "not_permitted", borrowerSignatureDetail},
		{"other program", "not_permitted", borrowerSignatureDetail},
		{"signed", "lent", ""},
	} {
		installBuild(t, program, builds[tc.tag])
		c := startBorrowerAt(t, program, endpoint, model)
		if c.report.Err != "" || c.report.Outcome != tc.outcome || (tc.detail != "" && c.report.Detail != tc.detail) {
			t.Fatalf("the %s borrower: %+v, want %s %q", tc.tag, c.report, tc.outcome, tc.detail)
		}
		if tc.outcome != "lent" && c.report.Loan != nil {
			t.Fatalf("the %s borrower received a loan", tc.tag)
		}
		c.exit(t)
	}
	if n := log.count("KIT-MR12 path rule"); n != 0 {
		t.Fatalf("a signed lender used the path rule: %q", log.lines)
	}
	if got := rights.calls.Load(); got != 4 {
		t.Fatalf("Rights received %d decisions, want initial and final for each signed Borrow", got)
	}
}

// A borrower renamed away and replaced while it runs is refused at the
// image binding, even when the file now at its path is a signed build:
// the verified file is the running image. The decision runs as the Host
// calls it, with the program the transport bound before the swap.
func TestABorrowerReplacedWhileItRunsIsRefused(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "modelhostd.exe")
	signed, again, unsigned := selfBuild(t, "signed"), selfBuild(t, "signed again"), selfBuild(t, "unsigned")
	signedBuilds(t, map[string]identity.Code{
		buildHash(signed): publishedAs("modelhostd.exe"),
		buildHash(again):  publishedAs("modelhostd.exe"),
	})
	authorize, err := EngineProviders(program)
	if err != nil {
		t.Fatal(err)
	}
	borrow := func(b *borrower) (error, bool) {
		ctx, image := withBorrowerImage(context.Background(), b, t.Logf)
		err := authorize(ctx, identity.CanonicalProgramPath(program), storage.BorrowAction, ResourceModel(digestOf([]byte("m"))))
		return err, image.refused.Load()
	}

	for i, running := range []struct {
		data   []byte
		signed bool
	}{{signed, true}, {unsigned, false}} {
		installBuild(t, program, running.data)
		b := startIdle(t, program)
		if err, refused := borrow(b); (err == nil) != running.signed || refused == running.signed {
			t.Fatalf("the running borrower (signed %v) before the swap: %v", running.signed, err)
		}
		if err := os.Rename(program, fmt.Sprintf("%s.%d.old", program, i)); err != nil {
			t.Fatal(err)
		}
		installBuild(t, program, again)
		if err, refused := borrow(b); err == nil || !refused {
			t.Fatalf("a borrower renamed away and replaced by a signed build was admitted: %v", err)
		}
		if err := os.Remove(program); err != nil {
			t.Fatal(err)
		}
	}
}

func ptr[T any](v T) *T { return &v }
