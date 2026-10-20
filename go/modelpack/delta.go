package modelpack

import (
	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

type BaseRef = packs.BaseRef

type DeltaBase = packs.DeltaBase

type ProvenBase = packs.ProvenBase

const TransformIntDiffV1 = packs.TransformIntDiffV1

var ErrBase = packs.ErrBase

func ProveBase(b []byte) ProvenBase {
	return packs.ProveBase(b)
}

func DecodeDelta(dst, p, b []byte) error {
	return packs.DecodeDelta(dst, p, b)
}
