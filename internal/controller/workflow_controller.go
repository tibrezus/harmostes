// Package controller implements the harmostes Deterministic Orchestration
// Kernel: a controller-runtime Reconciler that watches Workflow CRs and, when
// a run is due (spec changed or schedule elapsed), publishes a TriggerEvent to
// the Dapr pub/sub topic. The worker pool consumes the event and executes the
// workflow. The controller owns scheduling + observedGeneration; the worker
// owns the run outcome.
package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/robfig/cron/v3"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/tibrezus/harmostes/api/v1alpha1"
	"github.com/tibrezus/harmostes/internal/attempt"
	"github.com/tibrezus/harmostes/internal/dapr"
	"github.com/tibrezus/harmostes/internal/observability"
	"github.com/tibrezus/harmostes/version"
)

// WorkflowReconciler publishes trigger events for due Workflows.
type WorkflowReconciler struct {
	client.Client

	// Recorder emits the loud refusal events for the AgentProfile
	// compatibility guard (ADR-0011 amendment, phase 1a). Wired from the
	// manager in main; tests may pass an events.FakeRecorder.
	Recorder events.EventRecorder

	// KernelVersion is the running kernel's semantic version (the release
	// image tag, e.g. "1.4.1") — what compatibility statements evaluate
	// against. Empty falls back to the build's version package.
	KernelVersion string

	Scheme       *runtime.Scheme
	PollInterval time.Duration
	OTLPEndpoint string // OTLP collector endpoint (stamped on trigger events for the worker)
	OTLPInsecure bool   // set OTEL_EXPORTER_OTLP_INSECURE on workers (plain gRPC)

	// Pub/Sub trigger publishing.
	DaprClient   dapr.Client // the Dapr HTTP client for publishing trigger events
	TriggerTopic string      // pub/sub topic (default "harmostes-triggers")
}

// +kubebuilder:rbac:groups=harmostes.dev,resources=workflows,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=harmostes.dev,resources=workflows/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=harmostes.dev,resources=workflows/finalizers,verbs=update
// +kubebuilder:rbac:groups=harmostes.dev,resources=attempts,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=harmostes.dev,resources=attempts/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=harmostes.dev,resources=attempts/finalizers,verbs=update

