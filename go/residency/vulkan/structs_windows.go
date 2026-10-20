//go:build windows && (amd64 || arm64)

package vulkan

import "unsafe"

// The Vulkan structures this package passes, laid out as the 64-bit C
// headers lay them out (Vulkan SDK 1.4.357; sizes and offsets are pinned in
// layout_windows_test.go). Go aligns uint32 to 4 and uint64 and pointers to
// 8, as the C ABI of windows/amd64 and windows/arm64 does. Handles are
// uintptr: dispatchable handles are pointers, and non-dispatchable ones are
// pointers on 64-bit targets. Pointer members are Go pointers or
// unsafe.Pointer; every object one points at is pinned with runtime.Pinner
// for the call that reads it.

const (
	stApplicationInfo                = 0
	stInstanceCreateInfo             = 1
	stDeviceQueueCreateInfo          = 2
	stDeviceCreateInfo               = 3
	stSubmitInfo                     = 4
	stMemoryAllocateInfo             = 5
	stMappedMemoryRange              = 6
	stFenceCreateInfo                = 8
	stBufferCreateInfo               = 12
	stCommandPoolCreateInfo          = 39
	stCommandBufferAllocateInfo      = 40
	stCommandBufferBeginInfo         = 42
	stMemoryBarrier                  = 46
	stPhysicalDeviceProperties2      = 1000059001
	stPhysicalDeviceExternalBuffer   = 1000071002
	stExternalBufferProperties       = 1000071003
	stPhysicalDeviceIDProperties     = 1000071004
	stExternalMemoryBufferCreateInfo = 1000072000
	stExportMemoryAllocateInfo       = 1000072002
	stImportMemoryWin32HandleInfo    = 1000073000
	stExportMemoryWin32HandleInfo    = 1000073001
	stMemoryGetWin32HandleInfo       = 1000073003
	stMemoryDedicatedAllocateInfo    = 1000127001
	stPhysicalDeviceMaintenance3     = 1000168000
	stQueueGlobalPriorityCreateInfo  = 1000174000
)

const (
	vkSuccess           = 0
	vkTimeout           = 2
	vkIncomplete        = 5
	vkErrorDeviceLost   = -4
	vkErrorInitFailed   = -3
	vkErrorNotPermitted = -1000174001

	apiVersion11 = 1<<22 | 1<<12

	handleOpaqueWin32 = 0x2

	externalExportable = 0x2
	externalImportable = 0x4

	queueGraphics = 0x1
	queueCompute  = 0x2
	queueTransfer = 0x4

	globalPriorityLow = 128

	memDeviceLocal  = 0x1
	memHostVisible  = 0x2
	memHostCoherent = 0x4
	memHostCached   = 0x8

	bufTransferSrc   = 0x1
	bufTransferDst   = 0x2
	bufStorageBuffer = 0x20

	sharingExclusive  = 0
	sharingConcurrent = 1

	poolResetCommandBuffer = 0x2
	commandBufferPrimary   = 0
	beginOneTimeSubmit     = 0x1

	stageTransfer = 0x1000
	stageHost     = 0x4000
	accessWrite   = 0x1000 // VK_ACCESS_TRANSFER_WRITE_BIT
	accessHostRd  = 0x2000 // VK_ACCESS_HOST_READ_BIT

	wholeSize = ^uint64(0)

	genericRead = 0x80000000
)

type applicationInfo struct {
	sType              uint32
	pNext              unsafe.Pointer
	pApplicationName   *byte
	applicationVersion uint32
	pEngineName        *byte
	engineVersion      uint32
	apiVersion         uint32
}

type instanceCreateInfo struct {
	sType                   uint32
	pNext                   unsafe.Pointer
	flags                   uint32
	pApplicationInfo        *applicationInfo
	enabledLayerCount       uint32
	ppEnabledLayerNames     **byte
	enabledExtensionCount   uint32
	ppEnabledExtensionNames **byte
}

type physicalDeviceProperties struct {
	apiVersion        uint32
	driverVersion     uint32
	vendorID          uint32
	deviceID          uint32
	deviceType        uint32
	deviceName        [256]byte
	pipelineCacheUUID [16]byte
	limits            [63]uint64 // VkPhysicalDeviceLimits, 504 bytes, unread
	sparseProperties  [5]uint32
}

type physicalDeviceProperties2 struct {
	sType      uint32
	pNext      unsafe.Pointer
	properties physicalDeviceProperties
}

type physicalDeviceIDProperties struct {
	sType           uint32
	pNext           unsafe.Pointer
	deviceUUID      [16]byte
	driverUUID      [16]byte
	deviceLUID      [8]byte
	deviceNodeMask  uint32
	deviceLUIDValid uint32
}

type physicalDeviceMaintenance3Properties struct {
	sType                   uint32
	pNext                   unsafe.Pointer
	maxPerSetDescriptors    uint32
	maxMemoryAllocationSize uint64
}

