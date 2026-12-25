package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/libpath"
	"github.com/dc83-lab/playdocarr/internal/qbit"
)

// Connections (Settings → Connections): Radarr and Sonarr instances and at
// most one qBittorrent. Every one is optional; with none set the service
// behaves as it does without them. One JSON document in the settings table,
// read and written whole. Secrets (API keys, the qBittorrent password, the
// webhook secret) are stored like the media-server key and never returned:
// the API answers *_set flags. The owner alone changes them; agents never
// write settings.

// SettingConnections is the key of the stored connections document.
const SettingConnections = "connections.settings"

// Limits of the connections document.
const (
	arrInstancesMax = 10
	arrNameMaxLen   = 60
	pathMapMaxLen   = 2000
	// connReadWait is how long a save waits for a new connection's first list.
	connReadWait = 4 * time.Second
)

// WebhookUsername is the username Radarr or Sonarr sends with the "On
// Import" webhook; the instance's webhook secret is the password.
const WebhookUsername = "dpd"

// ArrConnection is one Radarr or Sonarr instance.
type ArrConnection struct {
	ID   string `json:"id"`   // stable; names the instance in the webhook address
	Kind string `json:"kind"` // arr.KindRadarr or arr.KindSonarr
	Name string `json:"name"`
	URL  string `json:"url"`
	// APIKey is the *arr's API key (Settings → General → Security).
	APIKey string `json:"api_key"`
	// PathMap translates the *arr's paths to this machine's:
	// "arr_prefix=local_prefix;…", the PLAYDOCARR_PATH_MAP syntax.
	PathMap string `json:"path_map"`
	// RescanAfterFix: ask the *arr to rescan an item after a fix or an undo.
	RescanAfterFix bool `json:"rescan_after_fix"`
	// ImportHint: accept the *arr's "On Import" webhook as a hint.
	ImportHint bool `json:"import_hint"`
	// WebhookSecret is the webhook's password; made the first time the
	// import hint is switched on.
	WebhookSecret string `json:"webhook_secret,omitempty"`
}

// QBitConnection is the qBittorrent connection.
type QBitConnection struct {
	URL      string `json:"url"`
	Auth     string `json:"auth"` // qbit.AuthPassword, qbit.AuthAPIKey or qbit.AuthNone
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	APIKey   string `json:"api_key,omitempty"`
	// HoldWhileSeeding: a file qBittorrent still seeds keeps its original.
	HoldWhileSeeding bool `json:"hold_while_seeding"`
}

// Connections is the stored document.
type Connections struct {
	Arr         []ArrConnection `json:"arr"`
	QBittorrent *QBitConnection `json:"qbittorrent"`
}

// ArrPathMap is the instance's path map, parsed; a stored map was checked
// when it was saved, so an error here means the document was edited by hand.
func (a ArrConnection) ArrPathMap() (libpath.PathMap, error) {
	return libpath.ParsePathMap(a.PathMap)
}

// QBitConfig is the connection as the qbit client takes it.
func (q QBitConnection) QBitConfig() qbit.Config {
	return qbit.Config{URL: q.URL, Auth: q.Auth, Username: q.Username, Password: q.Password, APIKey: q.APIKey}
}

// Connections returns the connections in force: none until some are saved.
func (s *Server) Connections() (Connections, error) {
	var c Connections
	_, err := s.loadDoc(SettingConnections, &c)
	if c.Arr == nil {
		c.Arr = []ArrConnection{}
	}
	return c, err
}

// ConnectionCheck is the last time a connection was tried, and how it went.
// It is a state of this run, not a setting: kept in memory.
type ConnectionCheck struct {
	At      time.Time `json:"at"`
	OK      bool      `json:"ok"`
	Code    string    `json:"code,omitempty"`    // a Fail code when not OK
	Version string    `json:"version,omitempty"` // what the program called itself when OK
}

// connChecks holds the last check per connection: an *arr by its id, the
// qBittorrent under qbitCheckKey.
type connChecks struct {
	mu sync.Mutex
	m  map[string]ConnectionCheck
}

const qbitCheckKey = "qbittorrent"

func (c *connChecks) set(key string, v ConnectionCheck) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]ConnectionCheck{}
	}
	c.m[key] = v
}

func (c *connChecks) get(key string) *ConnectionCheck {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[key]
	if !ok {
		return nil
	}
	return &v
}