func (r *WorkflowReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ctx, span := observability.Tracer().Start(ctx, "harmostes.controller.reconcile",
		trace.WithAttributes(attribute.String("harmostes.workflow", req.Name)))
	defer span.End()
	start := time.Now()
	defer func() { recordReconcileSeconds(ctx, req.Name, time.Since(start)) }()

	logger := log.FromContext(ctx)

	var wf v1alpha1.Workflow
	if err := r.Get(ctx, req.NamespacedName, &wf); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if wf.Spec.Disabled {
		return ctrl.Result{RequeueAfter: r.PollInterval}, nil
	}

	// Consume-on-completion (#647): a live claim's attempt recorded a
	// terminal run since the last dispatch — the workflow is due NOW, at
	// event time (the watch below carries the wake), not at the armed
	// carve-out's next poll. Beside the armed carve-out, same trigger
	// layer, no gate vocabulary: the ledger read is Attempts+RunRecords.
	// Evaluated UNCONDITIONALLY (not only when isDue says not-due): the
	// armed carve-out already claims due-ness for most live-claim
	// workflows, and the flag must survive that to (a) requeue losers at
	// the webhook floor, not the poll anchor, and (b) tell the truth in
	// the published reason. Cost: one cache-backed, server-side-bounded
	// List per reconcile of a gate-armed workflow.
	terminalWake := r.terminalRunPending(ctx, &wf)
	due, requeueAfter := r.isDue(&wf)
	if terminalWake {
		due, requeueAfter = true, 0
	}
	// The reason tells the truth about WHY (the wall tells the truth): the
	// completion wake must not masquerade as "schedule" in the run's
	// timeline and traces — that is exactly the ambiguity the #646
	// investigation had to cut through.
	reason := dueReason(&wf)
	if terminalWake {
		reason = "run-terminal"
	}
	span.SetAttributes(
		attribute.Bool("harmostes.due", due),
		attribute.String("harmostes.reason", reason),
	)
	if !due {
		return ctrl.Result{RequeueAfter: requeueAfter}, nil
	}

	// AgentProfile compatibility guard (ADR-0011 amendment 2026-10-26,
	// phase 1a — inert by default): the deployment may wire a namespace
	// AgentProfile (HARMOSTES_AGENT_PROFILE, same env the worker reads).
	// Its compatibility statement gates DISPATCH: an unsatisfied or
	// malformed statement refuses the run loudly — a warning Event names
	// the cause on the workflow, nothing publishes, the trigger slot is
	// not consumed. Unset env (or a profile without a statement) never
	// refuses. Deliberately a direct GET at due-time, not a watch: profiles
	// change on config-delivery cadence (Flux), not fleet cadence —
	// revisit informer caching in phase 2 when profiles become common.
	if blocked, cause := r.profileCompat(ctx, wf.Namespace); blocked {
		logger.Error(nil, "agent profile refuses dispatch", "workflow", wf.Name, "cause", cause)
		if r.Recorder != nil {
			r.Recorder.Eventf(&wf, nil, corev1.EventTypeWarning, "AgentProfileIncompatible", "DispatchRefused", "%s", cause)
		}
		return ctrl.Result{RequeueAfter: r.PollInterval}, nil
	}

	// Trigger slot (#343 fix 2): claim BEFORE publishing. Two racing
	// reconciles both pass isDue; only the one that wins the LastRunAt
	// compare-and-set publishes — the loser requeues. The armed-gate
	// carve-out above has NO time cooldown of its own, so without this slot
	// every reconcile of an armed workflow (attempt events, status patches)
	// scheduled another sweep — the claim churn loop's engine. Webhook wakes
	// keep a short window so a genuine human re-request is never swallowed:
	// the loser's annotation survives and wins the next reconcile.
	//
	// r6 P1: the SOURCE decision moved INSIDE the CAS closure. Keying it on
	// the reconcile's `wf` copy raced the informer cache: a wake arriving
	// before the cache caught up was evaluated WITHOUT the annotation, held
	// to the full PollInterval anchor (freshly re-stamped by the armed
	// sweep that published in the gap), and the human's re-request was
	// swallowed for up to a full poll — exactly what this comment promises
	// will not happen. The fresh Get inside claimTriggerSlot is FRESHER
	// than the reconcile's copy, but it is still informer-cached (r7 P4):
	// the freshness that actually closes the double-publish is the
	// MergeFromWithOptimisticLock RV precondition below — a stale cached
	// read yields a patch the API server rejects with a Conflict,
	// RetryOnConflict re-Gets, and the loser then sees the winner's
	// LastRunAt and correctly loses the slot. Do not swap this for plain
	// client.MergeFrom (the pattern used for metadata patches elsewhere in
	// this file): without the RV precondition a stale read silently
	// double-publishes, and no fake-client test can see the difference.
	won, err := r.claimTriggerSlot(ctx, &wf, r.PollInterval, webhookMinTriggerInterval)
	if err != nil {
		// #118 discipline: a persistently failing CAS silently suppresses
		// EVERY trigger — that must be visible, not just logged (r4 P7).
		logger.Error(err, "claim trigger slot")
		span.RecordError(err)
		span.SetStatus(codes.Error, "claim trigger slot")
		return ctrl.Result{RequeueAfter: r.PollInterval}, nil
	}
	// Post-deploy proof of the #343 churn-engine fix: the won/lost rate on
	// harmostes_trigger_slot_total is the sweep cadence, graphable (spans
	// are sampled; the attribute below is the correlating trace signal).
	recordTriggerSlot(ctx, wf.Name, won)
	span.SetAttributes(attribute.Bool("harmostes.trigger_slot_won", won))
	if !won {
		logger.V(1).Info("trigger slot on cooldown — no worker scheduled", "workflow", wf.Name)
		// A webhook-due (requeueAfter == 0) loser must not requeue
		// IMMEDIATELY — that is a busy loop until the 10s race window
		// closes. Requeue at the cooldown floor instead.
		if requeueAfter == 0 {
			requeueAfter = webhookMinTriggerInterval
		}
		return ctrl.Result{RequeueAfter: requeueAfter}, nil
	}
	logger.Info("scheduling worker", "workflow", wf.Name, "reason", reason)
	// Canonical Orchestration History (ADR-0005): resolve or create the Attempt
	// this run belongs to, so its history is recorded. Best-effort — an empty
	// attemptName means the worker records nothing (CRD absent / error).
	attemptName := r.resolveAttempt(ctx, &wf)
	// Trace handoff: stamp the reconcile span's W3C context onto the trigger
	// event so the worker's root harmostes.worker.run span is a child of this
	// reconcile span — one trace from "controller noticed a change" through
	// "worker ran".
	tp := observability.TraceparentFromContext(ctx)

	// For webhook wakes the revision under review is the trigger annotation
	// (the PR head SHA), not the last processed one.
	wakeRev := wf.Annotations[v1alpha1.TriggerRevisionAnnotation]
	if wakeRev == "" {
		wakeRev = wf.Status.LastProcessedRevision
	}
	if err := r.publishTrigger(ctx, &wf, reason, wakeRev, tp, attemptName); err != nil {
		logger.Error(err, "publish trigger to pub/sub")
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	} else {
		span.SetAttributes(attribute.Bool("harmostes.pubsub_trigger", true))
	}

	// If this run was triggered by a webhook, clear the trigger annotation now
	// that a worker has been scheduled. Without this, the status patch from
	// observeGeneration (below) triggers another reconcile, which sees the
	// annotation again and schedules another worker — an infinite rapid-fire
	// loop.
	if triggerRev := wf.Annotations[v1alpha1.TriggerRevisionAnnotation]; triggerRev != "" {
		// Lost-update discipline (#257): clear on a FRESH read under a
		// resourceVersion precondition — the cached copy may predate another
		// reconcile's writes, and metadata patches replace whole maps.
		// A permanently failed clear is self-healing (the annotation survives
		// and the next reconcile retries the whole trigger path) but must be
		// visible: surface the final error instead of discarding it.
		if err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
			var fresh v1alpha1.Workflow
			if err := r.Get(ctx, client.ObjectKeyFromObject(&wf), &fresh); err != nil {
				return err
			}
			if fresh.Annotations[v1alpha1.TriggerRevisionAnnotation] == "" {
				return nil // already cleared by the winning reconcile
			}
			base := fresh.DeepCopy()
			delete(fresh.Annotations, v1alpha1.TriggerRevisionAnnotation)
			// The PR pointer rode the TriggerEvent payload (Pr/Action); clearing
			// here too prevents a stale wake from re-arming every poll cycle.
			// TriggerRepoAnnotation rides the CI wake (#556) — same hygiene.
			delete(fresh.Annotations, "harmostes.dev/trigger-pr")
			delete(fresh.Annotations, "harmostes.dev/trigger-action")
			delete(fresh.Annotations, "harmostes.dev/trigger-title")
			delete(fresh.Annotations, v1alpha1.TriggerRepoAnnotation)
			patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
			return r.Patch(ctx, &fresh, patch)
		}); err != nil {
			logger.Error(err, "clear webhook trigger annotation")
		}
	}

	// Mark this generation as observed (scheduling happened); the worker records
	// the run outcome (gateStatus, lastRunAt, …) via its status patcher.
	if err := r.observeGeneration(ctx, &wf); err != nil {
		logger.Error(err, "observe generation")
	}
	return ctrl.Result{RequeueAfter: r.PollInterval}, nil
}

