//go:build !windows || !(amd64 || arm64)

package vulkan

import (
	"errors"
	"testing"
)

func importChild() int { return 2 }

func reexportChild() int { return 2 }

// Off 64-bit Windows every entry point answers errors.ErrUnsupported.
func TestEveryCallIsUnsupportedHere(t *testing.T) {
	if _, err := PhysicalDevices(); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("PhysicalDevices: %v", err)
	}
	if _, err := Open([8]byte{}); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("Open: %v", err)
	}
}
