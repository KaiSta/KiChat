package runtime

// SystemMemoryBytes is how much physical memory this machine has, in bytes, and 0 when it
// cannot be read.
//
// The store asks one question of it: a mixture keeps its experts in system memory, so a row
// that would spill more than the machine has is not a fit whatever the card says. 0 is
// "not reported" and never "no memory", the same rule the device readings follow — a row is
// not called impossible on a machine that did not answer.
//
// Read from the OS rather than from llama.cpp's device list, because that list names the
// accelerator and not the host: the shelf has to answer before any model is loaded, and a
// card with no runtime installed still has memory.
func SystemMemoryBytes() int64 { return systemMemoryBytes() }
