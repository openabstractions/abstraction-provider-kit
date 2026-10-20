//go:build windows && (amd64 || arm64)

package vulkan

import (
	"testing"
	"unsafe"
)

// The structures match the 64-bit C layout, as the Vulkan SDK 1.4.357
// headers compiled with gcc for windows/amd64 state it (sizeof and offsetof
// of each structure and of the members past its first padding).
func TestStructuresMatchTheCLayout(t *testing.T) {
	var (
		app applicationInfo
		ici instanceCreateInfo
		pdp physicalDeviceProperties
		p2  physicalDeviceProperties2
		id  physicalDeviceIDProperties
		m3  physicalDeviceMaintenance3Properties
		mp  physicalDeviceMemoryProperties
		qf  queueFamilyProperties
		ep  extensionProperties
		dq  deviceQueueCreateInfo
		gp  deviceQueueGlobalPriorityCreateInfo
		dci deviceCreateInfo
		bci bufferCreateInfo
		emb externalMemoryBufferCreateInfo
		req memoryRequirements
		mai memoryAllocateInfo
		ema exportMemoryAllocateInfo
		ewh exportMemoryWin32HandleInfo
		iwh importMemoryWin32HandleInfo
		gwh memoryGetWin32HandleInfo
		ded memoryDedicatedAllocateInfo
		ebi physicalDeviceExternalBufferInfo
		ebp externalBufferProperties
		pci commandPoolCreateInfo
		cai commandBufferAllocateInfo
		cbi commandBufferBeginInfo
		bc  bufferCopy
		mb  memoryBarrier
		fci fenceCreateInfo
		si  submitInfo
		mmr mappedMemoryRange
	)
	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"VkApplicationInfo", unsafe.Sizeof(app), 48},
		{"VkApplicationInfo.apiVersion", unsafe.Offsetof(app.apiVersion), 44},
		{"VkInstanceCreateInfo", unsafe.Sizeof(ici), 64},
		{"VkInstanceCreateInfo.ppEnabledExtensionNames", unsafe.Offsetof(ici.ppEnabledExtensionNames), 56},
		{"VkPhysicalDeviceProperties", unsafe.Sizeof(pdp), 824},
		{"VkPhysicalDeviceProperties.deviceName", unsafe.Offsetof(pdp.deviceName), 20},
		{"VkPhysicalDeviceProperties.limits", unsafe.Offsetof(pdp.limits), 296},
		{"VkPhysicalDeviceProperties.sparseProperties", unsafe.Offsetof(pdp.sparseProperties), 800},
		{"VkPhysicalDeviceProperties2", unsafe.Sizeof(p2), 840},
		{"VkPhysicalDeviceIDProperties", unsafe.Sizeof(id), 64},
		{"VkPhysicalDeviceIDProperties.deviceLUID", unsafe.Offsetof(id.deviceLUID), 48},
		{"VkPhysicalDeviceIDProperties.deviceLUIDValid", unsafe.Offsetof(id.deviceLUIDValid), 60},
		{"VkPhysicalDeviceMaintenance3Properties", unsafe.Sizeof(m3), 32},
		{"VkPhysicalDeviceMaintenance3Properties.maxMemoryAllocationSize", unsafe.Offsetof(m3.maxMemoryAllocationSize), 24},
		{"VkPhysicalDeviceMemoryProperties", unsafe.Sizeof(mp), 520},
		{"VkPhysicalDeviceMemoryProperties.memoryHeapCount", unsafe.Offsetof(mp.memoryHeapCount), 260},
		{"VkPhysicalDeviceMemoryProperties.memoryHeaps", unsafe.Offsetof(mp.memoryHeaps), 264},
		{"VkQueueFamilyProperties", unsafe.Sizeof(qf), 24},
		{"VkExtensionProperties", unsafe.Sizeof(ep), 260},
		{"VkDeviceQueueCreateInfo", unsafe.Sizeof(dq), 40},
		{"VkDeviceQueueCreateInfo.pQueuePriorities", unsafe.Offsetof(dq.pQueuePriorities), 32},
		{"VkDeviceQueueGlobalPriorityCreateInfoKHR", unsafe.Sizeof(gp), 24},
		{"VkDeviceCreateInfo", unsafe.Sizeof(dci), 72},
		{"VkDeviceCreateInfo.ppEnabledExtensionNames", unsafe.Offsetof(dci.ppEnabledExtensionNames), 56},
		{"VkDeviceCreateInfo.pEnabledFeatures", unsafe.Offsetof(dci.pEnabledFeatures), 64},
		{"VkBufferCreateInfo", unsafe.Sizeof(bci), 56},
		{"VkBufferCreateInfo.size", unsafe.Offsetof(bci.size), 24},
		{"VkBufferCreateInfo.usage", unsafe.Offsetof(bci.usage), 32},
		{"VkBufferCreateInfo.pQueueFamilyIndices", unsafe.Offsetof(bci.pQueueFamilyIndices), 48},
		{"VkExternalMemoryBufferCreateInfo", unsafe.Sizeof(emb), 24},
		{"VkMemoryRequirements", unsafe.Sizeof(req), 24},
		{"VkMemoryAllocateInfo", unsafe.Sizeof(mai), 32},
		{"VkMemoryAllocateInfo.memoryTypeIndex", unsafe.Offsetof(mai.memoryTypeIndex), 24},
		{"VkExportMemoryAllocateInfo", unsafe.Sizeof(ema), 24},
		{"VkExportMemoryWin32HandleInfoKHR", unsafe.Sizeof(ewh), 40},
		{"VkExportMemoryWin32HandleInfoKHR.dwAccess", unsafe.Offsetof(ewh.dwAccess), 24},
		{"VkExportMemoryWin32HandleInfoKHR.name", unsafe.Offsetof(ewh.name), 32},
		{"VkImportMemoryWin32HandleInfoKHR", unsafe.Sizeof(iwh), 40},
		{"VkImportMemoryWin32HandleInfoKHR.handle", unsafe.Offsetof(iwh.handle), 24},
		{"VkMemoryGetWin32HandleInfoKHR", unsafe.Sizeof(gwh), 32},
		{"VkMemoryGetWin32HandleInfoKHR.handleType", unsafe.Offsetof(gwh.handleType), 24},
		{"VkMemoryDedicatedAllocateInfo", unsafe.Sizeof(ded), 32},
		{"VkMemoryDedicatedAllocateInfo.buffer", unsafe.Offsetof(ded.buffer), 24},
		{"VkPhysicalDeviceExternalBufferInfo", unsafe.Sizeof(ebi), 32},
		{"VkPhysicalDeviceExternalBufferInfo.handleType", unsafe.Offsetof(ebi.handleType), 24},
		{"VkExternalBufferProperties", unsafe.Sizeof(ebp), 32},
		{"VkExternalBufferProperties.externalMemoryProperties", unsafe.Offsetof(ebp.externalMemoryFeatures), 16},
		{"VkCommandPoolCreateInfo", unsafe.Sizeof(pci), 24},
		{"VkCommandBufferAllocateInfo", unsafe.Sizeof(cai), 32},
		{"VkCommandBufferAllocateInfo.commandBufferCount", unsafe.Offsetof(cai.commandBufferCount), 28},
		{"VkCommandBufferBeginInfo", unsafe.Sizeof(cbi), 32},
		{"VkBufferCopy", unsafe.Sizeof(bc), 24},
		{"VkMemoryBarrier", unsafe.Sizeof(mb), 24},
		{"VkMemoryBarrier.dstAccessMask", unsafe.Offsetof(mb.dstAccessMask), 20},
		{"VkFenceCreateInfo", unsafe.Sizeof(fci), 24},
		{"VkSubmitInfo", unsafe.Sizeof(si), 72},
		{"VkSubmitInfo.pCommandBuffers", unsafe.Offsetof(si.pCommandBuffers), 48},
		{"VkSubmitInfo.pSignalSemaphores", unsafe.Offsetof(si.pSignalSemaphores), 64},
		{"VkMappedMemoryRange", unsafe.Sizeof(mmr), 40},
		{"VkMappedMemoryRange.size", unsafe.Offsetof(mmr.size), 32},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, the C layout is %d", c.name, c.got, c.want)
		}
	}
}

// The fill family copies; the re-check family is another one, a
// transfer-only family first.
func TestTheRecheckQueueIsAnotherFamilyTransferOnlyFirst(t *testing.T) {
	amd := []queueFamilyProperties{
		{queueFlags: queueGraphics | queueCompute | queueTransfer, queueCount: 1},
		{queueFlags: queueCompute | queueTransfer, queueCount: 4},
		{queueFlags: queueTransfer, queueCount: 2},
	}
	if fill, check := familiesOf(amd); fill != 0 || check != 2 {
		t.Fatalf("fill %d check %d, want 0 and 2", fill, check)
	}
	if fill, check := familiesOf(amd[:2]); fill != 0 || check != 1 {
		t.Fatalf("fill %d check %d, want 0 and 1", fill, check)
	}
	if fill, check := familiesOf(amd[:1]); fill != 0 || check != 0 {
		t.Fatalf("fill %d check %d, want 0 and 0", fill, check)
	}
	if fill, _ := familiesOf([]queueFamilyProperties{{queueFlags: 0x8, queueCount: 1}}); fill != -1 {
		t.Fatalf("a sparse-only family was picked: %d", fill)
	}
}
