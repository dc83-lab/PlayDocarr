package server

import (
	"io"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/agentview"
)

// agentDocOp is one operation of openapi-agent.yaml as the test reads it.
type agentDocOp struct {
	Method, Path, OperationID, Summary, Description string
	Params                                          map[string]string // name → in (path | query)
	Body                                            string            // the request body's component schema, "" = none
}

// agentDocSchema is one component schema: its property names and required list.
type agentDocSchema struct {
	Props    []string
	Required []string
}

// agentDoc is openapi-agent.yaml read line by line. The file is hand-written
// in one regular shape (two-space indents, flow-style parameters, request
// bodies and answers as component refs), and this reader holds it to that
// shape: what it cannot read fails the test.
type agentDoc struct {
	Version, InfoVersion string
	Ops                  []agentDocOp
	Schemas              map[string]agentDocSchema
	Refs                 []string // every $ref target
	Defined              map[string]bool
}

func readAgentDoc(t *testing.T) agentDoc {
	t.Helper()
	b, err := os.ReadFile("openapi-agent.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var (
		pathRe   = regexp.MustCompile(`^  (/\S*):$`)
		opRe     = regexp.MustCompile(`^    (get|post|put|delete|patch):$`)
		keyRe    = regexp.MustCompile(`^      (operationId|summary): (.+)$`)
		paramRe  = regexp.MustCompile(`^        - \{name: (\w+), in: (path|query),`)
		bodyRe   = regexp.MustCompile(`^            schema: \{\$ref: "#/components/schemas/(\w+)"\}$`)
		refRe    = regexp.MustCompile(`\$ref: "#/components/(\w+)/(\w+)"`)
		compRe   = regexp.MustCompile(`^  (\w+):$`)
		schemaRe = regexp.MustCompile(`^    (\w+):$`)
		propRe   = regexp.MustCompile(`^        (\w+):`)
		reqRe    = regexp.MustCompile(`^      required: \[(.*)\]$`)
	)
	doc := agentDoc{Schemas: map[string]agentDocSchema{}, Defined: map[string]bool{}}
	lines := strings.Split(string(b), "\n")
	section, comp, path, schema := "", "", "", ""
	var op *agentDocOp
	inBody, inProps := false, false
	for i := 0; i < len(lines); i++ {
		ln := lines[i]
		for _, m := range refRe.FindAllStringSubmatch(ln, -1) {
			doc.Refs = append(doc.Refs, m[1]+"/"+m[2])
		}
		if ln != "" && ln[0] != ' ' {
			section, _, _ = strings.Cut(ln, ":")
			switch {
			case strings.HasPrefix(ln, "openapi: "):
				doc.Version = strings.TrimPrefix(ln, "openapi: ")
			}
			continue
		}
		switch section {
		case "info":
			if v, ok := strings.CutPrefix(ln, "  version: "); ok {
				doc.InfoVersion = v
			}
		case "paths":
			if m := pathRe.FindStringSubmatch(ln); m != nil {
				path = m[1]
				continue
			}
			if m := opRe.FindStringSubmatch(ln); m != nil {
				doc.Ops = append(doc.Ops, agentDocOp{Method: strings.ToUpper(m[1]), Path: path, Params: map[string]string{}})
				op, inBody = &doc.Ops[len(doc.Ops)-1], false
				continue
			}
			if op == nil {
				continue
			}
			if m := keyRe.FindStringSubmatch(ln); m != nil {
				if m[1] == "operationId" {
					op.OperationID = m[2]
				} else {
					op.Summary = m[2]
				}
				continue
			}
			if ln == "      description: >" {
				var text []string
				for i+1 < len(lines) && strings.HasPrefix(lines[i+1], "        ") {
					i++
					text = append(text, strings.TrimSpace(lines[i]))
				}
				op.Description = strings.Join(text, " ")
				continue
			}
			if m := paramRe.FindStringSubmatch(ln); m != nil {
				op.Params[m[1]] = m[2]
				continue
			}
			switch ln {
			case "      requestBody:":
				inBody = true
			case "      responses:":
				inBody = false
			}
			if m := bodyRe.FindStringSubmatch(ln); m != nil && inBody {
				op.Body = m[1]
			}
		case "components":
			if m := compRe.FindStringSubmatch(ln); m != nil {
				comp = m[1]
				continue
			}
			if m := schemaRe.FindStringSubmatch(ln); m != nil {
				doc.Defined[comp+"/"+m[1]] = true
				schema, inProps = "", false
				if comp == "schemas" {
					schema = m[1]
					doc.Schemas[schema] = agentDocSchema{}
				}
				continue
			}
			if schema == "" {
				continue
			}
			s := doc.Schemas[schema]
			switch {
			case ln == "      properties:":
				inProps = true
			case strings.HasPrefix(ln, "      ") && !strings.HasPrefix(ln, "       "):
				inProps = false
				if m := reqRe.FindStringSubmatch(ln); m != nil {
					s.Required = strings.Split(m[1], ", ")
				}
			case inProps:
				if m := propRe.FindStringSubmatch(ln); m != nil {
					s.Props = append(s.Props, m[1])
				}
			}
			doc.Schemas[schema] = s
		}
	}
	return doc
}

