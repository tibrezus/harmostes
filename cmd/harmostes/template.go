package main

// Template commands: list.

import (
	"context"
	"flag"
	"io"
	"text/tabwriter"
)

const templateUsage = `usage: harmostes template <list> [flags]

  template list                      WorkflowTemplates in the namespace (what can run)

flags: -n/--namespace, --context, --kubeconfig, -o table|json`

func cmdTemplate(ctx context.Context, args []string, stdout, stderr io.Writer, newCore coreFactory) int {
	if len(args) == 0 || args[0] != "list" {
		return usageError(stderr, templateUsage, "template supports only list")
	}
	var g globals
	fs := flag.NewFlagSet("template", flag.ContinueOnError)
	registerFlags(fs, &g)
	if _, err := parseInterleaved(fs, args[1:]); err != nil {
		return usageError(stderr, templateUsage, "%v", err)
	}

	core, err := buildCore(g, newCore)
	if err != nil {
		return fail(stderr, err)
	}
	ts, err := core.ListTemplates(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, ts)
	}
	tw := tabwriter.NewWriter(stdout, 2, 4, 2, ' ', 0)
	sayln(tw, "NAME\tPREPARE\tAGENT\tDEPLOY\tAGE")
	for _, t := range ts {
		sayf(tw, "%s\t%s\t%s\t%s\t%s\n", t.Name, t.Prepare, t.Agent, t.Deploy, t.Age)
	}
	_ = tw.Flush()
	return 0
}
