package modelpack

import (
	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	files "github.com/openabstractions/abstraction-storage/go/modelfiles"
	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

type CatalogueEntry = packs.CatalogueEntry

type CatalogueOptions = packs.CatalogueOptions

type ProvenSection = packs.ProvenSection

type Representation = packs.Representation

const KindArchive = packs.KindArchive

const KindPlain = packs.KindPlain

type Catalogue packs.Catalogue

func OpenCatalogue(o CatalogueOptions) (*Catalogue, error) {
	object, err := packs.OpenCatalogue(o)
	return (*Catalogue)(object), err
}

func (c *Catalogue) Lookup(object string) (CatalogueEntry, bool) {
	return (*packs.Catalogue)(c).Lookup(object)
}

func (c *Catalogue) RecordPathRead(path, object string, size int64) error {
	return (*packs.Catalogue)(c).RecordPathRead(path, object, size)
}

func (c *Catalogue) Choose(adm *Admissions, object string, byPath bool) (Representation, bool) {
	return (*packs.Catalogue)(c).Choose(adm, object, byPath)
}

func (c *Catalogue) FillProven(archive string, s ProvenSection) ([]string, error) {
	return (*packs.Catalogue)(c).FillProven(archive, s)
}

func (c *Catalogue) MarkDamaged(archive, object string) error {
	return (*packs.Catalogue)(c).MarkDamaged(archive, object)
}

func (c *Catalogue) MarkPlainDamaged(path, object string, size int64) error {
	return (*packs.Catalogue)(c).MarkPlainDamaged(path, object, size)
}

func (c *Catalogue) PlainDamaged(object, path string) bool {
	return (*packs.Catalogue)(c).PlainDamaged(object, path)
}

func (c *Catalogue) Settle() ([]string, error) {
	return (*packs.Catalogue)(c).Settle()
}

type SettlementObservation = packs.SettlementObservation

func (c *Catalogue) MaySettle() bool {
	return (*packs.Catalogue)(c).MaySettle()
}

func (c *Catalogue) SettleObserved() ([]string, SettlementObservation, error) {
	return (*packs.Catalogue)(c).SettleObserved()
}

func (c *Catalogue) RecordAdmitted(adm *Admissions, records *modelfiles.SpanRecords, archive, object string) error {
	return (*packs.Catalogue)(c).RecordAdmitted(adm, (*files.SpanRecords)(records), archive, object)
}

func (c *Catalogue) Packaged(adm *Admissions) ([]string, error) {
	return (*packs.Catalogue)(c).Packaged(adm)
}
