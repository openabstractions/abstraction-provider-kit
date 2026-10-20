//go:build windows && (amd64 || arm64)

package vulkan

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-provider-kit/go/residency"
	"golang.org/x/sys/windows"
)

// liveEnv gates the tests that use the GPU. They allocate at most 256 MiB,
// keep every submission one copy of at most 64 MiB, and stop at the first
// timeout or lost device.
const liveEnv = "OA_LIVE_VULKAN"

const (
	childSpecEnv = "OA_VULKAN_CHILD_SPEC"
	probeBytes   = 64 << 10
	probeWord    = 0xDEADBEEF
)

// importAllocation imports an NT handle of OPAQUE_WIN32 memory another
// process exported, as a dedicated allocation of size bytes. Tests use it to
// play the borrower; nothing in production imports. The handle stays the
// caller's.
func (d *Device) importAllocation(handle uintptr, size int64) (*Allocation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	buf, req, err := d.newBuffer(uint64(size), bufTransferSrc|bufTransferDst|bufStorageBuffer, true, true)
	if err != nil {
		return nil, err
	}
	kind, ok := d.memoryType(req.memoryTypeBits, memDeviceLocal)
	if !ok {
		call(d.fn.destroyBuffer, d.h, buf, 0)
		return nil, errors.New("no device-local type for the import")
	}
	var p runtime.Pinner
	defer p.Unpin()
	imp := &importMemoryWin32HandleInfo{sType: stImportMemoryWin32HandleInfo, handleType: handleOpaqueWin32, handle: handle}
	ded := &memoryDedicatedAllocateInfo{sType: stMemoryDedicatedAllocateInfo, pNext: unsafe.Pointer(imp), buffer: buf}
	p.Pin(imp)
	p.Pin(ded)
	ai := memoryAllocateInfo{sType: stMemoryAllocateInfo, pNext: unsafe.Pointer(ded), allocationSize: req.size, memoryTypeIndex: kind}
	a := &Allocation{d: d, buf: buf, size: size}
	if r := call(d.fn.allocateMemory, d.h, pin(&p, &ai), 0, pin(&p, &a.mem)); r != vkSuccess {
		call(d.fn.destroyBuffer, d.h, buf, 0)
		return nil, vkError("vkAllocateMemory (import)", r)
	}
	if r := call(d.fn.bindBufferMemory, d.h, buf, a.mem, 0); r != vkSuccess {
		call(d.fn.destroyBuffer, d.h, buf, 0)
		call(d.fn.freeMemory, d.h, a.mem, 0)
		return nil, vkError("vkBindBufferMemory (import)", r)
	}
	d.allocs[a] = true
	return a, nil
}

// writeProbe fills the first 64 KiB of a from the GPU: one vkCmdFillBuffer.
func (d *Device) writeProbe(a *Allocation) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return err
	}
	if err := d.ready(d.upload, true); err != nil {
		return err
	}
	_, err := d.submit(d.upload, func(cmd uintptr, _ *runtime.Pinner) {
		call(d.fn.cmdFillBuffer, cmd, a.buf, 0, probeBytes, probeWord)
	})
	return err
}

// segment is one stretch of the role's object and where its bytes are read:
// the file for the header, an allocation for a device part.
type segment struct {
	off, n int64
	a      *Allocation
}

// feed writes the object's bytes [lo, hi) to w in order, reading each
// segment from its allocation or from the file.
func feed(w io.Writer, file *os.File, segs []segment, lo, hi int64) error {
	for _, s := range segs {
		from, to := max(lo, s.off), min(hi, s.off+s.n)
		if from >= to {
			continue
		}
		if s.a == nil {
			if _, err := io.Copy(w, io.NewSectionReader(file, from, to-from)); err != nil {
				return err
			}
			continue
		}
		if err := s.a.d.ReadBack(s.a, from-s.off, to-from, w); err != nil {
			return err
		}
	}
	return nil
}

