package residency

// The reads of a proof. A proof reads its spans on the fill's parallel
// streams, one goroutine each. A stream's thread is in background mode while
// no loan waits for the proof's verdict, and at normal priority while one
// does; each stream looks again before every span.

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"

	storagepack "github.com/openabstractions/abstraction-storage/go/modelpack"
)

// errProofRead marks a proof that stopped because a read failed: it proves
// nothing either way.
var errProofRead = errors.New("residency: a read of the proof failed")

// readSpans reads the spans idx of an object of length bytes from src, in
// parallel, and calls each with every span's index, bytes and SHA-256, on
// the stream that read it. inOrder, when set, is handed every span's bytes
// in idx's order on one goroutine, as an in-order hash needs them. urgent
// reports whether a loan waits for the proof now. A read error answers
// errProofRead; ctx's end answers its error.
func readSpans(ctx context.Context, src io.ReaderAt, length int64, idx []int64, urgent func() bool,
	each func(i int64, b []byte, sum [sha256.Size]byte) error, inOrder func(b []byte)) error {
	defer debug.FreeOSMemory()
	if len(idx) == 0 {
		return nil
	}
	streams := max(1, min(runtime.GOMAXPROCS(0), len(idx)))
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// free bounds the buffers: a stream takes one before it claims a span,
	// so the span inOrder needs next is always held by a stream.
	free := make(chan []byte, 2*streams)
	for range 2 * streams {
		free <- make([]byte, spanBytes)
	}
	type read struct {
		at int
		b  []byte
	}
	done := make(chan read, 2*streams)
	var next atomic.Int64
	var wg sync.WaitGroup
	for range streams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			back := false
			leave := func() {}
			defer func() { leave() }()
			for {
				var buf []byte
				select {
				case buf = <-free:
				case <-ctx.Done():
					return
				}
				at := int(next.Add(1) - 1)
				if at >= len(idx) {
					return
				}
				if want := urgent == nil || !urgent(); want != back {
					if want {
						leave = storagepack.BackgroundThread()
					} else {
						leave()
						leave = func() {}
					}
					back = want
				}
				i := idx[at]
				lo := i * spanBytes
				b := buf[:min(spanBytes, length-lo)]
				if err := readPiece(src, b, lo); err != nil {
					cancel(fmt.Errorf("%w: reading %d bytes at %d: %v", errProofRead, len(b), lo, err))
					return
				}
				if err := each(i, b, sha256.Sum256(b)); err != nil {
					cancel(err)
					return
				}
				select {
				case done <- read{at: at, b: buf}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	go func() {
		wg.Wait()
		close(done)
	}()
	held := map[int]read{}
	want := 0
	for r := range done {
		held[r.at] = r
		for {
			h, ok := held[want]
			if !ok {
				break
			}
			delete(held, want)
			if inOrder != nil {
				lo := idx[want] * spanBytes
				inOrder(h.b[:min(spanBytes, length-lo)])
			}
			free <- h.b
			want++
		}
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if want != len(idx) {
		return fmt.Errorf("%w: %d of %d spans read", errProofRead, want, len(idx))
	}
	return nil
}
