//go:build !linux

package cli

import "os"

// IsInteractiveTTY reports whether stdin appears to be an interactive character device on non-Linux systems.
func IsInteractiveTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}
