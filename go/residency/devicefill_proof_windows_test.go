//go:build windows

package residency

import (
	"context"
	"errors"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
)

// A first device fill lends before its proof ends: its loan reads Proven
// false. When the proof behind the load finds bytes that are not the
// published digest, the lender tells the resolver's owner (Disproved) and
// asks the running borrowers to yield, so no engine keeps serving them and
// the next borrow does not lend the same bytes as if nothing happened. The
// file marked damaged in OA's catalogue, as residencyd's Disproved marks
// it, the next borrow is refused, naming the damage, and fills nothing.
func TestAProofBehindTheLoadThatFailsStopsItsBorrowers(t *testing.T) {
	m := newDeviceModel(t)
	m.weights.Digest = digestOf([]byte("a digest the file does not hold"))
	records, err := storagefiles.OpenSpanRecords(filepath.Join(t.TempDir(), "spans"))
	if err != nil {
		t.Fatal(err)
	}
	store := t.TempDir()
	if _, err := modelpack.OpenCatalogue(modelpack.CatalogueOptions{Context: t.Context(), Dir: filepath.Join(store, "catalogue"), KeepPlain: true, Logf: t.Logf}); err != nil {
		t.Fatal(err)
	}
	packages, err := modelpack.OpenLoader(store, modelpack.LoaderOptions{Context: t.Context(), Name: "residency", Profile: "residency", Missing: errors.New("no kit"), Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	disproved := make(chan Part, 1)
	r := newDeviceRigWith(t, m, func(o *Options) {
		o.Records = records
		o.Packages = packages
		o.Disproved = func(_ string, p Part) {
			if err := packages.Catalogue().MarkPlainDamaged(p.Extent.Path, p.Digest, p.Length); err != nil {
				t.Errorf("marking the file damaged: %v", err)
			}
			disproved <- p
		}
	})
	proved := make(chan error, 1)
	r.l.proved = func(_ string, err error) { proved <- err }
	got := r.borrow(t, "engine-lease")
	if got.Proven {
		t.Error("a loan lent before its proof ended reads Proven true")
	}
	if err := <-proved; !errors.Is(err, modelfiles.ErrDigest) {
		t.Fatalf("the proof behind the load answered %v, want ErrDigest", err)
	}
	select {
	case p := <-disproved:
		if p.Role != m.weights.Role {
			t.Errorf("Disproved named %q", p.Role)
		}
	default:
		t.Error("a failed proof behind the load did not reach Disproved")
	}
	if !slices.ContainsFunc(r.groups.seen(), func(c string) bool { return strings.HasPrefix(c, "yield ") }) {
		t.Errorf("the running borrowers were not asked to yield: %v", r.groups.seen())
	}
	want := "the model's file is damaged on disk; nothing is lent from it until it is fetched again"
	again := r.l.Borrow(context.Background(), r.caller, r.m.model, "llama-server chat", deviceAccepts, vkNT, "engine-lease")
	if again.Outcome != loan.BorrowOutcomeUnavailable || again.Detail != want {
		t.Fatalf("the borrow after the file was marked damaged = %+v, want unavailable: %q", again, want)
	}
}

// A file a proof found damaged is marked as a file: a holding of the same
// file under another model id gives up too, and its next borrow is refused
// naming the damage, though no catalogue holds the mark.
func TestADamagedFileLendsUnderNoModelID(t *testing.T) {
	m := newDeviceModel(t)
	m.weights.Digest = digestOf([]byte("a digest the file does not hold"))
	const mib = 1 << 20
	other := Part{Role: "weights", Digest: fileDigest(t, m.weights.Extent.Path, 0, mib), Length: mib,
		Extent: modelfiles.Extent{Path: m.weights.Extent.Path, Packed: mib, Length: mib}}
	otherModel := digestOf([]byte("another manifest of the same file"))
	r := newDeviceRigWith(t, m, func(o *Options) {
		o.Resolver = staticModels{m.model: {m.weights, m.projector}, otherModel: {other}}
	})
	proved := make(chan error, 1)
	r.l.proved = func(_ string, err error) { proved <- err }
	first := r.l.Borrow(context.Background(), r.caller, otherModel, "llama-server chat", []loan.Delivery{loan.DeliveryMapping}, nil, "")
	if first.Outcome != loan.BorrowOutcomeLent {
		t.Fatalf("the other model id's first borrow = %+v", first)
	}
	r.borrow(t, "engine-lease")
	if err := <-proved; !errors.Is(err, modelfiles.ErrDigest) {
		t.Fatalf("the proof behind the load answered %v, want ErrDigest", err)
	}
	want := "the model's file is damaged on disk; nothing is lent from it until it is fetched again"
	for _, model := range []string{otherModel, m.model} {
		again := r.l.Borrow(context.Background(), r.caller, model, "llama-server chat", []loan.Delivery{loan.DeliveryMapping}, nil, "")
		if again.Outcome != loan.BorrowOutcomeUnavailable || again.Detail != want {
			t.Fatalf("a borrow of %s after its file was found damaged = %+v, want unavailable: %q", model, again, want)
		}
	}
}

// TestABorrowWhileADamagedHoldingIsGivenUpGetsNothing borrows another
// model id of the same file in the gap after the proof behind the load
// found other bytes and before the holding is given up and its borrowers
// asked to yield: the file is marked damaged first, so that borrow begins
// no fill from it and is refused.
func TestABorrowWhileADamagedHoldingIsGivenUpGetsNothing(t *testing.T) {
	m := newDeviceModel(t)
	m.weights.Digest = digestOf([]byte("a digest the file does not hold"))
	const mib = 1 << 20
	other := Part{Role: "weights", Digest: fileDigest(t, m.weights.Extent.Path, 0, mib), Length: mib,
		Extent: modelfiles.Extent{Path: m.weights.Extent.Path, Packed: mib, Length: mib}}
	otherModel := digestOf([]byte("another manifest of the same file"))
	var r *deviceRig
	inGap := make(chan loan.BorrowResult, 1)
	r = newDeviceRigWith(t, m, func(o *Options) {
		o.Resolver = staticModels{m.model: {m.weights, m.projector}, otherModel: {other}}
		// Storage is told of the damage before the holding is given up.
		o.Disproved = func(string, Part) {
			inGap <- r.l.Borrow(context.Background(), r.caller, otherModel, "llama-server chat", []loan.Delivery{loan.DeliveryMapping}, nil, "")
		}
	})
	r.borrow(t, "engine-lease")
	got := <-inGap
	want := "the model's file is damaged on disk; nothing is lent from it until it is fetched again"
	if got.Outcome != loan.BorrowOutcomeUnavailable || got.Detail != want {
		t.Fatalf("a borrow of the same file while its damaged holding was given up = %+v, want unavailable: %q", got, want)
	}
}