// RecordConnectionCheck records how a connection answered when it was used
// (a library read, a seeding question); err nil = it answered. key is an
// *arr instance's id or "qbittorrent".
func (s *Server) RecordConnectionCheck(key string, err error, code string) {
	c := ConnectionCheck{At: s.now(), OK: err == nil}
	if err != nil {
		c.Code = code
	} else if prev := s.connChecks.get(key); prev != nil {
		c.Version = prev.Version // a use does not ask the version; the last test said it
	}
	s.connChecks.set(key, c)
}

// webhookPath is where an instance's "On Import" webhook is sent.
func webhookPath(id string) string { return "/api/v1/hooks/arr/" + id }

// connectionsView never carries a secret — only whether one is set.
func (s *Server) connectionsView(c Connections) map[string]any {
	list := make([]map[string]any, 0, len(c.Arr))
	for _, a := range c.Arr {
		list = append(list, map[string]any{
			"id": a.ID, "kind": a.Kind, "name": a.Name, "url": withoutUserinfo(a.URL),
			"api_key_set": a.APIKey != "", "path_map": a.PathMap, "paths": s.arrPaths(a),
			"rescan_after_fix": a.RescanAfterFix, "import_hint": a.ImportHint,
			"webhook_secret_set": a.WebhookSecret != "", "webhook_path": webhookPath(a.ID),
			"webhook_username": WebhookUsername, "last_check": s.connChecks.get(a.ID),
			"last_hint": s.arrHints.get(a.ID),
		})
	}
	var q any
	if c.QBittorrent != nil {
		qb := c.QBittorrent
		q = map[string]any{
			"url": withoutUserinfo(qb.URL), "auth": qb.Auth, "username": qb.Username,
			"password_set": qb.Password != "", "api_key_set": qb.APIKey != "",
			"hold_while_seeding": qb.HoldWhileSeeding, "last_check": s.connChecks.get(qbitCheckKey),
		}
	}
	return map[string]any{"arr": list, "qbittorrent": q, "arr_kinds": arr.Kinds, "qbittorrent_auth_modes": qbit.AuthModes}
}

func (s *Server) getConnections(w http.ResponseWriter, r *http.Request) {
	c, err := s.Connections()
	if err != nil {
		writeErr(w, 500, "store_error", "the connections could not be read")
		return
	}
	writeJSON(w, 200, s.connectionsView(c))
}

// arrUpdate is one instance in a PUT. An absent id adds an instance; a
// secret sent empty keeps the saved one.
type arrUpdate struct {
	ID               string  `json:"id"`
	Kind             string  `json:"kind"`
	Name             string  `json:"name"`
	URL              string  `json:"url"`
	APIKey           string  `json:"api_key"`
	PathMap          *string `json:"path_map"`
	RescanAfterFix   *bool   `json:"rescan_after_fix"`
	ImportHint       *bool   `json:"import_hint"`
	NewWebhookSecret bool    `json:"new_webhook_secret"`
}

type qbitUpdate struct {
	URL              string  `json:"url"`
	Auth             string  `json:"auth"`
	Username         *string `json:"username"`
	Password         string  `json:"password"`
	APIKey           string  `json:"api_key"`
	HoldWhileSeeding *bool   `json:"hold_while_seeding"`
}

// connRefusal is a PUT that saved nothing: the status, the code and which
// connection it was about ("" = the request as a whole).
type connRefusal struct {
	status           int
	code, msg, which string
}

func (e *connRefusal) Error() string { return e.msg }

func refuseConn(status int, code, which, msg string) *connRefusal {
	return &connRefusal{status: status, code: code, msg: msg, which: which}
}

// newSecret is 24 random bytes, hex: the webhook's password.
func newSecret() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// cleanURL checks an address and returns it without a trailing slash.
func cleanURL(raw, example, which string) (string, error) {
	v := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", refuseConn(400, "bad_url", which, "the address must look like "+example)
	}
	return v, nil
}

