package modelpack

import (
	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

func EncodeExpANS(dst, src []byte, dtype string, base []byte) ([]byte, error) {
	return packs.EncodeExpANS(dst, src, dtype, base)
}

func DecodeExpANS(dst, p, base []byte) error {
	return packs.DecodeExpANS(dst, p, base)
}
