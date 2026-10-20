//go:build windows

package modelfiles

import (
	"context"

	models "github.com/openabstractions/abstraction-storage/go/modelfiles"
)

func (r *SpanRecords) FillAdmitted(ctx context.Context, source Extent, digest string, spans []string, decode Decoder, release func()) (*Section, error) {
	return wrapSection((*models.SpanRecords)(r).FillAdmitted(ctx, source, digest, spans, decode, release))
}
