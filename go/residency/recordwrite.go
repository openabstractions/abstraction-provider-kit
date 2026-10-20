package residency

import (
	"context"
	"errors"
	"sync"
	"time"

	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
)

// recordWrites retries the span records a proof could not write at once,
// one goroutine per record, each ended by a newer write of the same record
// or by the lender's end.
type recordWrites struct {
	mu      sync.Mutex
	retries map[string]*recordRetry
}

type recordRetry struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// writeRecord writes rec with one attempt, so the proof and the loans that
// wait for it never wait for a record file another program holds. A refused
// attempt is retried behind, outside the proof and every lock, until the
// write succeeds or the lender ends. A newer write of the same record ends
// the older retry first. Each retry is one attempt, and the store is free for
// other records between attempts.
func (l *Lender) writeRecord(records *storagefiles.SpanRecords, rec storagefiles.SpanRecord) {
	l.records.mu.Lock()
	if old := l.records.retries[rec.Digest]; old != nil {
		delete(l.records.retries, rec.Digest)
		old.cancel()
		l.records.mu.Unlock()
		<-old.done
		l.records.mu.Lock()
	}
	l.records.mu.Unlock()
	err := records.Put(context.WithoutCancel(l.ctx), rec)
	if err == nil || l.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(l.ctx)
	r := &recordRetry{cancel: cancel, done: make(chan struct{})}
	l.records.mu.Lock()
	if l.records.retries == nil {
		l.records.retries = map[string]*recordRetry{}
	}
	if newer := l.records.retries[rec.Digest]; newer != nil {
		// A newer write started its own retry meanwhile; it wins.
		l.records.mu.Unlock()
		cancel()
		return
	}
	l.records.retries[rec.Digest] = r
	l.behind.Add(1)
	l.records.mu.Unlock()
	l.logf("residency: the span record of %s waits for its file, which another program holds: %v", rec.Digest, err)
	go func() {
		defer l.behind.Done()
		defer close(r.done)
		defer cancel()
		err := retryRecord(ctx, records, rec)
		l.records.mu.Lock()
		if l.records.retries[rec.Digest] == r {
			delete(l.records.retries, rec.Digest)
		}
		l.records.mu.Unlock()
		if err != nil && ctx.Err() == nil {
			l.logf("residency: the span record of %s was not written: %v", rec.Digest, err)
		}
	}()
}

// The wait between retries of a held record doubles from recordFirstWait up
// to recordLastWait.
const (
	recordFirstWait = 5 * time.Millisecond
	recordLastWait  = 250 * time.Millisecond
)

// retryRecord writes rec with one attempt at a time until one succeeds or
// ctx ends. It holds no lock of the store while it waits.
func retryRecord(ctx context.Context, records *storagefiles.SpanRecords, rec storagefiles.SpanRecord) error {
	wait := recordFirstWait
	for {
		err := records.Put(context.WithoutCancel(ctx), rec)
		if err == nil {
			return nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(err, ctx.Err())
		case <-timer.C:
		}
		wait = min(2*wait, recordLastWait)
	}
}
