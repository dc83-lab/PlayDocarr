package fix

import (
	"strings"
	"testing"
)

// Every recipe the build runs has a revision and a plain-words kind name, and
// a kind name never opens with a format's technical name alone.
func TestRecipeKinds(t *testing.T) {
	for _, r := range Recipes() {
		if _, ok := recipes[r]; !ok {
			t.Errorf("%s: listed but not runnable", r)
		}
		if RecipeRevision(r) != 1 {
			t.Errorf("%s: revision %d, want 1", r, RecipeRevision(r))
		}
		if n := KindName(r); !strings.HasPrefix(n, "the TV needs ") {
			t.Errorf("%s: kind name %q", r, n)
		}
	}
	if len(Recipes()) != len(recipes) {
		t.Errorf("Recipes lists %d, the build runs %d", len(Recipes()), len(recipes))
	}
	if RecipeRevision("nope") != 0 || KindName("nope") != "" {
		t.Error("an unknown recipe has a revision or a name")
	}
}
