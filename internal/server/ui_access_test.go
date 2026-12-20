package server

import (
	"regexp"
	"strings"
	"testing"
)

// GET /whoami names the caller and its role for every role, and nothing else:
// no token id, no secret.
func TestWhoami(t *testing.T) {
	const env = "env-owner-secret"
	rig := newAccessRig(t, env)
	for _, c := range []struct{ bearer, name, role string }{
		{env, "env", "owner"},
		{rig.secrets["admin"], "admin", "owner"},
		{rig.secrets["bot"], "bot", "agent"},
		{rig.secrets["viewer"], "viewer", "read"},
	} {
		status, m := call(t, "GET", rig.url+"/api/v1/whoami", c.bearer, "web", "")
		if status != 200 || m["name"] != c.name || m["role"] != c.role || len(m) != 2 {
			t.Errorf("whoami as %s: %d %v", c.name, status, m)
		}
	}
	for _, bearer := range []string{"", rig.secrets["gone"], "dpd_not-a-token"} {
		if status, m := call(t, "GET", rig.url+"/api/v1/whoami", bearer, "", ""); status != 401 {
			t.Errorf("whoami with %q: %d %v", bearer, status, m)
		}
	}
	local := newAccessRig(t, "")
	if status, m := call(t, "GET", local.url+"/api/v1/whoami", "", "", ""); status != 200 || m["name"] != "local" || m["role"] != "owner" {
		t.Errorf("whoami without any token: %d %v", status, m)
	}
}

// accessBlock is the Agents & access part of app.js.
func accessBlock(t *testing.T, js string) string {
	t.Helper()
	i := strings.Index(js, "// ---- Agents & access (inside Settings)")
	j := strings.Index(js, "// ---- Help")
	if i < 0 || j < i {
		t.Fatal("app.js has no Agents & access block before Help")
	}
	return js[i:j]
}

