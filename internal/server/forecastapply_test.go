package server

import (
	"context"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// plainLib is a media server without a dry run (Emby, Plex).
type plainLib struct{}

func (plainLib) Files(context.Context) ([]diagnose.File, error) { return nil, nil }

// Forecasts left on after a move to a server without a dry run ask nothing
// and withhold nothing: only a server that can answer them makes them weigh.
func TestForecastsApplyOnlyWhereTheServerCanAnswer(t *testing.T) {
	s := &Server{cfg: Config{ForecastEnv: "on", Forecasts: &store.Store{}, Media: &Media{}}}
	s.cfg.Media.Set(fakeLib{}, "jellyfin", "", "", SourceEnvironment)
	if !s.forecastOn() || !s.forecastsApply() {
		t.Fatal("a server with a dry run: forecasts do not apply")
	}
	x := diagnose.Result{Verdict: diagnose.NoDirectPlay, File: diagnose.File{ItemID: "i1", SourceID: "s1"},
		Findings: []diagnose.Finding{{Code: diagnose.FindingDVProfile7, Remedy: diagnose.RemedyLossless, Action: "dv_p7_to_p81"}}}
	if why := s.lacksEvidence(x, &fixEvidence{}); why == "" {
		t.Fatal("a fix on the rules alone was not withheld where forecasts apply")
	}
	s.cfg.Media.Set(plainLib{}, "emby", "", "", SourceEnvironment)
	if !s.forecastOn() || s.forecastsApply() {
		t.Fatal("a server without a dry run: forecasts still weigh")
	}
	if why := s.lacksEvidence(x, &fixEvidence{}); why != "" {
		t.Fatalf("withheld on a server that cannot answer: %s", why)
	}
}
