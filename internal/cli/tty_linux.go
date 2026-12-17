//go:build linux

package cli

import (
	"os"
	"syscall"
	"unsafe"
)

// IsInteractiveTTY returns true when stdin is attached to a real Linux terminal (false for /dev/null or pipes).
func IsInteractiveTTY() bool {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdin.Fd(), uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&t)))
	return errno == 0
}
