//go:build !linux && !darwin && !windows

package runtime

// systemMemoryBytes answers nothing on a platform with no reader of its own, which keeps
// the shelf's rule in its "not measured" branch there instead of guessing a figure.
//
// The file exists at all because the reader is only written for the platforms the app ships
// on, while the package is built everywhere: without it `go build` fails with an undefined
// name on any other GOOS, and `make check`'s vet targets would not say so. 0 is the answer
// those platforms get, not a mistaken one — SystemMemoryBytes documents it as "not
// reported", the same rule the device readings follow.
func systemMemoryBytes() int64 { return 0 }
