//go:build !linux && !darwin && !windows

package runtime

// systemMemoryBytes answers nothing on a platform with no reader of its own, which keeps
// the shelf's rule in its "not measured" branch there instead of guessing a figure.
func systemMemoryBytes() int64 { return 0 }
