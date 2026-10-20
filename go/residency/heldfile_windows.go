//go:build windows

package residency

import (
	"archive/zip"
	"errors"
	"fmt"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"unsafe"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	"golang.org/x/sys/windows"
)

// fileSectionSDDL is the file-backed section's protected DACL: OWNER RIGHTS
// may query and map for reading (0x5), nothing more, so no handle to it is
// raised to write or to rewrite the DACL by duplication (as modelfiles'
// sections, INF-MS3).
const fileSectionSDDL = "D:P(A;;0x5;;;OW)"

// heldFile is the model file of a device holding, held for the holding's
// life (KIT-MR9): opened with FILE_SHARE_READ alone, so no process writes,
// renames or deletes it while it is held, on a local volume, with one
// read-only file-backed section of the whole file that the weights mapping
// part lends. A fill reads each piece through a view of that section
// (readPiece); other reads go through unbuffered region readers, one per
// reading goroutine.
type heldFile struct {
	extent  modelfiles.Extent
	file    windows.Handle
	section windows.Handle

	mu      sync.Mutex
	readers []*modelfiles.RegionReader
	closed  bool
}

// errNoDeviceForm says the model gets no device form; its loans are stage
// 2c's. The reason is wrapped.
var errNoDeviceForm = errors.New("residency: no device form")

// openHeldFile holds e's file for a device holding. e must be a whole file
// or a STORED region (KIT-MR9). A file another process holds open for
// writing, or without sharing reading, refuses the share-deny open, and the
// model gets no device form.
func openHeldFile(e modelfiles.Extent) (*heldFile, error) {
	if e.Method != zip.Store || e.Packed != e.Length || !filepath.IsAbs(e.Path) {
		return nil, fmt.Errorf("%w: the weights are not a plain file or a stored region", errNoDeviceForm)
	}
	p, err := windows.UTF16PtrFromString(longPath(e.Path))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNoDeviceForm, err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: the weights file could not be held against writing: %v", errNoDeviceForm, err)
	}
	f := &heldFile{extent: e, file: h}
	if err := f.check(); err != nil {
		f.Close()
		return nil, fmt.Errorf("%w: %v", errNoDeviceForm, err)
	}
	sd, err := windows.SecurityDescriptorFromString(fileSectionSDDL)
	if err != nil {
		f.Close()
		return nil, err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	created, err := windows.CreateFileMapping(h, sa, windows.PAGE_READONLY, 0, 0, nil)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%w: the weights file's section: %v", errNoDeviceForm, err)
	}
	// The creating handle is replaced by a map-read one, as modelfiles seals
	// its sections: this process holds no handle that maps for writing.
	var ro windows.Handle
	err = windows.DuplicateHandle(windows.CurrentProcess(), created, windows.CurrentProcess(), &ro, sectionMapRead|sectionQuery, false, 0)
	//unchecked: closing the creating handle; the map-read duplicate keeps the section
	windows.CloseHandle(created)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%w: the weights section's read-only handle: %v", errNoDeviceForm, err)
	}
	f.section = ro
	return f, nil
}

