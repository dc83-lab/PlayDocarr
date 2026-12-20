//go:build linux

package fsops

import (
	"os"
	"syscall"
	"unsafe"
)

// xattrCreate is XATTR_CREATE: fsetxattr fails with EEXIST when the
// attribute is already there, so a token is never overwritten.
const xattrCreate = 0x1

// Test seams: the descriptor-based xattr calls. Production uses fsetxattr and
// fgetxattr.
var (
	setxattrFd = fsetxattr
	getxattrFd = fgetxattr
)

// WriteToken gives the file open as f a fresh provenance token (TokenAttr,
// created, never replaced), reads it back through the same descriptor and
// returns its hex. An error (EOPNOTSUPP on a filesystem without user
// attributes, ENOSYS, a read-back that differs) returns "": the caller goes
// on without a token.
func WriteToken(f *os.File) (string, error) {
	fd := int(f.Fd())
	return writeToken(
		func(v []byte) error { return setxattrFd(fd, TokenAttr, v, xattrCreate) },
		func() ([]byte, error) { return getxattrFd(fd, TokenAttr) },
	)
}

// readToken reads the provenance token of the file open as fd: "" when it has
// none or the attribute cannot be read (a rebind that needs one then refuses).
func readToken(fd int) string {
	return tokenOf(getxattrFd(fd, TokenAttr))
}

// fsetxattr sets the extended attribute attr of the file open as fd.
func fsetxattr(fd int, attr string, val []byte, flags int) error {
	a, err := syscall.BytePtrFromString(attr)
	if err != nil {
		return err
	}
	var p unsafe.Pointer
	if len(val) > 0 {
		p = unsafe.Pointer(&val[0])
	}
	_, _, e := syscall.Syscall6(syscall.SYS_FSETXATTR, uintptr(fd), uintptr(unsafe.Pointer(a)),
		uintptr(p), uintptr(len(val)), uintptr(flags), 0)
	if e != 0 {
		return &os.SyscallError{Syscall: "fsetxattr " + attr, Err: e}
	}
	return nil
}

// fgetxattr reads the extended attribute attr of the file open as fd,
// growing the buffer while the value does not fit (ERANGE).
func fgetxattr(fd int, attr string) ([]byte, error) {
	a, err := syscall.BytePtrFromString(attr)
	if err != nil {
		return nil, err
	}
	size := 256
	for range 8 {
		buf := make([]byte, size)
		n, _, e := syscall.Syscall6(syscall.SYS_FGETXATTR, uintptr(fd), uintptr(unsafe.Pointer(a)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0)
		switch {
		case e == 0:
			return buf[:n], nil
		case e == syscall.ERANGE:
			size *= 4
		default:
			return nil, &os.SyscallError{Syscall: "fgetxattr " + attr, Err: e}
		}
	}
	return nil, &os.SyscallError{Syscall: "fgetxattr " + attr, Err: syscall.ERANGE}
}
