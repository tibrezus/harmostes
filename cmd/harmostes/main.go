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
	"strings"

	"github.com/tibrezus/harmostes/internal/ops"
)

// coreFactory abstracts cluster connection so tests inject a fake-backed
// core while main passes ops.New.
type coreFactory func(cfg ops.Config) (*ops.Core, error)

// usage is GENERATED from the ops surface registry (ADR-0025): the
// command list renders from ops.HelpLines() — the structure IS the
// registry. Hand-editing this text to add a command is drift; add a
// Capability instead.
func usage() string {
	lines := []string{
		"harmostes — operate the harmostes fleet",
		"",
		"Usage:",
		"  harmostes <command> [subcommand] [flags]",
		"",
		"Commands (generated from the surface registry):",
	}
	for _, l := range ops.HelpLines() {
		lines = append(lines, "  "+l)
	}
	lines = append(lines,
		"  mcp                          serve the same operations as MCP tools (stdio)",
		"  version                      build metadata",
		"",
		"Global flags (on every command):",
		"  -n, --namespace string   namespace to operate in (default: kubeconfig context)",
		"      --context string     kubeconfig context (default: current)",
		"      --kubeconfig string  kubeconfig path (default: $KUBECONFIG / ~/.kube/config)",
		"  -o, --output string      table | json (default: table)",
		"",
		"Exit codes: 0 ok · 1 error · 2 usage",
		"Documentation: wiki → Getting Started / How-to: Operate with the CLI / CLI Reference",
	)
	return strings.Join(lines, "\n")
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, ops.New))
}

// isGlobalFlag reports whether tok is one of the shared flags in their
// short or long form (=value counts as one token).
func isGlobalFlag(tok string) bool {
	for _, g := range []string{"-n", "--namespace", "--context", "--kubeconfig", "-o", "--output"} {
		if tok == g || strings.HasPrefix(tok, g+"=") {
			return true
		}
	}
	return false
}

// nounIndex finds the first non-global-flag token (the command noun),
// stepping over space-separated flag values.
func nounIndex(args []string) int {
	for i := 0; i < len(args); i++ {
		if !isGlobalFlag(args[i]) {
			return i
		}
		if !strings.Contains(args[i], "=") && i+1 < len(args) {
			i++ // consume this flag's value
		}
	}
	return 0
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, newCore coreFactory) int {
	if len(args) == 0 {
		say(stderr, usage())
		return 2
	}
	// kubectl-reflex support: leading globals are relocated after the noun
	// — `harmostes -n x attempt list` and `harmostes attempt list -n x`
	// parse identically (the noun's FlagSet sees one flat flag run; a
	// repeated flag is last-wins, as flag semantics go).
	if noun := nounIndex(args); noun > 0 {
		args = append(args[noun:], args[:noun]...)
	}
	noun := args[0]
	if noun == "mcp" {
		return cmdMCP(ctx, args[1:], stdout, stderr, newCore)
	}
	if noun == "version" {
		sayf(stdout, "harmostes %s (%s, %s)\n", versionValue, versionCommit, versionTime)
		return 0
	}
	if noun == "help" || noun == "--help" || noun == "-h" {
		say(stdout, usage())
		return 0
	}
	if !isNoun(noun) {
		sayf(stderr, "unknown command %q — registry has: %s, mcp, version\n\n%s",
			noun, strings.Join(ops.Nouns(), ", "), usage())
		return 2
	}
	return cmdResource(ctx, noun, args[1:], stdout, stderr, newCore)
}

// isNoun reports whether tok is a registry noun.
func isNoun(tok string) bool {
	for _, n := range ops.Nouns() {
		if n == tok {
			return true
		}
	}
	return false
}
