// Package livetest checks a media server's live answers against the shapes an
// adapter decodes them into, and records them, redacted, as fixtures that the
// offline tests replay through the adapter's own parsers.
//
// Only tests import this package. A live run needs PLAYDOCARR_LIVE_<KIND>_URL and
// PLAYDOCARR_LIVE_<KIND>_KEY (KIND is JELLYFIN, EMBY or PLEX); without them it is
// skipped, so CI never reaches a server. With -dpd.record it writes every
// answer, redacted, to testdata/live/<kind>-<major.minor>/<endpoint>.json.
//
// The shape check is derived from the adapter's own Go types: every field the
// adapter decodes is listed, with the JSON type its Go type needs. A field
// that is not optional must appear in at least one answer wherever its parent
// does (a renamed field disappears everywhere; a field a server leaves out of
// some entries does not); a field that appears must have the expected type.
//
// Redaction keeps only the fields the adapter decodes, so anything else a
// server sends (overviews, people, addresses, image tags) never reaches a
// fixture; every text field must be given a rule (keep, an invented id, name,
// path, file name or time), and a test fails until it has one. The free-text
// redaction of internal/server (diagnostics documents) is not reused: it finds
// paths and addresses inside sentences, while a fixture needs every value of a
// known field replaced, the same original by the same fake each time, so that
// an item id in a session still matches the item it names.
package livetest

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

var record = flag.Bool("dpd.record", false, "write the live answers, redacted, to testdata/live/<kind>-<major.minor>/")

// maxAnswer bounds one answer read by the tap, like the adapters' own decoders.
const maxAnswer = 256 << 20

// maxList is how many entries of a top-level list a recorded fixture keeps.
const maxList = 10

// Kind is how a recorded value is redacted.
type Kind int

const (
	Keep Kind = iota // a codec, a type, a version, an app's name: kept as it is
	ID               // replaced by a stable invented id of the same form
	Name             // a title, a server or device name, a user name: "Name N"
	Path             // an absolute file path: "/media/library/file-N.<ext>"
	File             // a bare file name: "file-N.<ext>"
	Time             // a timestamp: the same layout, an invented date
	Size             // a file size: an invented number
	// Profile is a player's device profile: only its codec, container,
	// subtitle and bitrate lists are kept (profileKeys); its name, id and
	// identification block (a device's name, serial or model) are dropped.
	Profile
)

// Endpoint is one answer the adapter reads.
type Endpoint struct {
	// Name is the fixture's file name without ".json".
	Name string
	// Match says whether a request is this endpoint's.
	Match func(*url.URL) bool
	// Text marks an answer that is not JSON (a log file): it is neither
	// checked nor recorded.
	Text bool
	// Shape is a value of the type the adapter decodes the answer into.
	Shape any
	// Wrap is the top-level key the shape sits under ("MediaContainer" on
	// Plex); "" when the answer is the shape itself.
	Wrap string
	// Optional lists fields that may be missing from every answer.
	Optional []string
	// Rules gives every text field's redaction; numbers and booleans are kept
	// unless a rule says otherwise.
	Rules map[string]Kind
	// Counts names top-level number fields that count a top-level list; a
	// recording cuts the list and sets the count to what it kept, so a
	// replayed listing ends.
	Counts map[string]string
}

// Exact matches a request for exactly this path.
func Exact(path string) func(*url.URL) bool {
	return func(u *url.URL) bool { return u.Path == path }
}

// Pattern matches a path in which each "{}" segment stands for any one
// segment: "/library/metadata/{}".
func Pattern(pattern string) func(*url.URL) bool {
	want := strings.Split(pattern, "/")
	return func(u *url.URL) bool {
		got := strings.Split(u.Path, "/")
		if len(got) != len(want) {
			return false
		}
		for i := range want {
			if want[i] != "{}" && want[i] != got[i] {
				return false
			}
		}
		return true
	}
}

// Suite is one adapter's live test.
type Suite struct {
	// Kind is the adapter's kind ("jellyfin"); its upper case names the
	// environment variables.
	Kind      string
	Endpoints []Endpoint
	// Exercise makes a client for s.URL and s.Key, hands its *http.Client to
	// s.Watch, and calls every read the adapter makes, through the adapter's
	// own methods. A read whose endpoint s.Has denies is skipped. It returns
	// what the server said about itself.
	Exercise func(t *testing.T, s *Session) mediaserver.Info
}