// Settings has an Agents & access section: tokens with state glyph + word and
// a Revoke button per live token, a create form, the newest 50 audit rows,
// the two agent switches above them (design product-surface-v1 §3: Agents &
// access holds them; saved alone, so the fix hours are not resent), and one
// line instead of tokens and audit for a caller without an owner token.
func TestUIAgentsAndAccess(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	for _, want := range []string{
		"['s-access', 'Agents & access']",
		"<section id=\"s-access\"><h2>Agents &amp; access</h2>${wv ? agentSwitchesHTML(wv) : ''}<div id=\"access\"></div></section>",
		"await drawAccess();",
		"api('/whoami')", "document.body.dataset.role = S.me.role || '';",
		"const TSTATE = {live: ['done', 'Live'], expired: ['wait', 'Expired'], revoked: ['skip', 'Revoked']};",
		`<div class="st ${s[0]}"><div class="wh"><span class="sw">${esc(s[1])}</span><span class="tt">${esc(t.name)}</span>`,
		"${revocable ? `<button class=\"small\" data-revoke=\"${esc(t.id)}\">Revoke</button>` : ''}",
		"api('/tokens/' + encodeURIComponent(b.dataset.revoke), {method: 'DELETE'})",
		`<input id="tkname" maxlength="40"`, `<select id="tkrole">`, `<input id="tkdays" type="number" min="0" max="3650"`,
		"api('/tokens', {method: 'POST', json: {name:",
		"Shown once. Store it in your agent's settings now.", `<button id="tkcopy">Copy</button>`,
		"api('/audit?limit=50')", "<h3>Recent actions</h3>",
		`<th>Time</th><th>Who</th><th>Client</th><th>Action</th><th>Target</th><th>Outcome</th>`,
		`href="#/settings?a=wkagent" data-jump="wkagent"`, `href="#/settings?a=wkagentundo" data-jump="wkagentundo"`,
		"if (S.me.role !== 'owner') {", "Tokens and recent actions need an owner token",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	// The agent switches live in Agents & access and nowhere else; their save sends only them.
	sw := slice(t, js, "function agentSwitchesHTML(wv) {", "\n}\n")
	work := slice(t, js, "function workHTML(wv) {", "\n}\n") + slice(t, js, "function wireWork(v, wv) {", "\n}\n")
	for _, id := range []string{`id="wkagent"`, `id="wkagentundo"`} {
		if !strings.Contains(sw, id) {
			t.Errorf("Agents & access lacks %s", id)
		}
		if strings.Contains(work, id) || strings.Contains(work, "agent_may_") {
			t.Errorf("Fixing still carries %s or sends an agent switch", id)
		}
	}
	mustContain(t, "app.js", js, "${saveButton('id=\"agsave\"', 'Save what agents may do')}",
		"api('/settings/work', {method: 'PUT', json: {agent_may_approve_lossy: $('#wkagent').checked, agent_may_undo: $('#wkagentundo').checked}})",
		"The agent tools never offer these switches; only a person sets them here or in the command line.")
	if strings.Contains(accessBlock(t, js), `type="checkbox"`) {
		t.Error("the token block carries a switch")
	}
	// A read caller sees no button that would be refused.
	css := get(t, s.URL, "/app.css")
	// Filters, the device pick and the Library's page buttons (.keep) stay.
	if !strings.Contains(css, "body[data-role=read] #view button:not(.tile):not([data-pick]):not(.keep){display:none}") {
		t.Error("app.css does not hide write buttons from a read caller")
	}
}

// A new token's secret is shown once: it is never written to the browser's
// storage or to S, and only the one draw after its creation receives it.
func TestUITokenSecretShownOnce(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	block := accessBlock(t, js)
	for _, bad := range []string{"store.set", "localStorage", "sessionStorage", "document.cookie", "S.secret", "S.token", "console."} {
		if strings.Contains(block, bad) {
			t.Errorf("Agents & access uses %s", bad)
		}
	}
	// Every mention of the secret is inside one of these: the draw's argument,
	// its test, the one escaped field, the one call that passes it, and text.
	var spans [][2]int
	for _, a := range []string{"async function drawAccess(secret)", "if (secret)", `value="${esc(secret)}"`,
		"await drawAccess(t.secret)", "The new token's secret", "a lost secret means", "// A new token's secret lives only"} {
		for off := 0; ; {
			i := strings.Index(block[off:], a)
			if i < 0 {
				break
			}
			spans = append(spans, [2]int{off + i, off + i + len(a)})
			off += i + len(a)
		}
	}
	for _, loc := range regexp.MustCompile(`(?i)\bsecret\b`).FindAllStringIndex(block, -1) {
		inside := false
		for _, sp := range spans {
			if loc[0] >= sp[0] && loc[1] <= sp[1] {
				inside = true
			}
		}
		if !inside {
			lo, hi := max(0, loc[0]-40), min(len(block), loc[1]+40)
			t.Errorf("the secret is used in %q", block[lo:hi])
		}
	}
	if strings.Count(block, "drawAccess(t.secret)") != 1 {
		t.Error("the secret must reach exactly one draw")
	}
	// The whole page writes only this key to storage: never a token (the
	// session cookie is HttpOnly).
	for _, m := range regexp.MustCompile(`store\.set\(('[^']*')`).FindAllStringSubmatch(js, -1) {
		if m[1] != "'dpd_profile'" {
			t.Errorf("app.js stores %s", m[1])
		}
	}
	if n := strings.Count(js, "localStorage.setItem"); n != 1 {
		t.Errorf("localStorage.setItem appears %d times; only the store helper may call it", n)
	}
}

// Every token and audit value the section shows goes through esc().
func TestUIAccessEscapesNames(t *testing.T) {
	s := srv("")
	defer s.Close()
	block := accessBlock(t, get(t, s.URL, "/app.js"))
	field := regexp.MustCompile(`\b(t|e)\.(name|role|id|token_name|client|route|method|target|code)\b(\s*(?:===|\?))?`)
	n := 0
	for _, line := range strings.Split(block, "\n") {
		for _, loc := range field.FindAllStringSubmatchIndex(line, -1) {
			if loc[6] >= 0 { // a comparison or a test, not output
				continue
			}
			n++
			before := line[:loc[0]]
			at := strings.LastIndex(before, "esc(")
			if at < 0 || strings.Count(before[at:], "(") <= strings.Count(before[at:], ")") {
				t.Errorf("%s is shown without esc(): %s", line[loc[0]:loc[1]], strings.TrimSpace(line))
			}
		}
	}
	if n < 10 {
		t.Errorf("only %d token or audit values found; the check reads the wrong block", n)
	}
}

// Agents & access says how an agent connects (/mcp, the agent OpenAPI, playdocarr
// mcp) and holds the owner's list of web pages allowed to call /mcp, saved
// alone through PUT /settings/agents and shown escaped.
func TestUIAgentsConnectAndOrigins(t *testing.T) {
	s := srv("")
	defer s.Close()
	block := accessBlock(t, get(t, s.URL, "/app.js"))
	for _, want := range []string{
		"<code>${esc(location.origin)}/mcp</code>", `href="/api/v1/openapi-agent.yaml"`, "<code>playdocarr mcp</code>", "<code>PLAYDOCARR_SERVER</code>",
		"api('/settings/agents')", `id="mcporigins"`, "${esc((origins || []).join('\\n'))}",
		"api('/settings/agents', {method: 'PUT', json: {mcp_allowed_origins: list}})",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("Agents & access lacks %s", want)
		}
	}
}

// Help's "For scripts and AI agents" card names the three ways an agent
// connects and points to Agents & access; it no longer offers playdocarr mcp as the
// whole API.
func TestUIHelpAgentCard(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	i := strings.Index(js, "<h3>For scripts and AI agents</h3>")
	if i < 0 {
		t.Fatal("Help has no For scripts and AI agents card")
	}
	card := js[i:]
	card = card[:strings.Index(card, "</div></div>`;")]
	for _, want := range []string{
		`href="/api/v1/openapi.yaml"`, "<b>agent</b> token", "<code>${esc(location.origin)}/mcp</code>",
		`href="/api/v1/openapi-agent.yaml"`, "<code>playdocarr mcp</code>", `href="#/settings?a=s-access"`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("the agent card lacks %s", want)
		}
	}
	if strings.Contains(card, "as agent tools (<code>playdocarr mcp</code>)") {
		t.Error("the agent card still offers playdocarr mcp as the agent tools of the whole API")
	}
}
