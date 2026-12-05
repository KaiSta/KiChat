//go:build windows

package runtime

import (
	"syscall"
	"unsafe"
)

// memoryStatusEx mirrors MEMORYSTATUSEX from WinBase.h: the length first, then the counters.
// It is declared here rather than imported because golang.org/x/sys does not carry the call
// in the version this module pins, and one field is all the answer needs.
type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

var globalMemoryStatusEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

// systemMemoryBytes asks GlobalMemoryStatusEx for TotalPhys, which is the installed RAM
// rather than what is free.
func systemMemoryBytes() int64 {
	status := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	ok, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status)))
	if ok == 0 {
		return 0
	}
	return int64(status.TotalPhys)
}
