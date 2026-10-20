package modelpack

import (
	"context"
	"io"

	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

func Restore(ctx context.Context, w io.Writer, src io.ReaderAt, index Index, workers int) error {
	return packs.Restore(ctx, w, src, index, workers)
}

func RestoreWithBase(ctx context.Context, w io.Writer, src io.ReaderAt, index Index, base ProvenBase, workers int) error {
	return packs.RestoreWithBase(ctx, w, src, index, base, workers)
}
