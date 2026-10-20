//go:build windows && (amd64 || arm64)

package vulkan

import (
	"errors"
	"testing"
)

// A fence wait that fails with anything but success leaves the submission
// pending and the device refusing every later copy: a later Fill would
// otherwise reset a fence and overwrite a staging buffer the device may
// still read, and upload bytes other than the ones it hashed (KIT-MR11).
// The failure reads as ErrTimeout, which the lender takes as a device that
// takes no more copies, and a lost device stays ErrDeviceLost.
func TestAFailedFenceWaitBreaksTheDevice(t *testing.T) {
	for _, c := range []struct {
		r    int32
		want error
	}{
		{vkTimeout, ErrTimeout},
		{vkErrorDeviceLost, ErrDeviceLost},
		{-1, ErrTimeout}, // VK_ERROR_OUT_OF_HOST_MEMORY
		{-2, ErrTimeout}, // VK_ERROR_OUT_OF_DEVICE_MEMORY
	} {
		d := &Device{}
		l := &lane{pending: true}
		err := d.waited(l, c.r)
		if !errors.Is(err, c.want) || !errors.Is(d.usable(), c.want) || !l.pending {
			t.Errorf("VkResult %d: %v, the device answers %v, pending %v; want %v and pending", c.r, err, d.usable(), l.pending, c.want)
		}
	}
	d := &Device{}
	l := &lane{pending: true}
	if err := d.waited(l, vkSuccess); err != nil || l.pending || d.usable() != nil {
		t.Fatalf("a signalled fence: %v, pending %v, device %v", err, l.pending, d.usable())
	}
}
