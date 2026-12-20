package fix

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"slices"
)

// WriteTimestampsV2 writes the original video's presentation timestamps
// (nanoseconds, from verify.Timeline) as an mkvmerge timestamps v2 file:
// one line per picture, in presentation order, in milliseconds with up to
// six decimals, so the copy shows every picture at the moment the original
// did (pipeline decision, D4). Packets without a timestamp, duplicate or
// negative timestamps make the file impossible to trust, and are refused.
func WriteTimestampsV2(w io.Writer, pts []int64, missing int) error {
	if missing > 0 {
		return fmt.Errorf("fix: %d pictures of the original carry no timestamp", missing)
	}
	if len(pts) == 0 {
		return errors.New("fix: no timestamps")
	}
	sorted := slices.Clone(pts)
	slices.Sort(sorted)
	bw := bufio.NewWriter(w)
	fmt.Fprintln(bw, "# timestamp format v2")
	for i, t := range sorted {
		if t < 0 {
			return fmt.Errorf("fix: negative timestamp %d ns", t)
		}
		if i > 0 && t == sorted[i-1] {
			return fmt.Errorf("fix: two pictures share the timestamp %d ns", t)
		}
		ms, frac := t/1_000_000, t%1_000_000
		if frac == 0 {
			fmt.Fprintf(bw, "%d\n", ms)
		} else {
			fmt.Fprintf(bw, "%d.%06d\n", ms, frac)
		}
	}
	return bw.Flush()
}
