//go:build windows

package vulkan

import (
	"os"
	"sync"
	"testing"
	"time"
)

// TestLiveCopyLaneRate uploads 2 GiB from memory into one allocation, at
// each upload size, with one or six goroutines calling Upload and with one
// that pauses between uploads, and logs
// the rate and the longest copy: the device's copy lane alone, with no disk
// read and no hash.
func TestLiveCopyLaneRate(t *testing.T) {
	if os.Getenv(liveEnv) != "1" {
		t.Skip("set " + liveEnv + "=1 to run on the GPU (one 2 GiB allocation)")
	}
	gpuLock(t, "residency/vulkan live test: copy lane rate (2 GiB)")
	adapters, err := PhysicalDevices()
	if err != nil {
		t.Fatal(err)
	}
	var pick *PhysicalDevice
	for i := range adapters {
		if a := adapters[i]; a.LUIDValid && (pick == nil || (a.VendorID == 0x1002 && pick.VendorID != 0x1002)) {
			pick = &adapters[i]
		}
	}
	if pick == nil {
		t.Skip("no Vulkan adapter states a LUID")
	}
	const total = int64(2 << 30)
	for _, size := range []int64{8 << 20, 64 << 20} {
		for _, callers := range []int{1, 6, -1} {
			// -1 is one caller that pauses 40 ms between uploads, as a fill
			// that waits for its disk reads does.
			pause := time.Duration(0)
			if callers < 0 {
				callers, pause = 1, 40*time.Millisecond
			}
			d, err := Open(pick.LUID)
			if err != nil {
				t.Fatal(err)
			}
			a, err := d.Allocate(total)
			if err != nil {
				d.Close()
				t.Fatal(err)
			}
			// A 1 GiB source, larger than any cache, as a fill's freshly
			// read buffers are.
			src := make([]byte, 1<<30)
			pattern(src, 3)
			per := total / int64(callers)
			started := time.Now()
			var wg sync.WaitGroup
			errs := make([]error, callers)
			for c := range callers {
				wg.Go(func() {
					for off := int64(c) * per; off < int64(c+1)*per; off += size {
						at := off % int64(len(src)-int(size))
						if errs[c] = d.Upload(a, off, src[at:at+min(size, int64(c+1)*per-off)]); errs[c] != nil {
							return
						}
						time.Sleep(pause)
					}
				})
			}
			wg.Wait()
			took := time.Since(started)
			copies, longest, copySize := d.Stats()
			t.Logf("upload %d MiB pieces, %d callers, %v pause: %.2f GB/s; %d copies, longest %v, copy size %d MiB; errors %v",
				size>>20, callers, pause, float64(total)/took.Seconds()/1e9, copies, longest, copySize>>20, errs)
			if err := a.Free(); err != nil {
				t.Error(err)
			}
			if err := d.Close(); err != nil {
				t.Error(err)
			}
		}
	}
}
