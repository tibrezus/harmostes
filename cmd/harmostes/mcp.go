package main

// The MCP surface: the ops core served as MCP tools over stdio (issue
// #996, ADR-0025). Tool REGISTRATION is generated from the surface
// registry — one tool per Capability, description from the table. The
// typed handlers below are semantics (In/Out structs), not structure:
// the handler map must cover every registry capability, and a missing
// entry fails loudly at registration (the conformance test pins it
// earlier). Hosts (pi, …) configure it as a stdio server:
//
//	pi mcp add harmostes -- harmostes mcp -n harmostes
//
// The server sees what the invoking user's kubeconfig sees; scoping is
// kubeconfig scoping.

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tibrezus/harmostes/internal/ops"
)

const mcpUsage = `usage: harmostes mcp [flags]

serve the harmostes operations as MCP tools over stdio. Runs until the
client disconnects. Configure it in an MCP host, e.g.:

  pi mcp add harmostes -- harmostes mcp -n harmostes

tools (generated from the surface registry — see the CLI Reference):
  workflow_list / workflow_get / workflow_trigger
  attempt_list / attempt_get / attempt_logs / attempt_wait
  template_list / template_get
  connectionprofile_list / connectionprofile_get
  agentprofile_list / agentprofile_get

flags: -n/--namespace, --context, --kubeconfig`

// ---- tool inputs (schemas inferred; jsonschema tags describe properties,
// json omitempty marks optionals) ----

type nameIn struct {
	Name string `json:"name" jsonschema:"the object name"`
}

type attemptListIn struct {
	Workflow string `json:"workflow,omitempty" jsonschema:"filter by workflow name; empty = all"`
}

type attemptLogsIn struct {
	Attempt string `json:"attempt" jsonschema:"the attempt name"`
	Run     string `json:"run"  jsonschema:"the run name (see attempt_get runs)"`
	Tail    int64  `json:"tail,omitempty" jsonschema:"log tail lines (default 200; 0 = all)"`
}

type attemptWaitIn struct {
	Name           string `json:"name" jsonschema:"the attempt name"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty" jsonschema:"give-up after this many seconds (default 1800)"`
	PollSeconds    int    `json:"pollSeconds,omitempty" jsonschema:"poll interval in seconds (default 3)"`
}

// ---- tool outputs (thin wrappers where a named envelope helps) ----

type triggerOut struct {
	Workflow       string `json:"workflow"`
	Revision       string `json:"revision"`
	TriggerPending bool   `json:"triggerPending"`
}

func cmdMCP(ctx context.Context, args []string, stdout, stderr io.Writer, newCore coreFactory) int {
	var g globals
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	registerFlags(fs, &g)
	if _, err := parseInterleaved(fs, args); err != nil {
		return usageError(stderr, mcpUsage, "%v", err)
	}
	if fs.NArg() > 0 {
		return usageError(stderr, mcpUsage, "mcp takes no positional args")
	}
	core, err := buildCore(g, newCore)
	if err != nil {
		return fail(stderr, err)
	}
	if err := serveMCP(ctx, core, versionValue); err != nil {
		sayf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

// serveMCP registers the tools and blocks on the stdio transport.
func serveMCP(ctx context.Context, core *ops.Core, version string) error {
	return runMCP(ctx, core, version, &mcp.StdioTransport{})
}

// runMCP is the test seam: same registration over any transport
// (in-memory pairs in the roundtrip test).
func runMCP(ctx context.Context, core *ops.Core, version string, t mcp.Transport) error {
	return serverFor(core, version).Run(ctx, t)
}

// serverFor registers every tool on a fresh server — GENERATING the
// registrations from the surface registry (ADR-0025). The handler map
// must cover every capability; a missing entry fails loudly here (the
// conformance test pins coverage before this can ever run).
func serverFor(core *ops.Core, version string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "harmostes", Version: version}, nil)
	handlers := mcpHandlers(core)
	for _, c := range ops.Capabilities() {
		h, ok := handlers[c.MCPTool()]
		if !ok {
			panic("mcp: registry capability " + c.MCPTool() + " has no handler — implementations go hand in hand with the registry")
		}
		h(server)
	}
	return server
}