// webhookMinTriggerInterval bounds how close two webhook wakes may fire —
// the CAS race dedup needs a nonzero window, and a genuine re-request
// delayed by this much is re-evaluated by the armed poll anyway (#343).
const webhookMinTriggerInterval = 10 * time.Second

// invalidScheduleRetry is how long a workflow whose cron cannot be parsed
// waits between re-evaluations (#574). Fail-closed: a mistyped cron must
// never fall open to fire-every-poll — that class starved the worker pool's
// rate limiter for 40 minutes on 2026-09-21 while weekly instances
// dispatched every PollInterval. The parse error is logged each evaluation
// so the breakage is loud until fixed.
const invalidScheduleRetry = 5 * time.Minute

// minScheduleRequeue clamps the cron look-ahead requeue: a sub-minute cron
// (or a desk-clock near the activation instant) must not turn into a
// reconcile storm — the floor trades a little fire-time precision for a
// bounded cadence.
const minScheduleRequeue = time.Minute

// nextCronActivation parses spec as a standard 5-field cron (with optional
// seconds prefix and @descriptors) and returns its first activation strictly
// after last. A zero last (never run) anchors at the zero time, whose next
// activation is always in the past — so a never-run workflow fires once
// immediately and the LastRunAt watermark takes over from there (#574).
func nextCronActivation(spec string, last time.Time) (time.Time, error) {
	sched, err := cron.ParseStandard(spec)
	if err != nil {
		return time.Time{}, err
	}
	return sched.Next(last), nil
}

