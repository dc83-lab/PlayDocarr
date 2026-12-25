package server

import (
	"testing"
)

// The share question is asked in Settings only, word for word; Home never asks for it.
func TestUIShareQuestion(t *testing.T) {
	js := readUI(t)
	mustNotContain(t, "Home", slice(t, js, "screens.home = async v => {", "\n};\n"), "/share/", "SHARE_QUESTION")
	mustContain(t, "app.js", js, "const SHARE_QUESTION = '"+SharePrepareQuestion+"';")
	if SharePrepareQuestion != "Prepare shareable player results? You review and post each report yourself." {
		t.Error("the share question is not worded as decided")
	}
}
