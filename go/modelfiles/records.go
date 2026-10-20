package modelfiles

import models "github.com/openabstractions/abstraction-storage/go/modelfiles"

type SpanRecord = models.SpanRecord

// SpanRecords forwards the published record methods to their Storage owner.
type SpanRecords models.SpanRecords

func OpenSpanRecords(dir string) (*SpanRecords, error) {
	records, err := models.OpenSpanRecords(dir)
	return (*SpanRecords)(records), err
}

func (r *SpanRecords) Lookup(digest string) (SpanRecord, bool) {
	return (*models.SpanRecords)(r).Lookup(digest)
}

func (r *SpanRecords) Put(record SpanRecord) error {
	return (*models.SpanRecords)(r).Put(record)
}
