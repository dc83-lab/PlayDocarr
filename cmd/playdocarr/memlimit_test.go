package main

import "testing"

func TestParseMemoryLimit(t *testing.T) {
	for in, want := range map[string]int64{"1073741824\n": 1 << 30, "536870912": 512 << 20} {
		if got, ok := parseMemoryLimit(in); !ok || got != want {
			t.Fatalf("%q: %d %v", in, got, ok)
		}
	}
	for _, in := range []string{"max\n", "9223372036854771712\n", "", "0", "-1", "lots"} {
		if got, ok := parseMemoryLimit(in); ok {
			t.Fatalf("%q read as a limit: %d", in, got)
		}
	}
}