func chunkDigests(file *os.File, segs []segment, size int64) ([][sha256.Size]byte, error) {
	h, err := residency.NewChunkHasher(0)
	if err != nil {
		return nil, err
	}
	if err := feed(h, file, segs, 0, size); err != nil {
		return nil, err
	}
	_, chunks := h.Sum()
	return chunks, nil
}

// gpuLock takes the worktree's GPU lock file exclusively, waiting while
// another worker holds it, and removes it when the test ends.
func gpuLock(t *testing.T, purpose string) {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no worktree root above the test's folder")
		}
		dir = parent
	}
	lock := filepath.Join(dir, ".forks", "gpu.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Minute)
	for {
		f, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			fmt.Fprintf(f, "%s (pid %d, %s)\n", purpose, os.Getpid(), time.Now().Format(time.RFC3339))
			f.Close()
			t.Cleanup(func() { os.Remove(lock) })
			return
		}
		if !errors.Is(err, os.ErrExist) || time.Now().After(deadline) {
			t.Fatalf("GPU lock %s: %v", lock, err)
		}
		time.Sleep(5 * time.Second)
	}
}

func pattern(b []byte, seed uint64) {
	x := seed
	for i := 0; i+8 <= len(b); i += 8 {
		x += 0x9E3779B97F4A7C15
		z := x
		z = (z ^ z>>30) * 0xBF58476D1CE4E5B9
		z = (z ^ z>>27) * 0x94D049BB133111EB
		binary.LittleEndian.PutUint64(b[i:], z^z>>31)
	}
	for i := len(b) &^ 7; i < len(b); i++ {
		b[i] = byte(i)
	}
}

