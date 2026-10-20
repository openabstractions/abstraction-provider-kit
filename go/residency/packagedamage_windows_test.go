//go:build windows

package residency

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
)

// wrongPackage writes a package of p's bytes whose index and spans are
// those of p's object while one stored unit holds other bytes, as a package
// from elsewhere can, and fixes the entry's CRC-32 so the zip itself reads
// as whole. It answers the package's path and the digest of its bytes.
func wrongPackage(t *testing.T, dir string, p Part) (string, string) {
	t.Helper()
	data, err := os.ReadFile(p.Extent.Path)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if _, err := modelpack.WriteZip(&b, []modelpack.ArchiveSource{{Path: filepath.Base(p.Extent.Path), Data: data}}, modelpack.Rates{}, nil); err != nil {
		t.Fatal(err)
	}
	pack := b.Bytes()
	zr, err := zip.NewReader(bytes.NewReader(pack), int64(len(pack)))
	if err != nil {
		t.Fatal(err)
	}
	var entry *zip.File
	for _, f := range zr.File {
		if f.Method == zip.Store && int64(f.CompressedSize64) >= p.Length {
			entry = f
		}
	}
	if entry == nil {
		t.Fatal("the package holds no stored entry of the object")
	}
	at, err := entry.DataOffset()
	if err != nil {
		t.Fatal(err)
	}
	region := pack[at : at+int64(entry.CompressedSize64)]
	// The unit's bytes lie in the entry as they are: change one of them.
	i := bytes.Index(region, data[len(data)/2:len(data)/2+64])
	if i < 0 {
		t.Fatal("the object's bytes are not stored as they are")
	}
	var oldCRC, newCRC [4]byte
	binary.LittleEndian.PutUint32(oldCRC[:], crc32.ChecksumIEEE(region))
	region[i] ^= 0xff
	binary.LittleEndian.PutUint32(newCRC[:], crc32.ChecksumIEEE(region))
	if n := bytes.Count(pack, oldCRC[:]); n < 2 {
		t.Fatalf("the entry's CRC-32 appears %d times", n)
	}
	pack = bytes.ReplaceAll(pack, oldCRC[:], newCRC[:])
	path := filepath.Join(dir, "elsewhere.oapack.zip")
	if err := os.WriteFile(path, pack, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pack)
	return path, "sha256:" + hex.EncodeToString(sum[:])
}

// A package from elsewhere, vouched for by its bytes digest, whose index
// names the object while one unit decodes to other bytes: the check beside
// its first fill and the package decoded from disk find the damage, its
// loan reads no release byte, then d, and ends, and the catalogue marks the package damaged. The next
// borrow fills from the plain file, and a loan of another model's section
// stays as it was.
func TestAPackageThatDecodesWrongEndsItsLoansWithD(t *testing.T) {
	dir := t.TempDir()
	const mib = 1 << 20
	packed := writeModel(t, dir, "projector", 2*mib)
	other := writeModel(t, dir, "weights", 1*mib)
	pkg, archive := wrongPackage(t, dir, packed)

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
	a, err := modelpack.Admit(context.Background(), adm, records, pkg, modelpack.AdmitOptions{Object: packed.Digest, Archive: archive})
	if err != nil || a.How != modelpack.AdmittedVouched {
		t.Fatalf("admission %+v, %v", a, err)
	}
	if err := cat.RecordAdmitted(adm, records, archive, packed.Digest); err != nil {
		t.Fatal(err)
	}
	packages, err := modelpack.OpenLoader(store, modelpack.LoaderOptions{Context: t.Context(), Name: "residency", Profile: "residency", Workers: 2, Conditions: onMains{}, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(packages.Wait)

	model, otherModel := digestOf([]byte("packaged manifest")), digestOf([]byte("other manifest"))
	r := newDeviceRigWith(t, deviceModel{model: model}, func(o *Options) {
		o.Records = records
		o.Packages = packages
		o.Resolver = staticModels{model: {packed}, otherModel: {other}}
	})
	lend := func(m string) lend2.LendResult {
		t.Helper()
		got := r.l.Lend(context.Background(), r.caller, "", m, "llama-server chat", []lend2.Delivery{lend2.DeliveryMapping}, nil, "engine-lease")
		if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil {
			t.Fatalf("Lend %s = %+v", m, got)
		}
		return got
	}
	untouched := lend(otherModel)
	got := lend(model)
	if got.Loan.Proven || got.Ended == nil {
		t.Fatalf("the package's loan = %+v, want proven false with its ended pipe", got)
	}
	ended := r.proc.take(*got.Ended, "ended")
	t.Cleanup(func() { ended.Close() })
	if b, err := io.ReadAll(ended); err != nil || string(b) != "d" {
		t.Fatalf("the ended pipe read %q, %v; want d and end of file", b, err)
	}
	packages.Wait()

	e, _ := packages.Catalogue().Lookup(packed.Digest)
	i := slices.IndexFunc(e.Representations, func(x modelpack.Representation) bool { return x.Kind == modelpack.KindArchive })
	if i < 0 || !e.Representations[i].Damaged || e.Representations[i].FillProven {
		t.Fatalf("entry %+v; want the package marked damaged with no proven fill", e)
	}
	if _, ok := packages.Package(packed.Digest); ok {
		t.Fatal("the loader still offers the damaged package")
	}
	again := lend(model)
	if !again.Loan.Proven {
		t.Fatalf("the borrow after the damage = %+v, want a proven fill from the plain file", again)
	}
	r.l.mu.Lock()
	row := r.l.ledger[untouched.Loan.ID]
	r.l.mu.Unlock()
	if row == nil {
		t.Fatal("the loan of another model's section ended with the damaged package")
	}
}

// onMains reads the machine as on mains power with idle cores, so the proof
// behind the load runs whatever the test machine's power.
type onMains struct{}

func (onMains) OnBattery() (bool, error) { return false, nil }

func (onMains) CoresBusy(context.Context, time.Duration, time.Duration) (float64, error) {
	return 0, nil
}
