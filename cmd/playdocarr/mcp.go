package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// playdocarr mcp is the stdio bridge for desktop MCP clients: a relay to the
// server's POST /mcp, and nothing more. Each line on stdin is one JSON-RPC
// message, POSTed as it is with the agent token from PLAYDOCARR_API_TOKEN; the answer
// goes back as one line on stdout, and an accepted notification (202) writes
// nothing. The tool list, the policy and every refusal live on the server, so
// the bridge and a network client see the same 11 tools (design
// product-surface-v1 §5).

// mcpBridgeMaxLine caps one stdin message; the server refuses a body over
// 1 MiB anyway, with an answer the client can read.
const mcpBridgeMaxLine = 4 << 20

// mcpBridgeMaxAnswer caps one answer read from the server.
const mcpBridgeMaxAnswer = 16 << 20

// mcpBridgeTimeout bounds one request: a diagnose that builds a new report
// of a large library is the slowest tool.
const mcpBridgeTimeout = 15 * time.Minute

const mcpNoTokenHelp = `playdocarr mcp needs an agent token, and PLAYDOCARR_API_TOKEN is not set.
The owner creates one in the web page under Settings → Agents & access
(or with: playdocarr token create NAME --role agent) and the MCP client starts
playdocarr mcp with PLAYDOCARR_API_TOKEN set to it, and PLAYDOCARR_SERVER set to the service's
address when it is not ` + defaultServer + `.
`

const mcpOwnerTokenHelp = `playdocarr mcp: the server refuses this token because it is an owner token.
Agents get their own token: create one in Settings → Agents & access
(or with: playdocarr token create NAME --role agent) and give the MCP client
that one in PLAYDOCARR_API_TOKEN instead.
`

const mcpBadTokenHelp = `playdocarr mcp: the server does not accept the token in PLAYDOCARR_API_TOKEN (unknown,
revoked or expired). Create an agent token in Settings → Agents & access.
`

const defaultServer = "http://127.0.0.1:8787"

func mcpMain() error {
	return mcpRelay(os.Stdin, os.Stdout, os.Stderr, env("PLAYDOCARR_SERVER", defaultServer), os.Getenv("PLAYDOCARR_API_TOKEN"))
}

// mcpBridge relays one client's messages to one server.
type mcpBridge struct {
	endpoint string
	token    string
	client   *http.Client
	stderr   io.Writer
	// version is the protocol revision an older client agreed in initialize;
	// it goes on every later message that names none.
	version string
	warned  map[string]bool
}

// mcpRelay serves one client: in and out are its stdio, errOut its log.
func mcpRelay(in io.Reader, out, errOut io.Writer, server, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		fmt.Fprint(errOut, mcpNoTokenHelp)
		return errors.New("no agent token in PLAYDOCARR_API_TOKEN")
	}
	b := &mcpBridge{endpoint: strings.TrimRight(server, "/") + "/mcp", token: token,
		client: &http.Client{Timeout: mcpBridgeTimeout}, stderr: errOut, warned: map[string]bool{}}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 1<<16), mcpBridgeMaxLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		answer := b.relay(line)
		if answer == nil {
			continue
		}
		if _, err := out.Write(append(answer, '\n')); err != nil {
			return err
		}
	}
	return sc.Err()
}

// bridgeMessage is what the bridge reads of a line to set the headers.
type bridgeMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Name json.RawMessage `json:"name"`
		Meta map[string]any  `json:"_meta"`
	} `json:"params"`
}

