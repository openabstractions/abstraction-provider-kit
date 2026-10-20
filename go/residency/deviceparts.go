package residency

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
)

// ChunkBytes is the integrity chunk of a device holding: 64 MiB ranges of a
// role's object from its byte 0, the last one short (KIT-MR11; loading
// ruling A4). Digests stay per chunk whatever copy size a device uses.
const ChunkBytes = 64 << 20

// DevicePart is one allocation of a device holding, in the coordinates of
// its role's object: Length bytes from Offset, holding the Tensors whole
// tensors from index First of the file's tensor table (KIT-MR9).
type DevicePart struct {
	Offset, Length int64
	First, Tensors int
}

// PackTensors packs whole tensors in file order into device parts of at
// most max bytes each (KIT-MR9). starts are the absolute data offsets of a
// GGUF file's tensors in file order and end is the file's length: a tensor
// ends where the next begins, and the last ends at end. A tensor longer than
// max gets no device part and ends the part before it; a tensor of no bytes
// joins the part it lies in, or none. The header and metadata before the
// first tensor stay outside every part.
func PackTensors(starts []int64, end, max int64) ([]DevicePart, error) {
	if max <= 0 {
		return nil, fmt.Errorf("residency: an allocation of %d bytes holds no tensor", max)
	}
	for i, s := range starts {
		if s < 0 || s > end || (i > 0 && s < starts[i-1]) {
			return nil, fmt.Errorf("residency: tensor %d's offset %d is out of file order or past the file end %d", i, s, end)
		}
	}
	var parts []DevicePart
	open := false
	for i, s := range starts {
		next := end
		if i+1 < len(starts) {
			next = starts[i+1]
		}
		n := next - s
		switch {
		case n > max:
			open = false
		case n == 0:
			if open {
				parts[len(parts)-1].Tensors++
			}
		case open && parts[len(parts)-1].Length+n <= max:
			p := &parts[len(parts)-1]
			p.Length += n
			p.Tensors++
		default:
			parts = append(parts, DevicePart{Offset: s, Length: n, First: i, Tensors: 1})
			open = true
		}
	}
	return parts, nil
}

// ChunkHasher hashes a role's object as one pass reads it, in order from a
// chunk boundary: the sha256 of everything written (the object's proof when
// it starts at 0) and the sha256 of each ChunkBytes chunk in the role's
// coordinates. The lender owns one per fill and writes to it the bytes it
// uploads to each device part and the bytes between parts it reads from the
// file, so a chunk that spans two allocations is hashed across both.
type ChunkHasher struct {
	at     int64
	whole  hash.Hash
	chunk  hash.Hash
	inPart int64
	chunks [][sha256.Size]byte
	summed bool
}

// NewChunkHasher starts a hasher at offset start of the role's object, which
// is a multiple of ChunkBytes.
func NewChunkHasher(start int64) (*ChunkHasher, error) {
	if start < 0 || start%ChunkBytes != 0 {
		return nil, errors.New("residency: a chunk hash starts on a chunk boundary")
	}
	return &ChunkHasher{at: start, whole: sha256.New(), chunk: sha256.New()}, nil
}

// Offset is the role offset the next byte written lands at. A caller checks
// it equals a device part's Offset before that part's fill.
func (h *ChunkHasher) Offset() int64 { return h.at }

// Write hashes p as the next bytes of the role's object. It fails only
// after Sum.
func (h *ChunkHasher) Write(p []byte) (int, error) {
	if h.summed {
		return 0, errors.New("residency: the chunk hash is already summed")
	}
	n := len(p)
	h.whole.Write(p)
	for len(p) > 0 {
		take := min(int64(len(p)), ChunkBytes-h.inPart)
		h.chunk.Write(p[:take])
		h.inPart += take
		h.at += take
		p = p[take:]
		if h.inPart == ChunkBytes {
			h.closeChunk()
		}
	}
	return n, nil
}

func (h *ChunkHasher) closeChunk() {
	var d [sha256.Size]byte
	h.chunk.Sum(d[:0])
	h.chunks = append(h.chunks, d)
	h.chunk.Reset()
	h.inPart = 0
}

// Sum closes the last short chunk and answers the sha256 of everything
// written and each chunk's sha256, in order. The hasher takes no more bytes
// after it.
func (h *ChunkHasher) Sum() (whole [sha256.Size]byte, chunks [][sha256.Size]byte) {
	h.summed = true
	if h.inPart > 0 {
		h.closeChunk()
	}
	h.whole.Sum(whole[:0])
	return whole, h.chunks
}
