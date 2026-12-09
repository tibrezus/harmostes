package graph

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os/exec"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	v1alpha1 "github.com/tibrezus/harmostes/api/v1alpha1"
	"github.com/tibrezus/harmostes/internal/observability"
	"github.com/tibrezus/harmostes/internal/timeline"
	"github.com/tibrezus/harmostes/internal/worker"
)

// Transient plugin exit codes (the ADR-0012 §9 classification contract):
// the SCRIPT declares "retrying me may help" via a conventional exit —
// 75 EX_TEMPFAIL (temporary failure, try again) or 69 EX_UNAVAILABLE
// (service unavailable, e.g. the remote refused). Everything else,
// including node timeouts and executor errors, is terminal. The kernel
// maps exit codes to the flag mechanically; it never parses stderr text.
const (
	transientExitTempfail    = 75
	transientExitUnavailable = 69
)

func transientExitCode(code int) bool {
	return code == transientExitTempfail || code == transientExitUnavailable
}

// PluginExecutor runs a "plugin" node — a deterministic shell-script block.
// It wraps the existing worker.RunPlugin + worker.PluginResolver infrastructure.
type PluginExecutor struct {
	resolver worker.PluginResolver
	tl       timeline.Writer // optional: plugin output tails as evidence
}

// NewPluginExecutor creates a plugin node executor.
func NewPluginExecutor(resolver worker.PluginResolver) *PluginExecutor {
	return &PluginExecutor{resolver: resolver}
}

func (e *PluginExecutor) Type() string           { return "plugin" }
func (e *PluginExecutor) Deterministic() bool    { return true }
func (e *PluginExecutor) ExecutionClass() string { return ExecutionClassWorkload }

func (e *PluginExecutor) Execute(ctx context.Context, node v1alpha1.NodeSpec, env NodeEnv) (NodeResult, error) {
	ctx, span := observability.Tracer().Start(ctx, "graph.node.plugin")
	defer span.End()
	span.SetAttributes(
		attribute.String("harmostes.node.id", node.ID),
		attribute.String("harmostes.node.type", "plugin"),
	)

	cfg, err := parseConfig[PluginNodeConfig](node.Config)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		return NodeResult{Status: StatusFailed, Feedback: err.Error()}, err
	}

	command, args, err := e.resolver.Resolve(ctx, cfg.ToPluginRef(), "plugin")
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		return NodeResult{Status: StatusFailed, Feedback: "resolve plugin: " + err.Error()}, err
	}

	specJSON := string(node.Config)
	pluginEnv := envToPluginEnv(env, "plugin", specJSON)
	// Config-level bound (#695 r2 4301215249): PluginNodeConfig.Timeout is
	// the inner belt for graph-native plugin nodes — NodeSpec.Timeout (the
	// G8 wrap) is the outer one, and a config that declares only this
	// timeout still bounds the run. Parse failures degrade to unbounded
	// (the node bound still applies), never fail the node.
	if cfg.Timeout != "" {
		if d, perr := time.ParseDuration(cfg.Timeout); perr == nil && d > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, d)
			defer cancel()
		}
	}
	res, out, runErr := worker.RunPlugin(ctx, command, args, pluginEnv, env.ExtraEnv)
	if e.tl != nil {
		payload := map[string]any{
			"plugin": cfg.Name,
			// Redacted before persistence: tails are run evidence, and the
			// combined output can echo credential-bearing URLs (#115 class).
			"tail": tailLines(worker.Redact(out), 20),
		}
		// The parsed artifact rides the same event (#685 r10): the deploy
		// verdict's truncation marker promises 'full text in the run
		// record', and this event IS that record — without the field the
		// pointer named a surface that retained nothing (green deploys
		// dropped the artifact everywhere: logs die with the pod, the
		// onDeployed pubsub event has no persisting subscriber). Redacted
		// for the same #115 reason as the tail; structured plugin output,
		// not free-form echo.
		if res.Artifact != "" {
			// The parsed result (status, event — carried bodies included),
			// not the bare artifact name: the truncation marker's promise
			// is about the event's carried list. Bounded (r12): a
			// pathological ledger could otherwise write ~1MB rows into the
			// statestore per event (7d TTL) — evidence rows, not log dumps
			// (the package convention). The plugin's own 96KB artifact
			// bound keeps real rounds far below this cap.
			if b, merr := json.Marshal(res); merr == nil {
				payload["artifact"] = truncateForTimeline(worker.Redact(string(b)), 128*1024)
			}
		}
		if err := e.tl.Emit(ctx, timeline.KindPluginTail, node.ID, payload); err != nil {
			// Evidence loss must be visible in process logs, not only tracing.
			slog.Warn("timeline emit plugin.tail failed", "node", node.ID, "err", err)
		}
	}

	span.SetAttributes(
		attribute.String("harmostes.plugin.name", cfg.Name),
		attribute.String("harmostes.plugin.artifact", res.Artifact),
	)
	if res.Changed != nil {
		span.SetAttributes(attribute.Bool("harmostes.plugin.changed", *res.Changed))
	}

	if runErr != nil {
		span.SetStatus(codes.Error, "plugin exited non-zero")
		// Transient classification (ADR-0012 §9): exit-code contract only.
		var exitErr *exec.ExitError
		transient := errors.As(runErr, &exitErr) && transientExitCode(exitErr.ExitCode())
		if transient {
			span.SetAttributes(attribute.Bool("harmostes.plugin.transient", true))
		}
		// An exec that never started (missing script, permission denied)
		// produces no output at all — the run error IS the only signal, so
		// it becomes the feedback instead of an empty string (#311: prepare
		// failed in 12ms with an empty message and nothing on the wall).
		if strings.TrimSpace(out) == "" {
			// Redacted before persistence, same as plugin tails (#115
			// credential-echo class) — the error embeds resolved paths and
			// can echo env-derived text. Truncated: an exec error is one
			// line of signal, not a tail.
			out = worker.Redact(runErr.Error())
			if len(out) > 512 {
				out = out[:512]
			}
		}
		return NodeResult{
			Status:    StatusFailed,
			Feedback:  out,
			Transient: transient,
		}, nil // non-zero exit is a node failure, not a system error
	}

	// Deterministic skip: when the plugin reports changed=false (nothing to
	// do), return StatusSkipped so conditional green-edges don't traverse
	// downstream. This mirrors the declarative pipeline's short-circuit.
	if res.Changed != nil && !*res.Changed {
		span.SetAttributes(attribute.String("harmostes.plugin.skip", "no_change"))
		outputs := NodeOutputs{
			"artifact": res.Artifact,
			"status":   res.Status,
			"changed":  false,
		}
		for k, v := range res.Event {
			outputs[k] = v
		}
		return NodeResult{
			Status:   StatusSkipped,
			Outputs:  outputs,
			Feedback: out,
			// A skipped plugin keeps its payload on purpose: the no-op run
			// (a weekly dead-man's-switch sync, a fork with nothing to merge)
			// is where its health matters MOST — an owed release cut is
			// visible ONLY there.
			Envelope: pluginEventEnvelope(res.Event),
		}, nil
	}

	outputs := NodeOutputs{
		"artifact": res.Artifact,
		"status":   res.Status,
		"changed":  true,
	}
	// Expose all event fields (rig_hash, commit, components, …) so downstream
	// nodes and the worker can access them without re-parsing plugin output.
	for k, v := range res.Event {
		outputs[k] = v
	}

	return NodeResult{
		Status:   StatusGreen,
		Outputs:  outputs,
		Feedback: out,
		Envelope: pluginEventEnvelope(res.Event),
	}, nil
}