var placeholderRe = regexp.MustCompile(`\{([^}]*)\}`)

// sorted is a sorted copy of names, nil for none.
func sorted(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	out := slices.Clone(names)
	sort.Strings(out)
	return out
}

// The agent OpenAPI is the tool list again: the same eleven operations in the
// same order, the same paths and methods as the agent routes, each with its
// tool's name, title, description and arguments; and every agent route is in
// openapi.yaml with x-dpd-role agent.
func TestAgentOpenAPIMatchesTheTools(t *testing.T) {
	doc := readAgentDoc(t)
	if !strings.HasPrefix(doc.Version, "3.") {
		t.Errorf("openapi: %q, want 3.x", doc.Version)
	}
	main, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if v := regexp.MustCompile(`(?m)^  version: (\S+)$`).FindSubmatch(main); v == nil || string(v[1]) != doc.InfoVersion {
		t.Errorf("info.version %q differs from openapi.yaml's", doc.InfoVersion)
	}
	ops, tools := AgentOperations(), mcpTools()
	if len(doc.Ops) != len(ops) || len(ops) != 11 || len(tools) != len(ops) {
		t.Fatalf("%d operations in openapi-agent.yaml, %d agent operations, %d tools", len(doc.Ops), len(ops), len(tools))
	}
	roles := openAPIRoles(t)
	for i, op := range ops {
		got, tool := doc.Ops[i], tools[i]
		route := agentPrefix + op.Path
		if tool.Name != op.Tool {
			t.Fatalf("tool %d is %s, operation %d is %s", i, tool.Name, i, op.Tool)
		}
		if got.OperationID != op.Tool {
			t.Errorf("operation %d: operationId %q, want %q", i, got.OperationID, op.Tool)
		}
		if got.Method != op.Method || placeholderRe.ReplaceAllString(got.Path, "{}") != placeholderRe.ReplaceAllString(route, "{}") {
			t.Errorf("%s: %s %s, the route is %s %s", op.Tool, got.Method, got.Path, op.Method, route)
		}
		if got.Summary != tool.Title {
			t.Errorf("%s: summary %q, the tool's title is %q", op.Tool, got.Summary, tool.Title)
		}
		if got.Description != tool.Description {
			t.Errorf("%s: description differs from the tool's:\n  %s\n  %s", op.Tool, got.Description, tool.Description)
		}
		// The path's placeholder is named like the tool's id argument.
		var inPath []string
		for _, m := range placeholderRe.FindAllStringSubmatch(got.Path, -1) {
			inPath = append(inPath, m[1])
			if got.Params[m[1]] != "path" {
				t.Errorf("%s: {%s} has no path parameter", op.Tool, m[1])
			}
		}
		if want := sorted(slices.DeleteFunc([]string{tool.PathArg}, func(s string) bool { return s == "" })); !slices.Equal(sorted(inPath), want) {
			t.Errorf("%s: path placeholders %v, the tool's id argument %v", op.Tool, inPath, want)
		}
		// The other arguments: the query of a GET, the request body of a POST.
		var args, required []string
		for name := range tool.Properties {
			if name != tool.PathArg {
				args = append(args, name)
			}
		}
		for _, name := range tool.Required {
			if name != tool.PathArg {
				required = append(required, name)
			}
		}
		var gotArgs, gotRequired []string
		for name, in := range got.Params {
			if in == "query" {
				gotArgs = append(gotArgs, name)
			}
		}
		if got.Body != "" {
			if got.Method == "GET" {
				t.Errorf("%s: a GET with a request body", op.Tool)
			}
			gotArgs = append(gotArgs, doc.Schemas[got.Body].Props...)
			gotRequired = doc.Schemas[got.Body].Required
		}
		if !slices.Equal(sorted(gotArgs), sorted(args)) {
			t.Errorf("%s: arguments %v, the tool's %v", op.Tool, sorted(gotArgs), sorted(args))
		}
		if !slices.Equal(sorted(gotRequired), sorted(required)) {
			t.Errorf("%s: required %v, the tool's %v", op.Tool, sorted(gotRequired), sorted(required))
		}
		// The full API documents the same route with role agent and the same operationId.
		if r, ok := roles[op.Method+" "+route]; !ok || r != roleAgent {
			t.Errorf("%s: openapi.yaml has %s %s with x-dpd-role %q (documented %v)", op.Tool, op.Method, route, r, ok)
		}
		if n := strings.Count(string(main), "operationId: "+op.Tool+"\n"); n != 1 {
			t.Errorf("%s: openapi.yaml names this operationId %d times", op.Tool, n)
		}
	}
	// No other route of the full API is documented as an agent's.
	agentOnes := 0
	for _, r := range roles {
		if r == roleAgent {
			agentOnes++
		}
	}
	if agentOnes != len(ops) {
		t.Errorf("openapi.yaml has %d operations with x-dpd-role agent, want %d", agentOnes, len(ops))
	}
	// Every reference resolves.
	for _, ref := range doc.Refs {
		if !doc.Defined[ref] {
			t.Errorf("$ref %s is not defined", ref)
		}
	}
}

