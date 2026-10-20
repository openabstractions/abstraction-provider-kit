package modelpack

import (
	"context"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	files "github.com/openabstractions/abstraction-storage/go/modelfiles"
	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

type LoaderOptions = packs.LoaderOptions

type StoreFolders = packs.StoreFolders

var ErrNoStore = packs.ErrNoStore

type Loader packs.Loader

func Folders(root string) StoreFolders {
	return packs.Folders(root)
}

func OpenLoader(root string, o LoaderOptions) (*Loader, error) {
	object, err := packs.OpenLoader(root, o)
	return (*Loader)(object), err
}

func (l *Loader) Catalogue() *Catalogue {
	return (*Catalogue)((*packs.Loader)(l).Catalogue())
}

func (l *Loader) Package(object string) (Representation, bool) {
	return (*packs.Loader)(l).Package(object)
}

func (l *Loader) Fill(ctx context.Context, r Representation, object string, length int64, release func()) (*modelfiles.Section, FillReport, error) {
	section, report, err := (*packs.Loader)(l).Fill(ctx, r, object, length, release)
	return (*modelfiles.Section)(section), report, err
}

func (l *Loader) Region(r Representation, object string) (Region, error) {
	return (*packs.Loader)(l).Region(r, object)
}

func (l *Loader) ProveRegion(r Representation, object string, damaged func(error)) {
	(*packs.Loader)(l).ProveRegion(r, object, damaged)
}

func (l *Loader) Prove(s *modelfiles.Section, r Representation, damaged func(error)) {
	(*packs.Loader)(l).Prove((*files.Section)(s), r, damaged)
}

// ProofOutcome is how a section's proof ended (packs.ProofOutcome).
type ProofOutcome = packs.ProofOutcome

const (
	ProofProven      = packs.ProofProven
	ProofDamaged     = packs.ProofDamaged
	ProofDeferred    = packs.ProofDeferred
	ProofQueued      = packs.ProofQueued
	ProofReadFailed  = packs.ProofReadFailed
	ProofStopped     = packs.ProofStopped
	ProofCopyDamaged = packs.ProofCopyDamaged
)

func (l *Loader) ReadsByPath(object, path string, size int64, engine string) {
	(*packs.Loader)(l).ReadsByPath(object, path, size, engine)
}

func (l *Loader) Wait() {
	(*packs.Loader)(l).Wait()
}

func (l *Loader) Packaged() ([]string, error) {
	return (*packs.Loader)(l).Packaged()
}
