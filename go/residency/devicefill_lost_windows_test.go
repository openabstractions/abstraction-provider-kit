//go:build windows

package residency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countingDevice counts the bytes uploaded.
type countingDevice struct {
	*fakeDevice
	uploaded atomic.Int64
}

func (d *countingDevice) Upload(a Allocation, off int64, b []byte) error {
	d.uploaded.Add(int64(len(b)))
	return d.fakeDevice.Upload(a, off, b)
}

// lostReader answers data; it counts reads in flight, and closes lost at
// its nth read.
type lostReader struct {
	data           []byte
	n              int32
	reads          atomic.Int32
	inFlight, most atomic.Int32
	lose           func()
	// gone is set once lose ran; overlapped counts the reads that began
	// after it while another read was in flight.
	gone       atomic.Bool
	overlapped atomic.Int32
	// slow is how long each read takes, so reads of several streams meet.
	slow time.Duration
}

func (r *lostReader) ReadAt(p []byte, off int64) (int, error) {
	now := r.inFlight.Add(1)
	defer r.inFlight.Add(-1)
	if now > 1 && r.gone.Load() {
		r.overlapped.Add(1)
	}
	time.Sleep(r.slow)
	for m := r.most.Load(); now > m && !r.most.CompareAndSwap(m, now); m = r.most.Load() {
	}
	if r.reads.Add(1) == r.n {
		r.lose()
		r.gone.Store(true)
	}
	return bytes.NewReader(r.data).ReadAt(p, off)
}

// A fill whose buffer lease is lost, already at its start or midway,
// goes on with one stream: every device part holds the file's bytes, each
// byte is uploaded once, and a lease lost at the start leaves one read in
// flight.
func TestAFillWhoseBufferLeaseIsLostUploadsEveryByteOnce(t *testing.T) {
	const mib = 1 << 20
	length := int64(400 * mib)
	data := make([]byte, length)
	for i := range data {
		data[i] = byte(i*11 + i/5003)
	}
	sum := sha256.Sum256(data)
	var parts []DevicePart
	for at := int64(mib); at+40*mib <= length; at += 40 * mib {
		parts = append(parts, DevicePart{Offset: at, Length: 40 * mib})
	}
	for _, at := range []int32{1, 7} {
		t.Run(fmt.Sprintf("lost at read %d", at), func(t *testing.T) {
			dev := &countingDevice{fakeDevice: &fakeDevice{max: length}}
			t.Cleanup(func() { dev.Close() })
			d := &deviceForm{part: Part{Role: "weights", Digest: "sha256:" + hex.EncodeToString(sum[:]), Length: length}, dev: dev}
			for _, p := range parts {
				a, err := dev.Allocate(p.Length)
				if err != nil {
					t.Fatal(err)
				}
				d.allocs = append(d.allocs, &deviceAlloc{DevicePart: p, alloc: a})
			}
			lost := make(chan struct{})
			var once sync.Once
			lose := func() { once.Do(func() { close(lost) }) }
			if at == 1 {
				lose()
			}
			d.buffers = func(streams int, _ int64) (int, <-chan struct{}, func()) { return max(streams, 4), lost, func() {} }
			src := &lostReader{data: data, n: at, lose: lose}
			if _, _, err := fillAllocations(context.Background(), d, src, nil); err != nil {
				t.Fatal(err)
			}
			var want int64
			for _, a := range d.allocs {
				want += a.Length
				if !bytes.Equal(a.alloc.(*fakeAllocation).bytes, data[a.Offset:a.Offset+a.Length]) {
					t.Fatalf("the part at %d holds other bytes than the file's", a.Offset)
				}
			}
			if got := dev.uploaded.Load(); got != want {
				t.Fatalf("uploaded %d bytes, want each of the parts' %d once", got, want)
			}
			if at == 1 && src.most.Load() != 1 {
				t.Fatalf("a lease lost at the start left %d reads in flight, want 1", src.most.Load())
			}
		})
	}
}

// A fill whose buffer lease is lost midway keeps one stream: the others
// give their lanes' rests back after the piece each reads, so their buffers
// go with them, and the one stream reads every rest. A stream that read
// past the loss before it saw it is the most that overlaps.
func TestAFillWhoseLeaseIsLostGivesItsBuffersBackAfterThePiece(t *testing.T) {
	const mib = 1 << 20
	const streams = 4
	length := int64(streams * 160 * mib)
	data := make([]byte, length)
	for i := range data {
		data[i] = byte(i*7 + i/4099)
	}
	sum := sha256.Sum256(data)
	dev := &countingDevice{fakeDevice: &fakeDevice{max: length}}
	t.Cleanup(func() { dev.Close() })
	d := &deviceForm{part: Part{Role: "weights", Digest: "sha256:" + hex.EncodeToString(sum[:]), Length: length}, dev: dev}
	for i := range int64(streams) {
		a, err := dev.Allocate(160 * mib)
		if err != nil {
			t.Fatal(err)
		}
		d.allocs = append(d.allocs, &deviceAlloc{DevicePart: DevicePart{Offset: i * 160 * mib, Length: 160 * mib}, alloc: a})
	}
	lost := make(chan struct{})
	var once sync.Once
	d.buffers = func(int, int64) (int, <-chan struct{}, func()) { return streams, lost, func() {} }
	src := &lostReader{data: data, n: streams + 1, lose: func() { once.Do(func() { close(lost) }) }, slow: 20 * time.Millisecond}
	if _, _, err := fillAllocations(context.Background(), d, src, nil); err != nil {
		t.Fatal(err)
	}
	for _, a := range d.allocs {
		if !bytes.Equal(a.alloc.(*fakeAllocation).bytes, data[a.Offset:a.Offset+a.Length]) {
			t.Fatalf("the part at %d holds other bytes than the file's", a.Offset)
		}
		part := sha256.Sum256(data[a.Offset : a.Offset+a.Length])
		if a.digest != "sha256:"+hex.EncodeToString(part[:]) {
			t.Fatalf("the part at %d reads digest %s across the streams that filled it", a.Offset, a.digest)
		}
	}
	if got := dev.uploaded.Load(); got != length {
		t.Fatalf("uploaded %d bytes, want %d once", got, length)
	}
	if o := src.overlapped.Load(); o > streams-1 {
		t.Fatalf("%d reads overlapped another after the lease was lost; the streams kept their lanes", o)
	}
}
