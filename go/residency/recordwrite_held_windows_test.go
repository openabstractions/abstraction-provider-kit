//go:build windows

package residency

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
)

// spanRecordOf is a one-span record of body.
func spanRecordOf(body string) storagefiles.SpanRecord {
	sum := sha256.Sum256([]byte(body))
	return storagefiles.SpanRecord{Digest: "sha256:" + hex.EncodeToString(sum[:]), Length: int64(len(body)), Spans: []string{hex.EncodeToString(sum[:])}}
}

// While one model's span record file is held by another program and its
// write waits behind, another model's record is written at once.
func TestAHeldRecordLeavesOtherRecordsFree(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spans")
	records, err := storagefiles.OpenSpanRecords(dir)
	if err != nil {
		t.Fatal(err)
	}
	held, free := spanRecordOf("held model"), spanRecordOf("other model")
	if err := records.Put(t.Context(), held); err != nil {
		t.Fatal(err)
	}
	// os.Open shares reads and writes, never delete: the record cannot be
	// replaced while it stays open.
	holder, err := os.Open(filepath.Join(dir, strings.TrimPrefix(held.Digest, "sha256:")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	l := New(Options{Logf: t.Logf})
	defer l.Close()
	l.writeRecord(records, held)
	// Each write of the other record finds the store free while the held
	// one waits between its attempts.
	for range 200 {
		l.writeRecord(records, free)
		if _, ok := records.Lookup(free.Digest); !ok {
			t.Fatal("the other model's record was not written while the first one's file was held")
		}
	}
	holder.Close()
}
