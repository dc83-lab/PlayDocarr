package server

// What the consent card allowed, and what a consent from before the card still
// covers (docs/decisions/2026-12-23-consent-card-and-earlier-consents.md).
// Fixes themselves ask only for the lossless consent, as before. Deleting by
// itself asks for more: a library's purge consent acts only while the card is
// accepted. The lossless consent of an installation from before the card counts
// as accepted for what it covered then, so its purge consents of that time go on
// removing undone copies and never reach a held original, which no version
// before the card could make.

import (
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/work"
)

const settingConsentCard = "consent.card"

// How the card counts as accepted (FirstFix.accepted).
const (
	acceptedByCard = "card"
	acceptedBefore = "before_card"
)

// consentCard is the stored state of the card.
type consentCard struct {
	// Since is the first start of a version with the card. BeforeCard says that
	// the lossless consent was given by then.
	Since      time.Time `json:"since"`
	BeforeCard bool      `json:"before_card"`
	// AcceptedAt is the last acceptance; ReportID and DeviceID what it showed.
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	ReportID   string     `json:"report_id,omitempty"`
	DeviceID   string     `json:"device_id,omitempty"`
}

func (s *Server) consentCard() (consentCard, error) {
	var c consentCard
	_, err := s.loadDoc(settingConsentCard, &c)
	return c, err
}

// startConsentCard records, once, at the first start of a version with the
// card, whether the lossless consent was given before it. When it cannot be
// read or saved nothing counts as accepted, and the next start tries again.
func (s *Server) startConsentCard() {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	var c consentCard
	saved, err := s.loadDoc(settingConsentCard, &c)
	if err == nil && saved {
		return
	}
	var ws work.Settings
	if err == nil {
		ws, _, err = s.WorkSettings()
	}
	if err == nil {
		err = s.saveDoc(settingConsentCard, consentCard{Since: s.now().UTC(), BeforeCard: ws.LosslessConsent.Granted})
	}
	if err != nil {
		s.logf("consent card: whether a consent dates from before it could not be recorded: %v; no library deletes by itself until it is", err)
	}
}

// accepted is how the card counts as accepted under ws, "" when it does not. An
// acceptance holds only with the consent it was given with: one withdrawn, or
// given again elsewhere since, does not bring it back.
func (c consentCard) accepted(ws work.Settings) string {
	at := ws.LosslessConsent.At
	switch {
	case !ws.LosslessConsent.Granted || at == nil:
		return ""
	case c.AcceptedAt != nil && !at.After(*c.AcceptedAt):
		return acceptedByCard
	case c.BeforeCard && !at.After(c.Since):
		return acceptedBefore
	}
	return ""
}

// purgeConsent is what a library's purge consent covers now.
func (c consentCard) purgeConsent(ws work.Settings, ps placement.Settings) fixqueue.PurgeConsent {
	if !ps.AutoPurge || ps.AutoPurgeSince == nil || ps.AutoPurgeSince.IsZero() {
		return fixqueue.PurgeConsent{}
	}
	since := *ps.AutoPurgeSince
	switch c.accepted(ws) {
	case acceptedByCard:
		if c.AcceptedAt.After(since) {
			since = *c.AcceptedAt // it acts since then
		}
		return fixqueue.PurgeConsent{Since: since, UndoneCopies: true, HeldOriginals: true}
	case acceptedBefore:
		if !since.After(c.Since) {
			return fixqueue.PurgeConsent{Since: since, UndoneCopies: true}
		}
	}
	return fixqueue.PurgeConsent{}
}

// deleteWaits: the library's purge consent is given and something it covers
// waits for the card.
func (c consentCard) deleteWaits(ws work.Settings, ps placement.Settings) bool {
	if !ps.AutoPurge {
		return false
	}
	p := c.purgeConsent(ws, ps)
	return !p.UndoneCopies || ps.Preset.IsReplace() && !p.HeldOriginals
}

// PurgeConsent is fixqueue.Config.PurgeConsent: what the purge may remove by
// itself in a library with these settings. Nothing while it cannot be read.
func (s *Server) PurgeConsent(ps placement.Settings) fixqueue.PurgeConsent {
	c, err := s.consentCard()
	if err == nil {
		var ws work.Settings
		if ws, _, err = s.WorkSettings(); err == nil {
			return c.purgeConsent(ws, ps)
		}
	}
	s.logf("consent card: it could not be read, so nothing is deleted by itself: %v", err)
	return fixqueue.PurgeConsent{}
}

// acceptCard gives the lossless consent, unless it is given, and marks the card
// accepted: both or neither.
func (s *Server) acceptCard(reportID, deviceID string) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	ws, _, err := s.WorkSettings()
	if err != nil {
		return storeError{err}
	}
	c, err := s.consentCard()
	if err != nil {
		return storeError{err}
	}
	yes, now := true, s.now().UTC().Truncate(time.Second)
	var u workUpdate
	u.LosslessConsent = &struct {
		Granted *bool   `json:"granted"`
		Note    *string `json:"note"`
	}{Granted: &yes}
	ws = mergeWork(ws, u, now)
	if err := ws.Validate(); err != nil {
		return err
	}
	c.AcceptedAt, c.ReportID, c.DeviceID = &now, reportID, deviceID
	if err := s.saveDocs(map[string]any{SettingWork: ws, settingConsentCard: c}); err != nil {
		return storeError{err}
	}
	return nil
}
