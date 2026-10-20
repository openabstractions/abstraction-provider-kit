package modelpack

import (
	"context"
	"os"

	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

var ErrNoPackage = packs.ErrNoPackage

func (l *Loader) RestorePlain(ctx context.Context, object, path string, size int64, reader string) (*os.File, error) {
	return (*packs.Loader)(l).RestorePlain(ctx, object, path, size, reader)
}

func (c *Catalogue) RecordPathReadOf(path string) ([]string, error) {
	return (*packs.Catalogue)(c).RecordPathReadOf(path)
}

func (c *Catalogue) RecordName(path string) ([]string, error) {
	return (*packs.Catalogue)(c).RecordName(path)
}

func (l *Loader) ReadsByPathAt(path, engine string) {
	(*packs.Loader)(l).ReadsByPathAt(path, engine)
}
