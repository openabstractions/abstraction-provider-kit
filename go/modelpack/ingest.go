package modelpack

import (
	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	files "github.com/openabstractions/abstraction-storage/go/modelfiles"
	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

type IngestFile = packs.IngestFile

type IngestResult = packs.IngestResult

type PackConditions = packs.PackConditions

type PackLease = packs.PackLease

type PackPolicy = packs.PackPolicy

type Packer = packs.Packer

const IngestDeferred = packs.IngestDeferred

const IngestFailed = packs.IngestFailed

const IngestPacked = packs.IngestPacked

const IngestPlain = packs.IngestPlain

var ErrResourceHeld = packs.ErrResourceHeld

type PackerOptions struct {
	Records    *modelfiles.SpanRecords
	Admissions *Admissions
	Catalogue  *Catalogue
	Dir        string
	Lease      PackLease
	Readings   PackConditions
	Policy     *PackPolicy
	Rates      Rates
	CheckSpace func(dir string, n int64) error
	Logf       func(string, ...any)
	OnResult   func(IngestFile, IngestResult)
}

func ParsePackPolicy(b []byte) (PackPolicy, error) {
	return packs.ParsePackPolicy(b)
}

func DefaultPackPolicy() PackPolicy {
	return packs.DefaultPackPolicy()
}

func SystemPackConditions() PackConditions {
	return packs.SystemPackConditions()
}

func NewPacker(o PackerOptions) (*Packer, error) {
	options := packs.PackerOptions{Records: (*files.SpanRecords)(o.Records), Dir: o.Dir,
		Lease: o.Lease, Readings: o.Readings, Policy: o.Policy, Rates: o.Rates,
		CheckSpace: o.CheckSpace, Logf: o.Logf, OnResult: o.OnResult}
	options.Admissions = o.Admissions
	options.Catalogue = (*packs.Catalogue)(o.Catalogue)
	return packs.NewPacker(options)
}
