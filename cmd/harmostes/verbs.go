package main

// Verb implementations, routed by the registry-driven dispatcher
// (resource.go). Structure is generated; these bodies are semantics.

import (
	"context"
	"io"
	"time"

	"github.com/tibrezus/harmostes/internal/ops"
)

func routeVerb(ctx context.Context, noun, verb string, core *ops.Core, g globals, positional []string, tail int64, timeout, interval time.Duration, stdout, stderr io.Writer) int {
	switch noun + " " + verb {
	case "workflow list":
		return verbWorkflowList(ctx, core, g, stdout, stderr)
	case "workflow get":
		return verbWorkflowGet(ctx, core, g, positional[0], stdout, stderr)
	case "workflow trigger":
		return verbWorkflowTrigger(ctx, core, positional[0], stdout, stderr)
	case "attempt list":
		w := ""
		if len(positional) == 1 {
			w = positional[0]
		}
		return verbAttemptList(ctx, core, g, w, stdout, stderr)
	case "attempt get":
		return verbAttemptGet(ctx, core, g, positional[0], stdout, stderr)
	case "attempt logs":
		return verbAttemptLogs(ctx, core, g, positional[0], positional[1], tail, stdout, stderr)
	case "attempt wait":
		return verbAttemptWait(ctx, core, g, positional[0], timeout, interval, stdout, stderr)
	case "template list":
		return verbTemplateList(ctx, core, g, stdout, stderr)
	case "template get":
		return verbTemplateGet(ctx, core, g, positional[0], stdout, stderr)
	case "connectionprofile list":
		return verbConnectionProfileList(ctx, core, g, stdout, stderr)
	case "connectionprofile get":
		return verbConnectionProfileGet(ctx, core, g, positional[0], stdout, stderr)
	case "agentprofile list":
		return verbAgentProfileList(ctx, core, g, stdout, stderr)
	case "agentprofile get":
		return verbAgentProfileGet(ctx, core, g, positional[0], stdout, stderr)
	default:
		// unreachable: the dispatcher validated noun+verb against the registry
		return fail(stderr, context.Canceled)
	}
}

func verbWorkflowList(ctx context.Context, core *ops.Core, g globals, stdout, stderr io.Writer) int {
	ws, err := core.ListWorkflows(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, ws)
	}
	printWorkflowsTable(stdout, ws)
	return 0
}

func verbWorkflowGet(ctx context.Context, core *ops.Core, g globals, name string, stdout, stderr io.Writer) int {
	w, err := core.GetWorkflow(ctx, name)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, w)
	}
	printWorkflowDetail(stdout, w)
	return 0
}

func verbWorkflowTrigger(ctx context.Context, core *ops.Core, name string, stdout, stderr io.Writer) int {
	rev, err := core.TriggerWorkflow(ctx, name)
	if err != nil {
		return fail(stderr, err)
	}
	sayf(stdout, "trigger armed: %s (revision %s)\nthe controller consumes it on its next sync; `workflow get` shows triggerPending until then\n", name, rev)
	return 0
}

func verbAttemptList(ctx context.Context, core *ops.Core, g globals, workflow string, stdout, stderr io.Writer) int {
	as, err := core.ListAttempts(ctx, workflow)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, as)
	}
	printAttemptsTable(stdout, as)
	return 0
}

func verbAttemptGet(ctx context.Context, core *ops.Core, g globals, name string, stdout, stderr io.Writer) int {
	a, err := core.GetAttempt(ctx, name)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, a)
	}
	printAttemptDetail(stdout, a)
	return 0
}

func verbAttemptLogs(ctx context.Context, core *ops.Core, g globals, attempt, run string, tail int64, stdout, stderr io.Writer) int {
	lr, err := core.AttemptLogs(ctx, attempt, run, tail)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, lr)
	}
	if lr.PodGone {
		sayf(stdout, "%s\n", lr.Note)
		return 0
	}
	if lr.ExitCode != nil {
		sayf(stdout, "# pod %s (container %s, exit %d)\n", lr.Pod, lr.Container, *lr.ExitCode)
	} else {
		sayf(stdout, "# pod %s (container %s)\n", lr.Pod, lr.Container)
	}
	say(stdout, lr.Text)
	return 0
}

func verbAttemptWait(ctx context.Context, core *ops.Core, g globals, name string, timeout, interval time.Duration, stdout, stderr io.Writer) int {
	d, err := core.WaitAttempt(ctx, name, timeout, interval)
	if err != nil {
		// A wait timeout still carries state worth seeing.
		if d != nil && g.output == "json" {
			_ = printJSON(stdout, d)
		}
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, d)
	}
	sayf(stdout, "attempt %s: %s", d.Name, d.Phase)
	if d.Message != "" {
		sayf(stdout, " — %s", d.Message)
	}
	sayln(stdout, "")
	return 0
}

func verbTemplateList(ctx context.Context, core *ops.Core, g globals, stdout, stderr io.Writer) int {
	ts, err := core.ListTemplates(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, ts)
	}
	printTemplatesTable(stdout, ts)
	return 0
}

func verbTemplateGet(ctx context.Context, core *ops.Core, g globals, name string, stdout, stderr io.Writer) int {
	t, err := core.GetTemplate(ctx, name)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, t)
	}
	printTemplateDetail(stdout, t)
	return 0
}

func verbConnectionProfileList(ctx context.Context, core *ops.Core, g globals, stdout, stderr io.Writer) int {
	ps, err := core.ListConnectionProfiles(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, ps)
	}
	printConnectionProfilesTable(stdout, ps)
	return 0
}

func verbConnectionProfileGet(ctx context.Context, core *ops.Core, g globals, name string, stdout, stderr io.Writer) int {
	p, err := core.GetConnectionProfile(ctx, name)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, p)
	}
	printConnectionProfileDetail(stdout, p)
	return 0
}

func verbAgentProfileList(ctx context.Context, core *ops.Core, g globals, stdout, stderr io.Writer) int {
	as, err := core.ListAgentProfiles(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, as)
	}
	printAgentProfilesTable(stdout, as)
	return 0
}

func verbAgentProfileGet(ctx context.Context, core *ops.Core, g globals, name string, stdout, stderr io.Writer) int {
	a, err := core.GetAgentProfile(ctx, name)
	if err != nil {
		return fail(stderr, err)
	}
	if g.output == "json" {
		return printJSON(stdout, a)
	}
	printAgentProfileDetail(stdout, a)
	return 0
}
