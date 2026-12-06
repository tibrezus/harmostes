// Command harmostes is the operator and agent CLI over the harmostes
// operations core (issue #996, ADR-0024):
//
//	harmostes workflow list|get|trigger     Workflow instances (what runs)
//	harmostes attempt list|get|logs|wait    Attempts (the canonical history, ADR-0005)
//	harmostes template list                 WorkflowTemplates (what can run)
//	harmostes mcp                           serve the same operations as MCP tools (stdio)
//	harmostes version                       build metadata
//
// Access is kubeconfig-driven — the CLI sees exactly what its kubeconfig
// sees; no in-cluster identity, no decision values (AGENTS.md: logic only).
// -o json gives agents and scripts the exact structs the MCP tools serve;
// tables are the human projection of the same data. One ops core, no drift.
//
// Exit codes: 0 ok · 1 error · 2 usage.
package main

import (
	"context"
	"io"
	"os"

	"github.com/tibrezus/harmostes/internal/ops"
)

// coreFactory abstracts cluster connection so tests inject a fake-backed
// core while main passes ops.New.
type coreFactory func(cfg ops.Config) (*ops.Core, error)

const usageShort = `harmostes — operate the harmostes fleet

Usage:
  harmostes <command> [subcommand] [flags]

Commands:
  workflow list|get|trigger    Workflow instances (what runs)
  attempt list|get|logs|wait   Attempts (the canonical history, ADR-0005)
  template list                WorkflowTemplates (what can run)
  mcp                          serve the same operations as MCP tools (stdio)
  version                      build metadata

Global flags (on every command):
  -n, --namespace string   namespace to operate in (default: kubeconfig context)
      --context string     kubeconfig context (default: current)
      --kubeconfig string  kubeconfig path (default: $KUBECONFIG / ~/.kube/config)
  -o, --output string      table | json (default: table)

Exit codes: 0 ok · 1 error · 2 usage
Documentation: wiki → Getting Started / How-to: Operate with the CLI`

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, ops.New))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, newCore coreFactory) int {
	if len(args) == 0 {
		say(stderr, usageShort)
		return 2
	}
	switch args[0] {
	case "workflow":
		return cmdWorkflow(ctx, args[1:], stdout, stderr, newCore)
	case "attempt":
		return cmdAttempt(ctx, args[1:], stdout, stderr, newCore)
	case "template":
		return cmdTemplate(ctx, args[1:], stdout, stderr, newCore)
	case "mcp":
		return cmdMCP(ctx, args[1:], stdout, stderr, newCore)
	case "version":
		sayf(stdout, "harmostes %s (%s, %s)\n", versionValue, versionCommit, versionTime)
		return 0
	case "help", "--help", "-h":
		say(stdout, usageShort)
		return 0
	default:
		sayf(stderr, "unknown command %q\n\n%s", args[0], usageShort)
		return 2
	}
}
