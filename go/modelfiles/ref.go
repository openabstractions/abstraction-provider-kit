package modelfiles

import (
	"context"

	storage "github.com/openabstractions/abstraction-storage/go"
	models "github.com/openabstractions/abstraction-storage/go/modelfiles"
)

func Located(store storage.Store, ref storage.Ref) (Extent, error) {
	return models.Located(store, ref)
}

func FillRef(ctx context.Context, records *SpanRecords, store storage.Store, ref storage.Ref, release func()) (*Section, error) {
	return wrapSection(models.FillRef(ctx, (*models.SpanRecords)(records), store, ref, release))
}
