//go:build windows

package residency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
)

// driftReader answers the object's bytes, except byte at: the first read
// that covers it answers it changed when firstWrong, and every later read
// does otherwise. A fill that reads a byte twice sees two values of it.
type driftReader struct {
	data       []byte
	at         int64
	firstWrong bool
	reads      atomic.Int32
}

func (r *driftReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := bytes.NewReader(r.data).ReadAt(p, off)
	if off <= r.at && r.at < off+int64(n) {
		if first := r.reads.Add(1) == 1; first == r.firstWrong {
			p[r.at-off] ^= 0xff
		}
	}
	return n, err
}

// A device fill reads each byte it uploads once, uploads it and hashes the
// same bytes; a trusted (recorded) object's load reads no byte outside its
// device parts' spans, and an unrecorded object is proven behind the load.
// A byte that reads wrong the first time lets the fill go on, and the
// whole object hashed from disk finds the file good and the copy in memory
// damaged (errHoldingDiffers), with no record written. A byte that reads
// wrong only on a later read changes nothing a recorded fill uploads;
// behind an unrecorded fill the proof's re-read finds the object damaged.
func TestADeviceFillRefusesBytesThatReadDifferentlyFromTheirProof(t *testing.T) {
	const mib = 1 << 20
	length := int64(150 * mib)
	data := make([]byte, length)
	for i := range data {
		data[i] = byte(i*7 + i/4099)
	}
	sum := sha256.Sum256(data)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	var spans []string
	for lo := int64(0); lo < length; lo += modelfiles.ChunkSize {
		s := sha256.Sum256(data[lo:min(lo+modelfiles.ChunkSize, length)])
		spans = append(spans, hex.EncodeToString(s[:]))
	}
	// One device part from 10 MiB to 140 MiB: its first and last spans and
	// chunks hold bytes outside it; 148 MiB lies outside every lane of a
	// recorded fill.
	part := DevicePart{Offset: 10 * mib, Length: 130 * mib}
	type result struct {
		d            *deviceForm
		records      *storagefiles.SpanRecords
		fill         error
		behind       error
		provenBehind bool
	}
	var fillBound func(t *testing.T, src *driftReader, recorded bool, bound string) result
	// binding is a journaled file's, as on NTFS; weak one without a
	// change journal's, as on exFAT.
	const binding = "windows:0123:0abc:157286400:1:usn:42:77"
	const weak = "windows:0123:0abc:157286400:1"
	fill := func(t *testing.T, src *driftReader, recorded bool) result {
		return fillBound(t, src, recorded, binding)
	}
	fillBound = func(t *testing.T, src *driftReader, recorded bool, bound string) result {
		records, err := storagefiles.OpenSpanRecords(filepath.Join(t.TempDir(), "spans"))
		if err != nil {
			t.Fatal(err)
		}
		if recorded {
			if err := records.Put(t.Context(), storagefiles.SpanRecord{Digest: digest, Length: length, Spans: spans, Bindings: []string{binding, weak}}); err != nil {
				t.Fatal(err)
			}
		}
		dev := &fakeDevice{max: length}
		t.Cleanup(func() { dev.Close() })
		a, err := dev.Allocate(part.Length)
		if err != nil {
			t.Fatal(err)
		}
		d := &deviceForm{part: Part{Role: "weights", Digest: digest, Length: length}, dev: dev,
			allocs: []*deviceAlloc{{DevicePart: part, alloc: a}}, binding: bound}
		r := result{d: d, records: records}
		var behind func(context.Context) error
		_, behind, r.fill = fillAllocations(context.Background(), d, src, records)
		if r.fill == nil && behind != nil {
			r.behind, r.provenBehind = behind(context.Background()), true
		}
		// A first read that differs from the record sends the whole object
		// to a pass behind the load; a recorded fill has no other.
		if recorded && bound == binding && behind != nil && !src.firstWrong {
			t.Fatal("a recorded fill has a proof behind it")
		}
		return r
	}
	partSum := sha256.Sum256(data[part.Offset : part.Offset+part.Length])
	uploaded := func(t *testing.T, r result) {
		t.Helper()
		if !bytes.Equal(r.d.allocs[0].alloc.(*fakeAllocation).bytes, data[part.Offset:part.Offset+part.Length]) {
			t.Fatal("the device part holds other bytes than the file's")
		}
		if r.d.allocs[0].digest != "sha256:"+hex.EncodeToString(partSum[:]) {
			t.Fatalf("the part's digest %s is not its bytes'", r.d.allocs[0].digest)
		}
	}
	t.Run("unchanged first fill", func(t *testing.T) {
		r := fill(t, &driftReader{data: data, at: -1}, false)
		if r.fill != nil || r.behind != nil {
			t.Fatalf("fill %v, proof behind it %v", r.fill, r.behind)
		}
		uploaded(t, r)
		if _, ok := r.records.Lookup(digest); !ok {
			t.Fatal("the proof behind the fill wrote no span record")
		}
	})
	for _, at := range []int64{12 * mib, 64*mib + 5, 139 * mib} {
		t.Run(fmt.Sprintf("at=%d", at), func(t *testing.T) {
			if r := fill(t, &driftReader{data: data, at: at}, true); r.fill != nil {
				t.Fatalf("a recorded fill whose later reads differ: %v", r.fill)
			} else {
				uploaded(t, r)
			}
			if r := fill(t, &driftReader{data: data, at: at, firstWrong: true}, true); r.fill != nil || !errors.Is(r.behind, errHoldingDiffers) {
				t.Fatalf("a recorded fill whose first read differs: fill %v, proof behind it %v, want errHoldingDiffers", r.fill, r.behind)
			}
			for _, firstWrong := range []bool{false, true} {
				r := fill(t, &driftReader{data: data, at: at, firstWrong: firstWrong}, false)
				want := modelfiles.ErrDigest
				if firstWrong {
					want = errHoldingDiffers
				}
				if r.fill != nil || !errors.Is(r.behind, want) {
					t.Fatalf("first read wrong %v: fill %v, proof behind it %v, want %v", firstWrong, r.fill, r.behind, want)
				}
				if _, ok := r.records.Lookup(digest); ok {
					t.Fatal("a refused proof wrote a record")
				}
			}
		})
	}
	t.Run("a file changed since its record", func(t *testing.T) {
		// Its binding differs, so the record proves nothing: the load goes
		// on and the proof behind it runs again.
		r := fillBound(t, &driftReader{data: data, at: -1}, true, "windows:0123:0abc:157286400:1:usn:43:77")
		if r.fill != nil || r.behind != nil {
			t.Fatalf("fill %v, proof behind it %v", r.fill, r.behind)
		}
		if !r.provenBehind {
			t.Fatal("a file whose binding changed was trusted by its old record")
		}
		if rec, _ := r.records.Lookup(digest); !rec.Holds("windows:0123:0abc:157286400:1:usn:43:77") || rec.Holds(binding) {
			t.Fatalf("the proof behind left bindings %q, want the file's new one alone", rec.Bindings)
		}
	})
	t.Run("a record of a file without a change journal", func(t *testing.T) {
		// The load goes on at once and the proof behind it reads the spans
		// the fill did not: a byte the fill read is not read again. One
		// outside the device parts that reads wrong once sends the proof to
		// the whole object, which reads right and proves the file.
		src := &driftReader{data: data, at: 64*mib + 5}
		r := fillBound(t, src, true, weak)
		if r.fill != nil || r.behind != nil || !r.provenBehind || src.reads.Load() != 1 {
			t.Fatalf("fill %v, proof behind it %v (ran %v), the fill's byte read %d times", r.fill, r.behind, r.provenBehind, src.reads.Load())
		}
		uploaded(t, r)
		if r := fillBound(t, &driftReader{data: data, at: 148 * mib, firstWrong: true}, true, weak); r.fill != nil || r.behind != nil {
			t.Fatalf("fill %v, proof behind it %v, want the whole object proven", r.fill, r.behind)
		}
	})
	t.Run("outside the device parts", func(t *testing.T) {
		src := &driftReader{data: data, at: 148 * mib, firstWrong: true}
		if r := fill(t, src, true); r.fill != nil || src.reads.Load() != 0 {
			t.Fatalf("a recorded fill read %d times the byte no part holds: %v", src.reads.Load(), r.fill)
		}
	})
}

