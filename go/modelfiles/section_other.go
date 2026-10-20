//go:build !windows

package modelfiles

import (
	"context"

	models "github.com/openabstractions/abstraction-storage/go/modelfiles"
)

func (r *SpanRecords) Fill(ctx context.Context, source Extent, digest string, release func()) (*Section, error) {
	return wrapSection((*models.SpanRecords)(r).Fill(ctx, source, digest, release))
}

func (r *SpanRecords) FillDecoded(ctx context.Context, source Extent, digest string, decode Decoder, release func()) (*Section, error) {
	return wrapSection((*models.SpanRecords)(r).FillDecoded(ctx, source, digest, decode, release))
}

func (r *SpanRecords) FillAdmitted(ctx context.Context, source Extent, digest string, spans []string, decode Decoder, release func()) (*Section, error) {
	return wrapSection((*models.SpanRecords)(r).FillAdmitted(ctx, source, digest, spans, decode, release))
}
