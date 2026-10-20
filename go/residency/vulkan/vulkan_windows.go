//go:build windows && (amd64 || arm64)

package vulkan

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The loader is vulkan-1.dll from System32 alone, never a copy beside the
// program or on PATH. It stays loaded for the process's life.
var loader struct {
	once                sync.Once
	err                 error
	getInstanceProcAddr uintptr
}

func load() error {
	loader.once.Do(func() {
		h, err := windows.LoadLibraryEx("vulkan-1.dll", 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
		if err != nil {
			loader.err = fmt.Errorf("vulkan: loading vulkan-1.dll from System32: %w", err)
			return
		}
		p, err := windows.GetProcAddress(h, "vkGetInstanceProcAddr")
		if err != nil {
			loader.err = fmt.Errorf("vulkan: vulkan-1.dll has no vkGetInstanceProcAddr: %w", err)
			return
		}
		loader.getInstanceProcAddr = p
	})
	return loader.err
}

// call calls a Vulkan entry point and answers its VkResult. Every pointer
// argument points at an object pinned for the call; a void entry point's
// result is ignored by its caller.
func call(fn uintptr, args ...uintptr) int32 {
	r, _, _ := syscall.SyscallN(fn, args...)
	return int32(r)
}

// pin pins v for the call and answers its address.
func pin[T any](p *runtime.Pinner, v *T) uintptr {
	p.Pin(v)
	return uintptr(unsafe.Pointer(v))
}

// cstr is s as a NUL-terminated C string, pinned.
func cstr(p *runtime.Pinner, s string) *byte {
	b := append([]byte(s), 0)
	p.Pin(&b[0])
	return &b[0]
}

func procAddr(get, handle uintptr, name string) uintptr {
	var p runtime.Pinner
	defer p.Unpin()
	r, _, _ := syscall.SyscallN(get, handle, uintptr(unsafe.Pointer(cstr(&p, name))))
	return r
}

// vkError names a failed call. A lost device is ErrDeviceLost.
func vkError(what string, r int32) error {
	if r == vkErrorDeviceLost {
		return fmt.Errorf("%w (%s)", ErrDeviceLost, what)
	}
	return fmt.Errorf("vulkan: %s: VkResult %d", what, r)
}

type instance struct {
	h                                         uintptr
	destroyInstance                           uintptr
	enumeratePhysicalDevices                  uintptr
	getPhysicalDeviceProperties2              uintptr
	getPhysicalDeviceMemoryProperties         uintptr
	getPhysicalDeviceQueueFamilyProperties    uintptr
	getPhysicalDeviceExternalBufferProperties uintptr
	enumerateDeviceExtensionProperties        uintptr
	createDevice                              uintptr
	getDeviceProcAddr                         uintptr
}

func newInstance() (*instance, error) {
	if err := load(); err != nil {
		return nil, err
	}
	create := procAddr(loader.getInstanceProcAddr, 0, "vkCreateInstance")
	if create == 0 {
		return nil, errors.New("vulkan: the loader has no vkCreateInstance")
	}
	var p runtime.Pinner
	defer p.Unpin()
	app := applicationInfo{sType: stApplicationInfo, pApplicationName: cstr(&p, "oa-residency"), apiVersion: apiVersion11}
	ci := instanceCreateInfo{sType: stInstanceCreateInfo, pApplicationInfo: &app}
	p.Pin(&app)
	in := &instance{}
	if r := call(create, pin(&p, &ci), 0, pin(&p, &in.h)); r != vkSuccess {
		return nil, vkError("vkCreateInstance", r)
	}
	for _, f := range []struct {
		name string
		at   *uintptr
	}{
		{"vkDestroyInstance", &in.destroyInstance},
		{"vkEnumeratePhysicalDevices", &in.enumeratePhysicalDevices},
		{"vkGetPhysicalDeviceProperties2", &in.getPhysicalDeviceProperties2},
		{"vkGetPhysicalDeviceMemoryProperties", &in.getPhysicalDeviceMemoryProperties},
		{"vkGetPhysicalDeviceQueueFamilyProperties", &in.getPhysicalDeviceQueueFamilyProperties},
		{"vkGetPhysicalDeviceExternalBufferProperties", &in.getPhysicalDeviceExternalBufferProperties},
		{"vkEnumerateDeviceExtensionProperties", &in.enumerateDeviceExtensionProperties},
		{"vkCreateDevice", &in.createDevice},
		{"vkGetDeviceProcAddr", &in.getDeviceProcAddr},
	} {
		if *f.at = procAddr(loader.getInstanceProcAddr, in.h, f.name); *f.at == 0 {
			if in.destroyInstance != 0 {
				call(in.destroyInstance, in.h, 0)
			}
			return nil, fmt.Errorf("vulkan: the instance has no %s (Vulkan 1.1 is required)", f.name)
		}
	}
	return in, nil
}

func (in *instance) close() { call(in.destroyInstance, in.h, 0) }

func (in *instance) physicalDevices() ([]uintptr, error) {
	var p runtime.Pinner
	defer p.Unpin()
	var n uint32
	if r := call(in.enumeratePhysicalDevices, in.h, pin(&p, &n), 0); r != vkSuccess {
		return nil, vkError("vkEnumeratePhysicalDevices", r)
	}
	if n == 0 {
		return nil, nil
	}
	list := make([]uintptr, n)
	if r := call(in.enumeratePhysicalDevices, in.h, pin(&p, &n), pin(&p, &list[0])); r != vkSuccess && r != vkIncomplete {
		return nil, vkError("vkEnumeratePhysicalDevices", r)
	}
	return list[:n], nil
}

func (in *instance) adapter(phys uintptr) PhysicalDevice {
	var p runtime.Pinner
	defer p.Unpin()
	m3 := physicalDeviceMaintenance3Properties{sType: stPhysicalDeviceMaintenance3}
	id := physicalDeviceIDProperties{sType: stPhysicalDeviceIDProperties, pNext: unsafe.Pointer(&m3)}
	p2 := physicalDeviceProperties2{sType: stPhysicalDeviceProperties2, pNext: unsafe.Pointer(&id)}
	p.Pin(&m3)
	p.Pin(&id)
	call(in.getPhysicalDeviceProperties2, phys, pin(&p, &p2))
	name := p2.properties.deviceName[:]
	if i := bytes.IndexByte(name, 0); i >= 0 {
		name = name[:i]
	}
	return PhysicalDevice{
		Name:              string(name),
		VendorID:          p2.properties.vendorID,
		DeviceID:          p2.properties.deviceID,
		LUID:              id.deviceLUID,
		LUIDValid:         id.deviceLUIDValid != 0,
		MaxAllocationSize: int64(min(m3.maxMemoryAllocationSize, 1<<62)),
	}
}

// PhysicalDevices lists the Vulkan physical devices in the loader's order, the
// order `card:<n>` resolution reads them in by LUID.
func PhysicalDevices() ([]PhysicalDevice, error) {
	in, err := newInstance()
	if err != nil {
		return nil, err
	}
	defer in.close()
	phys, err := in.physicalDevices()
	if err != nil {
		return nil, err
	}
	out := make([]PhysicalDevice, 0, len(phys))
	for _, ph := range phys {
		out = append(out, in.adapter(ph))
	}
	return out, nil
}

// Device is one adapter's logical device as residency owns it: a fill queue,
// a re-check queue, their staging buffers and the allocations made on it.
// One copy is in flight on a Device at a time; its methods are safe for
// concurrent use.
type Device struct {
	adapter         PhysicalDevice
	in              *instance
	h               uintptr
	fn              deviceFuncs
	mem             physicalDeviceMemoryProperties
	families        []uint32
	upload, recheck *lane
	lowPriority     bool

	mu       sync.Mutex
	broken   error
	closed   bool
	copySize int64
	copies   int
	longest  time.Duration
	block    []byte
	allocs   map[*Allocation]bool
}

type deviceFuncs struct {
	destroyDevice, getDeviceQueue                                      uintptr
	createBuffer, destroyBuffer, getBufferMemoryRequirements           uintptr
	allocateMemory, freeMemory, bindBufferMemory                       uintptr
	mapMemory, unmapMemory, invalidateMappedMemoryRanges               uintptr
	getMemoryWin32Handle                                               uintptr
	createCommandPool, destroyCommandPool, allocateCommandBuffers      uintptr
	beginCommandBuffer, endCommandBuffer                               uintptr
	cmdCopyBuffer, cmdFillBuffer, cmdPipelineBarrier                   uintptr
	createFence, destroyFence, resetFences, waitForFences, queueSubmit uintptr
}

// lane is one queue with its command buffer, fence and 64 MiB staging
// buffer: the fill lane uploads, the check lane reads back.
type lane struct {
	family   uint32
	queue    uintptr
	pool     uintptr
	cmd      uintptr
	fence    uintptr
	buf      uintptr
	mem      uintptr
	data     []byte
	coherent bool
	// pending says a submission's fence has not signalled: its staging and
	// the allocation it copies stay untouched until the device closes.
	pending bool
}

// Open opens the device of the adapter whose LUID is luid, with
// VK_KHR_external_memory_win32. Its re-check queue is created at the low
// global priority when the driver offers VK_KHR or VK_EXT_global_priority
// and grants it.
func Open(luid [8]byte) (*Device, error) {
	in, err := newInstance()
	if err != nil {
		return nil, err
	}
	d, err := openOn(in, luid)
	if err != nil {
		in.close()
		return nil, err
	}
	return d, nil
}

func openOn(in *instance, luid [8]byte) (*Device, error) {
	phys, err := in.physicalDevices()
	if err != nil {
		return nil, err
	}
	var ph uintptr
	var ad PhysicalDevice
	for _, c := range phys {
		if a := in.adapter(c); a.LUIDValid && a.LUID == luid {
			ph, ad = c, a
			break
		}
	}
	if ph == 0 {
		return nil, fmt.Errorf("vulkan: no Vulkan device has LUID %x", luid)
	}
	var p runtime.Pinner
	defer p.Unpin()

	ebi := physicalDeviceExternalBufferInfo{sType: stPhysicalDeviceExternalBuffer, usage: bufTransferSrc | bufTransferDst | bufStorageBuffer, handleType: handleOpaqueWin32}
	ebp := externalBufferProperties{sType: stExternalBufferProperties}
	call(in.getPhysicalDeviceExternalBufferProperties, ph, pin(&p, &ebi), pin(&p, &ebp))
	if ebp.externalMemoryFeatures&externalExportable == 0 {
		return nil, fmt.Errorf("vulkan: %s exports no OPAQUE_WIN32 buffer memory", ad.Name)
	}

	d := &Device{adapter: ad, in: in, copySize: maxCopy, allocs: map[*Allocation]bool{}}
	call(in.getPhysicalDeviceMemoryProperties, ph, pin(&p, &d.mem))

	var nq uint32
	call(in.getPhysicalDeviceQueueFamilyProperties, ph, pin(&p, &nq), 0)
	if nq == 0 {
		return nil, fmt.Errorf("vulkan: %s has no queue family", ad.Name)
	}
	qf := make([]queueFamilyProperties, nq)
	call(in.getPhysicalDeviceQueueFamilyProperties, ph, pin(&p, &nq), pin(&p, &qf[0]))
	fill, check := familiesOf(qf[:nq])
	if fill < 0 {
		return nil, fmt.Errorf("vulkan: %s has no queue that copies", ad.Name)
	}

	var ne uint32
	if r := call(in.enumerateDeviceExtensionProperties, ph, 0, pin(&p, &ne), 0); r != vkSuccess {
		return nil, vkError("vkEnumerateDeviceExtensionProperties", r)
	}
	exts := make([]extensionProperties, max(ne, 1))
	if r := call(in.enumerateDeviceExtensionProperties, ph, 0, pin(&p, &ne), pin(&p, &exts[0])); r != vkSuccess && r != vkIncomplete {
		return nil, vkError("vkEnumerateDeviceExtensionProperties", r)
	}
	has := map[string]bool{}
	for _, e := range exts[:ne] {
		name := e.extensionName[:]
		if i := bytes.IndexByte(name, 0); i >= 0 {
			name = name[:i]
		}
		has[string(name)] = true
	}
	if !has["VK_KHR_external_memory_win32"] {
		return nil, fmt.Errorf("vulkan: %s has no VK_KHR_external_memory_win32", ad.Name)
	}
	priorityExt := ""
	for _, e := range []string{"VK_KHR_global_priority", "VK_EXT_global_priority"} {
		if has[e] {
			priorityExt = e
			break
		}
	}

	r := d.create(in, ph, uint32(fill), uint32(check), priorityExt)
	if priorityExt != "" && (r == vkErrorNotPermitted || r == vkErrorInitFailed) {
		r = d.create(in, ph, uint32(fill), uint32(check), "")
	}
	if r != vkSuccess {
		return nil, vkError("vkCreateDevice", r)
	}
	if err := d.loadFuncs(); err != nil {
		if d.fn.destroyDevice != 0 {
			call(d.fn.destroyDevice, d.h, 0)
		}
		return nil, err
	}
	d.families = []uint32{uint32(fill)}
	if check != fill {
		d.families = append(d.families, uint32(check))
	}
	d.upload = &lane{family: uint32(fill)}
	d.recheck = &lane{family: uint32(check)}
	call(d.fn.getDeviceQueue, d.h, uintptr(fill), 0, pin(&p, &d.upload.queue))
	call(d.fn.getDeviceQueue, d.h, uintptr(check), 0, pin(&p, &d.recheck.queue))
	return d, nil
}

// familiesOf picks the fill family, the first that copies (graphics,
// compute or transfer), and the re-check family: another family, a
// transfer-only one first, then a compute one, else the fill family.
func familiesOf(qf []queueFamilyProperties) (fill, check int) {
	fill, check = -1, -1
	for i, f := range qf {
		if f.queueCount > 0 && f.queueFlags&(queueGraphics|queueCompute|queueTransfer) != 0 {
			fill = i
			break
		}
	}
	if fill < 0 {
		return -1, -1
	}
	for _, want := range []func(uint32) bool{
		func(fl uint32) bool { return fl&queueTransfer != 0 && fl&(queueGraphics|queueCompute) == 0 },
		func(fl uint32) bool { return fl&queueCompute != 0 },
	} {
		for i, f := range qf {
			if i != fill && f.queueCount > 0 && want(f.queueFlags) {
				return fill, i
			}
		}
	}
	return fill, fill
}

// create makes the logical device: one queue in the fill family and one in
// the re-check family, which carries the low global priority when
// priorityExt names the extension that grants it.
func (d *Device) create(in *instance, ph uintptr, fill, check uint32, priorityExt string) int32 {
	var p runtime.Pinner
	defer p.Unpin()
	high, low := float32(1), float32(0)
	p.Pin(&high)
	p.Pin(&low)
	queues := []deviceQueueCreateInfo{{sType: stDeviceQueueCreateInfo, queueFamilyIndex: fill, queueCount: 1, pQueuePriorities: &high}}
	if check != fill {
		queues = append(queues, deviceQueueCreateInfo{sType: stDeviceQueueCreateInfo, queueFamilyIndex: check, queueCount: 1, pQueuePriorities: &low})
	}
	names := []*byte{cstr(&p, "VK_KHR_external_memory_win32")}
	if priorityExt != "" {
		prio := &deviceQueueGlobalPriorityCreateInfo{sType: stQueueGlobalPriorityCreateInfo, globalPriority: globalPriorityLow}
		p.Pin(prio)
		queues[len(queues)-1].pNext = unsafe.Pointer(prio)
		names = append(names, cstr(&p, priorityExt))
	}
	p.Pin(&queues[0])
	p.Pin(&names[0])
	ci := deviceCreateInfo{
		sType:                   stDeviceCreateInfo,
		queueCreateInfoCount:    uint32(len(queues)),
		pQueueCreateInfos:       &queues[0],
		enabledExtensionCount:   uint32(len(names)),
		ppEnabledExtensionNames: &names[0],
	}
	r := call(in.createDevice, ph, pin(&p, &ci), 0, pin(&p, &d.h))
	d.lowPriority = r == vkSuccess && priorityExt != ""
	return r
}

func (d *Device) loadFuncs() error {
	f := &d.fn
	for _, e := range []struct {
		name string
		at   *uintptr
	}{
		{"vkDestroyDevice", &f.destroyDevice},
		{"vkGetDeviceQueue", &f.getDeviceQueue},
		{"vkCreateBuffer", &f.createBuffer},
		{"vkDestroyBuffer", &f.destroyBuffer},
		{"vkGetBufferMemoryRequirements", &f.getBufferMemoryRequirements},
		{"vkAllocateMemory", &f.allocateMemory},
		{"vkFreeMemory", &f.freeMemory},
		{"vkBindBufferMemory", &f.bindBufferMemory},
		{"vkMapMemory", &f.mapMemory},
		{"vkUnmapMemory", &f.unmapMemory},
		{"vkInvalidateMappedMemoryRanges", &f.invalidateMappedMemoryRanges},
		{"vkGetMemoryWin32HandleKHR", &f.getMemoryWin32Handle},
		{"vkCreateCommandPool", &f.createCommandPool},
		{"vkDestroyCommandPool", &f.destroyCommandPool},
		{"vkAllocateCommandBuffers", &f.allocateCommandBuffers},
		{"vkBeginCommandBuffer", &f.beginCommandBuffer},
		{"vkEndCommandBuffer", &f.endCommandBuffer},
		{"vkCmdCopyBuffer", &f.cmdCopyBuffer},
		{"vkCmdFillBuffer", &f.cmdFillBuffer},
		{"vkCmdPipelineBarrier", &f.cmdPipelineBarrier},
		{"vkCreateFence", &f.createFence},
		{"vkDestroyFence", &f.destroyFence},
		{"vkResetFences", &f.resetFences},
		{"vkWaitForFences", &f.waitForFences},
		{"vkQueueSubmit", &f.queueSubmit},
	} {
		if *e.at = procAddr(d.in.getDeviceProcAddr, d.h, e.name); *e.at == 0 {
			return fmt.Errorf("vulkan: the device has no %s", e.name)
		}
	}
	return nil
}

// PhysicalDevice is the physical device the Device was opened on.
func (d *Device) PhysicalDevice() PhysicalDevice { return d.adapter }

// MaxAllocationSize is the largest single allocation the device makes
// (maxMemoryAllocationSize, 2 GiB on the Radeon 8060S).
func (d *Device) MaxAllocationSize() int64 { return d.adapter.MaxAllocationSize }

// LowPriority says the re-check queue runs at the low global priority.
func (d *Device) LowPriority() bool { return d.lowPriority }

// Stats answers the copies submitted, the longest one's time from submit to
// fence, and the current copy size.
func (d *Device) Stats() (copies int, longest time.Duration, copySize int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.copies, d.longest, d.copySize
}

// usable answers why the device takes no more copies, or nil.
func (d *Device) usable() error {
	if d.closed {
		return errors.New("vulkan: the device is closed")
	}
	return d.broken
}

// memoryType is the first memory type in bits with every flag of want.
func (d *Device) memoryType(bits, want uint32) (uint32, bool) {
	for i := uint32(0); i < d.mem.memoryTypeCount && i < 32; i++ {
		if bits&(1<<i) != 0 && d.mem.memoryTypes[i].propertyFlags&want == want {
			return i, true
		}
	}
	return 0, false
}

// newBuffer creates a buffer of size bytes with usage, shared by the
// device's families when external is set, and answers its requirements.
func (d *Device) newBuffer(size uint64, usage uint32, external, shared bool) (uintptr, memoryRequirements, error) {
	var p runtime.Pinner
	defer p.Unpin()
	ci := bufferCreateInfo{sType: stBufferCreateInfo, size: size, usage: usage, sharingMode: sharingExclusive}
	if external {
		ext := &externalMemoryBufferCreateInfo{sType: stExternalMemoryBufferCreateInfo, handleTypes: handleOpaqueWin32}
		p.Pin(ext)
		ci.pNext = unsafe.Pointer(ext)
	}
	if shared && len(d.families) > 1 {
		fams := append([]uint32(nil), d.families...)
		p.Pin(&fams[0])
		ci.sharingMode, ci.queueFamilyIndexCount, ci.pQueueFamilyIndices = sharingConcurrent, uint32(len(fams)), &fams[0]
	}
	var buf uintptr
	if r := call(d.fn.createBuffer, d.h, pin(&p, &ci), 0, pin(&p, &buf)); r != vkSuccess {
		return 0, memoryRequirements{}, vkError("vkCreateBuffer", r)
	}
	var req memoryRequirements
	call(d.fn.getBufferMemoryRequirements, d.h, buf, pin(&p, &req))
	return buf, req, nil
}

// Allocation is one exportable dedicated allocation of the device-local
// type, bound to one buffer of Size bytes.
type Allocation struct {
	d      *Device
	buf    uintptr
	mem    uintptr
	size   int64
	handle windows.Handle
	freed  bool
}

// Allocate makes one exportable OPAQUE_WIN32 allocation of size bytes,
// dedicated, of the first DEVICE_LOCAL memory type the buffer allows, at
// most MaxAllocationSize. Its export carries GENERIC_READ alone, under a
// DACL that lets no handle to it gain more (readOnlyDACL).
func (d *Device) Allocate(size int64) (*Allocation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return nil, err
	}
	if size <= 0 || size > d.adapter.MaxAllocationSize {
		return nil, fmt.Errorf("vulkan: an allocation of %d bytes is outside 1 to %d", size, d.adapter.MaxAllocationSize)
	}
	buf, req, err := d.newBuffer(uint64(size), bufTransferSrc|bufTransferDst|bufStorageBuffer, true, true)
	if err != nil {
		return nil, err
	}
	kind, ok := d.memoryType(req.memoryTypeBits, memDeviceLocal)
	if !ok {
		call(d.fn.destroyBuffer, d.h, buf, 0)
		return nil, fmt.Errorf("vulkan: no device-local memory type in 0x%x", req.memoryTypeBits)
	}
	var p runtime.Pinner
	defer p.Unpin()
	sa, err := readOnlyAttributes(&p)
	if err != nil {
		call(d.fn.destroyBuffer, d.h, buf, 0)
		return nil, err
	}
	access := &exportMemoryWin32HandleInfo{sType: stExportMemoryWin32HandleInfo, pAttributes: unsafe.Pointer(sa), dwAccess: genericRead}
	dedicated := &memoryDedicatedAllocateInfo{sType: stMemoryDedicatedAllocateInfo, pNext: unsafe.Pointer(access), buffer: buf}
	export := &exportMemoryAllocateInfo{sType: stExportMemoryAllocateInfo, pNext: unsafe.Pointer(dedicated), handleTypes: handleOpaqueWin32}
	p.Pin(access)
	p.Pin(dedicated)
	p.Pin(export)
	ai := memoryAllocateInfo{sType: stMemoryAllocateInfo, pNext: unsafe.Pointer(export), allocationSize: req.size, memoryTypeIndex: kind}
	a := &Allocation{d: d, buf: buf, size: size}
	if r := call(d.fn.allocateMemory, d.h, pin(&p, &ai), 0, pin(&p, &a.mem)); r != vkSuccess {
		call(d.fn.destroyBuffer, d.h, buf, 0)
		return nil, vkError("vkAllocateMemory", r)
	}
	if r := call(d.fn.bindBufferMemory, d.h, buf, a.mem, 0); r != vkSuccess {
		call(d.fn.destroyBuffer, d.h, buf, 0)
		call(d.fn.freeMemory, d.h, a.mem, 0)
		return nil, vkError("vkBindBufferMemory", r)
	}
	d.allocs[a] = true
	return a, nil
}