// A fill's read buffers are held in the memory resource: as many streams as
// the resource gives memory for, halving while it refuses, and one stream
// without a lease when it refuses even that.
func TestAFillHoldsMemoryForItsReadBuffers(t *testing.T) {
	for _, tc := range []struct {
		limit int64
		want  int
	}{{limit: 12 * fillPiece, want: 12}, {limit: 7 * fillPiece, want: 6}, {limit: 2 * fillPiece, want: 1}, {limit: 0, want: 1}} {
		var asked []int64
		released := 0
		l := New(Options{Memory: "memory", Logf: t.Logf, Hold: func(_ context.Context, resource string, n int64, _ string) (HoldingLease, error) {
			asked = append(asked, n)
			if resource != "memory" || n > tc.limit {
				return HoldingLease{}, errors.New("no memory")
			}
			return HoldingLease{Lease: "buffers", Release: func() { released++ }}, nil
		}})
		streams, _, release := l.fillBuffers(context.Background(), "model", 12, fillPiece)
		release()
		l.Close()
		if streams != tc.want {
			t.Fatalf("memory for %d buffers: %d streams (asked %v), want %d", tc.limit/fillPiece, streams, asked, tc.want)
		}
		if leased := tc.limit >= fillPiece; leased != (released == 1) {
			t.Fatalf("memory for %d buffers: %d releases", tc.limit/fillPiece, released)
		}
	}
}