// check requires the held file to be a regular file on a local volume that
// holds the extent.
func (f *heldFile) check() error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(f.file, &info); err != nil {
		return err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		return errors.New("the weights are not a regular file")
	}
	size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	if f.extent.Offset < 0 || f.extent.Length <= 0 || f.extent.Length > size-f.extent.Offset {
		return fmt.Errorf("%d bytes at offset %d lie beyond the file's %d", f.extent.Length, f.extent.Offset, size)
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(f.file, &buf[0], uint32(len(buf)), 0)
	if err != nil || n == 0 || n >= uint32(len(buf)) {
		return fmt.Errorf("the weights file's volume could not be named: %v", err)
	}
	final := windows.UTF16ToString(buf[:n])
	if strings.HasPrefix(final, `\\?\UNC\`) {
		return errors.New("the weights file is on a network share")
	}
	name, err := windows.UTF16PtrFromString(strings.TrimPrefix(final, `\\?\`))
	if err != nil {
		return err
	}
	volume := make([]uint16, windows.MAX_LONG_PATH)
	if err := windows.GetVolumePathName(name, &volume[0], uint32(len(volume))); err != nil {
		return fmt.Errorf("the weights file's volume could not be named: %v", err)
	}
	switch windows.GetDriveType(&volume[0]) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_RAMDISK:
		return nil
	default:
		return errors.New("the weights file is on no local volume")
	}
}

// binding is the held file's identity (modelfiles.FileBinding), which a
// span record made from it carries. It reads under the lock Close closes
// the file handle under, so a closed holding's handle is never asked.
func (f *heldFile) binding() (string, error, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return "", nil, errors.New("residency: the weights file is no longer held")
	}
	return modelfiles.FileBindingJournal(uintptr(f.file))
}

// Section is the read-only file-backed section's handle in this process,
// which the lender duplicates into a borrower with SECTION_MAP_READ and
// SECTION_QUERY (KIT-MR9).
func (f *heldFile) Section() uintptr { return uintptr(f.section) }

// ReadAt reads the object's bytes at off, in the role's coordinates.
// Concurrent calls each take their own region reader.
func (f *heldFile) ReadAt(p []byte, off int64) (int, error) {
	r, err := f.reader()
	if err != nil {
		return 0, err
	}
	n, err := r.ReadAt(p, off)
	f.put(r)
	return n, err
}

// readPiece fills p with the object's bytes at off in one copy, from a view
// of the held section made for this piece alone: the memory manager reads
// the piece in large reads (PrefetchVirtualMemory) and the copy takes it,
// and unmapping the view leaves its pages to the standby list, out of this
// process's working set. While a section of a file exists, reads that
// bypass the file cache may first have the cache flushed for their range,
// and run several times slower. A view or prefetch the system refuses, or a
// held file without a section, reads through the unbuffered region reader
// as before. A page the disk does not give arrives as a fault in the copy;
// it is this piece's read error, naming the file and the offset.
func (f *heldFile) readPiece(p []byte, off int64) error {
	pos := f.extent.Offset + off
	start := pos &^ (viewGranularity - 1)
	size := uintptr(pos - start + int64(len(p)))
	// The view is mapped while the lock keeps the section handle open: a
	// handle closed meanwhile could name another object by the same value.
	f.mu.Lock()
	section, closed := f.section, f.closed
	var view uintptr
	err := errors.New("residency: no section to map")
	if !closed && section != 0 && prefetchVirtualMemory.Find() == nil {
		view, err = windows.MapViewOfFile(section, windows.FILE_MAP_READ, uint32(start>>32), uint32(start), size)
	}
	f.mu.Unlock()
	if closed {
		return errors.New("residency: the weights file is no longer held")
	}
	if err != nil {
		_, err := f.ReadAt(p, off)
		return err
	}
	//unchecked: unmapping this lender's own view
	defer windows.UnmapViewOfFile(view)
	entry := memoryRangeEntry{address: view, size: size}
	if ok, _, _ := prefetchVirtualMemory.Call(uintptr(windows.CurrentProcess()), 1, uintptr(unsafe.Pointer(&entry)), 0); ok == 0 {
		_, err := f.ReadAt(p, off)
		return err
	}
	if err := copyView(p, viewSource(view, pos-start)); err != nil {
		return fmt.Errorf("%s at offset %d: %w", f.extent.Path, pos, err)
	}
	return nil
}

// viewGranularity is the system's allocation granularity, which a view's
// file offset is a multiple of.
const viewGranularity = 64 << 10

// memoryRangeEntry is WIN32_MEMORY_RANGE_ENTRY.
type memoryRangeEntry struct {
	address uintptr
	size    uintptr
}

var prefetchVirtualMemory = windows.NewLazySystemDLL("kernel32.dll").NewProc("PrefetchVirtualMemory")

// viewSource is the address of the byte at off of a view; a test points
// it at memory that faults.
var viewSource = func(view uintptr, off int64) unsafe.Pointer {
	return unsafe.Add(*(*unsafe.Pointer)(unsafe.Pointer(&view)), off)
}

// copyView copies len(p) bytes from src. A fault while reading src, a page
// the disk did not give (EXCEPTION_IN_PAGE_ERROR) or an address that is
// not mapped, is answered as an error: the runtime turns it into a panic
// this goroutine recovers.
func copyView(p []byte, src unsafe.Pointer) (err error) {
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if r := recover(); r != nil {
			fault, ok := r.(interface{ Addr() uintptr })
			if !ok {
				panic(r)
			}
			err = fmt.Errorf("the disk did not give the page at address %#x: %v", fault.Addr(), r)
		}
	}()
	copy(p, unsafe.Slice((*byte)(src), len(p)))
	return nil
}

func (f *heldFile) reader() (*modelfiles.RegionReader, error) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil, errors.New("residency: the weights file is no longer held")
	}
	if n := len(f.readers); n > 0 {
		r := f.readers[n-1]
		f.readers = f.readers[:n-1]
		f.mu.Unlock()
		return r, nil
	}
	f.mu.Unlock()
	return modelfiles.OpenRegion(f.extent)
}

func (f *heldFile) put(r *modelfiles.RegionReader) {
	f.mu.Lock()
	if !f.closed && len(f.readers) < 16 {
		f.readers = append(f.readers, r)
		f.mu.Unlock()
		return
	}
	f.mu.Unlock()
	//unchecked: closing a reader past the pool's bound
	r.Close()
}

// Close closes the readers, the section and the file. A borrower's own
// duplicate of the section keeps it, and the file, until it closes it.
func (f *heldFile) Close() {
	f.mu.Lock()
	f.closed = true
	readers := f.readers
	f.readers = nil
	f.mu.Unlock()
	for _, r := range readers {
		//unchecked: closing this lender's own reader
		r.Close()
	}
	f.mu.Lock()
	section := f.section
	f.section = 0
	f.mu.Unlock()
	if section != 0 {
		//unchecked: closing this lender's own section handle
		windows.CloseHandle(section)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.file != 0 {
		//unchecked: closing this lender's own file handle
		windows.CloseHandle(f.file)
		f.file = 0
	}
}

// longPath gives a drive or UNC path the \\?\ prefix past MAX_PATH, as Go's
// os.Open would.
func longPath(p string) string {
	p = filepath.Clean(p)
	switch {
	case len(p) < 248, strings.HasPrefix(p, `\\?\`):
		return p
	case strings.HasPrefix(p, `\\`):
		return `\\?\UNC\` + p[2:]
	default:
		return `\\?\` + p
	}
}