// readOnlyDACL grants the object's owner GENERIC_READ alone through an
// OWNER RIGHTS entry, which also withdraws the owner's implicit READ_CONTROL
// and WRITE_DAC, and grants nobody else anything. A handle exported with
// GENERIC_READ then cannot be duplicated with more access, by the lender or
// by a borrower of the same account: with the default DACL the 8060S driver
// let DuplicateHandle raise it to GENERIC_ALL, GENERIC_WRITE and WRITE_DAC.
// Duplication with DUPLICATE_SAME_ACCESS makes no access check.
const readOnlyDACL = "D:P(A;;GR;;;OW)"

// readOnlyAttributes is the export's SECURITY_ATTRIBUTES with readOnlyDACL,
// pinned with the descriptor for the allocating call.
func readOnlyAttributes(p *runtime.Pinner) (*windows.SecurityAttributes, error) {
	sd, err := windows.SecurityDescriptorFromString(readOnlyDACL)
	if err != nil {
		return nil, fmt.Errorf("vulkan: the export's security descriptor: %w", err)
	}
	p.Pin(sd)
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	p.Pin(sa)
	return sa, nil
}

// Size is the allocation's length in bytes.
func (a *Allocation) Size() int64 { return a.size }

// Export answers the allocation's NT handle, which carries GENERIC_READ
// alone (KIT-MR10). The handle stays the Allocation's and closes at Free;
// the lender places it in a borrower with DuplicateHandle and
// DUPLICATE_SAME_ACCESS, non-inheritable, and never closes it itself.
func (a *Allocation) Export() (uintptr, error) {
	d := a.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if a.freed || d.closed {
		return 0, errors.New("vulkan: the allocation is freed")
	}
	if a.handle != 0 {
		return uintptr(a.handle), nil
	}
	var p runtime.Pinner
	defer p.Unpin()
	gi := memoryGetWin32HandleInfo{sType: stMemoryGetWin32HandleInfo, memory: a.mem, handleType: handleOpaqueWin32}
	var h windows.Handle
	if r := call(d.fn.getMemoryWin32Handle, d.h, pin(&p, &gi), pin(&p, &h)); r != vkSuccess {
		return 0, vkError("vkGetMemoryWin32HandleKHR", r)
	}
	a.handle = h
	return uintptr(h), nil
}

