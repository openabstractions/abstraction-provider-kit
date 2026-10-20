//go:build windows

package residency

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// CardAdapter is the LUID of the adapter of card:<n> as the resource
// service names it on Windows (resource RES-T2, abstraction-resource
// instrument card0Adapter): card:0 is the hardware graphics adapter with the
// most GPU-visible memory, its dedicated video memory, the system memory
// dedicated to it and the system memory it may share, and the first DXGI
// enumerates wins a tie. Windows names no other card. The lender opens the
// Vulkan device whose LUID this is (KIT-MR9).
func CardAdapter(card string) ([8]byte, error) {
	var luid [8]byte
	if card != "card:0" {
		return luid, fmt.Errorf("residency: %q is no card the resource service names on Windows; it names card:0", card)
	}
	if err := createDXGIFactory1.Find(); err != nil {
		return luid, err
	}
	var pin runtime.Pinner
	defer pin.Unpin()
	out := comOut[*comObject](&pin)
	hr, _, _ := createDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(out))) //unchecked: COM returns the checked HRESULT in hr, not GetLastError
	factory := *out
	if uint32(hr) != 0 || factory == nil {
		return luid, fmt.Errorf("residency: CreateDXGIFactory1: 0x%08x", uint32(hr))
	}
	defer factory.call(vtblRelease)
	var best int64
	found := false
	for index := uintptr(0); index < 64; index++ {
		slot := comOut[*comObject](&pin)
		hr := factory.call(vtblEnumAdapters1, index, uintptr(unsafe.Pointer(slot)))
		adapter := *slot
		if hr == dxgiErrorNotFound {
			break
		}
		if hr != 0 || adapter == nil {
			return luid, fmt.Errorf("residency: EnumAdapters1(%d): 0x%08x", index, hr)
		}
		desc := comOut[dxgiAdapterDesc1](&pin)
		hr = adapter.call(vtblGetDesc1, uintptr(unsafe.Pointer(desc)))
		adapter.call(vtblRelease)
		if hr != 0 {
			return luid, fmt.Errorf("residency: GetDesc1(%d): 0x%08x", index, hr)
		}
		if visible := adapterVisible(*desc); visible > best {
			best, found = visible, true
			*(*windows.LUID)(unsafe.Pointer(&luid)) = desc.AdapterLuid
		}
	}
	if !found {
		return luid, errors.New("residency: no hardware graphics adapter")
	}
	return luid, nil
}

var (
	dxgi               = windows.NewLazySystemDLL("dxgi.dll")
	createDXGIFactory1 = dxgi.NewProc("CreateDXGIFactory1")
	iidIDXGIFactory1   = windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
)

const (
	dxgiErrorNotFound   = 0x887A0002
	dxgiAdapterSoftware = 0x2
	// IDXGIFactory1::EnumAdapters1 and IDXGIAdapter1::GetDesc1 vtable slots.
	vtblEnumAdapters1 = 12
	vtblGetDesc1      = 10
	vtblRelease       = 2
)

// dxgiAdapterDesc1 is DXGI_ADAPTER_DESC1.
type dxgiAdapterDesc1 struct {
	Description           [128]uint16
	VendorID              uint32
	DeviceID              uint32
	SubSysID              uint32
	Revision              uint32
	DedicatedVideoMemory  uintptr
	DedicatedSystemMemory uintptr
	SharedSystemMemory    uintptr
	AdapterLuid           windows.LUID
	Flags                 uint32
}

// adapterVisible is one hardware adapter's GPU-visible bytes; a software
// adapter (the basic render driver) has none.
func adapterVisible(desc dxgiAdapterDesc1) int64 {
	if desc.Flags&dxgiAdapterSoftware != 0 {
		return 0
	}
	total := uint64(desc.DedicatedVideoMemory) + uint64(desc.DedicatedSystemMemory) + uint64(desc.SharedSystemMemory)
	if total > 1<<62 {
		return 0
	}
	return int64(total)
}

// comObject is a COM interface pointer's target: its first word is the
// vtable. Only the slots named above are read.
type comObject struct{ vtbl *[16]uintptr }

// call calls slot of the object's vtable with the object first. An address
// in args comes from comOut, which never moves.
func (o *comObject) call(slot int, args ...uintptr) uint32 {
	r, _, _ := syscall.SyscallN(o.vtbl[slot], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return uint32(r)
}

// comOut allocates a COM method's out parameter on the heap and keeps it
// pinned until pin is unpinned.
func comOut[T any](pin *runtime.Pinner) *T {
	p := new(T)
	pin.Pin(p)
	return p
}
