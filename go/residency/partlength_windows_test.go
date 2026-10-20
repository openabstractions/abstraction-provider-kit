//go:build windows

package residency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
	"golang.org/x/sys/windows"
)

// mappedSize answers the size of the section behind handle h, as a
// whole-section view of it reports it: the section's length rounded up to
// whole pages.
func mappedSize(t *testing.T, h int64) int64 {
	t.Helper()
	addr, err := windows.MapViewOfFile(windows.Handle(h), windows.FILE_MAP_READ, 0, 0, 0)
	if err != nil {
		t.Fatalf("mapping a lent section whole: %v", err)
	}
	defer windows.UnmapViewOfFile(addr)
	var info windows.MemoryBasicInformation
	if err := windows.VirtualQuery(addr, &info, unsafe.Sizeof(info)); err != nil {
		t.Fatal(err)
	}
	return int64(info.RegionSize)
}

// checkLengths asserts that every part of loan reads its own length from
// what it was lent: a mapping's Offset+Length bytes end in the section's
// last allocation unit (a filled section is made in whole 64 KiB units,
// its tail zero), and a device part's Length is its allocation's size, taken in
// the order of form's allocations. An engine imports each part with that
// length and cannot check it.
func checkLengths(t *testing.T, got lend2.LendResult, form *deviceForm) {
	t.Helper()
	const unit = 64 << 10
	devices := 0
	for _, p := range got.Loan.Parts {
		switch p.Delivery {
		case lend2.DeliveryMapping:
			size, end := mappedSize(t, p.Handle), p.Offset+p.Length
			if end > size || size-end >= unit {
				t.Errorf("part %s: offset %d and length %d end at %d; its section holds %d bytes", p.Role, p.Offset, p.Length, end, size)
			}
		case lend2.DeliveryDevice:
			if form == nil || devices >= len(form.allocs) {
				t.Fatalf("part %s: a device part with no allocation of its own", p.Role)
			}
			if size := form.allocs[devices].alloc.Size(); p.Length != size {
				t.Errorf("device part %d of %s: length %d, its allocation %d bytes", devices, p.Role, p.Length, size)
			}
			devices++
		default:
			t.Errorf("part %s: delivery %s", p.Role, p.Delivery)
		}
	}
	if form != nil && devices != len(form.allocs) {
		t.Errorf("%d device parts lent, %d allocations", devices, len(form.allocs))
	}
}

// Each lent part's length equals what it was lent from, for a model of one
// part, a model of several parts with device allocations, and a model
// filled from a package.
func TestALentPartsLengthIsItsAllocations(t *testing.T) {
	t.Run("one part", func(t *testing.T) {
		m := newDeviceModel(t)
		one := digestOf([]byte("one-part manifest"))
		r := newDeviceRigWith(t, m, func(o *Options) { o.Resolver = staticModels{one: {m.projector}} })
		got := r.l.Lend(context.Background(), r.caller, "", one, "llama-server chat", []lend2.Delivery{lend2.DeliveryMapping}, nil, "engine-lease")
		if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil || len(got.Loan.Parts) != 1 {
			t.Fatalf("Lend = %+v", got)
		}
		checkLengths(t, got, nil)
	})
	t.Run("several parts with device allocations", func(t *testing.T) {
		r := newDeviceRig(t)
		got, _ := lendDevice(t, r)
		checkLengths(t, got, formOf(t, r, r.m.model))
	})
	t.Run("filled from a package", func(t *testing.T) {
		dir := t.TempDir()
		packed := writeModel(t, dir, "projector", 2<<20+11)
		data, err := os.ReadFile(packed.Extent.Path)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		if _, err := modelpack.WriteZip(&b, []modelpack.ArchiveSource{{Path: "projector.bin", Data: data}}, modelpack.Rates{}, nil); err != nil {
			t.Fatal(err)
		}
		pkg := filepath.Join(dir, "projector.oapack.zip")
		if err := os.WriteFile(pkg, b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b.Bytes())
		archive := "sha256:" + hex.EncodeToString(sum[:])
		store := filepath.Join(t.TempDir(), "models")
		folders := modelpack.Folders(store)
		records, err := storagefiles.OpenSpanRecords(folders.Spans)
		if err != nil {
			t.Fatal(err)
		}
		adm, err := modelpack.OpenAdmissions(folders.Admissions)
		if err != nil {
			t.Fatal(err)
		}
		cat, err := modelpack.OpenCatalogue(modelpack.CatalogueOptions{Context: t.Context(), Dir: folders.Catalogue, KeepPlain: true, Logf: t.Logf})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := modelpack.Admit(context.Background(), adm, records, pkg, modelpack.AdmitOptions{Object: packed.Digest, Archive: archive}); err != nil {
			t.Fatal(err)
		}
		if err := cat.RecordAdmitted(adm, records, archive, packed.Digest); err != nil {
			t.Fatal(err)
		}
		packages, err := modelpack.OpenLoader(store, modelpack.LoaderOptions{Context: t.Context(), Name: "residency", Profile: "residency", Workers: 2, Conditions: onMains{}, Logf: t.Logf})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(packages.Wait)
		model := digestOf([]byte("packaged manifest"))
		r := newDeviceRigWith(t, deviceModel{model: model}, func(o *Options) {
			o.Records = records
			o.Packages = packages
			o.Resolver = staticModels{model: {packed}}
		})
		got := r.l.Lend(context.Background(), r.caller, "", model, "llama-server chat", []lend2.Delivery{lend2.DeliveryMapping}, nil, "engine-lease")
		if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil || len(got.Loan.Parts) != 1 {
			t.Fatalf("Lend = %+v", got)
		}
		if got.Loan.Parts[0].Length != packed.Length {
			t.Fatalf("the packaged part's length %d, the object's %d", got.Loan.Parts[0].Length, packed.Length)
		}
		checkLengths(t, got, nil)
	})
}
