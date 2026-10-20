//go:build !windows || !(amd64 || arm64)

package vulkan

import (
	"crypto/sha256"
	"errors"
	"io"
	"time"
)

// PhysicalDevices answers errors.ErrUnsupported off 64-bit Windows.
func PhysicalDevices() ([]PhysicalDevice, error) { return nil, errors.ErrUnsupported }

// Device is unsupported off 64-bit Windows.
type Device struct{}

// Allocation is unsupported off 64-bit Windows.
type Allocation struct{}

// Open answers errors.ErrUnsupported off 64-bit Windows.
func Open([8]byte) (*Device, error) { return nil, errors.ErrUnsupported }

func (*Device) PhysicalDevice() PhysicalDevice                      { return PhysicalDevice{} }
func (*Device) MaxAllocationSize() int64                            { return 0 }
func (*Device) LowPriority() bool                                   { return false }
func (*Device) Stats() (int, time.Duration, int64)                  { return 0, 0, 0 }
func (*Device) Allocate(int64) (*Allocation, error)                 { return nil, errors.ErrUnsupported }
func (*Device) ReadBack(*Allocation, int64, int64, io.Writer) error { return errors.ErrUnsupported }
func (*Device) Close() error                                        { return nil }
func (*Device) Fill(*Allocation, io.ReaderAt, int64, io.Writer) ([sha256.Size]byte, error) {
	return [sha256.Size]byte{}, errors.ErrUnsupported
}
func (*Device) FillRange(*Allocation, int64, int64, io.ReaderAt, int64, io.Writer) ([sha256.Size]byte, error) {
	return [sha256.Size]byte{}, errors.ErrUnsupported
}
func (*Device) Upload(*Allocation, int64, []byte) error { return errors.ErrUnsupported }
func (*Allocation) Size() int64                         { return 0 }
func (*Allocation) Export() (uintptr, error)            { return 0, errors.ErrUnsupported }
func (*Allocation) Free() error                         { return nil }