// Free closes the export handle and frees the allocation. An allocation a
// timed-out copy may still touch is left in place, with an error.
func (a *Allocation) Free() error {
	d := a.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if a.freed || d.closed {
		return nil
	}
	if d.upload.pending || d.recheck.pending {
		return errors.New("vulkan: a copy is still pending; the allocation stays until the device closes")
	}
	d.release(a)
	return nil
}

func (d *Device) release(a *Allocation) {
	if a.handle != 0 {
		//unchecked: closing this process's own export handle; borrowers hold their own duplicates
		windows.CloseHandle(a.handle)
		a.handle = 0
	}
	call(d.fn.destroyBuffer, d.h, a.buf, 0)
	call(d.fn.freeMemory, d.h, a.mem, 0)
	a.freed = true
	delete(d.allocs, a)
}

// ready makes the lane's command pool, command buffer, fence and 64 MiB
// staging buffer on first use. The fill lane's staging is host-visible and
// coherent; the check lane's is host-visible and host-cached, coherent when
// the device offers that, and falls back to coherent uncached memory.
func (d *Device) ready(l *lane, upload bool) error {
	if l.data != nil {
		return nil
	}
	var p runtime.Pinner
	defer p.Unpin()
	if l.pool == 0 {
		pci := commandPoolCreateInfo{sType: stCommandPoolCreateInfo, flags: poolResetCommandBuffer, queueFamilyIndex: l.family}
		if r := call(d.fn.createCommandPool, d.h, pin(&p, &pci), 0, pin(&p, &l.pool)); r != vkSuccess {
			return vkError("vkCreateCommandPool", r)
		}
		cai := commandBufferAllocateInfo{sType: stCommandBufferAllocateInfo, commandPool: l.pool, level: commandBufferPrimary, commandBufferCount: 1}
		if r := call(d.fn.allocateCommandBuffers, d.h, pin(&p, &cai), pin(&p, &l.cmd)); r != vkSuccess {
			return vkError("vkAllocateCommandBuffers", r)
		}
		fci := fenceCreateInfo{sType: stFenceCreateInfo}
		if r := call(d.fn.createFence, d.h, pin(&p, &fci), 0, pin(&p, &l.fence)); r != vkSuccess {
			return vkError("vkCreateFence", r)
		}
	}
	usage := uint32(bufTransferDst)
	wants := []uint32{memHostVisible | memHostCached | memHostCoherent, memHostVisible | memHostCached, memHostVisible | memHostCoherent}
	if upload {
		usage = bufTransferSrc
		wants = []uint32{memHostVisible | memHostCoherent}
	}
	if l.buf == 0 {
		buf, req, err := d.newBuffer(maxCopy, usage, false, false)
		if err != nil {
			return err
		}
		l.buf = buf
		kind, found := uint32(0), false
		for _, w := range wants {
			if kind, found = d.memoryType(req.memoryTypeBits, w); found {
				break
			}
		}
		if !found {
			return fmt.Errorf("vulkan: no host-visible memory type for staging in 0x%x", req.memoryTypeBits)
		}
		l.coherent = d.mem.memoryTypes[kind].propertyFlags&memHostCoherent != 0
		ai := memoryAllocateInfo{sType: stMemoryAllocateInfo, allocationSize: req.size, memoryTypeIndex: kind}
		if r := call(d.fn.allocateMemory, d.h, pin(&p, &ai), 0, pin(&p, &l.mem)); r != vkSuccess {
			return vkError("vkAllocateMemory (staging)", r)
		}
		if r := call(d.fn.bindBufferMemory, d.h, l.buf, l.mem, 0); r != vkSuccess {
			return vkError("vkBindBufferMemory (staging)", r)
		}
	}
	var at unsafe.Pointer
	if r := call(d.fn.mapMemory, d.h, l.mem, 0, maxCopy, 0, pin(&p, &at)); r != vkSuccess {
		return vkError("vkMapMemory (staging)", r)
	}
	l.data = unsafe.Slice((*byte)(at), maxCopy)
	return nil
}

