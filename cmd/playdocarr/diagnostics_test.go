package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIDiagnosticsWritesTheDocument(t *testing.T) {
	body := `{"redaction":"Free text in this document was redacted","service":{"version":"1.0.0"}}`
	var auth string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v1/diagnostics" {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Disposition", `attachment; filename="playdocarr-diagnostics-2026-12-11.json"`)
		fmt.Fprint(w, body)
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	t.Setenv("PLAYDOCARR_API_TOKEN", "owner-token")

	var out bytes.Buffer
	if err := diagnosticsCmd(nil, &out); err != nil || out.String() != body {
		t.Fatalf("stdout: %v %q", err, out.String())
	}
	if auth != "Bearer owner-token" {
		t.Errorf("the token was not sent: %q", auth)
	}

	file := filepath.Join(t.TempDir(), "diag.json")
	out.Reset()
	if err := diagnosticsCmd([]string{"-o", file}, &out); err != nil || out.Len() != 0 {
		t.Fatalf("-o: %v %q", err, out.String())
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != body {
		t.Fatalf("the file: %v %q", err, b)
	}
	if err := diagnosticsCmd([]string{"extra"}, &out); err == nil {
		t.Fatal("an argument was taken")
	}
}

// Only the secret settings that are set feed the redaction.
func TestSecretValuesAreTheSetSecrets(t *testing.T) {
	env := map[string]string{"PLAYDOCARR_API_TOKEN": "owner-secret", "PLAYDOCARR_MEDIA_URL": "http://box.example:8096"}
	getenv := func(k string) string { return env[k] }
	got := secretValues(getenv, installSettings(getenv, "data/scratch"))
	if len(got) != 1 || got[0] != "owner-secret" {
		t.Fatalf("secret values: %q", got)
	}
}

func TestCLIDiagnosticsRefused(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		fmt.Fprint(w, `{"error":"role_forbidden","message":"this needs an owner token"}`)
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	var out bytes.Buffer
	err := diagnosticsCmd(nil, &out)
	if err == nil || !strings.Contains(err.Error(), "403") || out.Len() != 0 {
		t.Fatalf("a read token: %v %q", err, out.String())
	}
}