// mergeArr applies the PUT's list to the saved one. It returns the new list
// and the ids whose kind, address or key changed (new ones included).
func mergeArr(cur []ArrConnection, ups []arrUpdate) ([]ArrConnection, map[string]bool, map[string]bool, error) {
	if len(ups) > arrInstancesMax {
		return nil, nil, nil, refuseConn(400, "too_many", "", "at most "+strconv.Itoa(arrInstancesMax)+" Radarr and Sonarr instances")
	}
	byID := map[string]ArrConnection{}
	for _, a := range cur {
		byID[a.ID] = a
	}
	out := []ArrConnection{}
	changed, freshSecret := map[string]bool{}, map[string]bool{}
	names := map[string]bool{}
	for i, u := range ups {
		which := u.ID
		if which == "" {
			which = "#" + strconv.Itoa(i+1)
		}
		a, exists := byID[u.ID]
		if u.ID != "" && !exists {
			return nil, nil, nil, refuseConn(400, "unknown_connection", which, "no saved connection has this id; leave id out to add one")
		}
		if exists {
			delete(byID, u.ID) // one id once in the list
		}
		if !exists {
			a = ArrConnection{ID: newID(), RescanAfterFix: true}
		}
		kind := strings.ToLower(strings.TrimSpace(u.Kind))
		if kind == "" {
			kind = a.Kind
		}
		if arr.Name(kind) == "" {
			return nil, nil, nil, refuseConn(400, "bad_kind", which, "kind must be radarr or sonarr")
		}
		name := strings.TrimSpace(u.Name)
		if name == "" {
			name = a.Name
		}
		if name == "" {
			name = arr.Name(kind)
			for n := 2; names[strings.ToLower(name)]; n++ {
				name = arr.Name(kind) + " " + strconv.Itoa(n)
			}
		}
		if len(name) > arrNameMaxLen {
			return nil, nil, nil, refuseConn(400, "bad_name", which, "a name is at most "+strconv.Itoa(arrNameMaxLen)+" characters")
		}
		if names[strings.ToLower(name)] {
			return nil, nil, nil, refuseConn(400, "duplicate_name", which, "two connections are named "+strconv.Quote(name)+"; give each its own name")
		}
		names[strings.ToLower(name)] = true
		addr := u.URL
		if strings.TrimSpace(addr) == "" {
			addr = a.URL
		}
		example := "http://host:7878"
		if kind == arr.KindSonarr {
			example = "http://host:8989"
		}
		addr, err := cleanURL(addr, example, which)
		if err != nil {
			return nil, nil, nil, err
		}
		key := strings.TrimSpace(u.APIKey)
		// An empty key keeps the saved one, but only for the same kind: a
		// Radarr's key is never sent to a Sonarr.
		if key == "" && kind == a.Kind {
			key = a.APIKey
		}
		if key == "" {
			return nil, nil, nil, refuseConn(400, "no_api_key", which, "an API key is required (in "+arr.Name(kind)+": Settings → General → Security)")
		}
		if u.PathMap != nil {
			pm := strings.TrimSpace(*u.PathMap)
			if len(pm) > pathMapMaxLen {
				return nil, nil, nil, refuseConn(400, "bad_path_map", which, "the path map is too long")
			}
			if _, err := libpath.ParsePathMap(pm); err != nil {
				return nil, nil, nil, refuseConn(400, "bad_path_map", which,
					"the path map is entries arr_prefix=local_prefix separated by \";\", each local prefix an absolute path here (for example /movies=/library/films)")
			}
			a.PathMap = pm
		}
		if !exists || kind != a.Kind || addr != a.URL || key != a.APIKey {
			changed[a.ID] = true
		}
		a.Kind, a.Name, a.URL, a.APIKey = kind, name, addr, key
		if u.RescanAfterFix != nil {
			a.RescanAfterFix = *u.RescanAfterFix
		}
		if u.ImportHint != nil {
			a.ImportHint = *u.ImportHint
		}
		if (a.ImportHint && a.WebhookSecret == "") || u.NewWebhookSecret {
			a.WebhookSecret = newSecret()
			freshSecret[a.ID] = true
		}
		out = append(out, a)
	}
	return out, changed, freshSecret, nil
}

