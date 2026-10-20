//go:build windows

package residency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// aheadReader answers data, counts the reads in flight, and holds the read
// at offset hold until release closes, after telling holding.
type aheadReader struct {
	data     []byte
	hold     int64
	holding  chan struct{}
	release  chan struct{}
	inFlight atomic.Int32
	once     sync.Once
	// started counts the reads begun; began, when set, hears each.
	started atomic.Int32
	began   chan struct{}
}

func (r *aheadReader) ReadAt(p []byte, off int64) (int, error) {
	r.started.Add(1)
	if r.began != nil {
		select {
		case r.began <- struct{}{}:
		default:
		}
	}
	r.inFlight.Add(1)
	defer r.inFlight.Add(-1)
	if off == r.hold && r.release != nil {
		r.once.Do(func() { close(r.holding) })
		<-r.release
	}
	return bytes.NewReader(r.data).ReadAt(p, off)
}

// aheadDevice is fakeDevice whose Upload calls during first.
type aheadDevice struct {
	*fakeDevice
	during func(n int) error
	n      atomic.Int32
}

func (d *aheadDevice) Upload(a Allocation, off int64, b []byte) error {
	if err := d.during(int(d.n.Add(1))); err != nil {
		return err
	}
	return d.fakeDevice.Upload(a, off, b)
}

func aheadForm(t *testing.T, dev Device, data []byte, buffers func(int, int64) (int, <-chan struct{}, func())) *deviceForm {
	t.Helper()
	a, err := dev.Allocate(int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return &deviceForm{part: Part{Role: "weights", Digest: "sha256:" + hex.EncodeToString(sum[:]), Length: int64(len(data))}, dev: dev,
		allocs: []*deviceAlloc{{DevicePart: DevicePart{Length: int64(len(data))}, alloc: a}}, buffers: buffers}
}

func aheadData(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*13 + i/7919)
	}
	return b
}

// A stream reads its next piece while the piece before it uploads, when
// its memory lease holds two buffers; with memory for one it reads, uploads
// and hashes in turn, as a fill did before. Either way the part holds the
// file's bytes and its digest is theirs, taken in order.
func TestAFillReadsItsNextPieceWhileOneUploads(t *testing.T) {
	data := aheadData(6 * fillPiece)
	for _, c := range []struct {
		name    string
		granted int
		overlap bool
	}{{"memory for two buffers", 2, true}, {"memory for one buffer", 1, false}} {
		t.Run(c.name, func(t *testing.T) {
			src := &aheadReader{data: data, hold: -1, began: make(chan struct{}, 1)}
			var overlapped atomic.Bool
			dev := &aheadDevice{fakeDevice: &fakeDevice{max: int64(len(data))}}
			dev.during = func(n int) error {
				// The n-th upload holds the n-th piece. With two buffers
				// the first upload waits until the next piece's read has
				// begun; with one, no read beyond the n-th has begun.
				if c.overlap && n == 1 {
					for src.started.Load() < 2 {
						select {
						case <-src.began:
						case <-t.Context().Done():
							return t.Context().Err()
						}
					}
				}
				if src.started.Load() > int32(n) {
					overlapped.Store(true)
				}
				return nil
			}
			t.Cleanup(func() { dev.Close() })
			var asked int
			d := aheadForm(t, dev, data, func(n int, piece int64) (int, <-chan struct{}, func()) {
				asked = n
				return min(n, c.granted), nil, func() {}
			})
			if _, _, err := fillAllocations(context.Background(), d, src, nil); err != nil {
				t.Fatal(err)
			}
			if asked != 2 {
				t.Fatalf("one lane's fill asked memory for %d buffers; want 2, one read beside one upload", asked)
			}
			if overlapped.Load() != c.overlap {
				t.Fatalf("a read ran beside an upload: %v; want %v", overlapped.Load(), c.overlap)
			}
			sum := sha256.Sum256(data)
			if !bytes.Equal(d.allocs[0].alloc.(*fakeAllocation).bytes, data) || d.allocs[0].digest != "sha256:"+hex.EncodeToString(sum[:]) {
				t.Fatal("the part holds other bytes, or its digest is not theirs")
			}
		})
	}
}

