// An external test package: players imports profilereport.
package profilereport_test

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/profilereport"
)

func TestFingerprintMatchesTheSessionRoute(t *testing.T) {
	doc, err := os.ReadFile("testdata/report.md")
	if err != nil {
		t.Fatal(err)
	}
	r, err := profilereport.Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	cp, ok := players.NewClientProfile("d", "tv", r.Client, r.ClientVersion, r.Profile, time.Time{})
	if !ok || cp.Hash != r.Fingerprint || len(r.Fingerprint) != 64 {
		t.Fatalf("report %s, session route %s", r.Fingerprint, cp.Hash)
	}
	// Formatting of the profile does not change the fingerprint.
	pretty := bytes.ReplaceAll(doc, []byte(`"MaxStaticBitrate": 100000000`), []byte("\"MaxStaticBitrate\":   100000000"))
	r2, err := profilereport.Parse(pretty)
	if err != nil || r2.Fingerprint != r.Fingerprint {
		t.Fatalf("%v %s %s", err, r2.Fingerprint, r.Fingerprint)
	}
}
