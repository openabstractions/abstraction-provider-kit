// Package vulkan holds model residency's device memory through in-house
// bindings to the Vulkan loader, vulkan-1.dll from System32, called with
// syscall (architect ruling 2026-11-24, 4e; provider kit KIT-MR9 to
// KIT-MR11). One process owns the device, the allocations, the export, the
// duplication into a borrower and the re-check.
//
// An allocation is exportable OPAQUE_WIN32 memory of the device-local type,
// dedicated to one buffer and at most the device's maxMemoryAllocationSize.
// The lender fills it through a host-visible staging buffer, one copy of at
// most 64 MiB per submission and a 1 s fence wait, and exports it with
// GENERIC_READ alone (KIT-MR10's shared branch). The re-check reads it back
// through a host-cached staging buffer on a queue at the lowest global
// priority the driver grants. A copy that takes over 250 ms halves the
// device's copy size, down to 4 MiB. A fence that does not signal in 1 s,
// or a lost device, fails the call and leaves the device alone: the Device
// refuses every later copy, and the lender gives its holding up.
//
// The package is built on 64-bit Windows; elsewhere every call answers
// errors.ErrUnsupported. Linux vk_fd lending takes its own ruling.
package vulkan

import (
	"errors"
	"time"
)

// PhysicalDevice is one Vulkan physical device as the loader lists it: its
// name, PCI vendor and device ids, its LUID (the adapter's Windows LUID,
// which DXGI and the GPU counters name it by; LUIDValid false when the
// driver states none) and its largest single allocation.
type PhysicalDevice struct {
	Name              string
	VendorID          uint32
	DeviceID          uint32
	LUID              [8]byte
	LUIDValid         bool
	MaxAllocationSize int64
}

// ErrTimeout says a copy's fence did not signal within 1 s, or its wait
// failed, so the copy may still run. ErrDeviceLost says the driver reported
// VK_ERROR_DEVICE_LOST. Either leaves the Device refusing every later copy.
var (
	ErrTimeout    = errors.New("vulkan: a copy did not finish within 1 s")
	ErrDeviceLost = errors.New("vulkan: the device was lost")
)

// The copy bounds of ruling 4d: at most 64 MiB per submission, halved after
// a copy slower than 250 ms down to 4 MiB, and a 1 s fence wait.
const (
	maxCopy      = 64 << 20
	minCopy      = 4 << 20
	slowCopy     = 250 * time.Millisecond
	fenceTimeout = time.Second
)

// nextCopy is the copy size after a copy of took: half of size when took
// passed slowCopy, never below minCopy, and size otherwise.
func nextCopy(size int64, took time.Duration) int64 {
	if took > slowCopy {
		return max(size/2, minCopy)
	}
	return size
}