// Session is one run of Exercise.
type Session struct {
	URL, Key string
	tap      *tap
	has      func(string) bool
}

// Watch routes the client's requests through the shape check and recorder.
func (s *Session) Watch(c *http.Client) {
	s.tap.base = c.Transport
	if s.tap.base == nil {
		s.tap.base = http.DefaultTransport
	}
	c.Transport = s.tap
}

// Has says whether the endpoint can answer: always on a live server; on a
// replay, when its fixture was recorded.
func (s *Session) Has(endpoint string) bool { return s.has == nil || s.has(endpoint) }

// Live runs the suite against the server the environment names, or skips.
func (s Suite) Live(t *testing.T) {
	env := "PLAYDOCARR_LIVE_" + strings.ToUpper(s.Kind)
	base, key := os.Getenv(env+"_URL"), os.Getenv(env+"_KEY")
	if base == "" || key == "" {
		t.Skipf("set %s_URL and %s_KEY to test against a live server", env, env)
	}
	sess := s.session(t, base, key, nil)
	info := s.Exercise(t, sess)
	t.Logf("%s server version %q", s.Kind, info.Version)
	sess.tap.finish(t)
	if !*record {
		return
	}
	dir := Dir(s.Kind, info.Version)
	if err := sess.tap.record(dir, secrets(base, key)); err != nil {
		t.Errorf("record: %v", err)
		return
	}
	t.Logf("recorded the answers to %s", dir)
}

// Dir is where a server's recorded answers go, relative to the adapter's
// package: testdata/live/<kind>-<major.minor>, or <kind>-unknown when the
// version does not parse.
func Dir(kind, version string) string {
	mm, ok := mediaserver.MajorMinor(version)
	if !ok {
		mm = "unknown"
	}
	return filepath.Join("testdata", "live", kind+"-"+mm)
}

// Replay replays every recorded fixture directory of the suite's kind
// through the adapter, and checks each answer's shape again. It skips when
// nothing has been recorded.
func (s Suite) Replay(t *testing.T) {
	dirs, err := filepath.Glob(filepath.Join("testdata", "live", s.Kind+"-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) == 0 {
		t.Skipf("no recorded %s answers under testdata/live", s.Kind)
	}
	for _, dir := range dirs {
		want := strings.TrimPrefix(filepath.Base(dir), s.Kind+"-")
		t.Run(filepath.Base(dir), func(t *testing.T) { s.replay(t, dir, want) })
	}
}

// RoundTrip runs the suite against a simulated server, records into a
// temporary directory, fails if any of private reached a fixture, and
// replays what it recorded. It proves the recorder and the replay without a
// live server.
func (s Suite) RoundTrip(t *testing.T, base, key string, private []string) string {
	t.Helper()
	sess := s.session(t, base, key, nil)
	s.Exercise(t, sess)
	sess.tap.finish(t)
	dir := t.TempDir()
	if err := sess.tap.record(dir, secrets(base, key)); err != nil {
		t.Fatalf("record: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("nothing recorded: %v", err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range private {
			if bytes.Contains(b, []byte(p)) {
				t.Errorf("%s keeps %q after redaction", e.Name(), p)
			}
		}
	}
	s.replay(t, dir, "")
	return dir
}

func (s Suite) replay(t *testing.T, dir, wantVersion string) {
	t.Helper()
	srv := replayServer(t, dir, s.Endpoints)
	defer srv.Close()
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name+".json"))
		return err == nil
	}
	sess := s.session(t, srv.URL, "replay-key", has)
	info := s.Exercise(t, sess)
	sess.tap.finish(t)
	if wantVersion != "" && wantVersion != "unknown" {
		if mm, _ := mediaserver.MajorMinor(info.Version); mm != wantVersion {
			t.Errorf("%s: recorded version %q is not %s", dir, info.Version, wantVersion)
		}
	}
}