// relay POSTs one message and returns the line to write back; nil = nothing
// (a notification, or an answer the server sent none for).
func (b *mcpBridge) relay(line []byte) []byte {
	var msg bridgeMessage
	// A line that is not a JSON-RPC object goes as it is: the server
	// answers it with the right error.
	parsed := json.Unmarshal(line, &msg) == nil
	req, err := http.NewRequest(http.MethodPost, b.endpoint, bytes.NewReader(line))
	if err != nil {
		// The address stays on stderr, for the person: the agent learns only
		// that PLAYDOCARR_SERVER is wrong.
		b.warnOnce("badurl", fmt.Sprintf("playdocarr mcp: PLAYDOCARR_SERVER does not make a valid address (%s): %v\n", b.endpoint, err))
		return b.localError(msg.ID, "PLAYDOCARR_SERVER is not a valid address; see the bridge's log")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("X-DPD-Client", "mcp")
	if parsed {
		b.setHeaders(req, msg)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		b.warnOnce("unreachable", fmt.Sprintf("playdocarr mcp: the server at %s could not be reached: %v\n", b.endpoint, err))
		return b.localError(msg.ID, "the PlayDocarr server could not be reached")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, mcpBridgeMaxAnswer))
	if err != nil {
		return b.localError(msg.ID, "the server's answer could not be read")
	}
	if resp.StatusCode == http.StatusAccepted || len(bytes.TrimSpace(body)) == 0 {
		if resp.StatusCode >= 300 {
			return b.localError(msg.ID, fmt.Sprintf("the server answered HTTP %d with no message", resp.StatusCode))
		}
		return nil
	}
	var answer map[string]json.RawMessage
	if json.Unmarshal(body, &answer) != nil || answer == nil {
		return b.localError(msg.ID, fmt.Sprintf("the server answered HTTP %d without a JSON-RPC message; is PLAYDOCARR_SERVER this service?", resp.StatusCode))
	}
	b.warnRefusal(resp.StatusCode, answer)
	if parsed && len(msg.ID) == 0 {
		// A notification is never answered, not even with a refusal; the
		// warning above is where its refusal shows.
		return nil
	}
	if msg.Method == "initialize" {
		var r struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(answer["result"], &r) == nil && r.ProtocolVersion != "" {
			b.version = r.ProtocolVersion
		}
	}
	// A refusal before the server read the message carries no id; a client
	// waiting for its request's answer gets it under that request's id.
	if id, ok := answer["id"]; (!ok || string(id) == "null") && len(msg.ID) > 0 && string(msg.ID) != "null" {
		answer["id"] = msg.ID
		if out, err := json.Marshal(answer); err == nil {
			body = out
		}
	}
	var one bytes.Buffer
	if json.Compact(&one, body) != nil {
		return b.localError(msg.ID, "the server's answer is not valid JSON")
	}
	return one.Bytes()
}

// setHeaders derives the protocol headers from the message itself: the
// revision a stateless client names in params._meta (else the one agreed in
// initialize), Mcp-Method always and Mcp-Name for a tool call.
func (b *mcpBridge) setHeaders(req *http.Request, msg bridgeMessage) {
	v, _ := msg.Params.Meta["io.modelcontextprotocol/protocolVersion"].(string)
	if v == "" && msg.Method != "initialize" {
		v = b.version
	}
	if v != "" {
		req.Header.Set("MCP-Protocol-Version", v)
	}
	if msg.Method != "" {
		req.Header.Set("Mcp-Method", headerValue(msg.Method))
	}
	var name string
	if msg.Method == "tools/call" && json.Unmarshal(msg.Params.Name, &name) == nil && name != "" {
		req.Header.Set("Mcp-Name", headerValue(name))
	}
}

// headerValue is a value as a header may carry it: printable ASCII as it
// is, anything else in the =?base64?…?= form the server decodes.
func headerValue(s string) string {
	plain := s == strings.TrimSpace(s)
	for i := 0; plain && i < len(s); i++ {
		plain = s[i] >= 0x20 && s[i] < 0x7f
	}
	if plain {
		return s
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(s)) + "?="
}

// warnRefusal tells the person who set the bridge up what to fix when the
// server refuses the token itself; the client gets the refusal too.
func (b *mcpBridge) warnRefusal(status int, answer map[string]json.RawMessage) {
	var e struct {
		Data struct {
			Code string `json:"code"`
		} `json:"data"`
	}
	json.Unmarshal(answer["error"], &e)
	switch {
	case status == http.StatusForbidden && e.Data.Code == "owner_token_refused":
		b.warnOnce("owner", mcpOwnerTokenHelp)
	case status == http.StatusForbidden && e.Data.Code == "agent_token_required":
		b.warnOnce("role", "playdocarr mcp: the server needs an agent token here, not this one. Create an agent token in Settings → Agents & access.\n")
	case status == http.StatusUnauthorized:
		b.warnOnce("unauthorized", mcpBadTokenHelp)
	}
}

func (b *mcpBridge) warnOnce(key, msg string) {
	if b.warned[key] {
		return
	}
	b.warned[key] = true
	fmt.Fprint(b.stderr, msg)
}

// localError is the bridge's own JSON-RPC error for a request it could not
// relay; a notification gets nothing.
func (b *mcpBridge) localError(id json.RawMessage, message string) []byte {
	if len(id) == 0 || string(id) == "null" {
		return nil
	}
	out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": -32603, "message": message}})
	return out
}