// errTriggerCooldown: the slot was claimed within the cooldown — the caller
// must NOT claim the publish (another reconcile already did, or the poll
// just ran — a false return with a nil error is the normal losing path, not
// an error path). Note the losing reconcile still holds its slot until
// PollInterval even if the winner's publish fails, and a nil DaprClient
// turns the publish itself into a no-op AFTER the slot was consumed —
// both edges are accepted (bounded by PollInterval; the slot now owns the
// outcome) rather than fixed with extra coordination.
var errTriggerCooldown = errors.New("trigger slot on cooldown")

// claimTriggerSlot atomically advances LastRunAt when it is at least
// minInterval old, reporting whether THIS reconcile won the right to publish
// a trigger. Stamp-before-publish closes the concurrent-reconcile race:
// the loser observes the fresh stamp on its retry and stands down (#343).
//
// The cooldown is keyed on the trigger SOURCE, read from the fresh copy
// inside the CAS (r6 P1): a webhook-due wake (annotation present on the
// authoritative object) is held only to webhookInterval — never to a
// scheduleInterval-sized anchor stamped by an armed/scheduled sweep that
// raced ahead of the informer cache. scheduleInterval applies to every
// other source (armed poll, spec change, schedule).
func (r *WorkflowReconciler) claimTriggerSlot(ctx context.Context, wf *v1alpha1.Workflow, scheduleInterval, webhookInterval time.Duration) (bool, error) {
	won := false
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		var fresh v1alpha1.Workflow
		if err := r.Get(ctx, client.ObjectKeyFromObject(wf), &fresh); err != nil {
			return err
		}
		// Match isDue's predicate EXACTLY (r11): a wake carrying an
		// already-processed revision (re-delivered event, annotation-clear
		// retry) is only SCHEDULE-due — keying the window on the annotation
		// alone let armed gates sweep every ~10s instead of per PollInterval,
		// the cadence #343 exists to bound. The two predicates must not
		// drift; dueReason(&fresh) == "webhook" is the same test.
		minInterval := scheduleInterval
		if ann := fresh.Annotations[v1alpha1.TriggerRevisionAnnotation]; ann != "" && ann != fresh.Status.LastProcessedRevision {
			minInterval = webhookInterval
		}
		// Consume-on-completion (#647): a terminal run standing on a live
		// claim is an event wake — held only to the webhook floor, never to
		// the full poll anchor an armed sweep stamped seconds ago (the #646
		// evidence-4 shape: Job Completed 00:20, sweep swallowed to ~00:32 by
		// the 5m anchor). terminalRunPending re-derives on the FRESH object
		// and is the SAME function the due leg calls — the r11 no-drift rule
		// holds by construction. The watermark de-arms the condition after
		// one win: no storm from a single completion.
		if minInterval == scheduleInterval && r.terminalRunPending(ctx, &fresh) {
			minInterval = webhookInterval
		}
		if !fresh.Status.LastRunAt.IsZero() && time.Since(fresh.Status.LastRunAt.Time) < minInterval {
			return errTriggerCooldown
		}
		base := fresh.DeepCopy()
		fresh.Status.LastRunAt = metav1.Now()
		patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
		if err := r.Status().Patch(ctx, &fresh, patch); err != nil {
			return err
		}
		won = true
		return nil
	})
	if errors.Is(err, errTriggerCooldown) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return won, nil
}

