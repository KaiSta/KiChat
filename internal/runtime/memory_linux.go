//go:build linux

package runtime

import (
	"os"
	"strconv"
	"strings"
)

// systemMemoryBytes reads MemTotal from /proc/meminfo, which is reported in kB.
func systemMemoryBytes() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	return parseMemTotal(string(data))
}

// parseMemTotal takes the one line out of a /proc/meminfo reading.
//
// Split out from the read so the shape is testable without depending on the machine the
// suite runs on: the line is `MemTotal:       32768456 kB`, and the unit is part of the
// contract rather than something to guess at. The two zero returns for a line without a
// number are guards, not code paths — the kernel always writes one, and a malformed line
// must not panic a bound call.
func parseMemTotal(meminfo string) int64 {
	for _, line := range strings.Split(meminfo, "\n") {
		rest, ok := strings.CutPrefix(line, "MemTotal:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0
		}
		kb, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return 0
		}
		return kb * 1024
	}
	return 0
}