// mergeQBit applies the PUT's qBittorrent to the saved one; changed says
// whether its address or credentials changed (or it is new).
func mergeQBit(cur *QBitConnection, u qbitUpdate) (*QBitConnection, bool, error) {
	q := QBitConnection{HoldWhileSeeding: true, Auth: qbit.AuthPassword}
	exists := cur != nil
	if exists {
		q = *cur
	}
	prev := q
	addr := u.URL
	if strings.TrimSpace(addr) == "" {
		addr = q.URL
	}
	addr, err := cleanURL(addr, "http://host:8080", qbitCheckKey)
	if err != nil {
		return nil, false, err
	}
	auth := strings.ToLower(strings.TrimSpace(u.Auth))
	if auth == "" {
		auth = q.Auth
	}
	switch auth {
	case qbit.AuthPassword, qbit.AuthAPIKey, qbit.AuthNone:
	default:
		return nil, false, refuseConn(400, "bad_auth", qbitCheckKey, "auth must be password, api_key or none")
	}
	q.URL, q.Auth = addr, auth
	if u.Username != nil {
		q.Username = strings.TrimSpace(*u.Username)
	}
	if u.Password != "" {
		q.Password = u.Password
	}
	if k := strings.TrimSpace(u.APIKey); k != "" {
		q.APIKey = k
	}
	// Only the credentials of the chosen way are kept.
	switch auth {
	case qbit.AuthPassword:
		q.APIKey = ""
		if q.Username == "" {
			return nil, false, refuseConn(400, "no_username", qbitCheckKey, "a username is required to log in (or choose an API key, or none)")
		}
	case qbit.AuthAPIKey:
		q.Username, q.Password = "", ""
		if q.APIKey == "" {
			return nil, false, refuseConn(400, "no_api_key", qbitCheckKey, "an API key is required (qBittorrent 5.2 and later: Options → Web UI)")
		}
	case qbit.AuthNone:
		q.Username, q.Password, q.APIKey = "", "", ""
	}
	if u.HoldWhileSeeding != nil {
		q.HoldWhileSeeding = *u.HoldWhileSeeding
	}
	changed := !exists || q.URL != prev.URL || q.Auth != prev.Auth || q.Username != prev.Username ||
		q.Password != prev.Password || q.APIKey != prev.APIKey
	return &q, changed, nil
}

