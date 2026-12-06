package main

// Workflow commands: list | get | trigger.

import (
	"context"
	"errors"
	"flag"
	"io"
	"text/tabwriter"

	"github.com/tibrezus/harmostes/internal/ops"
)

const workflowUsage = `usage: harmostes workflow <list|get|trigger> [flags] [args]

  workflow list                      all workflows in the namespace
  workflow get <name>                one workflow's status
  workflow trigger <name>            arm a manual trigger (controller wakes on it)

flags: -n/--namespace, --context, --kubeconfig, -o table|json`

func cmdWorkflow(ctx context.Context, args []string, stdout, stderr io.Writer, newCore coreFactory) int {
	if len(args) == 0 {
		return usageError(stderr, workflowUsage, "workflow needs a subcommand (list|get|trigger)")
	}
	var g globals
	fs := flag.NewFlagSet("workflow", flag.ContinueOnError)
	registerFlags(fs, &g)
	rest, err := parseInterleaved(fs, args[1:])
	if err != nil {
		return usageError(stderr, workflowUsage, "%v", err)
	}

	core, err := buildCore(g, newCore)
	if err != nil {
		return fail(stderr, err)
	}

	switch args[0] {
	case "list":
		ws, err := core.ListWorkflows(ctx)
		if err != nil {
			return fail(stderr, err)
		}
		if g.output == "json" {
			return printJSON(stdout, ws)
		}
		printWorkflowsTable(stdout, ws)
		return 0
	case "get":
		if len(rest) != 1 {
			return usageError(stderr, workflowUsage, "workflow get needs exactly one name")
		}
		w, err := core.GetWorkflow(ctx, rest[0])
		if err != nil {
			return fail(stderr, err)
		}
		if g.output == "json" {
			return printJSON(stdout, w)
		}
		printWorkflowDetail(stdout, w)
		return 0
	case "trigger":
		if len(rest) != 1 {
			return usageError(stderr, workflowUsage, "workflow trigger needs exactly one name")
		}
		rev, err := core.TriggerWorkflow(ctx, rest[0])
		if err != nil {
			return fail(stderr, err)
		}
		sayf(stdout, "trigger armed: %s (revision %s)\nthe controller consumes it on its next sync; `workflow get` shows triggerPending until then\n", rest[0], rev)
		return 0
	default:
		return usageError(stderr, workflowUsage, "unknown workflow subcommand %q", args[0])
	}
}

func printWorkflowsTable(w io.Writer, ws []ops.WorkflowSummary) {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	sayln(tw, "NAME\tTEMPLATE\tMODE\tGATE\tTRIGGER\tLAST RUN\tAGE")
	for _, x := range ws {
		trigger := "—"
		if x.TriggerPending {
			trigger = "pending"
		}
		sayf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", x.Name, x.TemplateRef, x.Mode, x.GateStatus, trigger, x.LastRunAt, x.Age)
	}
	_ = tw.Flush()
}

func printWorkflowDetail(w io.Writer, x *ops.WorkflowSummary) {
	sayf(w, "name:         %s\n", x.Name)
	sayf(w, "owner:        %s\n", orDash(x.Owner))
	sayf(w, "template:     %s\n", orDash(x.TemplateRef))
	sayf(w, "source:       %s\n", orDash(x.Source))
	sayf(w, "mode:         %s\n", x.Mode)
	sayf(w, "gate:         %s\n", orDash(x.GateStatus))
	sayf(w, "last run:     %s\n", orDash(x.LastRunAt))
	sayf(w, "age:          %s\n", x.Age)
	sayf(w, "trigger:      %s\n", map[bool]string{true: "pending", false: "—"}[x.TriggerPending])
	sayf(w, "last revision: %s\n", orDash(x.LastRevision))
	if x.Message != "" {
		sayf(w, "message:      %s\n", x.Message)
	}
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// fail prints an error, translating not-found to a clean message.
func fail(stderr io.Writer, err error) int {
	if errors.Is(err, ops.ErrNotFound) {
		sayf(stderr, "%s\n", err)
		return 1
	}
	sayf(stderr, "error: %v\n", err)
	return 1
}
