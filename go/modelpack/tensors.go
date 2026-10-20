package modelpack

import (
	"io"

	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

var ErrNotWeightFile = packs.ErrNotWeightFile

func ReadTensors(r io.ReaderAt, size int64) (string, []Tensor, error) {
	return packs.ReadTensors(r, size)
}
