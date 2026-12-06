package main

// MCP roundtrip: the real server over an in-memory transport, driven by a
// real client — tool discovery, schema requiredness, typed calls, error
// surfaces. The suite contract: CLI and MCP serve the same ops.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tibrezus/harmostes/internal/ops"
)

func mcpSession(t *testing.T) *mcp.ClientSession {
	t.Helper()
	core := testCore(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server := serverFor(core, versionValue) // registration only; Run happens via Connect
	go func() { _ = server.Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	sess, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func TestMCPDiscoveryAndSchema(t *testing.T) {
	sess := mcpSession(t)
	res, err := sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// want is DERIVED from the registry — tools == tracked surface, exactly
	want := map[string]bool{}
	for _, c := range ops.Capabilities() {
		want[c.MCPTool()] = false
	}
	seen := map[string]bool{}
	for _, tool := range res.Tools {
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = true
		} else {
			t.Errorf("tool %q served but NOT in the registry — hand-added tools are drift", tool.Name)
		}
		seen[tool.Name] = true
	}
	if len(seen) != len(want) {
		t.Errorf("tool count %d != registry count %d", len(seen), len(want))
	}
	for name, found := range want {
		if !found {
			t.Errorf("tool %q not advertised", name)
		}
	}
	// schema contract: required name on workflow_get, optional workflow on attempt_list
	for _, tool := range res.Tools {
		switch tool.Name {
		case "workflow_get":
			if !hasRequired(t, tool, "name") {
				t.Errorf("workflow_get must require name")
			}
		case "attempt_list":
			if hasRequired(t, tool, "workflow") {
				t.Errorf("attempt_list workflow filter must be optional")
			}
		}
	}
}

func hasRequired(t *testing.T, tool *mcp.Tool, field string) bool {
	t.Helper()
	if tool.InputSchema == nil {
		t.Fatalf("tool %q has no input schema", tool.Name)
	}
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("input schema for %q: %v", tool.Name, err)
	}
	for _, r := range schema.Required {
		if r == field {
			return true
		}
	}
	return false
}

func TestMCPCalls(t *testing.T) {
	sess := mcpSession(t)
	ctx := context.Background()

	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "workflow_list"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(firstText(t, res), "wf-x") {
		t.Errorf("workflow_list content: %s", firstText(t, res))
	}

	res, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "workflow_get", Arguments: map[string]any{"name": "wf-x"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(firstText(t, res), `"gateStatus":"green"`) && !strings.Contains(firstText(t, res), "green") {
		t.Errorf("workflow_get content: %s", firstText(t, res))
	}

	res, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "attempt_get", Arguments: map[string]any{"name": "att-x"}})
	if err != nil {
		t.Fatal(err)
	}
	var detail opsAttemptDetail
	if err := json.Unmarshal([]byte(firstText(t, res)), &detail); err != nil {
		t.Fatalf("attempt_get output must be JSON: %v (%s)", err, firstText(t, res))
	}
	if detail.Phase != "validated" || len(detail.Runs) != 1 {
		t.Errorf("attempt_get detail: %+v", detail)
	}

	// not-found surfaces as a tool error mentioning the sentinel
	res, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "workflow_get", Arguments: map[string]any{"name": "ghost"}})
	if err != nil {
		t.Fatalf("handler errors must become tool results, not transport errors: %v", err)
	}
	if !res.IsError || !strings.Contains(firstText(t, res), "not found") {
		t.Errorf("ghost workflow: isError=%v text=%s", res.IsError, firstText(t, res))
	}
}

// opsAttemptDetail mirrors ops.AttemptDetail fields the test asserts on.
type opsAttemptDetail struct {
	Phase string `json:"phase"`
	Runs  []struct {
		Name string `json:"name"`
	} `json:"runs"`
}

func firstText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		return ""
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content[0] is %T, want TextContent", res.Content[0])
	}
	return tc.Text
}
