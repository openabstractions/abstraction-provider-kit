package modelpack

import (
	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

func EncodeChunk(dst, src []byte, dtype string) ([]byte, error) {
	return packs.EncodeChunk(dst, src, dtype)
}

func DecodeChunk(dst, payload []byte) error {
	return packs.DecodeChunk(dst, payload)
}
