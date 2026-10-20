package modelpack

import (
	"context"
	"io"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	files "github.com/openabstractions/abstraction-storage/go/modelfiles"
	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

type ArchiveFile = packs.ArchiveFile

type ArchiveSource = packs.ArchiveSource

type ArchiveTensor = packs.ArchiveTensor

type ModelArchive = packs.ModelArchive

type FillOptions struct {
	Workers int
	Release func()
	// Device, when not nil, decodes the archive's exp-fixed3-v1 units of at
	// most ChunkBytes in batches while the CPU decodes every other unit
	// (INF-MP10). Give only a device that passed CheckFixedDevice.
	Device FixedDevice
	// Choice, when not nil, decides by its policy whether its device or
	// the CPU decodes this fill, and logs the decision (INF-MP14). It
	// takes the place of Device.
	Choice *DeviceChoice
	// Report, when not nil, receives how the fill decoded its
	// exp-fixed3-v1 units.
	Report *FillReport
	// Base, for an object holding delta units (INF-MP12), is the proven
	// section of its base: a section exists only once its bytes were proved
	// against its digest (INF-MS2, INF-MS8). The fill reads it through a
	// loan of its own, and a section is freed at its last loan's end
	// (INF-MS5): a base no engine holds is freed when the fill ends. A
	// caller that uses the base after the fill, or fills further deltas
	// from it, keeps a loan of its own on it until it is done.
	Base *modelfiles.Section
	// Length, when above zero, is the object's length the caller counted
	// the section's memory at: FillAdmitted refuses an index of another
	// length (ErrNotAdmitted) before a section exists.
	Length int64
}

func (o FillOptions) owned() packs.FillOptions {
	return packs.FillOptions{Workers: o.Workers, Release: o.Release, Device: o.Device, Choice: o.Choice,
		Report: o.Report, Base: (*files.Section)(o.Base), Length: o.Length}
}

func WriteZip(w io.Writer, sources []ArchiveSource, rates Rates, records *modelfiles.SpanRecords) (ModelArchive, error) {
	return packs.WriteZip(w, sources, rates, (*files.SpanRecords)(records))
}

func ReadZip(file string) (ModelArchive, error) {
	return packs.ReadZip(file)
}

func FillZip(ctx context.Context, records *modelfiles.SpanRecords, file, digest string, workers int, release func()) (*modelfiles.Section, error) {
	object, err := packs.FillZip(ctx, (*files.SpanRecords)(records), file, digest, workers, release)
	return (*modelfiles.Section)(object), err
}

func FillZipWith(ctx context.Context, records *modelfiles.SpanRecords, file, digest string, o FillOptions) (*modelfiles.Section, error) {
	object, err := packs.FillZipWith(ctx, (*files.SpanRecords)(records), file, digest, o.owned())
	return (*modelfiles.Section)(object), err
}

func RestoreFile(ctx context.Context, w io.Writer, a ArchiveFile, workers int) error {
	return packs.RestoreFile(ctx, w, a, workers)
}

func RestoreFileWithBase(ctx context.Context, w io.Writer, a ArchiveFile, base ProvenBase, workers int) error {
	return packs.RestoreFileWithBase(ctx, w, a, base, workers)
}
