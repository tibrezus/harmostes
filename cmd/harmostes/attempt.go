package main

// Attempt commands: list | get | logs | wait.

import (
	"context"
	"flag"
	"io"
	"text/tabwriter"

	"github.com/tibrezus/harmostes/internal/ops"
)

const attemptUsage = `usage: harmostes attempt <list|get|logs|wait> [flags] [args]

  attempt list [workflow]            attempts, newest activity first
  attempt get <name>                 runs + node envelopes (the CR ledger tail)
  attempt logs <name> <run>          a run's log tail (recycled pods point at the session store)
  attempt wait <name>                block until the attempt is terminal (validated|superseded|failed)

flags: -n/--namespace, --context, --kubeconfig, -o table|json
wait:  --timeout 30m, --interval 3s (interface defaults, not fleet decisions)
logs:  --tail 200`

func cmdAttempt(ctx context.Context, args []string, stdout, stderr io.Writer, newCore coreFactory) int {
	if len(args) == 0 {
		return usageError(stderr, attemptUsage, "attempt needs a subcommand (list|get|logs|wait)")
	}
	var g globals
	fs := flag.NewFlagSet("attempt", flag.ContinueOnError)
	registerFlags(fs, &g)
	tail := fs.Int64("tail", 200, "log tail lines (0 = all)")
	timeout := fs.Duration("timeout", ops.DefaultWaitTimeout, "wait timeout")
	interval := fs.Duration("interval", ops.DefaultWaitPoll, "wait poll interval")
	rest, err := parseInterleaved(fs, args[1:])
	if err != nil {
		return usageError(stderr, attemptUsage, "%v", err)
	}

	core, err := buildCore(g, newCore)
	if err != nil {
		return fail(stderr, err)
	}

	switch args[0] {
	case "list":
		workflow := ""
		if len(rest) > 1 {
			return usageError(stderr, attemptUsage, "attempt list takes at most one workflow name")
		}
		if len(rest) == 1 {
			workflow = rest[0]
		}
		as, err := core.ListAttempts(ctx, workflow)
		if err != nil {
			return fail(stderr, err)
		}
		if g.output == "json" {
			return printJSON(stdout, as)
		}
		printAttemptsTable(stdout, as)
		return 0
	case "get":
		if len(rest) != 1 {
			return usageError(stderr, attemptUsage, "attempt get needs exactly one name")
		}
		a, err := core.GetAttempt(ctx, rest[0])
		if err != nil {
			return fail(stderr, err)
		}
		if g.output == "json" {
			return printJSON(stdout, a)
		}
		printAttemptDetail(stdout, a)
		return 0
	case "logs":
		if len(rest) != 2 {
			return usageError(stderr, attemptUsage, "attempt logs needs <attempt> <run>")
		}
		lr, err := core.AttemptLogs(ctx, rest[0], rest[1], *tail)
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
	case "wait":
		if len(rest) != 1 {
			return usageError(stderr, attemptUsage, "attempt wait needs exactly one name")
		}
		d, err := core.WaitAttempt(ctx, rest[0], *timeout, *interval)
		if err != nil {
			// Print the last-known detail before failing — a wait timeout
			// still carries state worth seeing.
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
	default:
		return usageError(stderr, attemptUsage, "unknown attempt subcommand %q", args[0])
	}
}

func printAttemptsTable(w io.Writer, as []ops.AttemptSummary) {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	sayln(tw, "NAME\tWORKFLOW\tPHASE\tRUNS\tLAST RUN\tAGE")
	for _, x := range as {
		sayf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", x.Name, x.Workflow, x.Phase, x.TotalRuns, x.LastRunAt, x.CreatedAt)
	}
	_ = tw.Flush()
}

func printAttemptDetail(w io.Writer, a *ops.AttemptDetail) {
	sayf(w, "name:         %s\n", a.Name)
	sayf(w, "workflow:     %s\n", a.Workflow)
	sayf(w, "phase:        %s\n", a.Phase)
	sayf(w, "objective:    %s → %s\n", orDash(a.ObjectiveKind), orDash(a.TargetedState))
	if a.PrimarySubject != "" {
		sayf(w, "subject:      %s\n", a.PrimarySubject)
	}
	sayf(w, "outcome:      %s\n", orDash(a.DesiredOutcome))
	sayf(w, "runs:         %d\n", a.TotalRuns)
	sayf(w, "last run:     %s\n", orDash(a.LastRunAt))
	sayf(w, "created:      %s\n", a.CreatedAt)
	if a.Message != "" {
		sayf(w, "message:      %s\n", a.Message)
	}
	if a.CompactedNote != "" {
		sayf(w, "note:         %s\n", a.CompactedNote)
	}
	if len(a.Runs) > 0 {
		sayln(w, "")
		tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
		sayln(tw, "  RUN\tPHASE\tSTARTED\tENDED")
		for _, r := range a.Runs {
			sayf(tw, "  %s\t%s\t%s\t%s\n", r.Name, r.Phase, r.StartedAt, r.EndedAt)
		}
		_ = tw.Flush()
	}
	if len(a.Nodes) > 0 {
		sayln(w, "")
		tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
		sayln(tw, "  NODE\tSTATUS\tSUMMARY")
		for _, n := range a.Nodes {
			sayf(tw, "  %s\t%s\t%s\n", n.NodeID, n.Status, n.Summary)
		}
		_ = tw.Flush()
	}
}