// putConnections changes the connections. An absent field keeps what is
// saved: arr absent keeps the list, arr present is the whole list (an
// instance left out is removed); qbittorrent null removes it. Every
// connection whose address or credentials changed is tested first; one
// failed test saves nothing.
func (s *Server) putConnections(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Arr         *[]arrUpdate    `json:"arr"`
		QBittorrent json.RawMessage `json:"qbittorrent"`
		Retest      bool            `json:"retest"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "body must be a JSON object with arr and/or qbittorrent")
		return
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	cur, err := s.Connections()
	if err != nil {
		writeErr(w, 500, "store_error", "the connections could not be read")
		return
	}
	next := Connections{Arr: cur.Arr, QBittorrent: cur.QBittorrent}
	arrChanged, fresh := map[string]bool{}, map[string]bool{}
	if req.Arr != nil {
		next.Arr, arrChanged, fresh, err = mergeArr(cur.Arr, *req.Arr)
		if err != nil {
			s.writeConnRefusal(w, err)
			return
		}
	}
	qbitChanged := false
	switch raw := strings.TrimSpace(string(req.QBittorrent)); raw {
	case "":
	case "null":
		next.QBittorrent = nil
	default:
		var u qbitUpdate
		d := json.NewDecoder(strings.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&u); err != nil {
			writeErr(w, 400, "bad_request", "qbittorrent must be an object with url, auth, username, password, api_key, hold_while_seeding")
			return
		}
		next.QBittorrent, qbitChanged, err = mergeQBit(cur.QBittorrent, u)
		if err != nil {
			s.writeConnRefusal(w, err)
			return
		}
	}
	if req.Retest {
		for _, a := range next.Arr {
			arrChanged[a.ID] = true
		}
		qbitChanged = next.QBittorrent != nil
	}
	// Test before anything is saved: the working connections stay as they
	// were when one fails.
	type result struct {
		key   string
		check ConnectionCheck
	}
	var results []result
	for i, a := range next.Arr {
		if !arrChanged[a.ID] {
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		st, err := arr.Test(ctx, a.Kind, a.URL, a.APIKey, nil)
		cancel()
		if err != nil {
			code := arr.Failure(err)
			s.logf("%s test %q failed: %v", arr.Name(a.Kind), a.Name, err)
			// A saved instance is named by its id, a new one by its place in
			// the list (its id was only made for this request).
			which := "#" + strconv.Itoa(i+1)
			if existed(cur.Arr, a.ID) {
				which = a.ID
				s.connChecks.set(a.ID, ConnectionCheck{At: s.now(), Code: code})
			}
			s.writeConnRefusal(w, refuseConn(422, code, which, arrFailed(a, code, err)))
			return
		}
		results = append(results, result{a.ID, ConnectionCheck{At: s.now(), OK: true, Version: st.Version}})
	}
	if qbitChanged && next.QBittorrent != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		v, err := qbit.Test(ctx, next.QBittorrent.QBitConfig(), nil)
		cancel()
		if err != nil {
			code := qbit.Failure(err)
			s.logf("qBittorrent test failed: %v", err)
			if cur.QBittorrent != nil {
				s.connChecks.set(qbitCheckKey, ConnectionCheck{At: s.now(), Code: code})
			}
			s.writeConnRefusal(w, refuseConn(422, code, qbitCheckKey, qbitFailed(next.QBittorrent.Auth, code, err)))
			return
		}
		results = append(results, result{qbitCheckKey, ConnectionCheck{At: s.now(), OK: true, Version: v}})
	}
	if err := s.saveDoc(SettingConnections, next); err != nil {
		writeErr(w, 500, "store_error", "the connections could not be saved")
		return
	}
	for _, res := range results {
		s.connChecks.set(res.key, res.check)
	}
	// An instance removed, or read from another address, key or path map
	// now, drops its list (and the client in it) at once: no rescan or
	// history read goes to the old one.
	s.forgetArr(next.Arr)
	// The new list is read now, so that the answer can say where its folders are here.
	if unread := s.unreadArr(next.Arr); len(unread) > 0 && req.Arr != nil {
		s.readArrPicked(r.Context(), connReadWait, unread)
	}
	out := s.connectionsView(next)
	// A webhook secret made now is shown this once, so the owner can paste
	// it into Radarr or Sonarr; afterwards only webhook_secret_set.
	for i, a := range next.Arr {
		if fresh[a.ID] {
			out["arr"].([]map[string]any)[i]["webhook_secret"] = a.WebhookSecret
		}
	}
	writeJSON(w, 200, out)
}

func existed(list []ArrConnection, id string) bool {
	for _, a := range list {
		if a.ID == id {
			return true
		}
	}
	return false
}

func (s *Server) writeConnRefusal(w http.ResponseWriter, err error) {
	var cr *connRefusal
	if !errors.As(err, &cr) {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	body := map[string]any{"error": cr.code, "message": cr.msg}
	if cr.which != "" {
		body["connection"] = cr.which
	}
	writeJSON(w, cr.status, body)
}

// arrFailed is the sentence for a failed *arr test.
func arrFailed(a ArrConnection, code string, err error) string {
	name := arr.Name(a.Kind)
	switch code {
	case arr.FailUnreachable:
		return "could not reach " + name + " at this address (" + transportCause(err.Error()) +
			"); check the address and port, and that this service can reach that machine"
	case arr.FailKeyRefused:
		return name + " at this address refused this API key; copy it again from " + name + " → Settings → General → Security"
	}
	var ke *arr.KindError
	if errors.As(err, &ke) && ke.Got != "" {
		return "this address answers as " + ke.Got + ", not " + name + "; check the address and the kind"
	}
	return "this does not look like " + name + ": it did not answer as " + name + " does; check the address and the port"
}

// qbitFailed is the sentence for a failed qBittorrent test.
func qbitFailed(auth, code string, err error) string {
	switch code {
	case qbit.FailUnreachable:
		return "could not reach qBittorrent at this address (" + transportCause(err.Error()) +
			"); check the address and port of its Web UI, and that this service can reach that machine"
	case qbit.FailBanned:
		return "qBittorrent has banned this service's address after failed logins; wait for the ban to end or lift it in qBittorrent, then check the username and password"
	case qbit.FailKeyRefused:
		switch auth {
		case qbit.AuthAPIKey:
			return "qBittorrent refused this API key; copy it again from qBittorrent → Options → Web UI"
		case qbit.AuthNone:
			return "qBittorrent asks this service to log in; give a username and password or an API key"
		}
		return "qBittorrent refused this username or password; check them in qBittorrent → Options → Web UI"
	}
	return "this does not look like qBittorrent's Web UI: it did not answer as qBittorrent does; check the address and the port"
}
