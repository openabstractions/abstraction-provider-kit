//go:build windows && (amd64 || arm64)

package vulkan

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A borrower that holds a read-only device part could import it with an
// export chain and export it again with GENERIC_ALL, then import that new
// handle and write: KIT-MR10 says no writable device handle exists in any
// process. The child plays such a borrower; the exporter's bytes must stay
// as filled.
func TestLiveReadOnlyImportCannotBeReExportedWritable(t *testing.T) {
	if os.Getenv(liveEnv) != "1" {
		t.Skip("set " + liveEnv + "=1 to run on the GPU (one 4 MiB allocation, one copy at a time)")
	}
	const size = 4 << 20
	object := make([]byte, size)
	pattern(object, 11)

	gpuLock(t, "residency/vulkan live test: re-export of a read-only import (4 MiB)")

	adapters, err := PhysicalDevices()
	if err != nil {
		t.Fatal(err)
	}
	var pick *PhysicalDevice
	for i := range adapters {
		a := adapters[i]
		if a.LUIDValid && (pick == nil || (a.VendorID == 0x1002 && pick.VendorID != 0x1002)) {
			pick = &adapters[i]
		}
	}
	if pick == nil {
		t.Skip("no Vulkan adapter states a LUID")
	}
	d, err := Open(pick.LUID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	}()
	a, err := d.Allocate(size)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Fill(a, bytes.NewReader(object), 0, nil); err != nil {
		t.Fatal(err)
	}
	h, err := a.Export()
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), reexportChildEnv+"=1", childSpecEnv+"="+hex.EncodeToString(pick.LUID[:])+";"+strconv.Itoa(size))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	proc, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE, false, uint32(cmd.Process.Pid))
	if err != nil {
		cmd.Process.Kill()
		t.Fatal(err)
	}
	var dup windows.Handle
	err = windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(h), proc, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS)
	windows.CloseHandle(proc)
	if err != nil {
		cmd.Process.Kill()
		t.Fatal(err)
	}
	fmt.Fprintln(stdin, uint64(dup))
	stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-time.After(60 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("the re-exporting child did not finish in 60 s:\n%s", out.String())
	}
	t.Logf("child:\n%s", out.String())
	if path := os.Getenv("OA_VULKAN_REEXPORT_OUT"); path != "" {
		if werr := os.WriteFile(path, out.Bytes(), 0o600); werr != nil {
			t.Error(werr)
		}
	}
	if err != nil {
		t.Fatalf("the re-exporting child: %v", err)
	}
	var back bytes.Buffer
	if err := d.ReadBack(a, 0, probeBytes, &back); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back.Bytes(), object[:probeBytes]) {
		t.Fatal("a write through a re-export of a read-only import reached the exporter")
	}
}

// reexportChild imports its parent's read-only handle with an export chain
// asking GENERIC_ALL, exports it again, imports that export and writes
// through it from the GPU. Each step the driver refuses ends the attempt;
// the child exits 0 either way and prints what happened.
func reexportChild() int {
	fail := func(format string, args ...any) int {
		fmt.Printf("child: "+format+"\n", args...)
		return 1
	}
	spec := strings.Split(os.Getenv(childSpecEnv), ";")
	if len(spec) != 2 {
		return fail("bad spec %q", spec)
	}
	raw, err := hex.DecodeString(spec[0])
	if err != nil || len(raw) != 8 {
		return fail("bad LUID %q", spec[0])
	}
	var luid [8]byte
	copy(luid[:], raw)
	size, _ := strconv.ParseInt(spec[1], 10, 64)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return fail("reading the handle: %v", err)
	}
	hv, err := strconv.ParseUint(strings.TrimSpace(line), 10, 64)
	if err != nil {
		return fail("bad handle %q", line)
	}
	d, err := Open(luid)
	if err != nil {
		return fail("open: %v", err)
	}
	defer d.Close()
	first, err := d.importExportable(uintptr(hv), size)
	//unchecked: the child's copy of the lent handle
	windows.CloseHandle(windows.Handle(hv))
	if err != nil {
		fmt.Printf("child: the import with an export chain was refused: %v\n", err)
		return 0
	}
	again, err := first.Export()
	if err != nil {
		fmt.Printf("child: the re-export was refused: %v\n", err)
		return 0
	}
	if again == 0 {
		// The 8060S driver (0x80018b) answers VK_SUCCESS with no handle.
		fmt.Println("child: the re-export answered no handle")
		return 0
	}
	fmt.Printf("child: re-exported as handle %d\n", again)
	second, err := d.importAllocation(again, size)
	if err != nil {
		fmt.Printf("child: the re-export did not import: %v\n", err)
		return 0
	}
	if err := d.writeProbe(second); err != nil {
		return fail("write probe: %v", err)
	}
	fmt.Println("child: write probe through the re-export submitted and completed")
	return 0
}

// importExportable imports handle as importAllocation does, with an export
// chain asking GENERIC_ALL under the default DACL, as a borrower that tries
// to turn its read-only part into a writable handle would.
func (d *Device) importExportable(handle uintptr, size int64) (*Allocation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	buf, req, err := d.newBuffer(uint64(size), bufTransferSrc|bufTransferDst|bufStorageBuffer, true, true)
	if err != nil {
		return nil, err
	}
	kind, ok := d.memoryType(req.memoryTypeBits, memDeviceLocal)
	if !ok {
		call(d.fn.destroyBuffer, d.h, buf, 0)
		return nil, fmt.Errorf("no device-local type for the import")
	}
	var p runtime.Pinner
	defer p.Unpin()
	access := &exportMemoryWin32HandleInfo{sType: stExportMemoryWin32HandleInfo, dwAccess: 0x10000000}
	export := &exportMemoryAllocateInfo{sType: stExportMemoryAllocateInfo, pNext: unsafe.Pointer(access), handleTypes: handleOpaqueWin32}
	imp := &importMemoryWin32HandleInfo{sType: stImportMemoryWin32HandleInfo, pNext: unsafe.Pointer(export), handleType: handleOpaqueWin32, handle: handle}
	ded := &memoryDedicatedAllocateInfo{sType: stMemoryDedicatedAllocateInfo, pNext: unsafe.Pointer(imp), buffer: buf}
	p.Pin(access)
	p.Pin(export)
	p.Pin(imp)
	p.Pin(ded)
	ai := memoryAllocateInfo{sType: stMemoryAllocateInfo, pNext: unsafe.Pointer(ded), allocationSize: req.size, memoryTypeIndex: kind}
	a := &Allocation{d: d, buf: buf, size: size}
	if r := call(d.fn.allocateMemory, d.h, pin(&p, &ai), 0, pin(&p, &a.mem)); r != vkSuccess {
		call(d.fn.destroyBuffer, d.h, buf, 0)
		return nil, vkError("vkAllocateMemory (import with export)", r)
	}
	if r := call(d.fn.bindBufferMemory, d.h, buf, a.mem, 0); r != vkSuccess {
		call(d.fn.destroyBuffer, d.h, buf, 0)
		call(d.fn.freeMemory, d.h, a.mem, 0)
		return nil, vkError("vkBindBufferMemory (import with export)", r)
	}
	d.allocs[a] = true
	return a, nil
}