// isDue decides whether a run should start now. Due if the spec generation
// changed since last observed, the poll interval elapsed since the last run,
// or a webhook trigger annotation is present.
func (r *WorkflowReconciler) isDue(wf *v1alpha1.Workflow) (bool, time.Duration) {
	// Webhook trigger: check for trigger-revision annotation
	if triggerRev := wf.Annotations[v1alpha1.TriggerRevisionAnnotation]; triggerRev != "" {
		// Trigger if revision changed from last processed
		if triggerRev != wf.Status.LastProcessedRevision {
			return true, 0 // Trigger immediately
		}
	}

	// Spec changed
	if wf.Status.ObservedGeneration != wf.Generation {
		return true, r.PollInterval
	}

	// An ARMED Review-Ready gate (ADR-0006) must re-evaluate on schedule:
	// neither host sends a CI-completion wake (Forgejo has no status
	// webhooks; GitHub status/check_run events carry no `action`), so the
	// poll is the only thing that moves waiting → proceed. This carve-out
	// comes BEFORE the webhook-only guard: an armed gate on a kind:webhook
	// workflow would otherwise starve and die at the horizon.
	// ADR-0007 phase 4: the armed slot became claims on Attempts; the
	// Workflow status keeps aggregates. Poll while anything is in flight
	// (verdict consume checks) or waiting (CI pending → proceed).
	if rr := wf.Status.ReviewReady; rr != nil && (rr.LiveClaims > 0 || rr.LastDecision == "waiting") {
		return true, r.PollInterval
	}

	// Webhook-only workflows do not trigger on schedule — they wait for
	// push events. Without this guard, isDue falls through to the schedule
	// path and fires every PollInterval, defeating the event-driven model.
	if wf.Spec.Source.Kind == "webhook" {
		return false, r.PollInterval
	}

	// Cron-watermark schedule sources (#574): due only when the cron's next
	// activation after the last run has arrived — NOT every PollInterval.
	// Before this, spec.source.schedule was decorative: "0 4 * * 0" fired
	// once per poll (weekly instances dispatched every ~30m, each burning a
	// Job + clone and rate-limiter budget). Parse errors fail closed at
	// invalidScheduleRetry so a bad cron degrades to silence + a loud log,
	// never to fire-every-poll.
	if sched := strings.TrimSpace(wf.Spec.Source.Schedule); sched != "" {
		next, err := nextCronActivation(sched, wf.Status.LastRunAt.Time)
		if err != nil {
			if log.Log.GetSink() != nil {
				log.Log.Error(err, "invalid schedule — failing closed, no runs until fixed (#574)",
					"workflow", wf.Name, "schedule", sched)
			}
			return false, invalidScheduleRetry
		}
		if requeue := time.Until(next); requeue > 0 {
			return false, max(requeue, minScheduleRequeue)
		}
		return true, r.PollInterval
	}

	// Schedule elapsed
	if !wf.Status.LastRunAt.IsZero() {
		elapsed := time.Since(wf.Status.LastRunAt.Time)
		if elapsed < r.PollInterval {
			return false, r.PollInterval - elapsed
		}
	}
	return true, r.PollInterval
}