func (s Suite) session(t *testing.T, base, key string, has func(string) bool) *Session {
	t.Helper()
	eps := make([]*endpoint, 0, len(s.Endpoints))
	for _, e := range s.Endpoints {
		ep, err := compile(e)
		if err != nil {
			t.Fatalf("live test of %s: %v", s.Kind, err)
		}
		eps = append(eps, ep)
	}
	// A server behind a path prefix (Emby's /emby, a reverse proxy's base
	// URL) answers the same endpoints under it: the shape check matches the
	// path after the prefix.
	prefix := ""
	if u, err := url.Parse(base); err == nil {
		prefix = strings.TrimSuffix(u.Path, "/")
	}
	return &Session{URL: base, Key: key, has: has, tap: &tap{eps: eps, prefix: prefix, reached: map[string]bool{}, seen: map[string]bool{},
		reported: map[string]bool{}, first: map[string][]byte{}}}
}

// replayServer answers each request with its endpoint's fixture, 404 when
// the endpoint was not recorded or is not declared.
func replayServer(t *testing.T, dir string, eps []Endpoint) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, e := range eps {
			if e.Text || !e.Match(r.URL) {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, e.Name+".json"))
			if err != nil {
				break
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write(b)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
}

// secrets are strings a recording must never hold: the key and the server's
// address.
func secrets(base, key string) []string {
	out := []string{key, base}
	if u, err := url.Parse(base); err == nil && u.Hostname() != "" {
		out = append(out, u.Hostname())
	}
	return out
}

// jsonType is the JSON type a Go field decodes from.
type jsonType int

const (
	tAny jsonType = iota
	tString
	tInteger
	tNumber
	tBool
	tArray
	tObject
)

func (j jsonType) String() string {
	return [...]string{"any value", "a string", "an integer", "a number", "a boolean", "a list", "an object"}[j]
}

// field is one field the adapter decodes. path is its place in the answer:
// "Items[].MediaSources[].Size", "[].DeviceId" for an answer that is a list.
type field struct {
	path     string
	typ      jsonType
	pointer  bool // a Go pointer: may be missing
	children bool // a list of objects, or an object
}

var (
	unmarshaler = reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()
	rawMessage  = reflect.TypeOf(json.RawMessage(nil))
	timeType    = reflect.TypeOf(time.Time{})
)

// fieldsOf lists every field the type decodes.
func fieldsOf(t reflect.Type) []field {
	var out []field
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Struct && !special(t.Elem()) {
		walkStruct(t.Elem(), "[]", &out)
		return out
	}
	walkStruct(t, "", &out)
	return out
}

func special(t reflect.Type) bool {
	return t == rawMessage || t == timeType || reflect.PointerTo(t).Implements(unmarshaler)
}

func walkStruct(t reflect.Type, prefix string, out *[]field) {
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(sf.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		ft, ptr := sf.Type, false
		if ft.Kind() == reflect.Pointer {
			ft, ptr = ft.Elem(), true
		}
		if sf.Anonymous && name == "" && ft.Kind() == reflect.Struct {
			walkStruct(ft, prefix, out)
			continue
		}
		if name == "" {
			name = sf.Name
		}
		p := join(prefix, name)
		f := field{path: p, pointer: ptr}
		switch {
		case ft == timeType:
			f.typ = tString
		case special(ft):
			f.typ = tAny
		case ft.Kind() == reflect.Struct:
			f.typ, f.children = tObject, true
			*out = append(*out, f)
			walkStruct(ft, p, out)
			continue
		case ft.Kind() == reflect.Slice:
			f.typ = tArray
			el := ft.Elem()
			if el.Kind() == reflect.Pointer {
				el = el.Elem()
			}
			if el.Kind() == reflect.Struct && !special(el) {
				f.children = true
				*out = append(*out, f)
				walkStruct(el, p+"[]", out)
				continue
			}
		case ft.Kind() == reflect.String:
			f.typ = tString
		case ft.Kind() == reflect.Bool:
			f.typ = tBool
		case ft.Kind() >= reflect.Int && ft.Kind() <= reflect.Uint64:
			f.typ = tInteger
		case ft.Kind() == reflect.Float32 || ft.Kind() == reflect.Float64:
			f.typ = tNumber
		}
		*out = append(*out, f)
	}
}