// A fill that fails, or is cancelled, while a read ahead is in flight
// answers only once that read has ended, so no buffer is used again or
// given up while the disk still writes into it.
func TestAFillStoppedWithAReadInFlightEndsAfterIt(t *testing.T) {
	data := aheadData(6 * fillPiece)
	for _, c := range []struct {
		name   string
		cancel bool
	}{{"an upload fails", false}, {"the fill is cancelled", true}} {
		t.Run(c.name, func(t *testing.T) {
			src := &aheadReader{data: data, hold: 2 * fillPiece, holding: make(chan struct{}), release: make(chan struct{})}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			failed := errors.New("the upload failed")
			dev := &aheadDevice{fakeDevice: &fakeDevice{max: int64(len(data))}}
			dev.during = func(n int) error {
				if n < 2 {
					return nil
				}
				// The third piece's read is held now.
				<-src.holding
				if c.cancel {
					cancel()
					return nil
				}
				return failed
			}
			t.Cleanup(func() { dev.Close() })
			d := aheadForm(t, dev, data, nil)
			ended := make(chan error, 1)
			go func() {
				_, _, err := fillAllocations(ctx, d, src, nil)
				ended <- err
			}()
			<-src.holding
			select {
			case err := <-ended:
				t.Fatalf("the fill ended (%v) while a read into its buffer was in flight", err)
			case <-time.After(quietWindow):
			}
			close(src.release)
			err := <-ended
			switch {
			case c.cancel && !errors.Is(err, context.Canceled):
				t.Fatalf("the cancelled fill answered %v", err)
			case !c.cancel && !errors.Is(err, failed):
				t.Fatalf("the failed fill answered %v", err)
			}
			if src.inFlight.Load() != 0 {
				t.Fatal("a read is still in flight after the fill answered")
			}
		})
	}
}

// bufferReader answers data and records which buffers the reads at or past
// from fill.
type bufferReader struct {
	data []byte
	from int64
	mu   sync.Mutex
	used map[*byte]bool
}

func (r *bufferReader) ReadAt(p []byte, off int64) (int, error) {
	if off >= r.from {
		r.mu.Lock()
		r.used[&p[0]] = true
		r.mu.Unlock()
	}
	return bytes.NewReader(r.data).ReadAt(p, off)
}

// A memory lease lost while a stream reads ahead leaves that stream one
// buffer for the rest of its lane: every read after the loss goes into the
// same buffer, and the part still holds the file's bytes.
func TestAStreamGoesOnWithOneBufferAfterItsLeaseIsLost(t *testing.T) {
	data := aheadData(6 * fillPiece)
	src := &bufferReader{data: data, from: 2 * fillPiece, used: map[*byte]bool{}}
	lost := make(chan struct{})
	var d *deviceForm
	dev := &aheadDevice{fakeDevice: &fakeDevice{max: int64(len(data))}}
	dev.during = func(n int) error {
		if n == 1 {
			close(lost)
			for d.depth.Load() != 1 {
				runtime.Gosched()
			}
		}
		return nil
	}
	t.Cleanup(func() { dev.Close() })
	d = aheadForm(t, dev, data, func(n int, piece int64) (int, <-chan struct{}, func()) {
		return n, lost, func() {}
	})
	if _, _, err := fillAllocations(context.Background(), d, src, nil); err != nil {
		t.Fatal(err)
	}
	if len(src.used) != 1 {
		t.Fatalf("the reads after the lost lease used %d buffers; want 1", len(src.used))
	}
	if !bytes.Equal(d.allocs[0].alloc.(*fakeAllocation).bytes, data) {
		t.Fatal("the part holds other bytes")
	}
}

// quietWindow is how long a test watches for an end that must not come: an
// end that was going to happen arrives in well under a millisecond here, and
// 200 ms leaves a margin of more than a hundred times that under load.
const quietWindow = 200 * time.Millisecond