// mcpHandlers returns one registrar per registry capability, keyed by
// MCPTool name. Each binds the hand-written typed handler.
func mcpHandlers(core *ops.Core) map[string]func(*mcp.Server) {
	return map[string]func(*mcp.Server){
		"workflow_list": func(server *mcp.Server) {
			add(server, "workflow_list",
				"list Workflow instances (what runs) — name, template, mode, gate, trigger-pending",
				func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) ([]ops.WorkflowSummary, error) {
					return core.ListWorkflows(ctx)
				})
		},
		"workflow_get": func(server *mcp.Server) {
			add(server, "workflow_get",
				"one Workflow's status — gate, message, triggerPending, last processed revision",
				func(ctx context.Context, req *mcp.CallToolRequest, in nameIn) (*ops.WorkflowSummary, error) {
					return core.GetWorkflow(ctx, in.Name)
				})
		},
		"workflow_trigger": func(server *mcp.Server) {
			add(server, "workflow_trigger",
				"arm a manual trigger on a Workflow (the controller consumes the revision annotation and starts a run)",
				func(ctx context.Context, req *mcp.CallToolRequest, in nameIn) (triggerOut, error) {
					rev, err := core.TriggerWorkflow(ctx, in.Name)
					if err != nil {
						return triggerOut{}, err
					}
					return triggerOut{Workflow: in.Name, Revision: rev, TriggerPending: true}, nil
				})
		},
		"attempt_list": func(server *mcp.Server) {
			add(server, "attempt_list",
				"list Attempts (the canonical history, ADR-0005) — phase, objective, total runs, newest first",
				func(ctx context.Context, req *mcp.CallToolRequest, in attemptListIn) ([]ops.AttemptSummary, error) {
					return core.ListAttempts(ctx, in.Workflow)
				})
		},
		"attempt_get": func(server *mcp.Server) {
			add(server, "attempt_get",
				"one Attempt in full — recorded runs, node-result envelopes (the CR ledger tail), evidence count",
				func(ctx context.Context, req *mcp.CallToolRequest, in nameIn) (*ops.AttemptDetail, error) {
					return core.GetAttempt(ctx, in.Name)
				})
		},
		"attempt_logs": func(server *mcp.Server) {
			add(server, "attempt_logs",
				"a run's log tail — recycled pods return podGone=true with a pointer to the session store",
				func(ctx context.Context, req *mcp.CallToolRequest, in attemptLogsIn) (*ops.LogResult, error) {
					tail := in.Tail
					if tail == 0 && !hasJSONKey(req, "tail") {
						tail = 200
					}
					return core.AttemptLogs(ctx, in.Attempt, in.Run, tail)
				})
		},
		"attempt_wait": func(server *mcp.Server) {
			add(server, "attempt_wait",
				"block until an Attempt is terminal (validated|superseded|failed) — returns the final detail",
				func(ctx context.Context, req *mcp.CallToolRequest, in attemptWaitIn) (*ops.AttemptDetail, error) {
					return core.WaitAttempt(ctx, in.Name,
						secondsOrDefault(in.TimeoutSeconds, ops.DefaultWaitTimeout),
						secondsOrDefault(in.PollSeconds, ops.DefaultWaitPoll))
				})
		},
		"template_list": func(server *mcp.Server) {
			add(server, "template_list",
				"list WorkflowTemplates (what can run) — description, prepare/agent/deploy identity",
				func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) ([]ops.TemplateSummary, error) {
					return core.ListTemplates(ctx)
				})
		},
		"template_get": func(server *mcp.Server) {
			add(server, "template_get",
				"one WorkflowTemplate — description + the declared scope params (the instance-config surface)",
				func(ctx context.Context, req *mcp.CallToolRequest, in nameIn) (*ops.TemplateDetail, error) {
					return core.GetTemplate(ctx, in.Name)
				})
		},
		"connectionprofile_list": func(server *mcp.Server) {
			add(server, "connectionprofile_list",
				"list external-system profiles — host family, API/web base URL, auth transport",
				func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) ([]ops.ConnectionProfileSummary, error) {
					return core.ListConnectionProfiles(ctx)
				})
		},
		"connectionprofile_get": func(server *mcp.Server) {
			add(server, "connectionprofile_get",
				"one ConnectionProfile in full (secret NAMES only — contents stay in the store)",
				func(ctx context.Context, req *mcp.CallToolRequest, in nameIn) (*ops.ConnectionProfileSummary, error) {
					return core.GetConnectionProfile(ctx, in.Name)
				})
		},
		"agentprofile_list": func(server *mcp.Server) {
			add(server, "agentprofile_list",
				"list agent profiles — pinned harness, universal extension count, model windows",
				func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) ([]ops.AgentProfileSummary, error) {
					return core.ListAgentProfiles(ctx)
				})
		},
		"agentprofile_get": func(server *mcp.Server) {
			add(server, "agentprofile_get",
				"one AgentProfile in full",
				func(ctx context.Context, req *mcp.CallToolRequest, in nameIn) (*ops.AgentProfileSummary, error) {
					return core.GetAgentProfile(ctx, in.Name)
				})
		},
	}
}

// add registers one typed tool handler (the error path is the SDK's tool
// error result; output marshalling is automatic).
func add[In, Out any](server *mcp.Server, name, description string, h func(context.Context, *mcp.CallToolRequest, In) (Out, error)) {
	mcp.AddTool(server, &mcp.Tool{Name: name, Description: description},
		func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
			out, err := h(ctx, req, in)
			if err != nil {
				return nil, out, err
			}
			return nil, out, nil
		})
}

// hasJSONKey reports whether the client actually sent a key (distinguishing
// "tail omitted → default 200" from "tail: 0 → all lines").
func hasJSONKey(req *mcp.CallToolRequest, key string) bool {
	if len(req.Params.Arguments) == 0 {
		return false
	}
	var args map[string]any
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return false
	}
	_, present := args[key]
	return present
}

func secondsOrDefault(n int, def time.Duration) time.Duration {
	if n <= 0 {
		return def
	}
	return time.Duration(n) * time.Second
}