func join(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

// endpoint is an Endpoint with its fields worked out.
type endpoint struct {
	Endpoint
	fields  []field
	byLower map[string]*field
	opt     map[string]bool
}

func compile(e Endpoint) (*endpoint, error) {
	ep := &endpoint{Endpoint: e, byLower: map[string]*field{}, opt: map[string]bool{}}
	if e.Name == "" || e.Match == nil {
		return nil, errors.New("an endpoint needs a name and a match")
	}
	if e.Text {
		return ep, nil
	}
	if e.Shape == nil {
		return nil, fmt.Errorf("endpoint %s: no shape", e.Name)
	}
	ep.fields = fieldsOf(reflect.TypeOf(e.Shape))
	for i := range ep.fields {
		ep.byLower[strings.ToLower(ep.fields[i].path)] = &ep.fields[i]
	}
	known := func(p string) bool { _, ok := ep.byLower[strings.ToLower(p)]; return ok }
	for _, p := range e.Optional {
		if !known(p) {
			return nil, fmt.Errorf("endpoint %s: optional field %s is not one the adapter decodes", e.Name, p)
		}
		ep.opt[p] = true
	}
	for p := range e.Rules {
		if !known(p) {
			return nil, fmt.Errorf("endpoint %s: rule for %s, which the adapter does not decode", e.Name, p)
		}
	}
	for p, list := range e.Counts {
		if !known(p) || !known(list) || strings.Contains(p, ".") || strings.Contains(list, ".") {
			return nil, fmt.Errorf("endpoint %s: count %s of %s must name two top-level fields", e.Name, p, list)
		}
	}
	for _, f := range ep.fields {
		if f.children || f.typ == tInteger || f.typ == tNumber || f.typ == tBool {
			continue
		}
		if _, ok := e.Rules[f.path]; !ok {
			return nil, fmt.Errorf("endpoint %s: field %s has no redaction rule; add one to Rules (Keep, ID, Name, Path, File, Time, Size or Profile)", e.Name, f.path)
		}
	}
	return ep, nil
}

// tap sits between an adapter's client and the server: it checks each answer
// and keeps the first answer of each endpoint for the recorder.
type tap struct {
	base   http.RoundTripper
	eps    []*endpoint
	prefix string // the base URL's own path, cut before matching

	mu       sync.Mutex
	problems []string
	reported map[string]bool
	reached  map[string]bool // endpoint + field: a parent of the field was in an answer
	seen     map[string]bool // endpoint + field: the field was
	asked    map[string]string
	first    map[string][]byte
}

func (tp *tap) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := tp.base.RoundTrip(r)
	if err != nil {
		return resp, err
	}
	var ep *endpoint
	u := r.URL
	if tp.prefix != "" && strings.HasPrefix(u.Path, tp.prefix+"/") {
		cut := *u
		cut.Path = strings.TrimPrefix(u.Path, tp.prefix)
		cut.RawPath = ""
		u = &cut
	}
	for _, e := range tp.eps {
		if e.Match(u) {
			ep = e
			break
		}
	}
	tp.mu.Lock()
	defer tp.mu.Unlock()
	if ep == nil {
		tp.problem(fmt.Sprintf("the adapter called %s %s, which this live test does not declare", r.Method, r.URL.Path))
		return resp, nil
	}
	if ep.Text || resp.StatusCode != http.StatusOK {
		return resp, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(b))
	if tp.asked == nil {
		tp.asked = map[string]string{}
	}
	if _, ok := tp.asked[ep.Name]; !ok {
		tp.asked[ep.Name] = r.Method + " " + r.URL.Path
		tp.first[ep.Name] = b
	}
	tp.check(ep, b)
	return resp, nil
}

func (tp *tap) problem(p string) {
	if !tp.reported[p] {
		tp.reported[p] = true
		tp.problems = append(tp.problems, p)
	}
}

func (tp *tap) where(ep *endpoint) string {
	return ep.Name + " (" + tp.asked[ep.Name] + ")"
}