// submit records one command buffer on the lane, submits it and waits for
// its fence for at most 1 s. A timeout or a lost device marks the device
// broken; a timed-out submission stays pending.
func (d *Device) submit(l *lane, record func(cmd uintptr, p *runtime.Pinner)) (time.Duration, error) {
	var p runtime.Pinner
	defer p.Unpin()
	fence := l.fence
	if r := call(d.fn.resetFences, d.h, 1, pin(&p, &fence)); r != vkSuccess {
		return 0, d.fail(vkError("vkResetFences", r))
	}
	bi := commandBufferBeginInfo{sType: stCommandBufferBeginInfo, flags: beginOneTimeSubmit}
	if r := call(d.fn.beginCommandBuffer, l.cmd, pin(&p, &bi)); r != vkSuccess {
		return 0, d.fail(vkError("vkBeginCommandBuffer", r))
	}
	record(l.cmd, &p)
	if r := call(d.fn.endCommandBuffer, l.cmd); r != vkSuccess {
		return 0, d.fail(vkError("vkEndCommandBuffer", r))
	}
	cmd := l.cmd
	si := submitInfo{sType: stSubmitInfo, commandBufferCount: 1, pCommandBuffers: &cmd}
	p.Pin(&cmd)
	start := time.Now()
	if r := call(d.fn.queueSubmit, l.queue, 1, pin(&p, &si), l.fence); r != vkSuccess {
		return 0, d.fail(vkError("vkQueueSubmit", r))
	}
	l.pending = true
	r := call(d.fn.waitForFences, d.h, 1, pin(&p, &fence), 1, uintptr(fenceTimeout.Nanoseconds()))
	took := time.Since(start)
	if err := d.waited(l, r); err != nil {
		return took, err
	}
	d.copies++
	d.longest = max(d.longest, took)
	d.copySize = nextCopy(d.copySize, took)
	return took, nil
}

