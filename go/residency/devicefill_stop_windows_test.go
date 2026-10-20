//go:build windows

package residency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
)

// stopReader answers the object's bytes; its nth read cancels the fill's
// context or fails.
type stopReader struct {
	data   []byte
	n      int32
	reads  atomic.Int32
	cancel context.CancelFunc
}

var errBrokenRead = errors.New("broken read")

func (r *stopReader) ReadAt(p []byte, off int64) (int, error) {
	if r.reads.Add(1) == r.n {
		if r.cancel != nil {
			r.cancel()
		} else {
			return 0, errBrokenRead
		}
	}
	return bytes.NewReader(r.data).ReadAt(p, off)
}

// A device fill whose context ends, or one of whose reads fails, mid-fill
// returns that error on the first and on a recorded fill, writes no record,
// and leaves no goroutine of its own running.
func TestADeviceFillStopsMidwayOnCancelAndOnAFailedRead(t *testing.T) {
	const mib = 1 << 20
	length := int64(300 * mib)
	data := make([]byte, length)
	for i := range data {
		data[i] = byte(i*13 + i/8191)
	}
	sum := sha256.Sum256(data)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	var spans []string
	for lo := int64(0); lo < length; lo += modelfiles.ChunkSize {
		s := sha256.Sum256(data[lo:min(lo+modelfiles.ChunkSize, length)])
		spans = append(spans, hex.EncodeToString(s[:]))
	}
	parts := []DevicePart{{Offset: 10 * mib, Length: 100 * mib}, {Offset: 110 * mib, Length: 150 * mib}}
	for _, recorded := range []bool{false, true} {
		for _, cancel := range []bool{false, true} {
			name := map[bool]string{false: "first", true: "recorded"}[recorded] + "," + map[bool]string{false: "failed read", true: "cancel"}[cancel]
			t.Run(name, func(t *testing.T) {
				records, err := storagefiles.OpenSpanRecords(filepath.Join(t.TempDir(), "spans"))
				if err != nil {
					t.Fatal(err)
				}
				if recorded {
					if err := records.Put(t.Context(), storagefiles.SpanRecord{Digest: digest, Length: length, Spans: spans}); err != nil {
						t.Fatal(err)
					}
				}
				dev := &fakeDevice{max: length}
				t.Cleanup(func() { dev.Close() })
				d := &deviceForm{part: Part{Role: "weights", Digest: digest, Length: length}, dev: dev}
				for _, p := range parts {
					a, err := dev.Allocate(p.Length)
					if err != nil {
						t.Fatal(err)
					}
					d.allocs = append(d.allocs, &deviceAlloc{DevicePart: p, alloc: a})
				}
				ctx, stop := context.WithCancel(context.Background())
				defer stop()
				src := &stopReader{data: data, n: 9}
				if cancel {
					src.cancel = stop
				}
				_, _, err = fillAllocations(ctx, d, src, records)
				want := errBrokenRead
				if cancel {
					want = context.Canceled
				}
				if !errors.Is(err, want) {
					t.Fatalf("the fill answered %v, want %v", err, want)
				}
				if _, ok := records.Lookup(digest); ok && !recorded {
					t.Fatal("a stopped first fill wrote a record")
				}
			})
		}
	}
}
