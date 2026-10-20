// Package modelfiles preserves the Provider Kit's Go entry points for the
// Storage-owned model file and section implementation.
package modelfiles

import (
	"context"
	"errors"
	"runtime"

	"github.com/openabstractions/abstraction-provider-kit/go/modelbytes"
	models "github.com/openabstractions/abstraction-storage/go/modelfiles"
)

const ChunkSize = models.ChunkSize

type Extent = models.Extent
type Decoder = models.Decoder
type RegionReader = models.RegionReader

var (
	ErrSource    = models.ErrSource
	ErrDigest    = models.ErrDigest
	ErrReleased  = models.ErrReleased
	ErrRecord    = models.ErrRecord
	ErrDamaged   = models.ErrDamaged
	ErrRequested = models.ErrRequested
)

func CheckDigest(digest string) error                 { return models.CheckDigest(digest) }
func OpenRegion(source Extent) (*RegionReader, error) { return models.OpenRegion(source) }

func Fill(ctx context.Context, source Extent, digest string, release func()) (*Section, error) {
	return wrapSection(models.Fill(ctx, source, digest, release))
}

// Section keeps the legacy Loan return type while delegating handle custody
// and lifetime to Storage.
type Section models.Section

func wrapSection(section *models.Section, err error) (*Section, error) {
	return (*Section)(section), err
}

func (s *Section) owned() *models.Section { return (*models.Section)(s) }

func (s *Section) Length() int64                   { return s.owned().Length() }
func (s *Section) Digest() string                  { return s.owned().Digest() }
func (s *Section) ChunkDigests() []string          { return s.owned().ChunkDigests() }
func (s *Section) Extent() Extent                  { return s.owned().Extent() }
func (s *Section) RecordErr() error                { return s.owned().RecordErr() }
func (s *Section) Handle() uintptr                 { return s.owned().Handle() }
func (s *Section) Freed() bool                     { return s.owned().Freed() }
func (s *Section) Close() error                    { return s.owned().Close() }
func (s *Section) Prove(ctx context.Context) error { return s.owned().Prove(ctx) }
func (s *Section) Hold() (func(), error)           { return s.owned().Hold() }
func (s *Section) Proven() bool                    { return s.owned().Proven() }
func (s *Section) Damaged() bool                   { return s.owned().Damaged() }

func (s *Section) Lend() (*Loan, error) { return s.wrapLoan(s.owned().Lend()) }

func (s *Section) LendTo(duplicate func(uintptr, uint32) (uintptr, error)) (*Loan, error) {
	return s.wrapLoan(s.owned().LendTo(duplicate))
}

func (s *Section) wrapLoan(loan *models.Loan, err error) (*Loan, error) {
	if loan == nil {
		return nil, err
	}
	return &Loan{loan: loan, section: s.owned()}, err
}

// Loan delegates the lease to Storage and keeps engine URI formatting in the
// Provider Kit.
type Loan struct {
	loan    *models.Loan
	section *models.Section
}

func (l *Loan) owned() *models.Loan {
	if l == nil {
		return nil
	}
	if l.loan == nil {
		return &models.Loan{}
	}
	return l.loan
}

func (l *Loan) Handle() uintptr                { return l.owned().Handle() }
func (l *Loan) Started()                       { l.owned().Started() }
func (l *Loan) End()                           { l.owned().End() }
func (l *Loan) EndWhen(exited <-chan struct{}) { l.owned().EndWhen(exited) }

func (l *Loan) URI(lease uintptr) (modelbytes.URI, error) {
	if runtime.GOOS != "windows" {
		return modelbytes.URI{}, errors.ErrUnsupported
	}
	digest, err := modelbytes.DigestHex(l.section.Digest())
	if err != nil {
		return modelbytes.URI{}, err
	}
	return modelbytes.URI{Handle: uint64(l.Handle()), Length: uint64(l.section.Length()), SHA256: digest,
		Lease: uint64(lease), Memory: true}, nil
}
