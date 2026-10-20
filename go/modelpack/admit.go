package modelpack

import (
	"context"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	files "github.com/openabstractions/abstraction-storage/go/modelfiles"
	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

type Admission = packs.Admission

type Admissions = packs.Admissions

type AdmitOptions = packs.AdmitOptions

type Region = packs.Region

const AdmittedDecoded = packs.AdmittedDecoded

const AdmittedPacked = packs.AdmittedPacked

const AdmittedVouched = packs.AdmittedVouched

var ErrEncoded = packs.ErrEncoded

var ErrNotAdmitted = packs.ErrNotAdmitted

var ErrNotLocal = packs.ErrNotLocal

var ErrUnrecorded = packs.ErrUnrecorded

func OpenAdmissions(dir string) (*Admissions, error) {
	return packs.OpenAdmissions(dir)
}

func Admit(ctx context.Context, adm *Admissions, records *modelfiles.SpanRecords, file string, o AdmitOptions) (Admission, error) {
	return packs.Admit(ctx, adm, (*files.SpanRecords)(records), file, o)
}

func FillAdmitted(ctx context.Context, adm *Admissions, records *modelfiles.SpanRecords, archive, digest string, o FillOptions) (*modelfiles.Section, error) {
	object, err := packs.FillAdmitted(ctx, adm, (*files.SpanRecords)(records), archive, digest, o.owned())
	return (*modelfiles.Section)(object), err
}

func AdmittedRegion(adm *Admissions, records *modelfiles.SpanRecords, archive, digest string) (Region, error) {
	return packs.AdmittedRegion(adm, (*files.SpanRecords)(records), archive, digest)
}