// waited settles a submission's fence wait that answered r. Success ends
// the submission. Any other answer leaves it pending, with its staging, its
// command buffer and its fence possibly still in use by the device, and
// breaks the device: a wait that failed reads as a timeout, since the copy
// may still run, unless the device was lost.
func (d *Device) waited(l *lane, r int32) error {
	switch r {
	case vkSuccess:
		l.pending = false
		return nil
	case vkTimeout:
		return d.fail(ErrTimeout)
	case vkErrorDeviceLost:
		return d.fail(vkError("vkWaitForFences", r))
	default:
		return d.fail(fmt.Errorf("%w (vkWaitForFences answered VkResult %d)", ErrTimeout, r))
	}
}

func (d *Device) fail(err error) error {
	if errors.Is(err, ErrTimeout) || errors.Is(err, ErrDeviceLost) {
		d.broken = err
	}
	return err
}

// copyRegion records one vkCmdCopyBuffer, and for a read-back a barrier
// that makes the transfer's writes visible to the host.
func (d *Device) copyRegion(src, dst uintptr, srcOff, dstOff, n uint64, toHost bool) func(uintptr, *runtime.Pinner) {
	return func(cmd uintptr, p *runtime.Pinner) {
		region := bufferCopy{srcOffset: srcOff, dstOffset: dstOff, size: n}
		call(d.fn.cmdCopyBuffer, cmd, src, dst, 1, pin(p, &region))
		if toHost {
			mb := memoryBarrier{sType: stMemoryBarrier, srcAccessMask: accessWrite, dstAccessMask: accessHostRd}
			call(d.fn.cmdPipelineBarrier, cmd, stageTransfer, stageHost, 0, 1, pin(p, &mb), 0, 0, 0, 0)
		}
	}
}

