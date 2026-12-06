package main

// The registry-driven resource dispatcher (ADR-0025): noun and verb
// validation, usage rendering, and routing all derive from
// ops.Capabilities(). A verb's flags and implementation stay hand-written
// (they are semantics, not structure) — everything structural is
// generated, so the CLI cannot drift from the tracked surface.

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/tibrezus/harmostes/internal/ops"
)

// nounUsage renders a noun's usage from its capabilities.
func nounUsage(noun string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "usage: harmostes %s <verb> [flags] [args]\n\n", noun)
	for _, c := range ops.Capabilities() {
		if c.Noun != noun {
			continue
		}
		argpart := ""
		if c.Args != "" {
			argpart = " " + c.Args
		}
		fmt.Fprintf(&b, "  %s %s%s\n        %s\n", noun, c.Verb, argpart, c.Summary)
	}
	fmt.Fprintf(&b, "\nflags: -n/--namespace, --context, --kubeconfig, -o table|json")
	if noun == "attempt" {
		b.WriteString("\nwait:  --timeout 30m, --interval 3s · logs: --tail 200")
	}
	return b.String()
}

// cmdResource dispatches one registry noun: verb validation and the
// unknown-verb suggestions are generated; routing calls the hand-written
// verb implementations.
func cmdResource(ctx context.Context, noun string, args []string, stdout, stderr io.Writer, newCore coreFactory) int {
	var g globals
	fs := flag.NewFlagSet(noun, flag.ContinueOnError)
	registerFlags(fs, &g)
	tail := fs.Int64("tail", 200, "log tail lines (0 = all)")
	timeout := fs.Duration("timeout", ops.DefaultWaitTimeout, "wait timeout")
	interval := fs.Duration("interval", ops.DefaultWaitPoll, "wait poll interval")

	rest, err := parseInterleaved(fs, args)
	if err != nil {
		return usageError(stderr, nounUsage(noun), "%v", err)
	}
	usage := nounUsage(noun)
	if len(rest) == 0 {
		return usageError(stderr, usage, "%s needs a verb (registry: %s)",
			noun, strings.Join(ops.VerbsFor(noun), "|"))
	}
	verb := rest[0]
	cap, ok := ops.Lookup(noun, verb)
	if !ok {
		return usageError(stderr, usage, "unknown %s verb %q (registry: %s)",
			noun, verb, strings.Join(ops.VerbsFor(noun), "|"))
	}

	core, err := buildCore(g, newCore)
	if err != nil {
		return fail(stderr, err)
	}
	positional := rest[1:]
	if argCount(cap) != -1 && len(positional) != argCount(cap) {
		return usageError(stderr, usage, "%s %s needs %s", noun, verb, cap.Args)
	}
	return routeVerb(ctx, noun, verb, core, g, positional, *tail, *timeout, *interval, stdout, stderr)
}

// argCount maps the registry's Args spec to expected positional count;
// -1 = variable (bracketed args).
func argCount(c ops.Capability) int {
	switch c.Args {
	case "":
		return 0
	case "[workflow]":
		return -1
	case "<name>":
		return 1
	case "<attempt> <run>":
		return 2
	default:
		return -1
	}
}
