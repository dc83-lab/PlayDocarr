package notify

import (
	"strings"
	"testing"
	"time"
)

func TestCallbackCodec(t *testing.T) {
	id, err := NewOpaqueID()
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []Verb{VerbAnswer, VerbMore, VerbBack} {
		data, err := EncodeCallback(v, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) > MaxCallbackData || data != "v1:"+string(v)+":"+id {
			t.Fatalf("encoded %q", data)
		}
		gv, gid, err := ParseCallback(data)
		if err != nil || gv != v || gid != id {
			t.Fatalf("parse %q = %q %q %v", data, gv, gid, err)
		}
	}

	bad := []string{
		"",
		"v1:a",
		"v2:a:" + id,
		"v1:delete:" + id,
		"v1:now:" + id, // the verbs of an earlier draft, never sent by a release
		"v1:tonight:" + id,
		"v1:a:" + id + ":extra",
		"v1:a:/media/movies/a.mkv",
		"v1:a:../../etc/passwd/xxxxxx",
		"v1:a:short",
		"v1:a:" + strings.Repeat("a", 60),
		"v1:a:" + id + " ",
		"V1:a:" + id,
	}
	for _, s := range bad {
		if _, _, err := ParseCallback(s); err != ErrBadCallback {
			t.Errorf("ParseCallback(%q) accepted", s)
		}
	}
	if _, err := EncodeCallback(VerbAnswer, strings.Repeat("a", 60)); err == nil {
		t.Error("encoded over 64 bytes")
	}
	if _, err := EncodeCallback("delete", id); err == nil {
		t.Error("encoded an unknown verb")
	}
	other, _ := NewOpaqueID()
	if other == id {
		t.Error("opaque ids repeat")
	}
}

func TestDecisionLink(t *testing.T) {
	cases := []struct{ base, id, want string }{
		{"", "d1", ""},
		{"https://dpd.example.org", "", ""},
		{"https://dpd.example.org", "d1", "https://dpd.example.org/#/decisions/d1"},
		{"https://dpd.example.org/sub/", "d1", "https://dpd.example.org/sub/#/decisions/d1"},
		{"https://user:pass@dpd.example.org/?token=x#frag", "d1", "https://dpd.example.org/#/decisions/d1"},
		{"https://dpd.example.org", "a/b c", "https://dpd.example.org/#/decisions/a%2Fb%20c"},
		{"javascript:alert(1)", "d1", ""},
		{"dpd.example.org", "d1", ""},
	}
	for _, tc := range cases {
		if got := DecisionLink(tc.base, tc.id); got != tc.want {
			t.Errorf("DecisionLink(%q, %q) = %q, want %q", tc.base, tc.id, got, tc.want)
		}
	}
}

func TestEventValidate(t *testing.T) {
	id, _ := NewOpaqueID()
	kb := Keyboard{{{Verb: VerbAnswer, ID: id, Label: "Approve"}}, {{Verb: VerbMore, ID: id, Label: "Show the loss"}}}
	ok := Event{ID: "e1", Kind: KindDecisionPlan, Title: "t", Keyboard: kb}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []Event{
		{Kind: KindFinding, Title: "t"},
		{ID: "e", Kind: "other", Title: "t"},
		{ID: "e", Kind: KindTest},
		{ID: "e", Kind: KindJobDone, Title: "t", Keyboard: kb},
		{ID: "e", Kind: KindFinding, Title: "t", Keyboard: kb},
		{ID: "e", Kind: KindDecisionPlan, Title: "t", Keyboard: Keyboard{{{Verb: VerbAnswer, ID: "/a/path", Label: "x"}}}},
		{ID: "e", Kind: KindDecisionPlan, Title: "t", Keyboard: Keyboard{{{Verb: VerbAnswer, ID: id}}}},
		{ID: "e", Kind: KindDecisionPlan, Title: "t", Keyboard: Keyboard{{{Verb: "now", ID: id, Label: "x"}}}},
		{ID: "e", Kind: KindDecisionPlan, Title: "t", Keyboard: Keyboard{{}}},
	}
	for i, e := range bad {
		if e.Validate() == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("абвгд", 5); got != "абвгд" {
		t.Errorf("%q", got)
	}
	if got := truncate("абвгде", 5); got != "абвг…" {
		t.Errorf("%q", got)
	}
}

func TestPairingCodes(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p := &PairingCodes{TTL: time.Minute, Now: func() time.Time { return now }}
	code, err := p.New()
	if err != nil {
		t.Fatal(err)
	}
	if p.Consume("wrong") {
		t.Fatal("wrong code accepted")
	}
	if !p.Consume(code) {
		t.Fatal("valid code refused")
	}
	if p.Consume(code) {
		t.Fatal("code reused")
	}
	code, _ = p.New()
	now = now.Add(2 * time.Minute)
	if p.Consume(code) {
		t.Fatal("expired code accepted")
	}
	first, _ := p.New()
	second, _ := p.New()
	if p.Consume(first) || !p.Consume(second) {
		t.Fatal("a new code must replace the old one")
	}
}

// Each decision kind has its own valid event kind; a decision event takes a
// link and a keyboard.
func TestDecisionKinds(t *testing.T) {
	for _, dk := range []string{"plan", "lossy", "when_now", "canary", "regression", "error"} {
		k := DecisionKind(dk)
		if k != Kind("decision_"+dk) || !k.IsDecision() {
			t.Fatalf("%s: %q", dk, k)
		}
		e := Event{ID: "abc", Kind: k, Title: "t", Link: DecisionLink("https://dpd.example", "abc")}
		if err := e.Validate(); err != nil {
			t.Fatalf("%s: %v", dk, err)
		}
		id, _ := NewOpaqueID()
		e.Keyboard = Keyboard{{{Verb: VerbAnswer, ID: id, Label: "Dismiss"}}}
		if err := e.Validate(); err != nil {
			t.Fatalf("%s refused a button: %v", dk, err)
		}
	}
	for _, bad := range []string{"", "nonsense", "decision_plan"} {
		if DecisionKind(bad) != "" {
			t.Fatalf("%q has an event kind", bad)
		}
	}
	if KindFinding.IsDecision() {
		t.Fatal("a finding is not a decision")
	}
}
