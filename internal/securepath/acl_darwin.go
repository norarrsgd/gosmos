package securepath

import (
	"encoding/binary"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func checkACL(path string, file *os.File, private bool) error {
	const (
		refOffset  = 4 + 20
		headerSize = 44
		entrySize  = 24
		maxEntries = 128
	)
	attrs := unix.Attrlist{Bitmapcount: 5, Commonattr: unix.ATTR_CMN_RETURNED_ATTRS | unix.ATTR_CMN_EXTENDED_SECURITY}
	var buffer [refOffset + 8 + headerSize + entrySize*maxEntries]byte
	var errno syscall.Errno
	if file == nil {
		name, err := syscall.BytePtrFromString(path)
		if err != nil {
			return err
		}
		// nosemgrep: go.lang.security.audit.use-of-unsafe-block
		_, _, errno = syscall.Syscall6(syscall.SYS_GETATTRLIST, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), unix.FSOPT_NOFOLLOW, 0)
	} else {
		// nosemgrep: go.lang.security.audit.use-of-unsafe-block
		_, _, errno = syscall.Syscall6(syscall.SYS_FGETATTRLIST, file.Fd(), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), 0, 0)
		runtime.KeepAlive(file)
	}
	if errno != 0 {
		return fmt.Errorf("reading statistics path ACL: %w", errno)
	}
	size := int(binary.NativeEndian.Uint32(buffer[:4]))
	if size < refOffset || size > len(buffer) {
		return fmt.Errorf("invalid statistics ACL attributes")
	}
	if binary.NativeEndian.Uint32(buffer[4:8])&unix.ATTR_CMN_EXTENDED_SECURITY == 0 {
		return nil
	}
	if size < refOffset+8 {
		return fmt.Errorf("missing statistics ACL reference")
	}
	offset := refOffset + int(int32(binary.NativeEndian.Uint32(buffer[refOffset:])))
	length := int(binary.NativeEndian.Uint32(buffer[refOffset+4:]))
	if offset < refOffset+8 || length < 0 || offset > size || length > size-offset {
		return fmt.Errorf("invalid statistics ACL reference")
	}
	if length == 0 {
		return nil
	}
	security := buffer[offset : offset+length]
	if length < headerSize || binary.NativeEndian.Uint32(security) != 0x012cc16d {
		return fmt.Errorf("invalid statistics ACL header")
	}
	count := binary.NativeEndian.Uint32(security[36:40])
	if count == ^uint32(0) {
		return nil
	}
	if count > maxEntries || int(count)*entrySize > length-headerSize {
		return fmt.Errorf("invalid statistics ACL entry count")
	}
	const modify = 1<<2 | 1<<4 | 1<<5 | 1<<6 | 1<<8 | 1<<10 | 1<<12 | 1<<13 | 1<<21 | 1<<23
	const read = 1<<1 | 1<<24
	for i := range int(count) {
		entry := security[headerSize+i*entrySize:]
		flags := binary.NativeEndian.Uint32(entry[16:20])
		rights := binary.NativeEndian.Uint32(entry[20:24])
		const permit, fileInherit, inheritOnly = 1, 1 << 5, 1 << 8
		if flags&0xf != permit {
			continue
		}
		if flags&inheritOnly == 0 && rights&modify != 0 ||
			rights&(modify|read) != 0 && private && (file != nil || flags&fileInherit != 0) {
			return fmt.Errorf("statistics path has an extended access grant")
		}
	}
	return nil
}