func (d *Device) owns(a *Allocation) error {
	if a == nil || a.d != d || a.freed {
		return errors.New("vulkan: the allocation is not live on this device")
	}
	return nil
}

// Fill copies the allocation's Size bytes from src at offset at into it,
// through the staging buffer, one copy of at most the device's copy size
// per submission (KIT-MR9). Reads go 8 MiB at a time, eight in flight. Every
// byte uploaded is written to sink first when sink is non-nil (the caller's
// residency.ChunkHasher, positioned at the allocation's offset in the role's
// object), and Fill answers the sha256 of the allocation's bytes: the device
// part's digest.
func (d *Device) Fill(a *Allocation, src io.ReaderAt, at int64, sink io.Writer) ([sha256.Size]byte, error) {
	if a == nil {
		return [sha256.Size]byte{}, errors.New("vulkan: the allocation is not live on this device")
	}
	return d.FillRange(a, 0, a.size, src, at, sink)
}

// FillRange copies n bytes from src at offset at into the allocation from
// its byte off, as Fill does for the whole allocation, and answers the
// sha256 of those bytes. The lender refills one damaged chunk with it
// (KIT-MR11).
func (d *Device) FillRange(a *Allocation, off, n int64, src io.ReaderAt, at int64, sink io.Writer) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return sum, err
	}
	if err := d.owns(a); err != nil {
		return sum, err
	}
	if off < 0 || n < 0 || off > a.size || n > a.size-off {
		return sum, fmt.Errorf("vulkan: bytes %d+%d lie outside the allocation's %d", off, n, a.size)
	}
	if at < 0 || at > 1<<62-n {
		return sum, fmt.Errorf("vulkan: a fill from offset %d is out of range", at)
	}
	if err := d.ready(d.upload, true); err != nil {
		return sum, err
	}
	if d.block == nil {
		d.block = make([]byte, maxCopy)
	}
	h := sha256.New()
	for done := int64(0); done < n; {
		m := min(d.copySize, n-done)
		b := d.block[:m]
		if err := readBlock(src, b, at+done); err != nil {
			return sum, fmt.Errorf("vulkan: reading %d bytes at %d: %w", m, at+done, err)
		}
		h.Write(b)
		if sink != nil {
			if _, err := sink.Write(b); err != nil {
				return sum, err
			}
		}
		copy(d.upload.data, b)
		if _, err := d.submit(d.upload, d.copyRegion(d.upload.buf, a.buf, 0, uint64(off+done), uint64(m), false)); err != nil {
			return sum, err
		}
		done += m
	}
	h.Sum(sum[:0])
	return sum, nil
}

