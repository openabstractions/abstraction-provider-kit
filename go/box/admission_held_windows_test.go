//go:build windows

package box

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/recordfile"
)

// A box's start reading the admission record does not delay the runtime's
// next Publish, and the start's held read keeps the previous record.
func TestAdmissionPublishPassesAHeldRead(t *testing.T) {
	root := filepath.Join(t.TempDir(), "boxes")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	h, err := HoldAdmission(root)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	defer h.Close()
	if err := h.Publish([]string{"S-1-15-2-1"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	before, err := readAdmission(root)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := recordfile.Open(admissionRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := h.Publish([]string{"S-1-15-2-2"}, nil, nil); err != nil {
		t.Fatalf("publish while a start reads the record: %v", err)
	}
	var got admissionFile
	raw, err := readAdmission(root)
	if err != nil || json.Unmarshal(raw, &got) != nil || len(got.Containers) != 1 || got.Containers[0] != "S-1-15-2-2" {
		t.Fatalf("published record %s, %v", raw, err)
	}
	if old, err := io.ReadAll(reader); err != nil || string(old) != string(before) {
		t.Fatalf("held read %q, %v; want the previous record %q", old, err, before)
	}
}
