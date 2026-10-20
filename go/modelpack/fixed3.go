package modelpack

import (
	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

func EncodeExpFixed3(dst, src []byte, dtype string) ([]byte, error) {
	return packs.EncodeExpFixed3(dst, src, dtype)
}

func DecodeExpFixed3(dst, p []byte) error {
	return packs.DecodeExpFixed3(dst, p)
}
