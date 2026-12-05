//go:build linux

package runtime

import "testing"

// TestParseMemTotalReadsTheLine: /proc/meminfo reports kB, and a reader that took the
// number as bytes would make every machine look 1024 times smaller — OverSystemRAM tests
// inRAM > systemRAM, so the shelf would then mark mixtures that do fit as more than the
// machine can hold, which is the bug this figure exists to avoid.
func TestParseMemTotalReadsTheLine(t *testing.T) {
	const meminfo = "MemTotal:       32768456 kB\nMemFree:         1234567 kB\n"
	if got, want := parseMemTotal(meminfo), int64(32768456)*1024; got != want {
		t.Errorf("parseMemTotal = %d, want %d: the figure is kB, and a reading taken as bytes is 1024 times too small", got, want)
	}
	// No line at all is "not measured", which the shelf must not turn into a verdict.
	if got := parseMemTotal("MemFree: 12 kB\n"); got != 0 {
		t.Errorf("a reading with no MemTotal = %d, want 0", got)
	}
}

// TestSystemMemoryBytesReadsThisMachine: the reader is wired to the real file, so on a
// machine that has memory it must answer something rather than fall through to 0.
func TestSystemMemoryBytesReadsThisMachine(t *testing.T) {
	if got := SystemMemoryBytes(); got < 256<<20 {
		t.Errorf("SystemMemoryBytes = %d, want the machine's memory", got)
	}
}
