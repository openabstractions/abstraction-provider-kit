package residency

import (
	"crypto/sha256"
	"reflect"
	"testing"
)

// Whole tensors pack in file order up to the allocation size; a tensor
// larger than one allocation gets no part and splits the run around it; the
// last tensor ends at the file end; the header stays outside every part.
func TestPackTensorsKeepsWholeTensorsInFileOrder(t *testing.T) {
	// Tensors at 100 (40 bytes), 140 (50), 190 (0), 190 (30), 220 (200),
	// 420 (60), 480 (to the end at 530).
	starts := []int64{100, 140, 190, 190, 220, 420, 480}
	got, err := PackTensors(starts, 530, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := []DevicePart{
		{Offset: 100, Length: 90, First: 0, Tensors: 3}, // 40+50 and the empty tensor
		{Offset: 190, Length: 30, First: 3, Tensors: 1}, // 90+30 > 100; then 200 > 100 has no part
		{Offset: 420, Length: 60, First: 5, Tensors: 1},
		{Offset: 480, Length: 50, First: 6, Tensors: 1}, // 60+50 > 100
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parts %+v\nwant  %+v", got, want)
	}
	for _, p := range got {
		if p.Length > 100 {
			t.Fatalf("part %+v is larger than an allocation", p)
		}
	}
}

func TestPackTensorsRefusesTablesOutOfOrder(t *testing.T) {
	for _, c := range []struct {
		starts   []int64
		end, max int64
	}{
		{[]int64{10, 5}, 20, 8},
		{[]int64{10, 30}, 20, 8},
		{[]int64{-1}, 20, 8},
		{[]int64{0}, 20, 0},
	} {
		if _, err := PackTensors(c.starts, c.end, c.max); err == nil {
			t.Fatalf("PackTensors(%v, %d, %d) packed", c.starts, c.end, c.max)
		}
	}
	if parts, err := PackTensors(nil, 100, 8); err != nil || len(parts) != 0 {
		t.Fatalf("no tensors: %v, %v", parts, err)
	}
}

// The chunk digests are per ChunkBytes of the role's object whatever sizes
// the bytes arrive in, a chunk written across two parts hashes as one, and
// the whole digest is the object's sha256.
func TestChunkHasherHashesRoleChunksAcrossWrites(t *testing.T) {
	object := make([]byte, 2*ChunkBytes+12345)
	for i := range object {
		object[i] = byte(i*7 + i>>16)
	}
	h, err := NewChunkHasher(0)
	if err != nil {
		t.Fatal(err)
	}
	// A header, a part ending inside chunk 1, a part from there to the end.
	for _, cut := range [][2]int{{0, 4096}, {4096, ChunkBytes + 999}, {ChunkBytes + 999, len(object)}} {
		for at := cut[0]; at < cut[1]; {
			n := min(cut[1]-at, 3<<20+17)
			if h.Offset() != int64(at) {
				t.Fatalf("offset %d, want %d", h.Offset(), at)
			}
			h.Write(object[at : at+n])
			at += n
		}
	}
	whole, chunks := h.Sum()
	if whole != sha256.Sum256(object) {
		t.Fatal("whole digest differs")
	}
	if len(chunks) != 3 {
		t.Fatalf("%d chunks", len(chunks))
	}
	for i := range chunks {
		end := min((i+1)*ChunkBytes, len(object))
		if chunks[i] != sha256.Sum256(object[i*ChunkBytes:end]) {
			t.Fatalf("chunk %d differs", i)
		}
	}
	if _, err := h.Write([]byte{1}); err == nil {
		t.Fatal("a write after Sum was taken")
	}
	// A re-check of chunk 1 alone starts at its boundary.
	r, err := NewChunkHasher(ChunkBytes)
	if err != nil {
		t.Fatal(err)
	}
	r.Write(object[ChunkBytes : 2*ChunkBytes])
	if _, c := r.Sum(); len(c) != 1 || c[0] != chunks[1] {
		t.Fatal("a re-check of chunk 1 differs from the fill's")
	}
	if _, err := NewChunkHasher(ChunkBytes + 1); err == nil {
		t.Fatal("a hasher started off a chunk boundary")
	}
}
