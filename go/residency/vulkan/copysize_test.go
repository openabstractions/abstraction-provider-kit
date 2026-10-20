package vulkan

import (
	"testing"
	"time"
)

// A copy over 250 ms halves the copy size, never below 4 MiB; a copy at or
// under 250 ms keeps it (ruling 4d).
func TestACopyOver250msHalvesTheCopySizeDownTo4MiB(t *testing.T) {
	size := int64(maxCopy)
	for _, want := range []int64{32 << 20, 16 << 20, 8 << 20, 4 << 20, 4 << 20} {
		if size = nextCopy(size, slowCopy+time.Millisecond); size != want {
			t.Fatalf("copy size %d, want %d", size, want)
		}
	}
	if got := nextCopy(maxCopy, slowCopy); got != maxCopy {
		t.Fatalf("a 250 ms copy changed the size to %d", got)
	}
	if got := nextCopy(16<<20, 3*time.Millisecond); got != 16<<20 {
		t.Fatalf("a fast copy changed the size to %d; it never grows back", got)
	}
}
