package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// markerAttr marks a directory as a workspace, so `ls` and `rm` can tell it apart from
// the intermediate folders of names like feature/test. Invisible to tools.
const markerAttr = "com.workleaf.workspace"

func isWorkspace(dir string) bool {
	_, err := unix.Getxattr(dir, markerAttr, nil)
	return err == nil
}

// workspaceRoot returns the project a workspace was created from, stored in its marker.
func workspaceRoot(ws string) (string, error) {
	buf := make([]byte, unix.PathMax)
	n, err := unix.Getxattr(ws, markerAttr, buf)
	if err != nil {
		return "", err
	}
	root := string(buf[:n])
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("%s was created by an older wl: run `xattr -w %s <project path> %s`", ws, markerAttr, ws)
	}
	return root, nil
}

const attrCmnextPrivateSize = 0x8

// privateSize returns the bytes of a file that APFS does not share with any clone
// (getattrlist ATTR_CMNEXT_PRIVATESIZE, which x/sys/unix does not wrap).
func privateSize(path string) (int64, error) {
	al := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Forkattr: attrCmnextPrivateSize}
	var buf [12]byte // u_int32_t length, then off_t private size
	p, err := unix.BytePtrFromString(path)
	if err != nil {
		return 0, err
	}
	_, _, errno := unix.Syscall6(unix.SYS_GETATTRLIST,
		uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&al)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)),
		unix.FSOPT_NOFOLLOW|unix.FSOPT_ATTR_CMN_EXTENDED, 0)
	if errno != 0 {
		return 0, fmt.Errorf("getattrlist %s: %w", path, errno)
	}
	return int64(binary.LittleEndian.Uint64(buf[4:])), nil
}

type fileMetadata struct {
	size         int64
	modified     time.Time
	privateBytes int64
}

func readMetadata(dir string, withDisk bool, visit func(string, bool, fileMetadata)) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return os.NewSyscallError("open "+dir, err)
	}
	defer unix.Close(fd)
	attrs := unix.Attrlist{
		Bitmapcount: unix.ATTR_BIT_MAP_COUNT,
		Commonattr:  unix.ATTR_CMN_RETURNED_ATTRS | unix.ATTR_CMN_ERROR | unix.ATTR_CMN_NAME | unix.ATTR_CMN_OBJTYPE | unix.ATTR_CMN_MODTIME,
		Fileattr:    unix.ATTR_FILE_DATALENGTH,
	}
	if withDisk {
		attrs.Forkattr = attrCmnextPrivateSize
	}
	var buf [8192]byte
	for {
		count, _, errno := unix.Syscall6(unix.SYS_GETATTRLISTBULK, uintptr(fd), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), unix.FSOPT_PACK_INVAL_ATTRS|unix.FSOPT_ATTR_CMN_EXTENDED, 0)
		if errno == unix.EINTR {
			continue
		}
		if errno != 0 {
			return os.NewSyscallError("getattrlistbulk "+dir, errno)
		}
		if count == 0 {
			return nil
		}
		records := buf[:]
		for range count {
			if len(records) < 4 {
				return unix.EIO
			}
			length := int(binary.LittleEndian.Uint32(records))
			if length < 36 || length > len(records) {
				return unix.EIO
			}
			if err := visitRecord(dir, records[:length], withDisk, visit); err != nil {
				return err
			}
			records = records[length:]
		}
	}
}

func visitRecord(dir string, record []byte, withDisk bool, visit func(string, bool, fileMetadata)) error {
	order := binary.LittleEndian
	// Darwin packs attrreference_t and both timespec fields on four-byte boundaries.
	const (
		commonMask     = 4
		fileMask       = 16
		extendedMask   = 20
		entryError     = 24
		nameRef        = 28
		objectType     = 36
		modSeconds     = 40
		modNanos       = 48
		dataLength     = 56
		privateLength  = 64
		vnodeRegular   = 1
		vnodeDirectory = 2
	)
	attrError := unix.Errno(order.Uint32(record[entryError:]))
	if attrError == unix.ENOENT {
		return nil
	}
	if attrError != 0 {
		return os.NewSyscallError("getattrlistbulk "+dir, attrError)
	}
	start := nameRef + int(int32(order.Uint32(record[nameRef:])))
	end := start + int(order.Uint32(record[nameRef+4:]))
	if start < objectType+4 || end <= start || end > len(record) || record[end-1] != 0 {
		return unix.EIO
	}
	name := string(record[start : end-1])
	kind := order.Uint32(record[objectType:])
	common := order.Uint32(record[commonMask:])
	if common&unix.ATTR_CMN_OBJTYPE != 0 && kind == vnodeDirectory {
		visit(name, true, fileMetadata{})
		return nil
	}
	hasSize := order.Uint32(record[fileMask:])&unix.ATTR_FILE_DATALENGTH != 0
	hasPrivate := order.Uint32(record[extendedMask:])&attrCmnextPrivateSize != 0
	const requiredCommon = unix.ATTR_CMN_OBJTYPE | unix.ATTR_CMN_MODTIME
	if kind == vnodeRegular && common&requiredCommon == requiredCommon && hasSize && (!withDisk || hasPrivate) {
		if start < dataLength+8 || (withDisk && start < privateLength+8) {
			return unix.EIO
		}
		info := fileMetadata{
			size:     int64(order.Uint64(record[dataLength:])),
			modified: time.Unix(int64(order.Uint64(record[modSeconds:])), int64(order.Uint64(record[modNanos:]))),
		}
		if withDisk {
			info.privateBytes = int64(order.Uint64(record[privateLength:]))
		}
		visit(name, false, info)
		return nil
	}
	path := filepath.Join(dir, name)
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	info := fileMetadata{size: st.Size(), modified: st.ModTime()}
	if withDisk && st.Mode().IsRegular() {
		info.privateBytes, err = privateSize(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	visit(name, st.IsDir(), info)
	return nil
}