// The live test on the machine's GPU: a 160 MiB role object whose first
// MiB stays in the file and whose rest fills two allocations of 69 and 91
// MiB, so chunk 1 spans both. The fill's digests match the file's; the
// re-check reads them back; a child process imports the read-only exports,
// reads the same bytes, and its GPU write through the import does not reach
// the exporter.
func TestLiveFillExportImportReadBack(t *testing.T) {
	if os.Getenv(liveEnv) != "1" {
		t.Skip("set " + liveEnv + "=1 to run on the GPU (small allocations, one copy at a time)")
	}
	const mib = 1 << 20
	size := int64(160*mib + 12345)
	object := make([]byte, size)
	pattern(object, 7)
	path := filepath.Join(t.TempDir(), "role.bin")
	if err := os.WriteFile(path, object, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	gpuLock(t, "residency/vulkan live test: fill, export read-only, import in a child, read back (<= 160 MiB)")

	adapters, err := PhysicalDevices()
	if err != nil {
		t.Fatal(err)
	}
	var pick *PhysicalDevice
	for i := range adapters {
		a := adapters[i]
		t.Logf("adapter %d: %s vendor 0x%04x device 0x%04x LUID %x valid %v max allocation %d MiB", i, a.Name, a.VendorID, a.DeviceID, a.LUID, a.LUIDValid, a.MaxAllocationSize>>20)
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
	t.Logf("opened %s: max allocation %d MiB, re-check queue at low global priority: %v", d.PhysicalDevice().Name, d.MaxAllocationSize()>>20, d.LowPriority())

	parts := []segment{{off: 0, n: 1 * mib}, {off: 1 * mib, n: 69 * mib}, {off: 70 * mib, n: size - 70*mib}}
	h, err := residency.NewChunkHasher(0)
	if err != nil {
		t.Fatal(err)
	}
	h.Write(object[:parts[0].n])
	var partDigests [][sha256.Size]byte
	for i := 1; i < len(parts); i++ {
		p := &parts[i]
		if p.a, err = d.Allocate(p.n); err != nil {
			t.Fatal(err)
		}
		if h.Offset() != p.off {
			t.Fatalf("hasher at %d before the part at %d", h.Offset(), p.off)
		}
		start := time.Now()
		sum, err := d.Fill(p.a, file, p.off, h)
		if err != nil {
			t.Fatalf("fill of part %d: %v", i, err)
		}
		copies, longest, copySize := d.Stats()
		t.Logf("filled part %d (%d MiB) in %v; %d copies so far, longest %v, copy size %d MiB", i, p.n>>20, time.Since(start), copies, longest, copySize>>20)
		if sum != sha256.Sum256(object[p.off:p.off+p.n]) {
			t.Fatalf("part %d's digest differs from its bytes", i)
		}
		partDigests = append(partDigests, sum)
	}
	whole, chunks := h.Sum()
	if whole != sha256.Sum256(object) {
		t.Fatal("the fill's object digest differs from the file's")
	}
	want := make([][sha256.Size]byte, 0, 3)
	for lo := int64(0); lo < size; lo += residency.ChunkBytes {
		want = append(want, sha256.Sum256(object[lo:min(lo+residency.ChunkBytes, size)]))
	}
	if len(chunks) != len(want) {
		t.Fatalf("%d chunk digests, want %d", len(chunks), len(want))
	}
	for i := range want {
		if chunks[i] != want[i] {
			t.Fatalf("chunk %d's fill digest differs from the file's", i)
		}
	}

	// The re-check: every chunk read back from the device, and chunk 1,
	// which spans both allocations, alone from its boundary.
	start := time.Now()
	back, err := chunkDigests(file, parts, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("re-checked %d chunks in %v", len(back), time.Since(start))
	for i := range want {
		if back[i] != want[i] {
			t.Fatalf("chunk %d read back differs", i)
		}
	}
	one, err := residency.NewChunkHasher(residency.ChunkBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed(one, file, parts, residency.ChunkBytes, 2*residency.ChunkBytes); err != nil {
		t.Fatal(err)
	}
	if _, c := one.Sum(); len(c) != 1 || c[0] != want[1] {
		t.Fatal("chunk 1 re-checked alone differs")
	}

	// Export read-only and probe whether the handle's access can be raised.
	handles := make([]windows.Handle, 0, 2)
	for _, p := range parts[1:] {
		v, err := p.a.Export()
		if err != nil {
			t.Fatal(err)
		}
		handles = append(handles, windows.Handle(v))
	}
	for _, access := range []uint32{windows.GENERIC_ALL, windows.GENERIC_WRITE, windows.WRITE_DAC} {
		var up windows.Handle
		err := windows.DuplicateHandle(windows.CurrentProcess(), handles[0], windows.CurrentProcess(), &up, access, false, 0)
		if err == nil {
			windows.CloseHandle(up)
			t.Errorf("the read-only export was duplicated with access 0x%x", access)
		} else {
			t.Logf("duplicating the export with access 0x%x: %v", access, err)
		}
	}

	// The child imports both handles, read only.
	spec := []string{hex.EncodeToString(pick.LUID[:]), path, strconv.FormatInt(size, 10)}
	for _, p := range parts {
		spec = append(spec, fmt.Sprintf("%d:%d", p.off, p.n))
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), childEnv+"=1", childSpecEnv+"="+strings.Join(spec, ";"))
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
	var values []string
	for _, h := range handles {
		var dup windows.Handle
		if err := windows.DuplicateHandle(windows.CurrentProcess(), h, proc, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
			cmd.Process.Kill()
			t.Fatal(err)
		}
		values = append(values, strconv.FormatUint(uint64(dup), 10))
	}
	windows.CloseHandle(proc)
	fmt.Fprintln(stdin, strings.Join(values, " "))
	stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-time.After(60 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("the importing child did not finish in 60 s:\n%s", out.String())
	}
	t.Logf("child:\n%s", out.String())
	if err != nil {
		t.Fatalf("the importing child: %v", err)
	}
	seen := map[string]string{}
	for _, line := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(line); len(f) == 3 && (f[0] == "part" || f[0] == "chunk") {
			seen[f[0]+" "+f[1]] = f[2]
		}
	}
	for i, d := range partDigests {
		if seen[fmt.Sprintf("part %d", i+1)] != hex.EncodeToString(d[:]) {
			t.Fatalf("the child read part %d differently", i+1)
		}
	}
	for i, c := range want {
		if seen[fmt.Sprintf("chunk %d", i)] != hex.EncodeToString(c[:]) {
			t.Fatalf("the child's chunk %d differs", i)
		}
	}
	if !strings.Contains(out.String(), "probe submitted") {
		t.Fatal("the child's write probe did not run")
	}

	// The child's GPU write through its read-only import left the
	// exporter's bytes alone.
	var first bytes.Buffer
	if err := d.ReadBack(parts[1].a, 0, probeBytes, &first); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Bytes(), object[parts[1].off:parts[1].off+probeBytes]) {
		t.Fatal("the child's write through a read-only import reached the exporter")
	}
	copies, longest, copySize := d.Stats()
	t.Logf("exporter: %d copies, longest %v, copy size %d MiB", copies, longest, copySize>>20)
	for _, p := range parts[1:] {
		if err := p.a.Free(); err != nil {
			t.Fatal(err)
		}
	}
}

// importChild is the borrower: it imports its parent's handles, reads them
// back with the chunk digests of the whole object, writes through the first
// import from the GPU, and prints what it saw.
func importChild() int {
	fail := func(format string, args ...any) int {
		fmt.Printf("child: "+format+"\n", args...)
		return 1
	}
	spec := strings.Split(os.Getenv(childSpecEnv), ";")
	if len(spec) < 4 {
		return fail("bad spec %q", spec)
	}
	raw, err := hex.DecodeString(spec[0])
	if err != nil || len(raw) != 8 {
		return fail("bad LUID %q", spec[0])
	}
	var luid [8]byte
	copy(luid[:], raw)
	size, _ := strconv.ParseInt(spec[2], 10, 64)
	file, err := os.Open(spec[1])
	if err != nil {
		return fail("%v", err)
	}
	defer file.Close()
	var segs []segment
	for _, s := range spec[3:] {
		var off, n int64
		if _, err := fmt.Sscanf(s, "%d:%d", &off, &n); err != nil {
			return fail("bad part %q", s)
		}
		segs = append(segs, segment{off: off, n: n})
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return fail("reading the handles: %v", err)
	}
	values := strings.Fields(line)
	if len(values) != len(segs)-1 {
		return fail("%d handles for %d parts", len(values), len(segs)-1)
	}
	d, err := Open(luid)
	if err != nil {
		return fail("open: %v", err)
	}
	defer d.Close()
	for i, v := range values {
		h, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return fail("bad handle %q", v)
		}
		start := time.Now()
		a, err := d.importAllocation(uintptr(h), segs[i+1].n)
		windows.CloseHandle(windows.Handle(h))
		if err != nil {
			return fail("import of part %d: %v", i+1, err)
		}
		fmt.Printf("import %d %v\n", i+1, time.Since(start))
		segs[i+1].a = a
		sum := sha256.New()
		if err := d.ReadBack(a, 0, a.size, sum); err != nil {
			return fail("read-back of part %d: %v", i+1, err)
		}
		fmt.Printf("part %d %x\n", i+1, sum.Sum(nil))
	}
	chunks, err := chunkDigests(file, segs, size)
	if err != nil {
		return fail("chunks: %v", err)
	}
	for i, c := range chunks {
		fmt.Printf("chunk %d %x\n", i, c)
	}
	if err := d.writeProbe(segs[1].a); err != nil {
		return fail("write probe: %v", err)
	}
	fmt.Println("child: write probe submitted and completed")
	copies, longest, _ := d.Stats()
	fmt.Printf("child: %d copies, longest %v, low priority %v\n", copies, longest, d.LowPriority())
	return 0
}
