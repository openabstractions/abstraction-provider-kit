package modelpack

import (
	"context"

	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

type ModelRemoval = packs.ModelRemoval

var ErrChanged = packs.ErrChanged

var ErrHeldOpen = packs.ErrHeldOpen

var ErrReadByPath = packs.ErrReadByPath

var ErrStopped = packs.ErrStopped

func (c *Catalogue) Entries() ([]CatalogueEntry, error) {
	return (*packs.Catalogue)(c).Entries()
}

func (c *Catalogue) Remove(ctx context.Context, object string, matches func(CatalogueEntry) bool, ready func() error) (ModelRemoval, error) {
	return (*packs.Catalogue)(c).Remove(ctx, object, matches, ready)
}
