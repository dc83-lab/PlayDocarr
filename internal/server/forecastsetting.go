package server

import (
	"encoding/json"
	"net/http"
)

// The forecast switch (decision 2026-12-11-forecast-default-off-offered): off
// by default, turned on and off in Settings, effective without a restart.
// PLAYDOCARR_FORECAST, set to on or off, fixes the value instead.

// SettingForecast is the stored switch, "on" or "off"; "" = never set (off).
const SettingForecast = "forecast.enabled"

// What ForecastEnv reads from PLAYDOCARR_FORECAST besides "" (not set).
const (
	forecastEnvOn  = "on"
	forecastEnvOff = "off"
)

// Who decides whether forecasts are on (ForecastSettings.SetBy).
const (
	ForecastSetBySettings    = "settings"
	ForecastSetByEnvironment = "environment"
)

// ForecastSettings is the switch in force and what set it. Answered says
// whether a person has ever set the stored switch, on or off: until then the
// first-run wizard asks.
type ForecastSettings struct {
	Enabled  bool   `json:"enabled"`
	SetBy    string `json:"set_by"`
	Answered bool   `json:"answered"`
}

// loadForecastSetting reads the stored switch once, at start; afterwards only
// putForecastSettings changes it. One that cannot be read counts as off.
func (s *Server) loadForecastSetting() {
	v, err := s.cfg.Prefs.Setting(SettingForecast)
	if err != nil {
		s.logf("forecast: the stored setting could not be read, so forecasts are off until it is set again: %v", err)
	}
	s.forecastSaved.Store(err == nil && v == "on")
	s.forecastAnswered.Store(err == nil && v != "")
}

// forecastSettings is the environment's value when it names one, else the
// stored one.
func (s *Server) forecastSettings() ForecastSettings {
	answered := s.forecastAnswered.Load()
	switch s.cfg.ForecastEnv {
	case forecastEnvOn, forecastEnvOff:
		return ForecastSettings{Enabled: s.cfg.ForecastEnv == forecastEnvOn, SetBy: ForecastSetByEnvironment, Answered: answered}
	}
	return ForecastSettings{Enabled: s.forecastSaved.Load(), SetBy: ForecastSetBySettings, Answered: answered}
}

func (s *Server) forecastOn() bool { return s.cfg.Forecasts != nil && s.forecastSettings().Enabled }

// forecastsApply: forecasts are on and the connected media server can answer
// them (a dry run; Jellyfin). Only then do they weigh on a report or a fix
// request: a switch left on after a move to a server without a dry run asks
// nothing (the runner waits not_supported) and withholds nothing.
func (s *Server) forecastsApply() bool {
	if !s.forecastOn() {
		return false
	}
	if s.cfg.Media == nil {
		return true // a fixed connection: its library decides in reportForecasts
	}
	_, ok := s.cfg.Media.Forecaster()
	return ok
}

// forecastOffDetail says why forecasts are off and how they are turned on.
func (s *Server) forecastOffDetail() string {
	if s.forecastSettings().SetBy == ForecastSetByEnvironment {
		return "forecasts are off: " + EnvForecast + "=" + s.cfg.ForecastEnv + " is set in the service's environment"
	}
	return "forecasts are off; turn them on in Settings"
}

func (s *Server) getForecastSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.forecastSettings())
}

func (s *Server) putForecastSettings(w http.ResponseWriter, r *http.Request) {
	var u struct {
		Enabled *bool `json:"enabled"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil || u.Enabled == nil {
		writeErr(w, 400, "bad_request", "body must be {\"enabled\": true|false}")
		return
	}
	if s.forecastSettings().SetBy == ForecastSetByEnvironment {
		writeErr(w, 409, "set_by_environment", EnvForecast+"="+s.cfg.ForecastEnv+" is set in the service's environment and decides this; "+
			"remove the variable and restart the service to change it here")
		return
	}
	v := "off"
	if *u.Enabled {
		v = "on"
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if err := s.cfg.Prefs.SetSettings(map[string]string{SettingForecast: v}); err != nil {
		writeErr(w, 500, "store_error", "the forecast setting could not be saved")
		return
	}
	s.forecastAnswered.Store(true)
	if s.forecastSaved.Swap(*u.Enabled) != *u.Enabled {
		s.forecast.wakeUp()
	}
	writeJSON(w, 200, s.forecastSettings())
}

// wakeUp ends the runner's wait, so that a switch turned on is acted on now.
func (f *forecastRunner) wakeUp() {
	select {
	case f.wake <- struct{}{}:
	default: // a wake-up is already waiting
	}
}