func decode(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func (tp *tap) check(ep *endpoint, b []byte) {
	v, err := decode(b)
	if err != nil {
		tp.problem(fmt.Sprintf("%s: not JSON: %v", tp.where(ep), err))
		return
	}
	if ep.Wrap != "" {
		obj, _ := v.(map[string]any)
		if v, _, _ = lookup(obj, ep.Wrap); v == nil {
			tp.problem(fmt.Sprintf("%s: no %s in the answer", tp.where(ep), ep.Wrap))
			return
		}
	}
	if len(ep.fields) > 0 && strings.HasPrefix(ep.fields[0].path, "[]") {
		if _, ok := v.([]any); !ok {
			tp.problem(fmt.Sprintf("%s: the answer is %s, the adapter reads a list", tp.where(ep), typeName(v)))
			return
		}
	} else if _, ok := v.(map[string]any); !ok {
		tp.problem(fmt.Sprintf("%s: the answer is %s, the adapter reads an object", tp.where(ep), typeName(v)))
		return
	}
	for _, f := range ep.fields {
		key := ep.Name + "\x00" + f.path
		visit(v, strings.Split(f.path, "."), func(obj map[string]any, name string) {
			tp.reached[key] = true
			val, _, ok := lookup(obj, name)
			if !ok || val == nil {
				return
			}
			tp.seen[key] = true
			if !typeOK(val, f.typ) {
				tp.problem(fmt.Sprintf("%s: field %s is %s, the adapter reads %s", tp.where(ep), f.path, typeName(val), f.typ))
			}
		})
	}
}

// finish reports every problem, and every required field that was missing
// from every answer that had a place for it.
func (tp *tap) finish(t *testing.T) {
	t.Helper()
	for _, p := range tp.collect() {
		t.Error(p)
	}
}

func (tp *tap) collect() []string {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	for _, ep := range tp.eps {
		for _, f := range ep.fields {
			key := ep.Name + "\x00" + f.path
			if tp.reached[key] && !tp.seen[key] && !f.pointer && !ep.opt[f.path] {
				tp.problem(fmt.Sprintf("%s: field %s is missing from every answer", tp.where(ep), f.path))
			}
		}
	}
	return append([]string(nil), tp.problems...)
}

// visit calls fn with every object that holds the field at path segs.
func visit(v any, segs []string, fn func(obj map[string]any, name string)) {
	name, list := strings.CutSuffix(segs[0], "[]")
	if len(segs) == 1 {
		if obj, ok := v.(map[string]any); ok {
			fn(obj, name)
		}
		return
	}
	next := v
	if name != "" {
		obj, ok := v.(map[string]any)
		if !ok {
			return
		}
		next, _, _ = lookup(obj, name)
	}
	if !list {
		visit(next, segs[1:], fn)
		return
	}
	items, _ := next.([]any)
	for _, it := range items {
		visit(it, segs[1:], fn)
	}
}

// lookup finds a key the way encoding/json does: exactly, else ignoring case.
func lookup(obj map[string]any, name string) (any, string, bool) {
	if v, ok := obj[name]; ok {
		return v, name, true
	}
	for k, v := range obj {
		if strings.EqualFold(k, name) {
			return v, k, true
		}
	}
	return nil, "", false
}

func typeOK(v any, t jsonType) bool {
	switch t {
	case tString:
		_, ok := v.(string)
		return ok
	case tInteger:
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		_, err := n.Int64()
		return err == nil
	case tNumber:
		_, ok := v.(json.Number)
		return ok
	case tBool:
		_, ok := v.(bool)
		return ok
	case tArray:
		_, ok := v.([]any)
		return ok
	case tObject:
		_, ok := v.(map[string]any)
		return ok
	}
	return true
}

func typeName(v any) string {
	switch x := v.(type) {
	case string:
		return "a string"
	case json.Number:
		if _, err := x.Int64(); err == nil {
			return "an integer"
		}
		return "a number"
	case bool:
		return "a boolean"
	case []any:
		return "a list"
	case map[string]any:
		return "an object"
	case nil:
		return "null"
	}
	return fmt.Sprintf("%T", v)
}

// record writes the first answer of each endpoint, redacted, into dir. It
// writes nothing if any secret survives redaction.
func (tp *tap) record(dir string, secret []string) error {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	fk := newFakes()
	out := map[string][]byte{}
	names := make([]string, 0, len(tp.first))
	for n := range tp.first {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		var ep *endpoint
		for _, e := range tp.eps {
			if e.Name == n {
				ep = e
			}
		}
		b, err := redactAnswer(ep, tp.first[n], fk)
		if err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
		out[n] = b
	}
	leaks := append([]string{}, secret...)
	leaks = append(leaks, fk.originals()...)
	for n, b := range out {
		for _, s := range leaks {
			if len(s) >= 4 && bytes.Contains(b, []byte(s)) {
				return fmt.Errorf("%s still holds a private value after redaction; nothing was written", n)
			}
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for n, b := range out {
		if err := os.WriteFile(filepath.Join(dir, n+".json"), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}
