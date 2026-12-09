package config

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

func checkPocketIDFileACL(file *os.File) error {
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
	// The attribute reference gives the ACL size without reading its entries.
	var result struct {
		size   uint32
		offset int32
		length uint32
	}
	//nolint:staticcheck // x/sys has no fgetattrlist wrapper and release builds disable cgo.
	_, _, errno := unix.Syscall6(unix.SYS_FGETATTRLIST, file.Fd(), uintptr(unsafe.Pointer(&attrs)),
		uintptr(unsafe.Pointer(&result)), unsafe.Sizeof(result), unix.FSOPT_REPORT_FULLSIZE, 0)
	if errno != 0 || result.size < uint32(unsafe.Sizeof(result)) {
		return errors.New("could not verify file ACL")
	}
	if result.length != 0 {
		return errors.New("must not have an extended ACL")
	}
	return nil
}
