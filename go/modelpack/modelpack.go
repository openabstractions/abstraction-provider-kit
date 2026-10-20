// Package modelpack forwards the published pack operations to Storage.
package modelpack

import (
	"context"
	"io"

	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

type ChunkEntry = packs.ChunkEntry

type Encoding = packs.Encoding

type Index = packs.Index

type Rates = packs.Rates

type Tensor = packs.Tensor

const ChunkBytes = packs.ChunkBytes

const EncodingExpANSV1 = packs.EncodingExpANSV1

const EncodingExpFixed3V1 = packs.EncodingExpFixed3V1

const EncodingExpHuffmanV1 = packs.EncodingExpHuffmanV1

const EncodingStored = packs.EncodingStored

var ErrCorrupt = packs.ErrCorrupt

var ErrDType = packs.ErrDType

func Pack(w io.Writer, src []byte, tensors []Tensor, rates Rates) (Index, error) {
	return packs.Pack(w, src, tensors, rates)
}

func PackDelta(w io.Writer, src []byte, tensors []Tensor, rates Rates, base *DeltaBase) (Index, error) {
	return packs.PackDelta(w, src, tensors, rates, base)
}

func Unpack(ctx context.Context, dst []byte, src io.ReaderAt, index Index, spans []string, workers int) error {
	return packs.Unpack(ctx, dst, src, index, spans, workers)
}

func UnpackWithBase(ctx context.Context, dst []byte, src io.ReaderAt, index Index, spans []string, base ProvenBase, workers int) error {
	return packs.UnpackWithBase(ctx, dst, src, index, spans, base, workers)
}
