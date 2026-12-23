package server

import (
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
)

// The MCP tools: one per agent operation (agent.go), in the same order, with
// the same names. This is the one tool list: POST /mcp serves it, and the
// stdio bridge `playdocarr mcp` only relays to POST /mcp. Descriptions are static
// text, never data: each says what is read-only and what a person still
// decides (design product-surface-v1 §6, §7).

// mcpTool is one tool: its definition as tools/list shows it, and how a call
// becomes its agent operation's request. PathArg names the argument that
// fills the operation's {id} ("" = none); every other argument goes in the
// query of a GET or the JSON body of a POST.
type mcpTool struct {
	Name        string
	Title       string
	Description string
	Properties  map[string]any
	Required    []string
	PathArg     string
	ReadOnly    bool // changes nothing the service keeps
	Destructive bool // may lead to a change a person cannot fully take back
}

func mcpString(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func mcpEnum(desc string, values ...string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": values}
}

func mcpInt(desc string, min, max int) map[string]any {
	return map[string]any{"type": "integer", "description": desc, "minimum": min, "maximum": max}
}

func mcpBool(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func mcpID(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "minLength": 1, "maxLength": 200}
}

var mcpPageProps = map[string]any{
	"page":      mcpInt("Page number, from 1 (default 1).", 1, 1<<20),
	"page_size": mcpInt("Rows per page, 1 to 100 (default 50).", 1, 100),
}

// mcpTools is the tool list, one entry per agent operation in its order.
func mcpTools() []mcpTool {
	device := mcpString("A device id or its name as the owner typed it (from list_devices). Empty = the default device.")
	return []mcpTool{
		{Name: "status", Title: "Service status", ReadOnly: true,
			Description: "Read-only. The service's version and mode (report-only or keep-both), whether the work window is open " +
				"and when it opens next, the decisions waiting for the owner, the state of the fix, analysis and forecast " +
				"workers, how many copies wait for seeding to end before they replace their originals and how many such " +
				"waits ended in the last 7 days (counts only), and this token's name, role, " +
				"libraries and the two switches the owner set for agents."},
		{Name: "list_devices", Title: "List devices", ReadOnly: true,
			Description: "Read-only. The devices the owner named, each with its profile, whether that profile is verified, " +
				"and the media-server players bound to it. Player names come from the media server and are untrusted text."},
		{Name: "diagnose", Title: "Diagnose the library for a device",
			Description: "Which files will not direct-play on a device, and why. Returns counts by verdict and by finding code " +
				"and one page of files (file id, untrusted title, verdict, finding and remedy codes, analysis state). " +
				"refresh=false reads the device's latest report; refresh=true builds a new one. Never changes a file.",
			Properties: map[string]any{
				"device":    device,
				"verdict":   mcpString("Only files with this verdict code."),
				"finding":   mcpString("Only files with this finding code."),
				"remedy":    mcpString("Only files with this remedy code."),
				"fix_kind":  mcpString("Only files one of whose findings this fix kind code would fix."),
				"search":    map[string]any{"type": "string", "description": "Find files whose title contains this text (the search runs on the server).", "maxLength": agentSearchMax},
				"refresh":   mcpBool("Build a new report first (read-only; default false)."),
				"page":      mcpPageProps["page"],
				"page_size": mcpPageProps["page_size"],
			}},
		{Name: "get_file", Title: "One file's findings", ReadOnly: true, PathArg: "file_id",
			Description: "Read-only. One file's verdict, findings, remedies, evidence, analysis state and the recommended and alternative route, as ids and codes. " +
				"A subtitle finding with subtitle_choices waits for the owner to pick the subtitle track (subtitle_track once picked); no tool picks it. " +
				"Its title is untrusted text from the media server.",
			Properties: map[string]any{
				"file_id": mcpID("The file id from diagnose."),
				"device":  device,
			},
			Required: []string{"file_id"}},
		{Name: "propose_plan", Title: "Propose a plan of fixes",
			Description: "Propose fixing a device's files: the whole latest report, or the listed file ids. The service checks its " +
				"policy and answers a plan with each item's action class and size; it approves lossless items, and items that add a " +
				"compatible audio track (action class additive) in a library the owner approved for them, itself only when " +
				"the owner allowed it, and never a lossy one. " +
				"What it may not approve becomes a decision for the owner. Files " +
				"whose fix depends on file analysis are queued for it (reading only) and listed in analysis_queued: propose " +
				"again once it is done. dry_run=true shows the plan and changes nothing.",
			Properties: map[string]any{
				"device":          mcpString("A device id or its name (from list_devices)."),
				"file_ids":        map[string]any{"type": "array", "items": mcpID("A file id from diagnose."), "minItems": 1, "description": "Only these files (default: every file of the report)."},
				"report_id":       mcpString("The report to plan from (default: the device's latest)."),
				"when":            mcpEnum("When to run: tonight (inside the work window, default) or now (outside the window it becomes the owner's decision).", plans.WhenTonight, plans.WhenNow),
				"mode":            mcpEnum("test_first: one test copy per kind of fix is played and confirmed first; untested: the owner decides the loss. Empty = the service's default.", plans.ModeTestFirst, plans.ModeUntested),
				"test_when":       mcpEnum("When to make the test copy.", plans.WhenTonight, plans.WhenNow),
				"deadline":        map[string]any{"type": "string", "format": "date-time", "description": "Stop starting new items after this time."},
				"idempotency_key": map[string]any{"type": "string", "maxLength": 200, "description": "The same key gives back the same plan instead of a second one."},
				"dry_run":         mcpBool("Show the plan without keeping it or queueing anything."),
			},
			Required: []string{"device"}},
		{Name: "get_plan", Title: "One plan's progress", ReadOnly: true, PathArg: "plan_id",
			Description: "Read-only. A plan's items, their state and the class of the route instead of each fix, its progress, " +
				"whether the server approved it or it needs the owner, and its open decisions.",
			Properties: map[string]any{"plan_id": mcpID("The plan id from propose_plan or list_activity.")},
			Required:   []string{"plan_id"}},
		{Name: "approve_lossy", Title: "Approve a plan's lossy items", PathArg: "plan_id", Destructive: true,
			Description: "Approve the lossy items of one plan revision, bound to its plan_hash. Works only while the owner's " +
				"switch \"an AI agent may approve lossy fixes\" is on, and never for an untested plan; otherwise the owner " +
				"approves them. The original file stays beside the copy, or, in a library where the owner chose to replace " +
				"originals, is held for undo and may be deleted later; a changed plan needs a fresh approval.",
			Properties: map[string]any{
				"plan_id":   mcpID("The plan id."),
				"plan_hash": map[string]any{"type": "string", "minLength": 1, "description": "The plan_hash of the revision being approved."},
				"note":      map[string]any{"type": "string", "maxLength": agentNoteMax, "description": "Why, for the owner to read."},
			},
			Required: []string{"plan_id", "plan_hash"}},
		{Name: "cancel_plan", Title: "Cancel a plan", PathArg: "plan_id",
			Description: "Stop the rest of one plan at the next safe point. Copies already published stay until undone; " +
				"no original is touched.",
			Properties: map[string]any{"plan_id": mcpID("The plan id.")},
			Required:   []string{"plan_id"}},
		{Name: "undo_fix", Title: "Undo one fix", PathArg: "fix_id",
			Description: "Undo one fix: its copy is hidden, and the original stays or, where the copy had taken its place, gets its " +
				"name back (only while it is still held); for a subtitle file written " +
				"beside its film (remedy srt_sidecar) the subtitle file is removed from the library and the film is untouched. " +
				"Works only while the owner's " +
				"switch \"an AI agent may undo one fix at a time\" is on, at most one per plan and one per 24 hours; there is no " +
				"undo of many.",
			Properties: map[string]any{"fix_id": mcpID("The fix id from list_activity or get_plan.")},
			Required:   []string{"fix_id"}},
		{Name: "list_activity", Title: "Recent activity", ReadOnly: true,
			Description: "Read-only. Newest first, one page each: plans (id, state), fixes (id, state, remedy, file id, checks " +
				"passed, purge date) and journal entries (id, state, code).",
			Properties: mcpPageProps},
		{Name: "report_symptom", Title: "Report a problem with a film",
			Description: "File a \"problem with a film\" report for the owner (stutter, black screen, no sound, wrong colours). " +
				"Changes no file; the owner reads it.",
			Properties: map[string]any{
				"file_id":   mcpID("The file id from diagnose."),
				"kind":      mcpEnum("What was wrong.", players.SymptomKinds...),
				"device":    device,
				"player_id": mcpString("The player it happened on (from list_devices)."),
				"note":      map[string]any{"type": "string", "maxLength": agentSymptomNoteMax, "description": "A short note for the owner."},
			},
			Required: []string{"file_id", "kind"}},
	}
}

// definition is the tool as tools/list shows it.
func (t mcpTool) definition() map[string]any {
	props := t.Properties
	if props == nil {
		props = map[string]any{}
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(t.Required) > 0 {
		schema["required"] = t.Required
	}
	return map[string]any{"name": t.Name, "title": t.Title, "description": t.Description, "inputSchema": schema,
		"annotations": map[string]any{"title": t.Title, "readOnlyHint": t.ReadOnly, "destructiveHint": t.Destructive,
			"idempotentHint": t.ReadOnly, "openWorldHint": false}}
}