func dueReason(wf *v1alpha1.Workflow) string {
	// Wake annotation — manual prefix means a human asked from the UI
	// (#418); anything else is a webhook push.
	if triggerRev := wf.Annotations[v1alpha1.TriggerRevisionAnnotation]; triggerRev != "" {
		if strings.HasPrefix(triggerRev, v1alpha1.ManualTriggerPrefix) {
			return "manual"
		}
		return "webhook"
	}
	// Spec changed
	if wf.Status.ObservedGeneration != wf.Generation {
		return "spec changed"
	}
	return "schedule"
}

// observeGeneration patches status.observedGeneration + a Scheduling condition.
func (r *WorkflowReconciler) observeGeneration(ctx context.Context, wf *v1alpha1.Workflow) error {
	// Lost-update discipline (#257): read fresh, patch under a
	// resourceVersion precondition, retry on conflict — the one-shot worker
	// patches reviewReady concurrently, and a stale conditions-array
	// replacement must not drop its writes (arrays do not merge).
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		var fresh v1alpha1.Workflow
		if err := r.Get(ctx, client.ObjectKeyFromObject(wf), &fresh); err != nil {
			return err
		}
		base := fresh.DeepCopy()
		fresh.Status.ObservedGeneration = wf.Generation
		// Cooldown anchor: stamp LastRunAt at SCHEDULE time (not just on worker
		// completion). isDue guards re-scheduling with time.Since(LastRunAt) <
		// PollInterval. LastRunAt was only ever set by the worker; a worker that
		// never runs (init-container crash, DNS failure, image pull error) left it
		// frozen, so isDue returned true every reconcile → rapid-fire triggers
		// (#118). The worker overwrites this with the actual completion time.
		// The SCHEDULE-time stamp (this line + claimTriggerSlot's, same
		// reconcile) is the authoritative cooldown anchor; the worker's
		// completion-time overwrite is bookkeeping for the next due check
		// (#118). Do not remove either without re-reading isDue.
		fresh.Status.LastRunAt = metav1.Now()
		fresh.Status.Conditions = setCondition(fresh.Status.Conditions, metav1.Condition{
			Type: "Scheduled", Status: metav1.ConditionTrue, Reason: "TriggerPublished",
			Message: "monitor controller published a trigger event", ObservedGeneration: wf.Generation,
		})
		patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
		return r.Status().Patch(ctx, &fresh, patch)
	})
}

// SetupWithManager registers the reconciler + its watches.
func (r *WorkflowReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.registerActiveJobsGauge()
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Workflow{}).
		// Consume-on-completion (#647): attempt run terminal → the owning
		// workflow's reconcile fires at event time. The predicate admits ONLY
		// run-terminal transitions (attempt trigger.go); the reconcile's
		// terminalRunPending watermark + the trigger-slot CAS decide whether
		// the wake actually publishes — the watch is the wake, not the
		// authority.
		Watches(
			&v1alpha1.Attempt{},
			handler.EnqueueRequestsFromMapFunc(r.attemptTerminalToWorkflow),
			builder.WithPredicates(runTerminalPredicate{}),
		).
		Complete(r)
}

// triggerSourceOf derives the trigger channel (webhook | schedule | controller)
// from a Workflow. Shared by the Attempt objective derivation and the worker
// provenance env so the two agree on provenance.
func triggerSourceOf(wf *v1alpha1.Workflow) string {
	if wf.Annotations[v1alpha1.TriggerRevisionAnnotation] != "" {
		return "webhook"
	}
	if wf.Spec.Source.Schedule != "" {
		return "schedule"
	}
	return "controller"
}

