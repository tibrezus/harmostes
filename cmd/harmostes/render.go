package main

// Table + detail renderers for every registry noun — the human projection
// of the ops summaries (JSON in output.go is the machine projection).

import (
	"io"
	"text/tabwriter"

	"github.com/tibrezus/harmostes/internal/ops"
)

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

func printAttemptsTable(w io.Writer, as []ops.AttemptSummary) {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	sayln(tw, "NAME\tWORKFLOW\tPHASE\tRUNS\tLAST RUN\tCREATED")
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

func printTemplatesTable(w io.Writer, ts []ops.TemplateSummary) {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	sayln(tw, "NAME\tPREPARE\tAGENT\tDEPLOY\tAGE")
	for _, t := range ts {
		sayf(tw, "%s\t%s\t%s\t%s\t%s\n", t.Name, t.Prepare, t.Agent, t.Deploy, t.Age)
	}
	_ = tw.Flush()
}

func printTemplateDetail(w io.Writer, t *ops.TemplateDetail) {
	sayf(w, "name:         %s\n", t.Name)
	sayf(w, "description:  %s\n", orDash(t.Description))
	sayf(w, "prepare:      %s\n", orDash(t.Prepare))
	sayf(w, "agent:        %s\n", orDash(t.Agent))
	sayf(w, "deploy:       %s\n", orDash(t.Deploy))
	sayf(w, "age:          %s\n", t.Age)
	if len(t.Scope) > 0 {
		sayln(w, "")
		tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
		sayln(tw, "  SCOPE\tKIND\tLABEL")
		for _, sp := range t.Scope {
			sayf(tw, "  %s\t%s\t%s\n", sp.Name, orDash(sp.Kind), orDash(sp.Label))
		}
		_ = tw.Flush()
	}
}

func printConnectionProfilesTable(w io.Writer, ps []ops.ConnectionProfileSummary) {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	sayln(tw, "NAME\tFAMILY\tAPI BASE\tAUTH\tAGE")
	for _, p := range ps {
		sayf(tw, "%s\t%s\t%s\t%s\t%s\n", p.Name, p.HostFamily, p.APIBaseURL, p.AuthTransport, p.Age)
	}
	_ = tw.Flush()
}

func printConnectionProfileDetail(w io.Writer, p *ops.ConnectionProfileSummary) {
	sayf(w, "name:         %s\n", p.Name)
	sayf(w, "family:       %s\n", orDash(p.HostFamily))
	sayf(w, "api base:     %s\n", orDash(p.APIBaseURL))
	sayf(w, "web base:     %s\n", orDash(p.WebBaseURL))
	sayf(w, "auth:         %s\n", orDash(p.AuthTransport))
	sayf(w, "webhook verify: %s\n", orDash(p.WebhookVerify))
	if p.WebhookSecret != "" {
		sayf(w, "webhook secret: %s (name only — contents stay in the store)\n", p.WebhookSecret)
	}
	sayf(w, "age:          %s\n", p.Age)
}

func printAgentProfilesTable(w io.Writer, as []ops.AgentProfileSummary) {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	sayln(tw, "NAME\tHARNESS\tEXT\tMODELS\tAGE")
	for _, a := range as {
		sayf(tw, "%s\t%s\t%d\t%d\t%s\n", a.Name, orDash(a.Harness), a.Extensions, a.Models, a.Age)
	}
	_ = tw.Flush()
}

func printAgentProfileDetail(w io.Writer, a *ops.AgentProfileSummary) {
	sayf(w, "name:         %s\n", a.Name)
	sayf(w, "harness:      %s\n", orDash(a.Harness))
	sayf(w, "extensions:   %d (universal set, ADR-0011)\n", a.Extensions)
	sayf(w, "model windows: %d\n", a.Models)
	sayf(w, "age:          %s\n", a.Age)
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