type memoryType struct {
	propertyFlags uint32
	heapIndex     uint32
}

type memoryHeap struct {
	size  uint64
	flags uint32
}

type physicalDeviceMemoryProperties struct {
	memoryTypeCount uint32
	memoryTypes     [32]memoryType
	memoryHeapCount uint32
	memoryHeaps     [16]memoryHeap
}

type queueFamilyProperties struct {
	queueFlags                  uint32
	queueCount                  uint32
	timestampValidBits          uint32
	minImageTransferGranularity [3]uint32
}

type extensionProperties struct {
	extensionName [256]byte
	specVersion   uint32
}

type deviceQueueCreateInfo struct {
	sType            uint32
	pNext            unsafe.Pointer
	flags            uint32
	queueFamilyIndex uint32
	queueCount       uint32
	pQueuePriorities *float32
}

type deviceQueueGlobalPriorityCreateInfo struct {
	sType          uint32
	pNext          unsafe.Pointer
	globalPriority uint32
}

type deviceCreateInfo struct {
	sType                   uint32
	pNext                   unsafe.Pointer
	flags                   uint32
	queueCreateInfoCount    uint32
	pQueueCreateInfos       *deviceQueueCreateInfo
	enabledLayerCount       uint32
	ppEnabledLayerNames     **byte
	enabledExtensionCount   uint32
	ppEnabledExtensionNames **byte
	pEnabledFeatures        unsafe.Pointer
}

type bufferCreateInfo struct {
	sType                 uint32
	pNext                 unsafe.Pointer
	flags                 uint32
	size                  uint64
	usage                 uint32
	sharingMode           uint32
	queueFamilyIndexCount uint32
	pQueueFamilyIndices   *uint32
}

type externalMemoryBufferCreateInfo struct {
	sType       uint32
	pNext       unsafe.Pointer
	handleTypes uint32
}

type memoryRequirements struct {
	size           uint64
	alignment      uint64
	memoryTypeBits uint32
}

type memoryAllocateInfo struct {
	sType           uint32
	pNext           unsafe.Pointer
	allocationSize  uint64
	memoryTypeIndex uint32
}

type exportMemoryAllocateInfo struct {
	sType       uint32
	pNext       unsafe.Pointer
	handleTypes uint32
}

type exportMemoryWin32HandleInfo struct {
	sType       uint32
	pNext       unsafe.Pointer
	pAttributes unsafe.Pointer
	dwAccess    uint32
	name        *uint16
}

type importMemoryWin32HandleInfo struct {
	sType      uint32
	pNext      unsafe.Pointer
	handleType uint32
	handle     uintptr
	name       *uint16
}

type memoryGetWin32HandleInfo struct {
	sType      uint32
	pNext      unsafe.Pointer
	memory     uintptr
	handleType uint32
}

type memoryDedicatedAllocateInfo struct {
	sType  uint32
	pNext  unsafe.Pointer
	image  uintptr
	buffer uintptr
}

type physicalDeviceExternalBufferInfo struct {
	sType      uint32
	pNext      unsafe.Pointer
	flags      uint32
	usage      uint32
	handleType uint32
}

type externalBufferProperties struct {
	sType                         uint32
	pNext                         unsafe.Pointer
	externalMemoryFeatures        uint32
	exportFromImportedHandleTypes uint32
	compatibleHandleTypes         uint32
}

type commandPoolCreateInfo struct {
	sType            uint32
	pNext            unsafe.Pointer
	flags            uint32
	queueFamilyIndex uint32
}

type commandBufferAllocateInfo struct {
	sType              uint32
	pNext              unsafe.Pointer
	commandPool        uintptr
	level              uint32
	commandBufferCount uint32
}

type commandBufferBeginInfo struct {
	sType            uint32
	pNext            unsafe.Pointer
	flags            uint32
	pInheritanceInfo unsafe.Pointer
}

type bufferCopy struct {
	srcOffset uint64
	dstOffset uint64
	size      uint64
}

type memoryBarrier struct {
	sType         uint32
	pNext         unsafe.Pointer
	srcAccessMask uint32
	dstAccessMask uint32
}

type fenceCreateInfo struct {
	sType uint32
	pNext unsafe.Pointer
	flags uint32
}

type submitInfo struct {
	sType                uint32
	pNext                unsafe.Pointer
	waitSemaphoreCount   uint32
	pWaitSemaphores      *uintptr
	pWaitDstStageMask    *uint32
	commandBufferCount   uint32
	pCommandBuffers      *uintptr
	signalSemaphoreCount uint32
	pSignalSemaphores    *uintptr
}

type mappedMemoryRange struct {
	sType  uint32
	pNext  unsafe.Pointer
	memory uintptr
	offset uint64
	size   uint64
}