// resolveAttempt derives the Implementation Objective (ADR-0005) for this run,
// resolves or creates the Attempt realizing it, and returns its name.
//
// The objective derives from the MERGED spec — template defaults applied on a
// throwaway copy (#1005: the derivation used to run on the raw instance, so
// every template-carried input the derivation reads — gate plugin name,
// scope config — was invisible at mint time). The copy keeps template
// defaults out of the reconcile's own view of the CR: resolution here is a
// derivation input, not a materialization. Best-effort: a failure (e.g. the
// Attempt CRD not yet installed in the cluster) returns an empty name —
// scheduling proceeds without canonical history rather than blocking the run.
func (r *WorkflowReconciler) resolveAttempt(ctx context.Context, wf *v1alpha1.Workflow) string {
	resolved := *wf
	if ref := wf.Spec.TemplateRef; ref != "" {
		var tmpl v1alpha1.WorkflowTemplate
		if err := r.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: ref}, &tmpl); err != nil {
			log.FromContext(ctx).V(1).Info("attempt derivation on the raw instance (template unavailable)",
				"workflow", wf.Name, "templateRef", ref, "reason", err)
		} else {
			v1alpha1.ApplyTemplateDefaults(&resolved, &tmpl)
		}
	}
	revision := wf.Annotations[v1alpha1.TriggerRevisionAnnotation]
	obj := attempt.DeriveObjective(&resolved, attempt.TriggerContext{
		Revision: revision,
		Source:   triggerSourceOf(wf),
	})
	att, _, err := attempt.ResolveOrCreate(ctx, r.Client, obj, attempt.ResolveOptions{
		Namespace:   wf.Namespace,
		WorkflowRef: wf.Namespace + "/" + wf.Name,
		Owner:       wf,
		Scheme:      r.Scheme,
	})
	if err != nil {
		log.FromContext(ctx).Error(err, "resolve attempt (canonical history disabled for this run)")
		return ""
	}
	// (#583) A concrete targeted state supersedes the prior heads of this
	// objective — ADR-0005's superseded leg, never implemented until now.
	// Webhook-only: the schedule tick targets "head" and supersedes nothing.
	if revision != "" {
		if n, err := attempt.SupersedePriorAttempts(ctx, r.Client, wf.Namespace, wf.Name, att); err != nil {
			log.FromContext(ctx).Error(err, "supersede prior attempts (best-effort)", "workflow", wf.Name)
		} else if n > 0 {
			log.FromContext(ctx).Info("superseded prior attempts", "workflow", wf.Name, "count", n, "target", revision)
		}
	}
	return att.Name
}

func setCondition(conds []metav1.Condition, c metav1.Condition) []metav1.Condition {
	c.LastTransitionTime = metav1.Now()
	for i, existing := range conds {
		if existing.Type == c.Type {
			if existing.Status != c.Status {
				conds[i] = c
			} else {
				conds[i].LastTransitionTime = existing.LastTransitionTime
				conds[i].Reason = c.Reason
				conds[i].Message = c.Message
			}
			return conds
		}
	}
	return append(conds, c)
}

// profileCompat reports whether the namespace's wired AgentProfile (env
// HARMOSTES_AGENT_PROFILE) refuses dispatch, and if so the named cause. No
// env → (false, "") — the inert default. A configured-but-absent profile or
// a malformed/unsatisfied compatibility statement refuses (fail loud, #504):
// dispatching would only produce attempts the worker fatal-fails at run
// start, later and louder.
// runningKernelVersion reports the version compatibility statements evaluate
// against: the reconciler's explicit field, else the build-injected version.
func (r *WorkflowReconciler) runningKernelVersion() string {
	if r.KernelVersion != "" {
		return r.KernelVersion
	}
	return version.Version
}

func (r *WorkflowReconciler) profileCompat(ctx context.Context, namespace string) (bool, string) {
	ref := v1alpha1.AgentProfileRefFromEnv(nil)
	if ref == "" {
		return false, ""
	}
	var p v1alpha1.AgentProfile
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ref}, &p); err != nil {
		return true, fmt.Sprintf("agent profile %s/%s is wired (HARMOSTES_AGENT_PROFILE) but cannot be read: %v — fix the profile or unset the env", namespace, ref, err)
	}
	if cause := p.Spec.CompatibilityCause(r.runningKernelVersion()); cause != "" {
		return true, cause
	}
	return false, ""
}
