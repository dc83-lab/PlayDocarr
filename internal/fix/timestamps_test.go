package fix

import (
	"bytes"
	"testing"
)

func TestWriteTimestampsV2(t *testing.T) {
	var b bytes.Buffer
	// Decode order with B-frames; 41.708333 ms frames.
	if err := WriteTimestampsV2(&b, []int64{0, 125_125_000, 41_708_333, 83_416_667}, 0); err != nil {
		t.Fatal(err)
	}
	want := "# timestamp format v2\n0\n41.708333\n83.416667\n125.125000\n"
	if b.String() != want {
		t.Fatalf("got\n%s", b.String())
	}
	for name, c := range map[string]struct {
		pts     []int64
		missing int
	}{
		"missing":   {[]int64{0, 1}, 1},
		"empty":     {nil, 0},
		"duplicate": {[]int64{0, 5, 5}, 0},
		"negative":  {[]int64{-1, 0}, 0},
	} {
		if err := WriteTimestampsV2(&bytes.Buffer{}, c.pts, c.missing); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
