package fixqueue

import "syscall"

// writableDir reports whether this process may create a file in dir. A
// read-only mount answers EROFS, missing permission EACCES.
func writableDir(dir string) bool { return syscall.Access(dir, 0x2 /* W_OK */) == nil }
