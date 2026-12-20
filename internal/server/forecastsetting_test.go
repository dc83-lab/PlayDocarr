package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// put sends PUT /settings/forecast and gives the status and the answer.
func (r *forecastRig) put(body string) (int, map[string]any) {
	r.t.Helper()
	w := httptest.NewRecorder()
	r.api.Handler().ServeHTTP(w, localRequest("PUT", "/api/v1/settings/forecast", strings.NewReader(body)))
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		r.t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Code, m
}

// turn sets the stored switch through the API.
func (r *forecastRig) turn(on bool) {
	r.t.Helper()
	if st, m := r.put(fmt.Sprintf(`{"enabled":%t}`, on)); st != 200 || m["enabled"] != on || m["set_by"] != "settings" {
		r.t.Fatalf("turn %t: %d %v", on, st, m)
	}
}

func (r *forecastRig) settings() string {
	r.t.Helper()
	w := httptest.NewRecorder()
	r.api.Handler().ServeHTTP(w, localRequest("GET", "/api/v1/settings/forecast", nil))
	if w.Code != 200 {
		r.t.Fatalf("%d %s", w.Code, w.Body)
	}
	return strings.TrimSpace(w.Body.String())
}

// envRig is the forecast rig with PLAYDOCARR_FORECAST as given and its settings kept
// in the store.
func envRig(t *testing.T, env string) *forecastRig {
	t.Helper()
	r := newForecastRig(t)
	r.cfg.ForecastEnv, r.cfg.Prefs = env, r.db
	r.api = New(r.cfg)
	return r
}

// With PLAYDOCARR_FORECAST not set the switch is off until it is turned on in
// Settings; turned off again, nothing more is asked. It outlives a restart.
func TestForecastSettingTurnsForecastsOnAndOff(t *testing.T) {
	r := envRig(t, "")
	if got := r.settings(); got != `{"enabled":false,"set_by":"settings","answered":false}` {
		t.Fatalf("default: %s", got)
	}
	r.step("")
	if n := r.jf.total(); n != 0 {
		t.Fatalf("off: %d requests to the media server", n)
	}
	r.waits("off")
	if st := r.status(); st.On || st.SetBy != ForecastSetBySettings || !strings.Contains(st.Waiting.Detail, "turn them on in Settings") {
		t.Fatalf("status while off: %+v", st)
	}

	r.turn(true)
	r.waits("starting")
	r.step("i1")
	if st := r.status(); !st.On || st.SetBy != ForecastSetBySettings || st.Pending != 1 {
		t.Fatalf("status while on: %+v", st)
	}

	r.turn(false)
	r.later()
	r.step("i1")
	if st := r.status(); st.On || st.Pending != 0 || st.Waiting == nil || st.Waiting.Reason != "off" {
		t.Fatalf("status once off again: %+v", st)
	}

	r.turn(true)
	r.api = New(r.cfg) // a restart
	if got := r.settings(); got != `{"enabled":true,"set_by":"settings","answered":true}` {
		t.Fatalf("after a restart: %s", got)
	}
	r.step("i1,i2")
}

// "Not now" is an answer: forecasts stay off, and no later visit of the
// first-run wizard, after a restart included, asks again.
func TestForecastNotNowIsAnAnswer(t *testing.T) {
	r := envRig(t, "")
	r.turn(false)
	const want = `{"enabled":false,"set_by":"settings","answered":true}`
	if got := r.settings(); got != want {
		t.Fatalf("after Not now: %s", got)
	}
	r.api = New(r.cfg) // a restart
	if got := r.settings(); got != want {
		t.Fatalf("after a restart: %s", got)
	}
	r.step("")
}

// The loop started while forecasts are off is still there when they are
// turned on, and acts on it at once rather than at its next look.
func TestRunForecastsPicksUpTheSwitch(t *testing.T) {
	r := envRig(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.api.RunForecasts(ctx, t.Logf); close(done) }()
	select {
	case <-done:
		t.Fatal("the loop ended while forecasts were off")
	case <-time.After(50 * time.Millisecond):
	}
	if n := r.jf.total(); n != 0 {
		t.Fatalf("off: %d requests to the media server", n)
	}
	r.turn(true)
	for end := time.Now().Add(5 * time.Second); r.jf.asked() == ""; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("turned on, but nothing was asked")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
}

// PLAYDOCARR_FORECAST wins over the stored switch, which then cannot be changed.
func TestForecastEnvironmentWinsOverTheSetting(t *testing.T) {
	for _, c := range []struct{ env, stored, asked string }{{"off", "on", ""}, {"on", "off", "i1"}} {
		t.Run(c.env, func(t *testing.T) {
			r := envRig(t, c.env)
			if err := r.db.SetSettings(map[string]string{SettingForecast: c.stored}); err != nil {
				t.Fatal(err)
			}
			r.api = New(r.cfg)
			if got, want := r.settings(), fmt.Sprintf(`{"enabled":%t,"set_by":"environment","answered":true}`, c.env == "on"); got != want {
				t.Fatalf("%s, want %s", got, want)
			}
			for _, body := range []string{`{"enabled":true}`, `{"enabled":false}`} {
				st, m := r.put(body)
				if msg, _ := m["message"].(string); st != 409 || m["error"] != "set_by_environment" || !strings.Contains(msg, "PLAYDOCARR_FORECAST="+c.env) {
					t.Fatalf("PUT %s: %d %v", body, st, m)
				}
			}
			if v, err := r.db.Setting(SettingForecast); err != nil || v != c.stored {
				t.Fatalf("a refused change was stored: %q %v", v, err)
			}
			r.step(c.asked)
			st := r.status()
			if st.On != (c.env == "on") || st.SetBy != ForecastSetByEnvironment {
				t.Fatalf("status: %+v", st)
			}
			if !st.On && !strings.Contains(st.Waiting.Detail, "PLAYDOCARR_FORECAST=off") {
				t.Fatalf("the status does not name the variable: %+v", st.Waiting)
			}
		})
	}
}

func TestPutForecastSettingsRefusesABadBody(t *testing.T) {
	r := envRig(t, "")
	for _, bad := range []string{`{}`, `{"enabled":"yes"}`, `{"enabled":null}`, `{"enabled":true,"set_by":"settings"}`, `nope`} {
		if st, m := r.put(bad); st != 400 || m["error"] != "bad_request" {
			t.Errorf("%s: %d %v", bad, st, m)
		}
	}
	if v, _ := r.db.Setting(SettingForecast); v != "" {
		t.Fatalf("stored %q", v)
	}
}

// brokenPrefs is a settings store that cannot be read or written.
type brokenPrefs struct{}

func (brokenPrefs) Setting(string) (string, error)      { return "", errors.New("disk I/O error") }
func (brokenPrefs) SetSettings(map[string]string) error { return errors.New("disk I/O error") }

// A switch that could not be saved is not turned.
func TestForecastSettingThatCannotBeSaved(t *testing.T) {
	r := newForecastRig(t)
	r.cfg.ForecastEnv, r.cfg.Prefs = "", brokenPrefs{}
	r.api = New(r.cfg)
	if st, m := r.put(`{"enabled":true}`); st != 500 || m["error"] != "store_error" {
		t.Fatalf("%d %v", st, m)
	}
	if got := r.settings(); got != `{"enabled":false,"set_by":"settings","answered":false}` {
		t.Fatal(got)
	}
}
