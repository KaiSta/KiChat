//go:build darwin

package runtime

import "golang.org/x/sys/unix"

// systemMemoryBytes asks the kernel for `hw.memsize`, which is the installed RAM rather
// than what is free.
func systemMemoryBytes() int64 {
	total, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return 0
	}
	return int64(total)
}