// pluginEventEnvelope rides the plugin's event map onto the Node Result
// Envelope PAYLOAD (ADR-0004), the same seam agent nodes already use (
// agent_executor.go:214 Envelope.Payload -> wall.go's usageFromAttempt), so
// the Attempt CR — not only the in-run graph — carries plugin data.
//
// Before this, event reached NodeOutputs (downstream nodes + edge conditions)
// and NOTHING further: synthesizeEnvelope keeps Summary/Artifacts/Claims/Payload
// /References from an executor envelope, and the plugin executor provided none,
// so plugin event data was dropped before the Attempt write. A consumer reading
// the attempt timeline — a fork-health lag/drift/lockstep view (forgejo-monorepo
// #98 phase 3) — could never render numbers no matter how correct the emitter
// was.
//
// The event fields are copied at the TOP level of the payload (NOT nested
// under an "event" key): a payload shape the consumer must decode twice is a
// shape nobody decodes correctly by accident. Nil payload when the plugin
// emitted no event — an absent record stays absent, never "{}" read as "all
// healthy".
func pluginEventEnvelope(event map[string]any) *v1alpha1.NodeResultEnvelope {
	if len(event) == 0 {
		return nil
	}
	b, err := json.Marshal(event)
	if err != nil {
		// The impossible case: never abort a live run over an observability
		// record (same degradation mustJSONPayload chose).
		return nil
	}
	return &v1alpha1.NodeResultEnvelope{Payload: b}
}

// envToPluginEnv converts the graph NodeEnv to the existing worker.PluginEnv.
func envToPluginEnv(env NodeEnv, phase, specJSON string) worker.PluginEnv {
	return worker.PluginEnv{
		Workflow:       env.Workflow,
		Namespace:      env.Namespace,
		Phase:          phase,
		Spec:           specJSON,
		Source:         env.Source,
		Workdir:        env.Workdir,
		State:          env.State,
		SourceURL:      env.SourceURL,
		SourceBranch:   env.SourceBranch,
		SourceLanguage: env.SourceLanguage,
		WorkspaceDir:   env.WorkspaceDir,
		Shadow:         env.Shadow,
	}
}

// tailLines returns the last n non-empty lines of a combined output stream —
// what the plugin printed while working, kept as run evidence.
func tailLines(s string, n int) []string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	out := make([]string, 0, n)
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		out = append(out, l)
		if len(out) > n {
			out = out[1:]
		}
	}
	return out
}
