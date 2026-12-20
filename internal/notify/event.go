package notify

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// Kind is what an event reports.
type Kind string

// Event kinds.
const (
	KindFinding   Kind = "finding"    // a file that will not direct-play
	KindDigest    Kind = "digest"     // several findings folded into one message
	KindJobDone   Kind = "job_done"   // a fix finished and was verified
	KindJobFailed Kind = "job_failed" // a fix failed; the library file is unchanged
	KindTest      Kind = "test"       // a test-send from the settings page
	KindPurge     Kind = "purge"      // a person's retention purge run ended
	// KindArrWarning: after a fix, a replace or an undo, Radarr or Sonarr
	// manages another file than the expected one, or none, or still describes
	// the file that was there before. Always sent, like a decision: it may
	// lead the *arr to download the item again.
	KindArrWarning Kind = "arr_warning"
	// KindSeeding: copies started waiting for seeding to end before they
	// replace their originals, or such a wait ended — batched into one notice
	// (docs/decisions/2026-12-09-batched-seeding-notice.md). Informational:
	// nothing waits for an answer, so it never carries buttons.
	KindSeeding Kind = "seeding"
)

// Decision event kinds: one per kind of decision, so a receiver can route
// them. Each says a decision opened and carries its link.
const (
	KindDecisionPlan       Kind = "decision_plan"       // a plan's lossless fixes wait for approval
	KindDecisionLossy      Kind = "decision_lossy"      // a plan's lossy fixes wait for approval
	KindDecisionWhenNow    Kind = "decision_when_now"   // a plan asks to run outside the work window
	KindDecisionCanary     Kind = "decision_canary"     // a test copy waits for "did it play right?"
	KindDecisionRegression Kind = "decision_regression" // a copy plays worse than its original
	KindDecisionError      Kind = "decision_error"      // a fix failed
	KindDecisionRelease    Kind = "decision_release"    // a kind's test passed: its held films wait for a click
	KindDecisionWrong      Kind = "decision_wrong"      // a copy was not right on the device: what now
	// KindDecisionPurgeConflict: an automatic purge stopped at a conflict.
	KindDecisionPurgeConflict Kind = "decision_purge_conflict"
)

// DecisionKinds are the decision event kinds.
var DecisionKinds = []Kind{KindDecisionPlan, KindDecisionLossy, KindDecisionWhenNow, KindDecisionCanary,
	KindDecisionRegression, KindDecisionError, KindDecisionRelease, KindDecisionWrong, KindDecisionPurgeConflict}

// DecisionKind is the event kind of a decision of kind decisionKind ("plan",
// "canary", …), or "" for a kind this version does not know.
func DecisionKind(decisionKind string) Kind {
	k := Kind("decision_" + decisionKind)
	if k.IsDecision() {
		return k
	}
	return ""
}

// IsDecision reports whether k is a decision event kind.
func (k Kind) IsDecision() bool {
	for _, d := range DecisionKinds {
		if k == d {
			return true
		}
	}
	return false
}

func (k Kind) valid() bool {
	switch k {
	case KindFinding, KindDigest, KindJobDone, KindJobFailed, KindTest, KindPurge, KindArrWarning, KindSeeding:
		return true
	}
	return k.IsDecision()
}

// Verb is what a chat button asks for.
type Verb string

// Button verbs (decision 2026-12-08-telegram-decision-buttons). What a press
// does is stored with its opaque id; the verb only says which kind of step it
// is, and the host refuses an id pressed with a verb it was not sent with.
const (
	// VerbAnswer answers the decision with the button's stored resolution.
	VerbAnswer Verb = "a"
	// VerbMore opens a second-step keyboard: the symptoms of a test that went
	// wrong, or the list of what a lossy approval loses.
	VerbMore Verb = "m"
	// VerbBack returns from a second-step keyboard to the first one.
	VerbBack Verb = "b"
)

func (v Verb) valid() bool { return v == VerbAnswer || v == VerbMore || v == VerbBack }

// Button is one chat button. ID is the opaque, single-use id the host
// stored for this press; it is never a path.
type Button struct {
	Verb  Verb
	ID    string
	Label string
}

// Keyboard is an inline keyboard: rows of buttons, top to bottom. Long labels
// go one per row.
type Keyboard [][]Button

// Validate checks every button: a label, and data EncodeCallback accepts.
func (k Keyboard) Validate() error {
	for _, row := range k {
		if len(row) == 0 {
			return errors.New("notify: a keyboard row needs a button")
		}
		for _, b := range row {
			if _, err := EncodeCallback(b.Verb, b.ID); err != nil {
				return err
			}
			if b.Label == "" {
				return errors.New("notify: button needs a label")
			}
		}
	}
	return nil
}

// Event is one notification. It carries no filesystem paths unless the host
// deliberately puts one in Text; the default is titles only.
type Event struct {
	ID        string // stable; retries and every channel reuse it
	Kind      Kind
	Title     string
	Text      string
	Link      string // decision link from DecisionLink, or empty
	CreatedAt time.Time
	// Keyboard is attached only to decision notices, and only by the Telegram
	// channel; every other channel shows Link only.
	Keyboard Keyboard
}

// Validate checks the event before any channel sees it.
func (e Event) Validate() error {
	if e.ID == "" || len(e.ID) > 128 || !utf8.ValidString(e.ID) {
		return errors.New("notify: event id must be 1–128 bytes")
	}
	if !e.Kind.valid() {
		return fmt.Errorf("notify: unknown event kind %q", e.Kind)
	}
	if e.Title == "" {
		return errors.New("notify: event needs a title")
	}
	if len(e.Keyboard) > 0 && !e.Kind.IsDecision() {
		return errors.New("notify: buttons belong only to decision notices")
	}
	return e.Keyboard.Validate()
}

// NewEventID returns a random event ID.
func NewEventID() (string, error) { return randomID(16) }

// NewOpaqueID returns a random id for a button: 16 random bytes, base64url.
func NewOpaqueID() (string, error) { return randomID(16) }

func randomID(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// DecisionLink is the Web UI link to a decision record, or "" when
// externalBaseURL is empty or not an http(s) URL. Credentials, query and
// fragment in the base URL are dropped: a link never carries them.
func DecisionLink(externalBaseURL, decisionID string) string {
	if externalBaseURL == "" || decisionID == "" {
		return ""
	}
	u, err := url.Parse(externalBaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	u.User, u.RawQuery, u.Fragment, u.RawFragment = nil, "", "", ""
	return strings.TrimRight(u.String(), "/") + "/#/decisions/" + url.PathEscape(decisionID)
}

// messageText is the plain-text body shared by chat-style shapes: title,
// text and link on separate lines, cut to max runes.
func messageText(e Event, withTitle bool, max int) string {
	var parts []string
	if withTitle {
		parts = append(parts, e.Title)
	}
	if e.Text != "" {
		parts = append(parts, e.Text)
	}
	if e.Link != "" {
		parts = append(parts, e.Link)
	}
	return truncate(strings.Join(parts, "\n\n"), max)
}

// truncate cuts s to at most max runes, marking the cut with an ellipsis.
func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}
