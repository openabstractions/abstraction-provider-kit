//go:build windows

package sandbox

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A link is a reparse point whose tag is a name surrogate: it names another
// file or folder, as a symbolic link, a junction or a volume mount point
// does. Every other reparse point (a cloud placeholder, a deduplicated file,
// a third party's tag, an AF_UNIX socket) is the object itself: its access
// list governs it and a folder's entries are its own. Go's mode bits cannot
// tell the two apart, so the tag decides (KIT-S2).
const reparseTagNameSurrogate = 0x20000000

// FILE_INFO_BY_HANDLE_CLASS values (minwinbase.h).
const (
	fileAttributeTagInfo          = 9
	fileFullDirectoryInfo         = 14
	fileFullDirectoryRestartInfo  = 15
	fileFullDirInfoNameOffset     = 68
	fileFullDirInfoAttributes     = 56
	fileFullDirInfoNameLength     = 60
	fileFullDirInfoEaSizeOrTag    = 64
	directoryListingBufferInBytes = 64 << 10
)

type fileAttributeTag struct {
	FileAttributes uint32
	ReparseTag     uint32
}

// isNameSurrogate reports whether attributes and tag, as Windows reports them
// for one object, make it a link.
func isNameSurrogate(attributes, tag uint32) bool {
	return attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 && tag&reparseTagNameSurrogate != 0
}

// handleIsLink reports whether the object h is open on, opened as itself
// (FILE_FLAG_OPEN_REPARSE_POINT), is a link.
func handleIsLink(h windows.Handle) (bool, error) {
	var info fileAttributeTag
	if err := windows.GetFileInformationByHandleEx(h, fileAttributeTagInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return false, err
	}
	return isNameSurrogate(info.FileAttributes, info.ReparseTag), nil
}

// pathIsLink reports whether path, which Lstat read as info, is a link. A
// mode Go marks as neither a link nor irregular is no reparse point it
// recognizes; an irregular one is judged by its tag.
func pathIsLink(path string, info os.FileInfo) (bool, error) {
	mode := info.Mode()
	if mode&fs.ModeSymlink != 0 {
		return true, nil
	}
	if mode&fs.ModeIrregular == 0 {
		return false, nil
	}
	p, err := windows.UTF16PtrFromString(literalPath(path))
	if err != nil {
		return false, err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(h)
	return handleIsLink(h)
}

// treeEntry is one object below a folder as the folder's listing reports it.
type treeEntry struct {
	name      string
	directory bool
	link      bool
}

// listFolder lists folder's own entries through a handle opened on the folder
// itself: a folder carrying a reparse point that is no link is listed as the
// folder it is, with no filter recalling or refusing it, and nothing is
// followed.
func listFolder(folder string) ([]treeEntry, error) {
	p, err := windows.UTF16PtrFromString(literalPath(folder))
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY|windows.SYNCHRONIZE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "list", Path: folder, Err: err}
	}
	defer windows.CloseHandle(h)
	return listHandle(h, folder)
}

// listHandle lists the entries of the folder h is open on with
// FILE_LIST_DIRECTORY; folder names it in errors.
func listHandle(h windows.Handle, folder string) ([]treeEntry, error) {
	var out []treeEntry
	// The listing's records hold 64-bit fields: Windows refuses a buffer
	// that is not aligned for them.
	words := make([]uint64, directoryListingBufferInBytes/8)
	buf := unsafe.Slice((*byte)(unsafe.Pointer(&words[0])), directoryListingBufferInBytes)
	class := uint32(fileFullDirectoryRestartInfo)
	for {
		err := windows.GetFileInformationByHandleEx(h, class, &buf[0], uint32(len(buf)))
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return out, nil
		}
		if err != nil {
			return nil, &fs.PathError{Op: "list", Path: folder, Err: err}
		}
		class = fileFullDirectoryInfo
		for at := 0; ; {
			if at+fileFullDirInfoNameOffset > len(buf) {
				return nil, &fs.PathError{Op: "list", Path: folder, Err: errors.New("malformed listing")}
			}
			next := *(*uint32)(unsafe.Pointer(&buf[at]))
			attributes := *(*uint32)(unsafe.Pointer(&buf[at+fileFullDirInfoAttributes]))
			nameBytes := int(*(*uint32)(unsafe.Pointer(&buf[at+fileFullDirInfoNameLength])))
			// The EA size field holds the reparse tag of a reparse point.
			tag := *(*uint32)(unsafe.Pointer(&buf[at+fileFullDirInfoEaSizeOrTag]))
			start := at + fileFullDirInfoNameOffset
			if nameBytes%2 != 0 || start+nameBytes > len(buf) {
				return nil, &fs.PathError{Op: "list", Path: folder, Err: errors.New("malformed listing")}
			}
			name := windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&buf[start])), nameBytes/2))
			if name != "." && name != ".." {
				out = append(out, treeEntry{name: name, directory: attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0, link: isNameSurrogate(attributes, tag)})
			}
			if next == 0 {
				break
			}
			at += int(next)
		}
		runtime.KeepAlive(words)
	}
}

// walkTree visits root, a folder, and every object below it, each folder
// before what it holds. A link is visited as itself and never entered; a
// folder carrying any other reparse point is entered as a folder.
func walkTree(root string, visit func(path string, directory, link bool) error) error {
	if err := visit(root, true, false); err != nil {
		return err
	}
	entries, err := listFolder(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		// The listed name is joined as it is: filepath.Join would clean it.
		p := strings.TrimSuffix(root, `\`) + `\` + e.name
		if e.directory && !e.link {
			if err := walkTree(p, visit); err != nil {
				return err
			}
			continue
		}
		if err := visit(p, e.directory, e.link); err != nil {
			return err
		}
	}
	return nil
}

// literalPath is path in the \\?\ form, which Win32 passes to the file system
// as it is: no trailing dot or space stripped, no "..." or device name
// rewritten, no length limit. A path already in that form, or not on a drive,
// is returned as it is.
func literalPath(path string) string {
	if strings.HasPrefix(path, `\\?\`) || len(path) < 3 || path[1] != ':' || path[2] != '\\' {
		return path
	}
	return `\\?\` + path
}