// Upload copies b into the allocation from its byte off through the
// staging buffer, one copy of at most the device's copy size per
// submission, as FillRange does. The caller has read and hashed b; Upload
// reads no file and hashes nothing, so a lender that reads and hashes on
// several goroutines keeps the device's one copy lane busy.
func (d *Device) Upload(a *Allocation, off int64, b []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return err
	}
	if err := d.owns(a); err != nil {
		return err
	}
	n := int64(len(b))
	if off < 0 || off > a.size || n > a.size-off {
		return fmt.Errorf("vulkan: bytes %d+%d lie outside the allocation's %d", off, n, a.size)
	}
	if err := d.ready(d.upload, true); err != nil {
		return err
	}
	for done := int64(0); done < n; {
		m := min(d.copySize, n-done)
		copy(d.upload.data, b[done:done+m])
		if _, err := d.submit(d.upload, d.copyRegion(d.upload.buf, a.buf, 0, uint64(off+done), uint64(m), false)); err != nil {
			return err
		}
		done += m
	}
	return nil
}

// readBlock reads len(b) bytes at off from src, 8 MiB per ReadAt, all in
// flight at once (eight for a 64 MiB block).
func readBlock(src io.ReaderAt, b []byte, off int64) error {
	const piece = 8 << 20
	var wg sync.WaitGroup
	errs := make([]error, (len(b)+piece-1)/piece)
	for i := range errs {
		lo, hi := i*piece, min((i+1)*piece, len(b))
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := src.ReadAt(b[lo:hi], off+int64(lo))
			switch {
			case n == hi-lo:
				err = nil
			case err == nil || err == io.EOF:
				err = io.ErrUnexpectedEOF
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// ReadBack copies n bytes from offset off of the allocation to w through the
// host-cached staging buffer, on the re-check queue, one copy of at most the
// device's copy size at a time (KIT-MR11). w receives each copy's bytes in
// order; the caller hashes them per chunk.
func (d *Device) ReadBack(a *Allocation, off, n int64, w io.Writer) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return err
	}
	if err := d.owns(a); err != nil {
		return err
	}
	if off < 0 || n < 0 || off > a.size || n > a.size-off {
		return fmt.Errorf("vulkan: bytes %d+%d lie outside the allocation's %d", off, n, a.size)
	}
	if err := d.ready(d.recheck, false); err != nil {
		return err
	}
	var p runtime.Pinner
	defer p.Unpin()
	for done := int64(0); done < n; {
		m := min(d.copySize, n-done)
		if _, err := d.submit(d.recheck, d.copyRegion(a.buf, d.recheck.buf, uint64(off+done), 0, uint64(m), true)); err != nil {
			return err
		}
		if !d.recheck.coherent {
			rg := mappedMemoryRange{sType: stMappedMemoryRange, memory: d.recheck.mem, size: wholeSize}
			if r := call(d.fn.invalidateMappedMemoryRanges, d.h, 1, pin(&p, &rg)); r != vkSuccess {
				return vkError("vkInvalidateMappedMemoryRanges", r)
			}
		}
		if _, err := w.Write(d.recheck.data[:m]); err != nil {
			return err
		}
		done += m
	}
	return nil
}

// Close frees every allocation still live, the staging buffers and the
// device. A copy that timed out gets one more 1 s fence wait; when it is
// still pending, everything stays in place for the process's life and Close
// says so.
func (d *Device) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	var p runtime.Pinner
	defer p.Unpin()
	for _, l := range []*lane{d.upload, d.recheck} {
		if l.pending && !errors.Is(d.broken, ErrDeviceLost) {
			fence := l.fence
			if r := call(d.fn.waitForFences, d.h, 1, pin(&p, &fence), 1, uintptr(fenceTimeout.Nanoseconds())); r == vkSuccess {
				l.pending = false
			}
		}
		if l.pending && !errors.Is(d.broken, ErrDeviceLost) {
			return errors.New("vulkan: a copy is still pending; the device and its allocations stay for the process's life")
		}
	}
	for a := range d.allocs {
		d.release(a)
	}
	for _, l := range []*lane{d.upload, d.recheck} {
		if l.data != nil {
			call(d.fn.unmapMemory, d.h, l.mem)
		}
		if l.buf != 0 {
			call(d.fn.destroyBuffer, d.h, l.buf, 0)
		}
		if l.mem != 0 {
			call(d.fn.freeMemory, d.h, l.mem, 0)
		}
		if l.fence != 0 {
			call(d.fn.destroyFence, d.h, l.fence, 0)
		}
		if l.pool != 0 {
			call(d.fn.destroyCommandPool, d.h, l.pool, 0)
		}
	}
	call(d.fn.destroyDevice, d.h, 0)
	d.in.close()
	return nil
}
