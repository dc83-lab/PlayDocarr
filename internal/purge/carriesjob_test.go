package purge

import (
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// Every name the planner offers for an undone copy carries its job as the
// purge of a renumbered copy recognises it (swap.CarriesJob): the undo's
// hidden name and the fix's partial name, at any length.
func TestPlannedNamesCarryTheirJob(t *testing.T) {
	for _, final := range []string{sibling, "/lib/Film (2020)/" + strings.Repeat("я", 120) + ".mkv"} {
		partial, err := fix.PartialPath(final, pubJob)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{swap.UndoneName(final, pubJob), partial} {
			if !swap.CarriesJob(name, pubJob) {
				t.Errorf("%q does not carry job %s", name, pubJob)
			}
			if swap.CarriesJob(name, pubJob+"0") {
				t.Errorf("%q carries another job", name)
			}
		}
	}
	if fix.PartialSuffix != ".dpd-partial" {
		t.Fatalf("fix.PartialSuffix %q is not the suffix swap.CarriesJob knows", fix.PartialSuffix)
	}
}