// jsonFields lists the JSON names of a struct's fields, embedded structs
// flattened, and which of them are always present (no omitempty or omitzero).
func jsonFields(typ reflect.Type) (all, always []string) {
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if f.Anonymous && name == "" {
			a, b := jsonFields(f.Type)
			all, always = append(all, a...), append(always, b...)
			continue
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		all = append(all, name)
		if !strings.Contains(opts, "omitempty") && !strings.Contains(opts, "omitzero") {
			always = append(always, name)
		}
	}
	return all, always
}

// The answers' schemas are the projection's own types: the same fields, and
// required exactly where a field is always written.
func TestAgentOpenAPISchemasMatchTheAnswers(t *testing.T) {
	doc := readAgentDoc(t)
	for name, v := range map[string]any{
		"AgentError": agentview.Error{}, "Status": agentStatus{}, "Window": agentWindow{}, "Decisions": agentDecisions{},
		"Decision": agentDecision{}, "Worker": agentWorker{}, "TokenInfo": agentToken{}, "Device": agentview.Device{},
		"Player": agentview.Player{}, "DiagnoseAnswer": agentDiagnoseAnswer{}, "FileRow": agentview.FileRow{},
		"File": agentview.File{}, "Video": agentview.Video{}, "Audio": agentview.Audio{}, "Finding": agentview.Finding{},
		"SubtitleTrack": agentview.SubtitleTrack{},
		"Evidence":      agentview.Evidence{}, "Proposal": agentProposal{}, "Plan": agentPlan{}, "Actor": agentview.Actor{},
		"PlanItem": agentview.PlanItem{}, "RefusedFile": agentview.RefusedFile{}, "Fix": agentview.Fix{},
		"Check": agentview.Check{}, "JournalEntry": agentview.JournalEntry{}, "ActivityPlan": agentActivityPlan{},
		"Symptom": agentview.Symptom{}, "Seeding": agentSeeding{}, "Route": agentview.Route{},
	} {
		s, ok := doc.Schemas[name]
		if !ok {
			t.Errorf("no schema %s", name)
			continue
		}
		all, always := jsonFields(reflect.TypeOf(v))
		if !slices.Equal(sorted(s.Props), sorted(all)) {
			t.Errorf("%s: properties %v, the answer writes %v", name, sorted(s.Props), sorted(all))
		}
		if !slices.Equal(sorted(s.Required), sorted(always)) {
			t.Errorf("%s: required %v, always written %v", name, sorted(s.Required), sorted(always))
		}
	}
	// The status lists the three workers the server reports.
	for _, w := range []string{"fix:", "analysis:", "forecast:"} {
		if !strings.Contains(sectionOf(t, "Status"), "            "+w) {
			t.Errorf("Status.workers does not list %s", w)
		}
	}
}

// sectionOf is a component schema's text in openapi-agent.yaml.
func sectionOf(t *testing.T, name string) string {
	t.Helper()
	b, _ := os.ReadFile("openapi-agent.yaml")
	_, rest, ok := strings.Cut(string(b), "\n    "+name+":\n")
	if !ok {
		t.Fatalf("no schema %s", name)
	}
	if i := regexp.MustCompile(`\n    \w+:\n`).FindStringIndex(rest); i != nil {
		rest = rest[:i[0]]
	}
	return rest
}

// The agent OpenAPI is served to anyone — no token, a wrong one, an agent's —
// as the embedded file; the full one still needs a token.
func TestAgentOpenAPIIsServedWithoutAToken(t *testing.T) {
	rig := newAccessRig(t, "env-owner-secret")
	want, err := os.ReadFile("openapi-agent.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, bearer := range []string{"", "dpd_not-a-token", rig.secrets["bot"], rig.secrets["old"]} {
		req, _ := http.NewRequest("GET", rig.url+agentOpenAPIPath, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/yaml" || string(body) != string(want) {
			t.Errorf("bearer %q: %d %s, %d bytes", bearer, resp.StatusCode, resp.Header.Get("Content-Type"), len(body))
		}
	}
	if st, _ := call(t, "GET", rig.url+"/api/v1/openapi.yaml", "", "", ""); st != 401 {
		t.Errorf("the full OpenAPI without a token: %d", st)
	}
	if st, _ := call(t, "POST", rig.url+agentOpenAPIPath, "", "", ""); st != 401 {
		t.Errorf("POST to the agent OpenAPI without a token: %d", st)
	}
}
