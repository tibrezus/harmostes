package gate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tibrezus/harmostes/internal/review"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/tibrezus/harmostes/api/v1alpha1"
	"github.com/tibrezus/harmostes/internal/attempt"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// gateEnv: a fake k8s client (claim storage) + fake status (aggregates) +
// GateDeps wired to both. Callers pin the review API via pinReviewAPI.
func gateEnv(t *testing.T, wf *v1alpha1.Workflow, st *fakeStatus, objects ...runtime.Object) (GateDeps, context.Context) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatalf("batchv1: %v", err)
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.Attempt{}).
		WithRuntimeObjects(objects...).
		Build()
	deps := GateDeps{
		Status:             st,
		Client:             cl,
		Scheme:             scheme,
		FleetMaxConcurrent: 3,
		Log:                t.Logf,
	}
	return deps, context.Background()
}

// claimFixture builds an unreleased review claim on wf. The attempt name
// is the REAL derived identity (source repo + head SHA) — ArmClaim resolves
// pointer-locally by that name (r7 P1), so a synthetic name would silently
// test a different object.
func claimFixture(wf *v1alpha1.Workflow, pr, sha string, armedSince time.Time, dispatchedAt *time.Time) *v1alpha1.Attempt {
	obj := attempt.DeriveObjective(wf, attempt.TriggerContext{Revision: sha, Source: "webhook"})
	name := attempt.AttemptName(wf.Name, attempt.Identity(obj))
	at := &v1alpha1.Attempt{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: wf.Namespace,
			CreationTimestamp: metav1.NewTime(armedSince.Add(-time.Minute)),
			// No review-claim marker: ABSENCE means live (r8 P1) — the
			// fixture IS the pre-upgrade shape. The objective-kind label
			// rides along: the live-list selector pins it.
			Labels: map[string]string{
				"harmostes.dev/workflow":       wf.Name,
				"harmostes.dev/objective-kind": attempt.DeriveKind(wf),
			},
		},
		Spec: v1alpha1.AttemptSpec{WorkflowRef: wf.Namespace + "/" + wf.Name},
	}
	r := &v1alpha1.ReviewClaimStatus{PR: pr, HeadSHA: sha, Label: "needs-review"}
	t := metav1.NewTime(armedSince)
	r.ArmedSince = &t
	if dispatchedAt != nil {
		d := metav1.NewTime(*dispatchedAt)
		r.DispatchedAt = &d
	}
	at.Status.Review = r
	return at
}

// gateEnvW is gateEnv with the trigger event threaded the production way:
// GateDeps.Wake* as handed down from the RunRequest (#349). The old
// annotation/env scraping is gone — the controller clears the annotations
// at schedule time and the env vars land on dispatched JOB pods (which
// skip the gate), so in the worker-pool topology the wake never arrived.
func gateEnvW(t *testing.T, wf *v1alpha1.Workflow, st *fakeStatus, pr, action, sha string, objects ...runtime.Object) (GateDeps, context.Context) {
	deps, ctx := gateEnv(t, wf, st, objects...)
	deps.Wake = GateWake{PR: pr, Action: action, Revision: sha}
	return deps, ctx
}

// greenPullBody is the green, labeled, open PR at deadbeef123.
func greenPullBody() map[string]any {
	return map[string]any{
		"state": "open", "head": map[string]string{"sha": "deadbeef123"},
		"base":   map[string]string{"ref": "main"},
		"labels": []map[string]string{{"name": "needs-review"}},
	}
}

// labeledListServer serves the labeled-PR scan (two green labeled PRs).
func labeledListServer(t *testing.T, numbers ...int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/pulls"):
			var pulls []map[string]any
			for _, n := range numbers {
				pulls = append(pulls, map[string]any{
					"number": n, "updated_at": "2026-08-30T00:00:00Z",
					"labels": []map[string]string{{"name": "needs-review"}},
				})
			}
			_ = json.NewEncoder(w).Encode(pulls)
		case strings.Contains(req.URL.Path, "/pulls/"):
			_ = json.NewEncoder(w).Encode(greenPullBody())
		case strings.Contains(req.URL.Path, "/branch_protections/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status_check_contexts": []string{"ci / build-test (push)"}})
		case strings.HasSuffix(req.URL.Path, "/statuses"):
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"context": "ci / build-test (push)", "status": "success"},
			})
		case strings.Contains(req.URL.Path, "/comments"):
			// #567: the standing-verdict scan reads the conversation before
			// any proceed — the green-world fixture has no verdicts.
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, req)
		}
	}))
}

// consumedServer: PR 99 has NO label but a verdict comment (the consume
// signal); the labeled scan lists PR 100.
func consumedServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/pulls"):
			_ = json.NewEncoder(w).Encode([]map[string]any{{"number": 100, "updated_at": "2026-08-30T00:00:00Z", "labels": []map[string]string{{"name": "needs-review"}}}})
		case strings.HasSuffix(req.URL.Path, "/pulls/99"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "deadbeef123"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{},
			})
		case strings.Contains(req.URL.Path, "/pulls/100"):
			_ = json.NewEncoder(w).Encode(greenPullBody())
		case strings.Contains(req.URL.Path, "/issues/99/comments"):
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"body": "review done\n<!-- pr-review: APPROVE @ deadbeef123 -->", "created_at": "2026-08-30T01:00:00Z"},
			})
		case strings.Contains(req.URL.Path, "/comments"):
			// PR 100's conversation is its own (#567: the standing-verdict
			// scan reads it pre-proceed) — clean, no verdicts.
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.Contains(req.URL.Path, "/branch_protections/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status_check_contexts": []string{"ci / build-test (push)"}})
		case strings.HasSuffix(req.URL.Path, "/statuses"):
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"context": "ci / build-test (push)", "status": "success"},
			})
		default:
			http.NotFound(w, req)
		}
	}))
}

// noLabelServer: the PR is open and green but carries no label.
func noLabelServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/reviews") && strings.Contains(req.URL.Path, "/pulls/"):
			// #749 Phase 3: the converge's thread listing (ListReviewThreads
			// reviews route). Serves an empty thread set — the budget models
			// Evaluate's PR-fetch reads, not the converge's.
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.Contains(req.URL.Path, "/pulls/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "deadbeef123"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{},
			})
		default:
			http.NotFound(w, req)
		}
	}))
}

// ── Waiting: label absent, no verdict → the claim arms (persists) and
// nothing dispatches. ──
func TestMultiArmWaitingArmsClaimWithoutDispatch(t *testing.T) {
	clearTriggerEnv(t)
	srv := noLabelServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	// wake rides the EVENT (GateDeps.Wake*), not annotations (#349):
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "labeled", "deadbeef123")

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("waiting must not dispatch, got %d", len(out))
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("waiting must arm a claim, got %d (%v)", len(claims), err)
	}
	if claims[0].Status.Review.Released {
		t.Fatal("waiting claim must stay unreleased")
	}
	if st.last.ReviewReady == nil || st.last.ReviewReady.LastDecision != "waiting" {
		t.Fatalf("aggregates must record waiting, got %+v", st.last.ReviewReady)
	}
}

// ── #512: a FAILED waiting-arm must not print the success-shaped
// "armed" line nor enter newlyArmed — the fall-through used to read as
// if the arm had committed (error line followed by a success line for
// the same PR: the triage confusion filed in the issue). ──
func TestMultiArmWaitingArmFailureSkipsArmedLine(t *testing.T) {
	clearTriggerEnv(t)
	srv := noLabelServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatalf("batchv1: %v", err)
	}
	// Fail the claim resolve the way the #512 incident did ("resolve claim
	// attempt: client rate limiter Wait returned an error"): every Attempt
	// Create errors, so ArmClaim aborts before any visibility commit.
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.Attempt{}).
		WithInterceptorFuncs(interceptor.Funcs{Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*v1alpha1.Attempt); ok {
				return fmt.Errorf("client rate limiter Wait returned an error")
			}
			return cl.Create(ctx, obj, opts...)
		}}).
		Build()
	var logs []string
	deps := GateDeps{
		Status: st, Client: cl, Scheme: scheme, FleetMaxConcurrent: 3,
		Log:  func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
		Wake: GateWake{PR: "git.rezus.cloud/tibrez/rhesadox#99", Action: "labeled", Revision: "deadbeef123"},
	}
	ctx := context.Background()

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("waiting must not dispatch, got %d", len(out))
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "arm claim git.rezus.cloud/tibrez/rhesadox#99 failed") {
		t.Fatalf("the arm failure must be logged, got:\n%s", joined)
	}
	if strings.Contains(joined, "armed git.rezus.cloud/tibrez/rhesadox#99 at") {
		t.Fatalf("no success-shaped armed line may follow a failed arm (#512), got:\n%s", joined)
	}
	// The arm did not commit: nothing live, no claim object created.
	if claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf); err != nil || len(claims) != 0 {
		t.Fatalf("failed arm must leave no live claim, got %d (%v)", len(claims), err)
	}
	// The evaluation outcome is still recorded — the sweep reports WHY it
	// held, so aggregates answer "what did the gate decide" (#512 dir 4).
	if st.last.ReviewReady == nil || st.last.ReviewReady.LastDecision != "waiting" {
		t.Fatalf("aggregates must record waiting, got %+v", st.last.ReviewReady)
	}
}

// ── r4 core: proceed dispatches; a SECOND sweep with the claim dispatched
// must not re-dispatch (the verdict window is the consume signal). ──
func TestMultiArmInFlightNotReDispatched(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	// wake rides the EVENT (GateDeps.Wake*), not annotations (#349):
	st := &fakeStatus{}
	now := time.Now()
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", now.Add(-2*time.Minute), &now)
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "labeled", "deadbeef123", claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("in-flight claim must not re-dispatch, got %d dispatches", len(out))
	}
	if st.last.ReviewReady == nil || st.last.ReviewReady.LiveClaims != 1 {
		t.Fatalf("aggregates must count the in-flight claim, got %+v", st.last.ReviewReady)
	}
}

// ── r6: verdict posted + label absent → the claim consumes, the slot
// frees, and the NEXT labeled PR dispatches on the same sweep. ──
func TestMultiArmVerdictConsumesAndDrains(t *testing.T) {
	clearTriggerEnv(t)
	srv := consumedServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", now.Add(-10*time.Minute), &now)
	deps, ctx := gateEnv(t, wf, st, claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 || out[0].Envelope.PR != 100 {
		t.Fatalf("consumed claim must free the slot for PR 100, got %+v (aggregates %+v)", out, st.last.ReviewReady)
	}
	claims, _ := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	for _, c := range claims {
		if c.Status.Review.PR == "git.rezus.cloud/tibrez/rhesadox#99" && !c.Status.Review.Released {
			t.Fatal("the consumed claim must be released")
		}
	}
}

// ── #248: dispatch timeout expires a dead run; the still-labeled PR re-arms
// as a FRESH claim (bounded retry, no external label toggle). ──
func TestMultiArmDispatchTimeoutReleasesAndReArms(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	wf.Spec.ReviewReady.DispatchTimeout = "45m"
	// wake rides the EVENT (GateDeps.Wake*), not annotations (#349):
	st := &fakeStatus{}
	stale := time.Now().Add(-50 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", stale, &stale)
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "labeled", "deadbeef123", claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("expired claim must re-dispatch (bounded retry), got %d", len(out))
	}
	// The re-dispatch arms the DETERMINISTIC attempt (workflow × head —
	// ADR-0005): armed, unreleased, at the reviewed head. The stale fixture
	// claim (same PR, artificial name) must stay released — one live claim
	// per PR.
	var re v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: out[0].Attempt}, &re); err != nil {
		t.Fatalf("dispatched claim: %v", err)
	}
	if re.Status.Review == nil || re.Status.Review.Released || re.Status.Review.HeadSHA != "deadbeef123" {
		t.Fatalf("dispatched claim must be armed at the head, got %+v", re.Status.Review)
	}
	if claim.Status.Review.Released == false {
		_ = claim // fixture object is a pre-patch snapshot; state checked via re-list below
	}
	// #343 era reuse: the stale fixture claim (same pr + head) is REVIVED as
	// the deterministic attempt rather than duplicated — exactly ONE live
	// claim for the PR may exist.
	claims, _ := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	live := 0
	for _, c := range claims {
		if c.Status.Review.PR == "git.rezus.cloud/tibrez/rhesadox#99" {
			live++
		}
	}
	if live != 1 {
		t.Fatalf("era reuse must leave exactly one live claim for the PR, got %d", live)
	}
}

// ── r5 re-indexed: a request-shaped wake on a claimed PR whose head moved
// supersedes the old claim and arms fresh at the new head. ──
func TestMultiArmRequestWakeSupersedesMovedHead(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t) // PR 99 green at NEW head deadbeef123
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	// wake rides the EVENT (GateDeps.Wake*), not annotations (#349):
	st := &fakeStatus{}
	armed := time.Now().Add(-5 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "oldhead000", armed, nil)
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "labeled", "deadbeef123", claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("head move must re-arm and dispatch, got %d", len(out))
	}
	if out[0].Attempt == claim.Name {
		t.Fatal("the moved-head review must arm a NEW claim")
	}
	claims, _ := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	for _, c := range claims {
		if c.Name == claim.Name && !c.Status.Review.Released {
			t.Fatal("the stale-head claim must be released as superseded")
		}
	}
}

// ── ADR-0007 drain-to-capacity: two labeled green PRs + capacity 2 → both
// dispatch in ONE sweep. ──
func TestMultiArmDrainsToCapacity(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 99, 100)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	wf.Spec.ReviewReady.MaxConcurrent = 2
	st := &fakeStatus{}
	deps, ctx := gateEnv(t, wf, st)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("one sweep must fill capacity, got %d dispatches", len(out))
	}
}

// ── Capacity: a live dispatched claim leaves no free slot. ──
func TestMultiArmCapacityHoldsQueue(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 99, 100)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	wf.Spec.ReviewReady.MaxConcurrent = 1
	st := &fakeStatus{}
	now := time.Now()
	inFlight := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", now.Add(-2*time.Minute), &now)
	deps, ctx := gateEnv(t, wf, st, inFlight)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("at capacity nothing new may dispatch, got %d", len(out))
	}
	// The saturated sweep SKIPS the labeled scan (r11 — the one
	// unbounded-per-repo call) and says so in the aggregates: "capacity
	// full", not the sweep-start "nothing to evaluate" (pillar 7).
	if st.last.ReviewReady == nil {
		t.Fatal("no aggregates recorded")
	}
	if !strings.Contains(st.last.ReviewReady.LastReason, "capacity full") {
		t.Fatalf("a saturated sweep must report capacity, got %q", st.last.ReviewReady.LastReason)
	}
}

// ── Per-PR dedupe: a labeled candidate whose PR already has an armed-queued
// claim re-evaluates THE EXISTING claim (r27 #379): when CI is green the
// sweep completes the dispatch against the SAME attempt — it must never arm
// a second attempt for a claimed pointer. ──
func TestMultiArmLiveClaimSkipsCandidate(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	armed := time.Now().Add(-time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", armed, nil)
	deps, ctx := gateEnv(t, wf, st, claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("the green queued claim must complete its dispatch, got %d", len(out))
	}
	if out[0].Attempt != claim.Name {
		t.Fatalf("dispatch must reuse the existing attempt %s, got %s", claim.Name, out[0].Attempt)
	}
}

// ── #268 in claim form: a bare-form wake arms the host-qualified claim. ──
func TestMultiArmBarePointerNormalizesIntoClaim(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	// wake rides the EVENT (GateDeps.Wake*), not annotations (#349):
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "tibrez/rhesadox#99", "labeled", "deadbeef123")

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	if len(out) != 1 || out[0].Envelope.Repo != "git.rezus.cloud/tibrez/rhesadox" {
		t.Fatalf("bare pointer must normalize, got %+v", out)
	}
	claims, _ := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if len(claims) != 1 || claims[0].Status.Review.PR != "git.rezus.cloud/tibrez/rhesadox#99" {
		t.Fatalf("claim must carry the normalized pointer, got %+v", claims)
	}
}

// ── Out-of-scope wakes arm and dispatch nothing. ──
func TestMultiArmOutOfScopeWakeIgnored(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	// wake rides the EVENT (GateDeps.Wake*), not annotations (#349):
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "github.com/other/repo#7", "labeled", "deadbeef123")

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("out-of-scope wake must not dispatch, got %d", len(out))
	}
	claims, _ := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if len(claims) != 0 {
		t.Fatalf("out-of-scope wake must not arm, got %d claims", len(claims))
	}
}

// #279: a claim armed but never dispatched (its arming sweep died before
// the Job create landed) must not hold the PR until the horizon. Past the
// re-dispatch grace, the sweep releases it as dispatch-lost and re-fills
// the slot in the same cycle.
func TestMultiArmDispatchLostClaimRefilled(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 99)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	stale := time.Now().Add(-10 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", stale, nil)
	deps, ctx := gateEnv(t, wf, &fakeStatus{}, claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("dispatch-lost claim must be refilled in the same sweep, got %d dispatches", len(out))
	}
	var re v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: out[0].Attempt}, &re); err != nil {
		t.Fatalf("re-armed claim: %v", err)
	}
	if re.Status.Review == nil || re.Status.Review.Released || re.Status.Review.HeadSHA != "deadbeef123" {
		t.Fatalf("refilled claim must be armed at the head, got %+v", re.Status.Review)
	}
	var old v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &old); err != nil {
		t.Fatalf("stale claim: %v", err)
	}
	// #343 era reuse is the CONTRACT: the refill REVIVES the same (pr, head)
	// claim — the armed era stays sticky, the slot stays filled, and exactly
	// one live claim exists for the pointer (r4 P8: no disjunction — a
	// supersede-recreate regression must fail here).
	if old.Name != re.Name {
		t.Fatalf("era reuse must revive the same attempt, got %s", re.Name)
	}
	if re.Status.Review.Released {
		t.Fatalf("revived era must be live, got %+v", re.Status.Review)
	}
}

// #279/r27: a freshly armed claim whose CI is GREEN completes its dispatch
// on the next sweep — same attempt, no re-arm (the createMu + live-Job
// dedupe make a racing arming sweep safe). The claim stays live either way.
func TestMultiArmFreshArmedClaimHoldsDuringGrace(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 99)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	fresh := time.Now().Add(-time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", fresh, nil)
	deps, ctx := gateEnv(t, wf, &fakeStatus{}, claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("green queued claim must complete its dispatch, got %d", len(out))
	}
	if out[0].Attempt != claim.Name {
		t.Fatalf("dispatch must reuse the existing attempt %s, got %s", claim.Name, out[0].Attempt)
	}
	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if got.Status.Review == nil || got.Status.Review.Released {
		t.Fatalf("dispatched claim must stay live, got %+v", got.Status.Review)
	}
}

// #285: a dispatched claim whose Job is terminally failed does not wait
// out the DispatchTimeout — the sweep sees no live Job and refills.
func TestMultiArmDeadJobClaimRefilled(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 99)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	stale := time.Now().Add(-10 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", stale, &stale)
	deps, ctx := gateEnv(t, wf, &fakeStatus{}, claim) // no Job seeded: the run died

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("dead-job claim must be refilled in the same sweep, got %d dispatches", len(out))
	}
	var old v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &old); err != nil {
		t.Fatalf("claim: %v", err)
	}
	// #343 era reuse is the CONTRACT (r4 P8): the refill revives the dead
	// claim's era (same pr + head) — same attempt, live, one claim for the
	// pointer. NOTE: a dispatch-TIMEOUT death is the dead-dispatch class —
	// reuse excludes it (fresh era), so this test's release reason matters;
	// the fixture uses the never-dispatched class by construction.
	if old.Name != out[0].Attempt {
		t.Fatalf("era reuse must revive the same attempt, got %s", out[0].Attempt)
	}
	if old.Status.Review.Released {
		t.Fatalf("revived era must be live, got %+v", old.Status.Review)
	}
}

// #285: a dispatched claim WITH a live Job (past the grace) is untouched —
// the run is in flight; the dispatch-timeout bound still governs it.
func TestMultiArmLiveJobClaimHolds(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 99)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	stale := time.Now().Add(-10 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", stale, &stale)
	liveJob := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: "attempt-claim-99-rx8sr", Namespace: wf.Namespace,
		Labels: map[string]string{
			"app.kubernetes.io/name": "harmostes",
			"harmostes.dev/workflow": wf.Name,
			"harmostes.dev/attempt":  claim.Name,
		},
	}}
	deps, ctx := gateEnv(t, wf, &fakeStatus{}, claim, liveJob)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("in-flight claim must not be re-dispatched, got %d", len(out))
	}
	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if got.Status.Review == nil || got.Status.Review.Released {
		t.Fatalf("live-job claim must stay dispatched, got %+v", got.Status.Review)
	}
}

// ── #328: a dispatched claim with no live job is a dead dispatch — the
// sweeper counts it, releases the slot, and finalizes the ledger (the
// SIGKILLed worker can never write its own outcome). ──
func TestSweepDeadDispatchCountsAndFinalizes(t *testing.T) {
	clearTriggerEnv(t)
	srv := noLabelServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-3 * time.Minute) // past jobDeathGrace: the Job is provably gone
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", now.Add(-3*time.Minute), &disp)
	claim.Status.Phase = v1alpha1.AttemptPhaseReconciling
	claim.Status.Message = ""
	claim.Status.Runs = []v1alpha1.RunRecord{
		{Name: "run-lost-1", StartedAt: metav1.NewTime(now.Add(-3 * time.Minute)), Phase: "running"},
	}
	deps, ctx := gateEnv(t, wf, st, claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("dead claim must not dispatch, got %d", len(out))
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	r := got.Status.Review
	if !r.Released || r.ReleaseReason != "dispatch-lost" {
		t.Fatalf("claim = released:%v reason:%q, want released dispatch-lost", r.Released, r.ReleaseReason)
	}
	if r.DeadDispatches != 1 {
		t.Fatalf("dead dispatches = %d, want 1", r.DeadDispatches)
	}
	if got.Status.Phase != v1alpha1.AttemptPhaseFailed {
		t.Fatalf("phase = %q, want failed (the gate is the death observer)", got.Status.Phase)
	}
	if !strings.Contains(got.Status.Message, "run ended without a verdict") {
		t.Fatalf("message = %q, want the honest no-verdict reason", got.Status.Message)
	}
	for _, run := range got.Status.Runs {
		if run.Name == "run-lost-1" && run.Phase != "failed" {
			t.Fatalf("stale running record not finalized: %+v", run)
		}
	}
}

// ── #328: at MaxDeadDispatchesPerHead the breaker refuses the automatic
// re-arm and the sweep surfaces it as the decision, not a failure. ──
func TestSweepBreakerBlocksReDispatch(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledGreenServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	// Build the dead-dispatch history through the REAL primitives — the
	// breaker lives on the deterministic attempt ArmClaim will resolve,
	// so a hand-built fixture under a guessed name would never be found.
	deps, ctx := gateEnv(t, wf, st)
	for i := 0; i < v1alpha1.MaxDeadDispatchesPerHead; i++ {
		at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
			"git.rezus.cloud/tibrez/rhesadox#100", "deadbeef123", "needs-review", false)
		if err != nil {
			t.Fatalf("arm %d: %v", i+1, err)
		}
		if err := attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x"); err != nil {
			t.Fatalf("dispatch %d: %v", i+1, err)
		}
		if _, _, err := attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost"); err != nil {
			t.Fatalf("dead release %d: %v", i+1, err)
		}
	}

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("breaker must block dispatch, got %d", len(out))
	}
	if st.last.ReviewReady == nil || st.last.ReviewReady.LastDecision != "standdown" {
		t.Fatalf("aggregates must surface the breaker, got %+v", st.last.ReviewReady)
	}
	if !strings.Contains(st.last.ReviewReady.LastReason, "dead-dispatch breaker") {
		t.Fatalf("reason = %q, want the breaker explanation", st.last.ReviewReady.LastReason)
	}
	// The evidence survived the refused arm — the sweep must not clobber it.
	obj := attempt.DeriveObjective(wf, attempt.TriggerContext{Revision: "deadbeef123"})
	at2, _, err := attempt.ResolveOrCreate(ctx, deps.Client, obj, attempt.ResolveOptions{
		Namespace: wf.Namespace, WorkflowRef: wf.Namespace + "/" + wf.Name, Scheme: deps.Scheme,
	})
	if err != nil {
		t.Fatalf("resolve claim: %v", err)
	}
	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: at2.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	if got.Status.Review.DeadDispatches != v1alpha1.MaxDeadDispatchesPerHead {
		t.Fatalf("dead dispatches after refused arm = %d, want %d (evidence preserved)", got.Status.Review.DeadDispatches, v1alpha1.MaxDeadDispatchesPerHead)
	}
}

// labeledGreenServer: the labeled scan finds PR 100, and everything about
// it is green — the drain proceeds to the arm, where the breaker lives.
func labeledGreenServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/pulls"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 100, "updated_at": "2026-08-30T00:00:00Z", "labels": []map[string]string{{"name": "needs-review"}}},
			})
		case strings.Contains(req.URL.Path, "/pulls/100"):
			_ = json.NewEncoder(w).Encode(greenPullBody())
		case strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.Contains(req.URL.Path, "/branch_protections/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status_check_contexts": []string{"ci / build-test (push)"}})
		case strings.HasSuffix(req.URL.Path, "/statuses"):
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"context": "ci / build-test (push)", "status": "success"},
			})
		default:
			http.NotFound(w, req)
		}
	}))
}

// ── #328 escape hatch: an explicit label wake on a breaker-open head is
// the human override — it resets the counter and dispatches. ──
func TestSweepBreakerHumanOverrideDispatches(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	// wake rides the EVENT (GateDeps.Wake*), not annotations (#349):
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "labeled", "deadbeef123")
	for i := 0; i < v1alpha1.MaxDeadDispatchesPerHead; i++ {
		at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
			"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
		if err != nil {
			t.Fatalf("arm %d: %v", i+1, err)
		}
		_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
		_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")
	}

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("human override must dispatch, got %d", len(out))
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("override must leave a live claim, got %d (%v)", len(claims), err)
	}
	if claims[0].Status.Review.DeadDispatches != 0 {
		t.Fatalf("override must reset the counter, got %d", claims[0].Status.Review.DeadDispatches)
	}
}

// ── #423: Forgejo's PR-label webhook emits only "label_updated" — for add
// AND remove. The breaker's human override ("re-apply the label") must
// resolve the direction against the PR's current labels, or the override is
// unreachable on git.rezus.cloud (found live on rhesadox#2065). ──

func TestSweepBreakerOverrideViaForgejoLabelUpdated(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t) // PR carries needs-review → the touch was an ADD
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "label_updated", "deadbeef123")
	for i := 0; i < v1alpha1.MaxDeadDispatchesPerHead; i++ {
		at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
			"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
		if err != nil {
			t.Fatalf("arm %d: %v", i+1, err)
		}
		_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
		_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")
	}

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("label_updated with the label present must override the breaker, got %d dispatch(es)", len(out))
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("override must leave a live claim, got %d (%v)", len(claims), err)
	}
	if claims[0].Status.Review.DeadDispatches != 0 {
		t.Fatalf("override must reset the counter, got %d", claims[0].Status.Review.DeadDispatches)
	}
}

// The claimed-branch path: a LIVE claim at the same head + dead dispatches.
// humanOverride (not the Proceed-branch shortcut) is the decider here —
// mutant-probe: reverting it to pre-#423 behavior (label_updated never
// overrides) must turn this red.
func TestSweepBreakerOverrideViaForgejoLabelUpdatedThroughLiveClaim(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "label_updated", "deadbeef123")
	// Two deaths, then a re-arm: a LIVE claim holding a partial count.
	for i := 0; i < 2; i++ {
		at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
			"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
		if err != nil {
			t.Fatalf("arm %d: %v", i+1, err)
		}
		_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
		_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")
	}
	if _, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
		"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false); err != nil {
		t.Fatalf("re-arm: %v", err)
	}

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("label_updated (label present) through a live partial-count claim must dispatch, got %d", len(out))
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("exactly one live claim after override, got %d (%v)", len(claims), err)
	}
	if claims[0].Status.Review.DeadDispatches != 0 {
		t.Fatalf("override must reset the counter, got %d", claims[0].Status.Review.DeadDispatches)
	}
}

// The reviewer-required arm (r1 blocker): label_updated REMOVAL with NO live
// claim on a breaker-open head — the real rhesadox#2065 end-state (every era
// released). Evaluate returns WAITING for label-absent-no-verdict (the #1635
// stay-armed ambiguity), so the Waiting arm's ArmClaim is the decider: with
// human=false the breaker refuses and the counter survives; OR-ing
// granularLabel into that arm (the r1 shortcut) resets 3 → 0 and revives the
// era. Mutant: human := cand.labeled || cand.granularLabel at Waiting → red.
func TestSweepForgejoLabelUpdatedRemovalNoLiveClaimKeepsBreaker(t *testing.T) {
	clearTriggerEnv(t)
	srv := prServerWithLabels(t, "full-pipeline") // the label is gone; no live claim; breaker open
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "label_updated", "deadbeef123")
	for i := 0; i < v1alpha1.MaxDeadDispatchesPerHead; i++ {
		at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
			"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
		if err != nil {
			t.Fatalf("arm %d: %v", i+1, err)
		}
		_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
		_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")
	}

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("a label REMOVAL on a breaker-open head must not dispatch, got %d", len(out))
	}
	// The breaker must still be open: an automatic re-arm is still refused
	// (the counter survived the label_updated wake untouched).
	if _, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
		"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false); err == nil {
		t.Fatal("dead-dispatch breaker must still be open after a label_updated removal — the counter was erased")
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 0 {
		t.Fatalf("no live claim may be revived by a removal, got %d (%v)", len(claims), err)
	}
}

func TestSweepForgejoLabelUpdatedRemovalIsNotOverride(t *testing.T) {
	clearTriggerEnv(t)
	// The PR's labels no longer carry needs-review: the label_updated was a
	// REMOVAL — the human asked to stop, so a live claim must survive.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(req.URL.Path, "/pulls/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "deadbeef123"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{{"name": "full-pipeline"}},
			})
		case strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.HasSuffix(req.URL.Path, "/statuses"):
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"context": "ci / build-test (push)", "status": "success"},
			})
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "label_updated", "deadbeef123")
	// One dead dispatch, then a live dispatched claim at the same head.
	at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
		"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
	if err != nil {
		t.Fatalf("arm 1: %v", err)
	}
	_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
	_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")
	at, err = attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
		"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
	if err != nil {
		t.Fatalf("re-arm: %v", err)
	}
	_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("label_updated REMOVAL must not supersede a live claim or dispatch, got %d", len(out))
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("the live claim must survive a label removal, got %d (%v)", len(claims), err)
	}
	if claims[0].Status.Review.DeadDispatches != 1 {
		t.Fatalf("a removal must not reset the dead-dispatch counter, got %d", claims[0].Status.Review.DeadDispatches)
	}
}

// prServerWithLabels is greenPRServer with an arbitrary label list — the
// removal/identity tests differ ONLY in labels (r2 P9: shape-identical
// hand-rolled servers drift into tests that pass on shape).
func prServerWithLabels(t *testing.T, labels ...string) *httptest.Server {
	t.Helper()
	ls := make([]map[string]string, 0, len(labels))
	for _, l := range labels {
		ls = append(ls, map[string]string{"name": l})
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/reviews") && strings.Contains(req.URL.Path, "/pulls/"):
			// #749 Phase 3: the converge's thread listing (ListReviewThreads
			// reviews route). Serves an empty thread set — the budget models
			// Evaluate's PR-fetch reads, not the converge's.
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.Contains(req.URL.Path, "/pulls/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "deadbeef123"},
				"base":   map[string]string{"ref": "main"},
				"labels": ls,
			})
		case strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.HasSuffix(req.URL.Path, "/statuses"):
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"context": "ci / build-test (push)", "status": "success"},
			})
		default:
			http.NotFound(w, req)
		}
	}))
}

// Kills mutant B (r2 P9): humanOverride FAILING OPEN on a PR-fetch error.
// A granular same-head wake + breaker + live claim + a host whose PR fetch
// 500s: the direction is UNKNOWN — the live claim must survive and nothing
// dispatch. Fail-open here destroys a live review on a transient blip
// (r2 P1's hot path).
// prServerWithPRFetchError 500s the PR fetch — the fail-closed/unknown
// direction case (r2 P4: dedicated helper only where the shape differs).
func prServerWithPRFetchError(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(req.URL.Path, "/pulls/") {
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
			return
		}
		http.NotFound(w, req)
	}))
}

func TestSweepForgejoOverrideFailsClosedOnFetchError(t *testing.T) {
	clearTriggerEnv(t)
	srv := prServerWithPRFetchError(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "label_updated", "deadbeef123")
	at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
		"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
	if err != nil {
		t.Fatalf("arm 1: %v", err)
	}
	_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
	_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")
	at, err = attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
		"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
	if err != nil {
		t.Fatalf("re-arm: %v", err)
	}
	_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("unknown direction must not dispatch, got %d", len(out))
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("the live claim must survive an unknown direction, got %d (%v)", len(claims), err)
	}
	if claims[0].Status.Review.DeadDispatches != 1 {
		t.Fatalf("unknown direction must not reset the counter, got %d", claims[0].Status.Review.DeadDispatches)
	}
	// The discriminating observable (r2 P9 mutant B): the claim must be the
	// ORIGINAL DISPATCHED one, not a revived armed-waiting era. Fail-open
	// supersedes the dispatched claim, the fetch-failed Waiting arm re-arms
	// a fresh era (DispatchedAt nil), and — at counter < max — every other
	// assertion above still passes. DispatchedAt is what proves no
	// destructive supersede happened.
	if claims[0].Status.Review.DispatchedAt == nil {
		t.Fatal("the dispatched claim was superseded by an armed-waiting revival — fail-open destroyed a live review")
	}
}

// Kills mutant C (r2 P9): "unlabeled" is request-shaped but NEVER
// override-eligible — #328's rule must not hinge on one == and a comment.
func TestSweepUnlabeledWakeNeverOverridesBreaker(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t) // label present — only the ACTION decides here
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "unlabeled", "deadbeef123")
	for i := 0; i < 2; i++ {
		at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
			"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
		if err != nil {
			t.Fatalf("arm %d: %v", i+1, err)
		}
		_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
		_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")
	}
	if _, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
		"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false); err != nil {
		t.Fatalf("re-arm: %v", err)
	}

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("unlabeled must never trip the breaker override, got %d dispatch(es)", len(out))
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("the live claim must survive an unlabeled wake, got %d (%v)", len(claims), err)
	}
	if claims[0].Status.Review.DeadDispatches != 2 {
		t.Fatalf("unlabeled must not reset the counter, got %d", claims[0].Status.Review.DeadDispatches)
	}
}

// Documents the P5(d) identity boundary: Forgejo's label_updated fires for a
// touch of ANY label — an unrelated-label touch while needs-review sits on
// the PR resolves to present and (on a green head with a live claim)
// overrides. That over-breadth is pre-existing on GitHub too ("labeled"
// fires for unrelated labels); this test pins the CURRENT semantics so the
// payload-label threading (#408) changes it deliberately, not silently.
func TestSweepForgejoOverrideOnUnrelatedLabelTouch(t *testing.T) {
	clearTriggerEnv(t)
	srv := prServerWithLabels(t, "needs-review", "bug")
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "label_updated", "deadbeef123")
	at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
		"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
	if err != nil {
		t.Fatalf("arm 1: %v", err)
	}
	_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
	_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("present-resolved granular wake overrides (pinned current semantics), got %d", len(out))
	}
}

// THE precedence test (r3 P9 blocker): the carried resolution and the
// evaluator's presence fact DISAGREE. The pre-read (humanOverride's fetch)
// sees the label present; Evaluate's own fetch then fails — the r2-P1
// window. humanApplied must honor the CARRIED verdict (human=true → the
// breaker resets, counter 2→0, armed waiting): the human demonstrably
// re-applied, and the alternative (evaluator-only) is exactly the
// destroyed-live-review bug the carried fact exists to prevent. Mutant:
// replacing humanApplied(res.LabelPresent) with res.LabelPresent at either
// arm → the breaker refuses (human=false) → counter stays 2 → RED here.
func TestSweepForgejoOverrideCarriedResolutionBeatsFetchFailure(t *testing.T) {
	clearTriggerEnv(t)
	// Stateful host: the first TWO PR fetches succeed WITH the label (fetch
	// #1 is section A's in-flight-claim evaluation, #2 is the pre-read in
	// humanOverride); every later fetch (section C's Evaluate) 500s — the
	// two override facts DISAGREE: carried present, evaluator unknown.
	var prFetches int32
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(req.URL.Path, "/pulls/"):
			mu.Lock()
			n := atomic.AddInt32(&prFetches, 1)
			mu.Unlock()
			if n <= 2 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": "open", "head": map[string]string{"sha": "deadbeef123"},
					"base":   map[string]string{"ref": "main"},
					"labels": []map[string]string{{"name": "needs-review"}},
				})
				return
			}
			http.Error(w, `{"message":"transient"}`, http.StatusInternalServerError)
		case strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.HasSuffix(req.URL.Path, "/statuses"):
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"context": "ci / build-test (push)", "status": "success"},
			})
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "label_updated", "deadbeef123")
	// Two deaths, then a LIVE dispatched claim at partial count — the same
	// shape as the claimed-branch tests: supersede happens, then the arm.
	for i := 0; i < 2; i++ {
		at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
			"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
		if err != nil {
			t.Fatalf("arm %d: %v", i+1, err)
		}
		_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
		_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")
	}
	if _, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
		"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false); err != nil {
		t.Fatalf("re-arm: %v", err)
	}

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("an override on a fetch-failed evaluation arms WAITING, it must not dispatch, got %d", len(out))
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("exactly one live claim after the carried-resolution override, got %d (%v)", len(claims), err)
	}
	if claims[0].Status.Review.DeadDispatches != 0 {
		t.Fatalf("the carried resolution must win over the failed evaluator read: counter must reset to 0, got %d", claims[0].Status.Review.DeadDispatches)
	}
	if claims[0].Status.Review.DispatchedAt != nil {
		t.Fatal("the revived claim is armed-waiting (CI unknown), not dispatched")
	}
}

// ── #328 blocking finding: the two release passes (timer + job-death) both
// observe a claim dispatched 46m ago with a dead Job — the death must be
// counted ONCE (idempotent ReleaseClaimDead), or MaxDeadDispatchesPerHead
// is secretly 2 cycles. ──
func TestSweepDeadDispatchCountedOnceAcrossPasses(t *testing.T) {
	clearTriggerEnv(t)
	srv := noVerdictServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-46 * time.Minute) // past DispatchTimeout (45m) AND jobDeathGrace (2m)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", now.Add(-46*time.Minute), &disp)
	claim.Status.Phase = v1alpha1.AttemptPhaseReconciling
	claim.Status.Runs = []v1alpha1.RunRecord{
		{Name: "run-lost-x", StartedAt: metav1.NewTime(disp), Phase: "running"},
	}
	deps, ctx := gateEnv(t, wf, st, claim)

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	if got.Status.Review.DeadDispatches != 1 {
		t.Fatalf("one death counted %d times — double-count halves the breaker's budget", got.Status.Review.DeadDispatches)
	}
	if got.Status.Review.ReleaseReason != "dispatch-timeout" {
		t.Fatalf("first observer wins the classification, got %q", got.Status.Review.ReleaseReason)
	}
	if got.Status.Phase != v1alpha1.AttemptPhaseFailed {
		t.Fatalf("phase = %q, want failed", got.Status.Phase)
	}
}

// ── #328: the override fires even when a claim is LIVE at the same head
// (armed with prior deaths): the labeled wake supersedes (uncounted),
// re-arms, and resets the counter. ──
func TestSweepBreakerOverrideThroughLiveClaim(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	// wake rides the EVENT (GateDeps.Wake*), not annotations (#349):
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "labeled", "deadbeef123")
	// Two deaths, then a re-arm: a LIVE claim holding a partial count.
	for i := 0; i < 2; i++ {
		at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
			"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
		if err != nil {
			t.Fatalf("arm %d: %v", i+1, err)
		}
		_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
		_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")
	}
	if _, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
		"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false); err != nil {
		t.Fatalf("re-arm: %v", err)
	}

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("labeled wake through a live partial-count claim must dispatch, got %d", len(out))
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("exactly one live claim after override, got %d (%v)", len(claims), err)
	}
	if claims[0].Status.Review.DeadDispatches != 0 {
		t.Fatalf("override must reset the counter, got %d", claims[0].Status.Review.DeadDispatches)
	}
}

// neverVerdictServer: the single-PR fetch answers, the verdict check finds
// no comments — the in-flight claim stays, waiting.
func noVerdictServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/reviews") && strings.Contains(req.URL.Path, "/pulls/"):
			// #749 Phase 3: the converge's thread listing (ListReviewThreads
			// reviews route). Serves an empty thread set — the budget models
			// Evaluate's PR-fetch reads, not the converge's.
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.Contains(req.URL.Path, "/pulls/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "deadbeef123"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{{"name": "needs-review"}},
			})
		case strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, req)
		}
	}))
}

// #331: the dispatch-timeout bound presumes death, but if the attempt's Job
// is observably still alive, the fact wins — no count, no release, the claim
// stays live for the job-death pass to classify from fact. The negative
// control (a live Job belonging to a DIFFERENT attempt) pins the label
// matcher: an implementation that treats any live Job as proof of life must
// fail.
func TestSweepDispatchTimeoutWithAliveJobNotCounted(t *testing.T) {
	clearTriggerEnv(t)
	srv := noVerdictServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-46 * time.Minute) // past DispatchTimeout (45m)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#101", "deadbeef123", now.Add(-46*time.Minute), &disp)
	claim.Status.Phase = v1alpha1.AttemptPhaseReconciling
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "attempt-job-alive", Namespace: wf.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name": "harmostes",
				"harmostes.dev/workflow": wf.Name,
				v1alpha1.AttemptLabel:    claim.Name,
			},
		},
	}
	deps, ctx := gateEnv(t, wf, st, claim, job)

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	if got.Status.Review.Released {
		t.Fatal("an observably alive run must not be released by the timer pass")
	}
	if got.Status.Review.DeadDispatches != 0 {
		t.Fatalf("dead dispatches = %d, want 0 — a live run counted dead burns breaker budget", got.Status.Review.DeadDispatches)
	}
	if got.Status.Phase == v1alpha1.AttemptPhaseFailed {
		t.Fatal("ledger finalized a failed phase while the run is still alive")
	}
	// Positive control on the mechanism: the hold is durable evidence, not a
	// silent pass — the sweep's aggregates record the standdown evaluation
	// with the hold.
	if st.last.ReviewReady == nil || st.last.ReviewReady.LastDecision != "standdown" || !strings.Contains(st.last.ReviewReady.LastReason, "held") {
		t.Fatalf("aggregates must record the held standdown, got %+v", st.last.ReviewReady)
	}
}

// Negative control: a live Job belonging to a DIFFERENT attempt is not
// proof of life for this claim — the label matcher is what saves the run,
// so with only a foreign live Job present, the dispatch-timeout death is
// counted.
func TestSweepDispatchTimeoutForeignLiveJobStillCounts(t *testing.T) {
	clearTriggerEnv(t)
	srv := noVerdictServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-46 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#102", "deadbeef123", now.Add(-46*time.Minute), &disp)
	claim.Status.Phase = v1alpha1.AttemptPhaseReconciling
	foreign := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "attempt-job-foreign", Namespace: wf.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name": "harmostes",
				"harmostes.dev/workflow": wf.Name,
				v1alpha1.AttemptLabel:    "attempt-some-other-claim",
			},
		},
	}
	deps, ctx := gateEnv(t, wf, st, claim, foreign)

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	if !got.Status.Review.Released || got.Status.Review.DeadDispatches != 1 {
		t.Fatalf("a foreign live Job is not proof of life: released=%v dead=%d, want released=true dead=1", got.Status.Review.Released, got.Status.Review.DeadDispatches)
	}
}

// Fail-closed: a ListActiveJobs failure latches for the whole sweep, so the
// timer pass cannot consult the fact — release is destructive, unknown is
// treated as dead (the pre-#328-class behavior must not silently skip).
func TestSweepDispatchTimeoutJobListFailureCountsDead(t *testing.T) {
	clearTriggerEnv(t)
	srv := noVerdictServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-46 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#103", "deadbeef123", now.Add(-46*time.Minute), &disp)
	claim.Status.Phase = v1alpha1.AttemptPhaseReconciling

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatalf("batchv1: %v", err)
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.Attempt{}).
		WithRuntimeObjects(claim).
		WithInterceptorFuncs(interceptor.Funcs{List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*batchv1.JobList); ok {
				return fmt.Errorf("api blip")
			}
			return cl.List(ctx, list, opts...)
		}}).
		Build()
	deps := GateDeps{Status: st, Client: cl, Scheme: scheme, FleetMaxConcurrent: 3, Log: t.Logf}
	ctx := context.Background()

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	if !got.Status.Review.Released || got.Status.Review.DeadDispatches != 1 || got.Status.Review.ReleaseReason != "dispatch-timeout" {
		t.Fatalf("unknown liveness must fail closed: released=%v dead=%d reason=%q", got.Status.Review.Released, got.Status.Review.DeadDispatches, got.Status.Review.ReleaseReason)
	}
}

// ── r6 P1: the aged never-dispatched release is DISPATCH-LOST, not horizon
// r27 #379: an aged queued claim converges through Evaluate's horizon
// bound — the claim is released as HORIZON (the ambiguity dismissal), NOT
// dispatch-lost: waiting for CI past the horizon is not a dispatch failure
// and must not burn the churn budget. The churn counter converges at the
// re-dispatch boundary instead
// (TestSweepRefusalAttribution_ChurnRefusalReportsBudget).
func TestMultiArmAgedQueuedClaimConvergesHorizon(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 103)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow() // horizon 6h
	aged := time.Now().Add(-7 * time.Hour)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#103", "deadbeef123", aged, nil)
	deps, ctx := gateEnv(t, wf, &fakeStatus{}, claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("a horizon-expired queued claim must not dispatch, got %d", len(out))
	}
	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	if !got.Status.Review.Released || got.Status.Review.ReleaseReason != v1alpha1.ReleaseReasonHorizon {
		t.Fatalf("aged queued claim must release as horizon, got released=%v reason=%q",
			got.Status.Review.Released, got.Status.Review.ReleaseReason)
	}
	if got.Status.Review.DispatchLostReleases != 0 {
		t.Fatalf("a CI-wait expiry is not a dispatch failure — churn counter must stay 0, got %d",
			got.Status.Review.DispatchLostReleases)
	}
}

// TestPollSweepReDispatchesArmedClaimWhenCIGoesGreen pins the #568 live
// failure (#570): a claim armed while CI was RED (synchronize wake beat the
// green), the label re-added, and the CI re-run completed — with NO wake
// reaching the gate (the #571 webhook gap: GitHub check_suite completions
// never arrive). The next POLL sweep must re-evaluate the armed-queued
// claim (r27), see green, and complete the dispatch against the EXISTING
// attempt — not release it (the v1.2.0-244 immortality: the in-flight skip
// fired before any re-evaluation), not re-arm a second claim, and not burn
// the churn budget.
func TestPollSweepReDispatchesArmedClaimWhenCIGoesGreen(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 103)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	// Armed 1 minute ago at the served head, NEVER dispatched (the #568
	// round-2 arm: armedSince set, dispatchedAt empty, released empty).
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#103", "deadbeef123",
		time.Now().Add(-time.Minute), nil)
	// gateEnv (no Wake.Repo): a POLL sweep — the schedule tick that ran
	// while the check_suite webhook was silently missing (#571).
	deps, ctx := gateEnv(t, wf, &fakeStatus{}, claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("green poll sweep must complete the armed claim's dispatch, got %d dispatches", len(out))
	}
	if out[0].Attempt != claim.Name {
		t.Fatalf("dispatch must complete the EXISTING attempt %s, got %s", claim.Name, out[0].Attempt)
	}
	if out[0].Envelope.HeadSHA != "deadbeef123" {
		t.Fatalf("dispatch must review the claim's head, got %s", out[0].Envelope.HeadSHA)
	}
	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	if got.Status.Review.Released {
		t.Fatalf("a green queued claim must dispatch, not release (reason=%q)", got.Status.Review.ReleaseReason)
	}
	if got.Status.Review.DispatchLostReleases != 0 {
		t.Fatalf("a successful re-dispatch must not burn the churn budget, got %d", got.Status.Review.DispatchLostReleases)
	}
}

// ── r8: refusal ATTRIBUTION + budget reset, both driven through the gate. ──

// TestSweepRefusalAttribution_ChurnRefusalReportsBudget drives the
// never-dispatched convergence THROUGH RunReviewGateSweep (the r6-era test
// called ArmClaim directly, which is why the guard's attribution was never
// observed at the boundary): an exhausted counter must surface as the
// CHURN BUDGET's standdown ("re-apply the label..."), never as the
// dead-dispatch breaker nor as the horizon dismissal — the three refusal
// classes are distinct failures to an operator, in the timeline and in
// harmostes_review_gate_total (r7 P4.2/P7, r12 must-fix 2).
func TestSweepRefusalAttribution_ChurnRefusalReportsBudget(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 104)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	// The fixture head MUST equal the served PR head (greenPullBody's
	// deadbeef123) — the sweep evaluates the candidate at the PR's head,
	// and the pointer-local guard only fires on the matching attempt.
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#104", "deadbeef123", time.Now().Add(-time.Hour), nil)
	claim.Status.Review.DispatchLostReleases = v1alpha1.MaxDispatchLostReleases
	st := &fakeStatus{}
	deps, ctx := gateEnv(t, wf, st, claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("exhausted counter must refuse the dispatch, got %d", len(out))
	}
	if st.last.ReviewReady == nil || st.last.ReviewReady.LastDecision != "standdown" {
		t.Fatalf("aggregates must surface the standdown, got %+v", st.last.ReviewReady)
	}
	reason := st.last.ReviewReady.LastReason
	if !strings.Contains(reason, "re-apply the label to request a fresh review") {
		t.Fatalf("churn refusal must carry the override text, got %q", reason)
	}
	if strings.Contains(reason, "dead-dispatch breaker") {
		t.Fatalf("never-dispatched churn must NOT be reported as the dead-dispatch breaker, got %q", reason)
	}
	if strings.Contains(reason, "recently dismissed by horizon") {
		t.Fatalf("never-dispatched churn must NOT be reported as the horizon dismissal, got %q", reason)
	}
	if !strings.Contains(reason, "consecutive never-dispatched releases") {
		t.Fatalf("churn refusal must carry the BUDGET cause, got %q", reason)
	}
}

// TestRunGate_DispatchClearsChurnBudget pins the field's contract at the
// boundary the cycle actually runs (r7 P4.3/P8: the reset lived only in
// MarkClaimDispatched and no test observed it — deleting the line left the
// suite green). Dispatch success clears the never-dispatched budget, so a
// single later release starts from 1 and the head is NOT refused.
func TestRunGate_DispatchClearsChurnBudget(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 105)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	// The churn cycle's actual shape: the era was RELEASED dispatch-lost
	// (counter at Max-1), and this sweep's drain REVIVES it — the revival
	// arms, the dispatcher marks dispatched, and THAT must clear the
	// budget. Head matches the served PR (greenPullBody's deadbeef123).
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#105", "deadbeef123", time.Now().Add(-time.Hour), nil)
	claim.Status.Review.Released = true
	claim.Status.Review.ReleaseReason = v1alpha1.ReleaseReasonDispatchLost
	claim.Status.Review.DispatchLostReleases = v1alpha1.MaxDispatchLostReleases - 1
	claim.Labels[v1alpha1.ReviewClaimLabel] = v1alpha1.ReviewClaimReleased
	st := &fakeStatus{}
	deps, ctx := gateEnv(t, wf, st, claim)

	const pr = "git.rezus.cloud/tibrez/rhesadox#105"
	const sha = "deadbeef123"

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil || len(out) != 1 {
		t.Fatalf("counter under max must dispatch, got %d dispatches err=%v", len(out), err)
	}
	// The dispatcher's contract: a created job marks the claim dispatched.
	if err := attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, out[0].Attempt, "job-x"); err != nil {
		t.Fatalf("mark dispatched: %v", err)
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Review.DispatchLostReleases != 0 {
		t.Fatalf("dispatch success must clear the budget (was %d), got %d", v1alpha1.MaxDispatchLostReleases-1, got.Status.Review.DispatchLostReleases)
	}
	if got.Status.Review.Released {
		t.Fatal("the revival must have committed Released=false")
	}
	if _, marked := got.Labels[v1alpha1.ReviewClaimLabel]; marked {
		t.Fatal("the revival must have removed the released marker (absence = live)")
	}

	// One later never-dispatched release starts from 1 (not 3) — the head
	// is still revivable. This is the assertion the reset-line deletion
	// flips (mutation probe).
	if err := attempt.ReleaseClaim(ctx, deps.Client, wf.Namespace, claim.Name, v1alpha1.ReleaseReasonDispatchLost); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Review.DispatchLostReleases != 1 {
		t.Fatalf("one release after a successful dispatch must count 1, got %d", got.Status.Review.DispatchLostReleases)
	}
	if _, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf, pr, sha, "needs-review", false); err != nil {
		t.Fatalf("one churned release after a dispatch must NOT refuse the auto re-arm: %v", err)
	}
}

// withManualMeter / collectMetrics mirror internal/controller/telemetry_test.go
// (package-private there — the 18 lines are cheaper than an exported testutil
// for two packages; revisit if a third package needs the pattern).
func withManualMeter(t *testing.T) (*sdkmetric.ManualReader, func() metricdata.ResourceMetrics) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(mp)
	t.Cleanup(func() {
		otel.SetMeterProvider(prev)
		_ = mp.Shutdown(context.Background())
	})
	return reader, func() metricdata.ResourceMetrics {
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &rm); err != nil {
			t.Fatalf("collect: %v", err)
		}
		return rm
	}
}

// TestSweepHeldReasonSurvivesLaterRefusal (r8 F2): pass A's hold — "a live
// Job is observably alive past its DispatchTimeout" (#331) — is a
// durability promise about a run IN FLIGHT. A second candidate whose arm
// the churn guard refuses later in the same sweep must not clobber it:
// the aggregates must still carry the held reason. This is the test the
// r8 HasPrefix form was written for and could never pass (the marker is a
// suffix; the flag now tracks it).
func TestSweepHeldReasonSurvivesLaterRefusal(t *testing.T) {
	clearTriggerEnv(t)
	// Combined server: the labeled scan lists ONLY PR 106 (the churned
	// candidate); PR 101 (the held claim) fetches as open, green, and
	// VERDICT-LESS — the hold's Evaluate must see no verdict to classify
	// dispatch-timeout. labeledListServer cannot serve that shape (its
	// /comments 404s), so this test carries its own handler.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/pulls"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 106, "updated_at": "2026-08-30T00:00:00Z",
					"labels": []map[string]string{{"name": "needs-review"}}},
			})
		case strings.HasSuffix(req.URL.Path, "/pulls/101"):
			// The held claim's own head — distinct from the refused claim's
			// (attempt names derive from repo+sha, so the two fixtures cannot
			// share one), and equal to it so the dispatched branch reaches the
			// timer hold instead of the moved-head supersede (#410).
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "beeff00d"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{{"name": "needs-review"}},
			})
		case strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.Contains(req.URL.Path, "/branch_protections/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status_check_contexts": []string{"ci / build-test (push)"}})
		case strings.HasSuffix(req.URL.Path, "/statuses"):
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"context": "ci / build-test (push)", "status": "success"},
			})
		case strings.Contains(req.URL.Path, "/pulls/"):
			_ = json.NewEncoder(w).Encode(greenPullBody())
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-46 * time.Minute) // past DispatchTimeout (45m)

	// Claim A: dispatched, past the timeout, Job observably ALIVE → held.
	// Name-derived order (attempt-w-5fb2eed538b4 < attempt-w-94243c5e2da0)
	// makes this claim process before the refused one — the durability
	// promise under test is "a hold recorded first survives a later
	// refusal". The shas are chosen so the derived objective-identity names
	// sort held-first UNDER THE CURRENT IDENTITY (each identity rehash —
	// #584's kind flip, #1005's subject seam — reshuffles every attempt
	// name); the assertion below fails loudly if that assumption drifts.
	held := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#101", "beeff00d", now.Add(-46*time.Minute), &disp)
	heldObj := attempt.DeriveObjective(wf, attempt.TriggerContext{Revision: "beeff00d", Source: "webhook"})
	refusedObj := attempt.DeriveObjective(wf, attempt.TriggerContext{Revision: "deadbeef123", Source: "webhook"})
	if got := attempt.AttemptName(wf.Name, attempt.Identity(heldObj)); got != held.Name {
		t.Fatalf("fixture drift: held name %s, derived %s", held.Name, got)
	}
	refused := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#106", "deadbeef123", now.Add(-time.Hour), nil) // Claim B: churned out — its automatic arm must be refused in the drain.
	if got := attempt.AttemptName(wf.Name, attempt.Identity(refusedObj)); got != refused.Name {
		t.Fatalf("fixture drift: refused name %s, derived %s", refused.Name, got)
	}
	if held.Name >= refused.Name {
		t.Fatalf("order assumption broken: held %s must sort before refused %s", held.Name, refused.Name)
	}
	held.Status.Phase = v1alpha1.AttemptPhaseReconciling
	liveJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "attempt-job-alive", Namespace: wf.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name": "harmostes",
				"harmostes.dev/workflow": wf.Name,
				v1alpha1.AttemptLabel:    held.Name,
			},
		},
	}

	refused.Status.Review.DispatchLostReleases = v1alpha1.MaxDispatchLostReleases

	_, collect := withManualMeter(t)
	deps, ctx := gateEnv(t, wf, st, held, liveJob, refused)

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if st.last.ReviewReady == nil {
		t.Fatal("no aggregates recorded")
	}
	if !strings.Contains(st.last.ReviewReady.LastReason, "held") {
		t.Fatalf("the held durability promise must survive a later candidate's refusal, got %q", st.last.ReviewReady.LastReason)
	}

	// PREFERENCE, not a mute (r10): the preserved headline must not
	// swallow the refusal — the turned-away candidate is still counted.
	rm := collect()
	found := false
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "harmostes_review_gate_total" {
				continue
			}
			found = true
			dp, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("unexpected datapoint type %T", m.Data)
			}
			total := int64(0)
			budget := int64(0)
			for _, point := range dp.DataPoints {
				total += point.Value
				for _, kv := range point.Attributes.ToSlice() {
					if kv.Key == attribute.Key("reason") && kv.Value.String() == "budget" {
						budget += point.Value
					}
				}
			}
			// Claim B's refusal is the BUDGET class (exhausted dispatch-lost
			// counter) — the r12 sentinel split means it must count under
			// reason="budget", NOT "dismissed" (that is the horizon's).
			if total == 0 || budget == 0 {
				t.Fatalf("the refusal must be counted (reason=budget), got total=%d budget=%d", total, budget)
			}
		}
	}
	if !found {
		t.Fatal("harmostes_review_gate_total was never incremented — the refusal went unrecorded")
	}
}

// TestSweepNeverDispatchedPassSparesLiveJob (r9 (b)): DispatchedAt == nil
// means "nobody ran MarkClaimDispatched", NOT "no Job" — the dispatcher can
// Create the Job and fail the mark, and the live-Job dedupe continues
// before the mark. Pass C (the never-dispatched release) is the only pass
// that never consulted jobAlive; before the fix it spent the churn budget
// on a RUNNING review (probe-verified upstream: counter 1→2 while the Job
// lived). The budget must only be spent on claims with no Job at all.
func TestSweepNeverDispatchedPassSparesLiveJob(t *testing.T) {
	clearTriggerEnv(t)
	srv := noVerdictServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()

	// Armed past reDispatchGrace, never marked dispatched, budget already
	// warm — and a LIVE Job carrying the attempt label.
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#107", "deadbeef123", now.Add(-10*time.Minute), nil)
	claim.Status.Review.DispatchLostReleases = 1
	liveJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "attempt-job-running-unmarked", Namespace: wf.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name": "harmostes",
				"harmostes.dev/workflow": wf.Name,
				v1alpha1.AttemptLabel:    claim.Name,
			},
		},
	}
	deps, ctx := gateEnv(t, wf, st, claim, liveJob)

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Review.Released {
		t.Fatal("a claim whose review Job is RUNNING must not be released as never-dispatched")
	}
	if gotCount := got.Status.Review.DispatchLostReleases; gotCount != 1 {
		t.Fatalf("the churn budget must not be spent on a live run: counter = %d, want 1", gotCount)
	}
}

// TestSweepNeverDispatchedPassFailsClosedOnJobListError (r11 must-fix 3):
// an empty Job snapshot on a list error means "we could not tell", not "no
// Job" — and on the Create-succeeded-mark-failed case the claim's Job is
// RUNNING. Releasing it there is the r9 (b) bug class on the error path;
// passes A/B fail closed on this exact signal and pass C must too.
func TestSweepNeverDispatchedPassFailsClosedOnJobListError(t *testing.T) {
	clearTriggerEnv(t)
	srv := noVerdictServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()

	// Armed far past reDispatchGrace, never marked dispatched: pass C's
	// exact release shape — if it consulted the (broken) Job snapshot, it
	// would see "no Job" and release. The head MATCHES the served PR
	// (r30): a moved-head queued claim is section A's superseded-release
	// class — a liveness-independent head-currency decision — and would
	// bypass the fail-closed contract this test pins.
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#108", "deadbeef123", now.Add(-10*time.Minute), nil)
	claim.Status.Review.DispatchLostReleases = 1

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatalf("batchv1: %v", err)
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.Attempt{}).
		WithRuntimeObjects(claim).
		WithInterceptorFuncs(interceptor.Funcs{List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*batchv1.JobList); ok {
				return fmt.Errorf("api blip")
			}
			return cl.List(ctx, list, opts...)
		}}).
		Build()
	deps := GateDeps{Status: st, Client: cl, Scheme: scheme, FleetMaxConcurrent: 3, Log: t.Logf}
	ctx := t.Context()

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	var got v1alpha1.Attempt
	if err := cl.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Review.Released {
		t.Fatal("liveness-unknown must fail closed: pass C must not release on a Job-list error")
	}
	if gotCount := got.Status.Review.DispatchLostReleases; gotCount != 1 {
		t.Fatalf("the churn budget must not be spent on liveness-unknown: counter = %d, want 1", gotCount)
	}
}

// TestGateSweepDeadlineInsideReDispatchGrace pins the ordering invariant the
// comments on both constants describe (r11 pillar 1): the sweep deadline plus
// an arm's worst case must stay comfortably inside reDispatchGrace, or an
// aborted sweep strands armed claims the NEXT sweep eats before their
// dispatch loop can speak — retuning either constant alone re-opens #343.
// Three lines here do what two packages of prose cannot: fail CI on a
// retune that violates it.
func TestGateSweepDeadlineInsideReDispatchGrace(t *testing.T) {
	if gateSweepDeadline >= reDispatchGrace {
		t.Fatalf("gateSweepDeadline (%v) must stay strictly below reDispatchGrace (%v): an aborted sweep must leave armed claims room for the next sweep's dispatch loop", gateSweepDeadline, reDispatchGrace)
	}
	if reDispatchGrace < 2*gateSweepDeadline {
		t.Fatalf("reDispatchGrace (%v) should be at least 2x gateSweepDeadline (%v): the sweep is not the only consumer of the grace window (arm + dispatch are)", reDispatchGrace, gateSweepDeadline)
	}
}

// TestSweepAbortSpeaksInTheAggregates (r11 pillar 7): an aborted sweep must
// not leave the sweep-start default "nothing to evaluate" as the reason a
// human reads first — the round the operator most needs the cause is the
// round it was being erased. The abort keeps its counter (sweep-abort) AND
// lands in LastReason.
func TestSweepAbortSpeaksInTheAggregates(t *testing.T) {
	clearTriggerEnv(t)
	srv := noVerdictServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()

	// Armed far past the grace window: pass C would release this claim if
	// the sweep got that far — it must not, and the status must say why.
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#109", "deadbeef789", now.Add(-10*time.Minute), nil)
	deps, ctx := gateEnv(t, wf, st, claim)

	deadlineCtx, cancel := context.WithTimeout(ctx, time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond) // let the deadline actually fire
	// The sweep handles its own abort: it returns nil (the abort is logged
	// and counted, not an error to the caller) — the assertions below pin
	// what must still be TRUE after it: aggregates written, cause recorded,
	// no releases.
	_, _ = RunReviewGateSweep(deadlineCtx, deps, wf)

	if st.last.ReviewReady == nil {
		t.Fatal("no aggregates recorded — durable records must survive the abort")
	}
	if !strings.Contains(st.last.ReviewReady.LastReason, "sweep aborted") {
		t.Fatalf("an aborted sweep must record its cause in the aggregates, got %q", st.last.ReviewReady.LastReason)
	}
	var got v1alpha1.Attempt
	if err := deps.Client.Get(context.Background(), client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Review.Released {
		t.Fatal("an aborted sweep must not release claims")
	}
}

// TestRunGate_StaleAnnotationsDoNotOverride (issue #349): the breaker's
// human override must engage on the EVENT (GateDeps.Wake* from the
// RunRequest), never on scraped state. The controller stamps
// harmostes.dev/trigger-* annotations before publishing and CLEARS them at
// schedule time; a stale pair left on the fetched CR (failed clear, manual
// kubectl edit, pre-upgrade object) used to wake the gate as a HUMAN
// request — an automatic override with no human in the loop. The event
// threading replaced the scrape; this pins that the scrape is gone: stale
// annotations plus NO event must leave the breaker closed.
func TestRunGate_StaleAnnotationsDoNotOverride(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 99)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	// The stale state: annotations still on the CR, event never delivered.
	wf.Annotations = map[string]string{
		"harmostes.dev/trigger-pr":       "git.rezus.cloud/tibrez/rhesadox#99",
		"harmostes.dev/trigger-action":   "labeled",
		"harmostes.dev/trigger-revision": "deadbeef123",
	}
	st := &fakeStatus{}
	deps, ctx := gateEnv(t, wf, st) // no wake: the pool got no event
	for i := 0; i < v1alpha1.MaxDeadDispatchesPerHead; i++ {
		at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
			"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
		if err != nil {
			t.Fatalf("arm %d: %v", i+1, err)
		}
		_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
		_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")
	}

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("stale annotations must NOT engage the human override, got %d dispatches", len(out))
	}
	reason := st.last.ReviewReady.LastReason
	if !strings.Contains(reason, "dead-dispatch breaker") {
		t.Fatalf("the refusal must still be the breaker's, got %q", reason)
	}
}

// TestGateWakeActionVocabulary (#357 Judge): the action mapping moved from
// parseWake into GateDeps.wake — pin the WHOLE vocabulary, not just
// "labeled". Request-shaped (label touched) wakes may supersede a live
// claim; of those, only the label APPLYING is the breaker's human override.
// Push-shaped actions arm nothing into a live claim (review_gate.go's
// !cand.request continue) and are not human arms.
func TestGateWakeActionVocabulary(t *testing.T) {
	wf := gateWorkflow()
	cases := []struct {
		action      string
		wantRequest bool
		wantLabeled bool
	}{
		{"labeled", true, true},
		// A labeled wake WITHOUT a revision cannot name the head the human
		// re-labeled ("" != HeadSHA reads as a moved head and supersedes a
		// dispatched claim on no evidence) — the override is refused
		// (r16 pillar 4). It is still the label being applied (labeled).
		{"labeled-without-revision", false, true},
		{"unlabeled", true, false},
		{"label_updated", true, false},
		{"synchronize", false, false},
		{"opened", false, false},
		{"reopened", false, false},
		{"closed", false, false},
		{"ready_for_review", false, false},
	}
	for _, tc := range cases {
		rev := "deadbeef123"
		action := tc.action
		if action == "labeled-without-revision" {
			action, rev = "labeled", ""
		}
		deps := GateDeps{Log: t.Logf, Wake: GateWake{
			PR: "git.rezus.cloud/tibrez/rhesadox#99", Action: action, Revision: rev,
		}}
		c := deps.wake(wf)
		if c == nil {
			t.Fatalf("%s: wake must materialize (candidate build is action-independent)", tc.action)
		}
		if c.request != tc.wantRequest || c.labeled != tc.wantLabeled {
			t.Fatalf("%s: want request=%v labeled=%v, got request=%v labeled=%v",
				tc.action, tc.wantRequest, tc.wantLabeled, c.request, c.labeled)
		}
	}
	// And the dead-dispatch-counter distinction this encodes (#328): the
	// counter resets only through the human arm (labeled), so an unlabeled
	// wake riding a live claim may supersede NOTHING and reset NOTHING —
	// covered behaviorally by the !cand.request continue and ArmClaim's
	// humanRequest gate; the table above is the seam's contract.
}

// TestRunGate_RevisionlessWakeCannotSupersedeDispatched (r17 must-fix — the
// behavioral pin the vocabulary table cannot be): a labeled wake carrying NO
// revision names no head; "" != HeadSHA reads as "the head moved", so the
// drain would release a live, DISPATCHED review and burn its slot on no
// evidence. The wake must arm nothing and leave the claim untouched.
// Mutation-verified: dropping the Revision leg of requestShaped turns this
// red (the claim is released and re-armed).
func TestRunGate_RevisionlessWakeCannotSupersedeDispatched(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-5 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", now.Add(-30*time.Minute), &disp)
	claim.Status.Phase = v1alpha1.AttemptPhaseReconciling
	// An observably ALIVE Job: pass C must HOLD the dispatched claim (the
	// thing under test is the drain's supersede, not a dispatch-lost release).
	liveJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "attempt-job-alive-revless", Namespace: wf.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name": "harmostes",
				"harmostes.dev/workflow": wf.Name,
				v1alpha1.AttemptLabel:    claim.Name,
			},
		},
	}
	deps, ctx := gateEnv(t, wf, st, claim, liveJob)
	// The wake IS delivered (labeled) but carries NO revision: the head the
	// human re-labeled is unnameable, so the override must not engage.
	deps.Wake = GateWake{PR: "git.rezus.cloud/tibrez/rhesadox#99", Action: "labeled", Revision: ""}

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("a revisionless labeled wake must not dispatch, got %d", len(out))
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("the dispatched claim must stay live, got %d (%v)", len(claims), err)
	}
	if claims[0].Name != claim.Name || claims[0].Status.Review.Released {
		t.Fatalf("the dispatched claim must be untouched: %v", claims[0].Status.Review)
	}
}

// TestMultiArmHostilePrefixWakeIgnored (r18 nit — the security row): a wake
// pointer with a hostile host PREFIX must be rejected by repoInScope's
// EXACT match. If a future refactor loosens the match (suffix/prefix
// contains), this row goes red before the gate arms against evil.com.
func TestMultiArmHostilePrefixWakeIgnored(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "evil.com/github.com/tibrezus/harmostes#99", "labeled", "deadbeef123")

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("hostile host prefix must not arm, got %d dispatches", len(out))
	}
}

// ── r30 F1: a POLL sweep (no wake) whose queued claim armed at an older
// head must release it SUPERSEDED and re-arm+dispatch at the new head in
// the same sweep — holding the stale-head claim strands the PR (the
// strand the moved-head branch's old comment promised a wake would fix). ──
func TestMultiArmMovedHeadPollReleasesSupersededAndReArms(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 99) // PR 99 green at deadbeef123
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	armed := time.Now().Add(-6 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "oldhead000", armed, nil)
	deps, ctx := gateEnv(t, wf, st, claim) // poll sweep: no wake

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("moved-head queued claim must release and re-dispatch at the new head, got %d dispatches", len(out))
	}
	if out[0].Attempt == claim.Name || out[0].Envelope.HeadSHA != "deadbeef123" {
		t.Fatalf("dispatch must be the NEW-head claim, got attempt=%s head=%s", out[0].Attempt, out[0].Envelope.HeadSHA)
	}
	var re v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: claim.Namespace, Name: claim.Name}, &re); err != nil {
		t.Fatalf("re-list stale claim: %v", err)
	}
	if !re.Status.Review.Released || re.Status.Review.ReleaseReason != "superseded" {
		t.Fatalf("stale-head claim must be released superseded, got released=%t reason=%q",
			re.Status.Review.Released, re.Status.Review.ReleaseReason)
	}
	if re.Status.Review.DispatchLostReleases != 0 {
		t.Fatalf("superseded release must not burn the churn budget, got %d strikes", re.Status.Review.DispatchLostReleases)
	}
}

// ── r30 F2: a request-shaped wake on a queued claim's pointer escapes
// section A — the SAME sweep's never-dispatched release pass must not eat
// the claim when C declines to decide (same head, no override). An aged
// claim is the sharp case: only the keepArmed shield saves it. The release
// write is observed directly: a same-head wake REVIVES a released claim
// (clearing Released and resetting the counter), so final state cannot
// testify — the interceptor's count can. ──
func TestMultiArmWakeEscapeShieldsQueuedClaimFromReleasePass(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	armed := time.Now().Add(-6 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", armed, nil)

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatalf("batchv1: %v", err)
	}
	lostWrites := 0
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.Attempt{}).
		WithRuntimeObjects(claim).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if at, ok := obj.(*v1alpha1.Attempt); ok && at.Status.Review != nil &&
					at.Status.Review.Released && at.Status.Review.ReleaseReason == v1alpha1.ReleaseReasonDispatchLost {
					lostWrites++
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		}).
		Build()
	deps := GateDeps{Status: st, Client: cl, Scheme: scheme, FleetMaxConcurrent: 3, Log: t.Logf}
	deps.Wake = GateWake{PR: "git.rezus.cloud/tibrez/rhesadox#99", Action: "labeled", Revision: "deadbeef123"}
	ctx := context.Background()

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	_ = out // C may skip (same head, no override) — the finding is the release pass
	var re v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: claim.Namespace, Name: claim.Name}, &re); err != nil {
		t.Fatalf("re-list claim: %v", err)
	}
	if re.Status.Review.Released {
		t.Fatalf("wake-escape must shield the queued claim, got released reason=%q", re.Status.Review.ReleaseReason)
	}
	if lostWrites != 0 {
		t.Fatalf("the release pass must never write a dispatch-lost release for the shielded claim, saw %d", lostWrites)
	}
}

// ── r30 F3: the churn-guard standdown must not be contradicted one pass
// later — the never-dispatched release pass must not re-release the refused
// claim and bump the counter PAST Max on every sweep. ──
func TestMultiArmChurnGuardStanddownNotDoubleReleased(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	armed := time.Now().Add(-6 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", armed, nil)
	claim.Status.Review.DispatchLostReleases = v1alpha1.MaxDispatchLostReleases
	deps, ctx := gateEnv(t, wf, st, claim) // poll sweep: no wake

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("churn-refused claim must not dispatch, got %d", len(out))
	}
	if st.last.ReviewReady == nil || !strings.Contains(st.last.ReviewReady.LastReason, "consecutive never-dispatched releases") {
		t.Fatalf("aggregates must record the churn refusal, got %+v", st.last.ReviewReady)
	}
	var re v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: claim.Namespace, Name: claim.Name}, &re); err != nil {
		t.Fatalf("re-list claim: %v", err)
	}
	if re.Status.Review.Released {
		t.Fatalf("the refused claim must stay unreleased (no double release), got reason=%q", re.Status.Review.ReleaseReason)
	}
	if re.Status.Review.DispatchLostReleases != v1alpha1.MaxDispatchLostReleases {
		t.Fatalf("the refusal must not increment the budget it refuses to spend, got %d", re.Status.Review.DispatchLostReleases)
	}
}

// ── blockingTL: a sidecar that accepts the connection and never answers —
// the #379 hazard. Bounded by tlWriteTimeout, non-fatal to the sweep. ──
type blockingTL struct{ block chan struct{} }

func (b *blockingTL) Emit(ctx context.Context, kind, node string, payload any) error {
	select {
	case <-b.block: // released only by the test
	case <-ctx.Done(): // a real dapr client honors ctx — the bound relies on it
	}
	return ctx.Err()
}

// ── r30 #379 acceptance: a hung TL write must not own the sweep — the
// dispatch still lands. ──
func TestSweepTLWriteBoundedNonFatal(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", now.Add(-2*time.Minute), nil)
	deps, ctx := gateEnv(t, wf, st, claim)
	tl := &blockingTL{block: make(chan struct{})}
	deps.TL = tl
	prev := tlWriteTimeout
	tlWriteTimeout = 30 * time.Millisecond
	t.Cleanup(func() { tlWriteTimeout = prev; close(tl.block) })

	start := time.Now()
	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("a hung timeline write must not eat the dispatch, got %d", len(out))
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Fatalf("the bounded write must cap the hang at tlWriteTimeout, sweep took %s", took)
	}
}

// ── r30 #379 acceptance: a sweep that dies mid-flight records the abort
// (status stamp), and the strand it left behind releases as sweep-aborted —
// NO churn strike — on the next healthy sweep. ──
func TestSweepAbortRecordedNoChurnStrike(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	armed := time.Now().Add(-30 * time.Minute) // far past reDispatchGrace
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", armed, nil)

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatalf("batchv1: %v", err)
	}
	var killCurrent context.CancelFunc
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.Attempt{}).
		WithRuntimeObjects(claim).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				err := c.List(ctx, list, opts...)
				if killCurrent != nil {
					killCurrent() // the sweep ctx dies right after the claims list
					killCurrent = nil
				}
				return err
			},
		}).
		Build()
	deps := GateDeps{Status: st, Client: cl, Scheme: scheme, FleetMaxConcurrent: 3, Log: t.Logf}

	// Sweep 1: the abort. The claim list succeeds; everything after runs on
	// a dead ctx — the pass must skip and the abort must be STAMPED.
	ctx1, cancel1 := context.WithCancel(context.Background())
	killCurrent = cancel1
	if _, err := RunReviewGateSweep(ctx1, deps, wf); err != nil {
		t.Fatalf("sweep1: %v", err)
	}
	cancel1()
	if st.last.ReviewReady == nil || st.last.ReviewReady.LastSweepAbortAt == nil {
		t.Fatalf("the abort must be stamped in status, got %+v", st.last.ReviewReady)
	}
	var re v1alpha1.Attempt
	if err := deps.Client.Get(context.Background(), client.ObjectKey{Namespace: claim.Namespace, Name: claim.Name}, &re); err != nil {
		t.Fatal(err)
	}
	if re.Status.Review.Released {
		t.Fatal("an aborted sweep must not release the claim itself (fail closed)")
	}

	// Sweep 2: healthy. The designed recovery is STRONGER than a release:
	// section A re-evaluates the strand and dispatches the EXISTING claim
	// (r27 backfill). The sweep-aborted release below the pass is the
	// floor for sweeps that CANNOT re-evaluate — either way, no churn
	// strike may land on an abort the operator already owns.
	deps2 := GateDeps{Status: st, Client: cl, Scheme: scheme, FleetMaxConcurrent: 3, Log: t.Logf}
	out2, err := RunReviewGateSweep(context.Background(), deps2, wf)
	if err != nil {
		t.Fatalf("sweep2: %v", err)
	}
	if err := deps.Client.Get(context.Background(), client.ObjectKey{Namespace: claim.Namespace, Name: claim.Name}, &re); err != nil {
		t.Fatal(err)
	}
	if len(out2) == 1 && out2[0].Attempt == claim.Name {
		// backfilled by dispatch — the good path
		if re.Status.Review.DispatchLostReleases != 0 {
			t.Fatalf("the backfill must not burn the churn budget, got %d", re.Status.Review.DispatchLostReleases)
		}
		return
	}
	// floor: released as sweep-aborted, still no strike
	if !re.Status.Review.Released || re.Status.Review.ReleaseReason != "sweep-aborted" {
		t.Fatalf("the strand must be backfilled by dispatch (got %+v) or released sweep-aborted (got released=%t reason=%q)",
			out2, re.Status.Review.Released, re.Status.Review.ReleaseReason)
	}
	if re.Status.Review.DispatchLostReleases != 0 {
		t.Fatalf("an aborted-sweep stranding must not burn the churn budget, got %d", re.Status.Review.DispatchLostReleases)
	}
}

// ── r30 #379 acceptance: wake backfill — a request-shaped wake shields the
// stranded claim, and the NEXT (poll) sweep dispatches the EXISTING claim. ──
func TestWakeBackfillDispatchesStrandedClaim(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	armed := time.Now().Add(-30 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", armed, nil)
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "labeled", "deadbeef123", claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake sweep: %v", err)
	}
	for _, g := range out {
		if g.Attempt == claim.Name {
			t.Fatalf("the wake sweep must not dispatch the shielded claim itself, got %+v", out)
		}
	}

	deps.Wake = GateWake{} // the label event is consumed — the next sweep polls
	out, err = RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("poll sweep: %v", err)
	}
	if len(out) != 1 || out[0].Attempt != claim.Name {
		t.Fatalf("the poll sweep must backfill-dispatch the stranded claim, got %+v (want attempt %s)", out, claim.Name)
	}
}

// ── r30 #376: the churn budget is a WINDOW, not a life sentence — strikes
// older than the horizon self-clear on the next automatic arm and the PR
// dispatches (the webhook-less forge's operator exit). ──
func TestChurnBudgetSelfClearsAfterHorizon(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow() // horizon 6h
	st := &fakeStatus{}
	armed := time.Now().Add(-30 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", armed, nil)
	claim.Status.Review.DispatchLostReleases = v1alpha1.MaxDispatchLostReleases
	stale := metav1.NewTime(time.Now().Add(-7 * time.Hour))
	claim.Status.Review.LastDispatchLostAt = &stale
	deps, ctx := gateEnv(t, wf, st, claim) // automatic sweep: no human request

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("stale-exhausted budget must self-clear and dispatch, got %d dispatches (aggregates %+v)", len(out), st.last.ReviewReady)
	}
}

// captureLog replaces t.Logf with a buffer so tests can assert on what the
// sweep told the operator (#386: dropped candidates must name themselves).
func captureLog() (func(string, ...any), *strings.Builder) {
	var b strings.Builder
	return func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }, &b
}

// ── #390 finding 4, gate mirror: the section-A churn standdown reads the
// SAME window predicate as ArmClaim — a stale-stamped budget must not
// stand down a young claim whose arm is still inside the verdict window
// (the two guards used to disagree on what expiry meant). The
// unstamped-nil case is Evaluate-shadowed at the gate (an old CLAIM's arm
// is itself expired) and is covered at the ArmClaim level in claim_test.
func TestGateMirror_StaleBudgetDoesNotStandDownYoungClaim(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	old := time.Now().Add(-8 * time.Hour) // claim older than the 6h horizon
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", time.Now().Add(-30*time.Minute), nil)
	claim.Status.Review.DispatchLostReleases = v1alpha1.MaxDispatchLostReleases
	stale := metav1.NewTime(old) // newest strike 8h old — outside the 6h window
	claim.Status.Review.LastDispatchLostAt = &stale
	deps, ctx := gateEnv(t, wf, st, claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("a stale-stamped budget must not stand the young claim down (dispatch), got %d", len(out))
	}
	var re v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: claim.Namespace, Name: claim.Name}, &re); err != nil {
		t.Fatal(err)
	}
	if re.Status.Review.Released {
		t.Fatalf("the stale-budget claim must dispatch, not stand down (reason=%q)", re.Status.Review.ReleaseReason)
	}
}

// ── #386: every dropped candidate names itself. Four drop sites. ──

func TestSaturatedSweepSkipsScanWithLog(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 99, 100)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	wf.Spec.ReviewReady.MaxConcurrent = 1
	st := &fakeStatus{}
	disp := time.Now().Add(-2 * time.Minute)
	// The claim's head MUST match the fixture's served head (deadbeef123):
	// the standing-verdict scan made the conversation readable, so a stale
	// head now correctly supersedes and frees the slot — masking that as a
	// 404-wait was the fixture's old crutch.
	live := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#42", "deadbeef123", time.Now().Add(-5*time.Minute), &disp)
	logf, buf := captureLog()
	deps, ctx := gateEnv(t, wf, st, live, liveJobFor(t, wf, live))
	deps.Log = logf

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("a saturated sweep must not dispatch, got %d", len(out))
	}
	if !strings.Contains(buf.String(), "labeled scan skipped") {
		t.Fatalf("saturation must speak in the log, got:\n%s", buf.String())
	}
}

func TestStrandedCandidatesLoggedOnSaturation(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 99, 100)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	wf.Spec.ReviewReady.MaxConcurrent = 1
	st := &fakeStatus{}
	logf, buf := captureLog()
	deps, ctx := gateEnv(t, wf, st)
	deps.Log = logf

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("capacity 1 must dispatch exactly the first candidate, got %d", len(out))
	}
	if !strings.Contains(buf.String(), "stranded this sweep") || !strings.Contains(buf.String(), "rhesadox#100") {
		t.Fatalf("the stranded candidate must name itself, got:\n%s", buf.String())
	}
}

func TestClaimedCandidateDropLogged(t *testing.T) {
	clearTriggerEnv(t)
	srv := labeledListServer(t, 99)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	disp := time.Now().Add(-2 * time.Minute)
	live := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", time.Now().Add(-5*time.Minute), &disp)
	logf, buf := captureLog()
	deps, ctx := gateEnv(t, wf, st, live, liveJobFor(t, wf, live)) // poll sweep: the scan candidate hits the live claim
	deps.Log = logf

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("a claimed PR must not re-dispatch from a scan candidate, got %d", len(out))
	}
	if !strings.Contains(buf.String(), "already claimed") || !strings.Contains(buf.String(), "rhesadox#99") {
		t.Fatalf("the claimed drop must name the PR, got:\n%s", buf.String())
	}
}

func TestSameHeadReRequestDropLogged(t *testing.T) {
	clearTriggerEnv(t)
	srv := greenPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	live := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", time.Now().Add(-5*time.Minute), nil)
	logf, buf := captureLog()
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "labeled", "deadbeef123", live)
	deps.Log = logf

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("a same-head re-request with no dead dispatches must not re-dispatch, got %d", len(out))
	}
	if !strings.Contains(buf.String(), "same-head re-request") {
		t.Fatalf("the same-head drop must speak, got:\n%s", buf.String())
	}
}

// liveJobFor builds the Job a dispatched claim needs in the fake store to
// count as alive — without it the dead-dispatch detector releases the claim
// and frees the slot under test.
func liveJobFor(t *testing.T, wf *v1alpha1.Workflow, claim *v1alpha1.Attempt) *batchv1.Job {
	t.Helper()
	return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: "job-" + claim.Name, Namespace: wf.Namespace,
		Labels: map[string]string{
			"app.kubernetes.io/name": "harmostes",
			"harmostes.dev/workflow": wf.Name,
			v1alpha1.AttemptLabel:    claim.Name,
		},
	}}
}

// ── #352 finding 2: a claim with NO arm clock must never be released as
// dispatch-lost by the never-dispatched pass (a nil ArmedSince would read
// as the zero time — age ≈ forever — and spend a churn unit on an
// un-ageable object). Post-r30 the observable path is section A's
// re-evaluation healing the object (green CI → re-dispatch, no release, no
// churn); the pass-level nil guard is defense-in-depth for the exotic
// interleavings where the pass still sees a claim section A did not cover
// (e.g. mid-sweep list changes) — its check sits before the age read.
func TestNilArmClockClaimConvergesWithoutChurn(t *testing.T) {
	clearTriggerEnv(t)
	srv := noVerdictServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}

	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#107", "deadbeef123", time.Now().Add(-10*time.Minute), nil)
	claim.Status.Review.ArmedSince = nil // the edge object: no clock
	deps, ctx := gateEnv(t, wf, st, claim)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var re v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: claim.Namespace, Name: claim.Name}, &re); err != nil {
		t.Fatal(err)
	}
	if re.Status.Review.Released {
		t.Fatalf("a nil-clock claim must not be released (reason=%q)", re.Status.Review.ReleaseReason)
	}
	if re.Status.Review.DispatchLostReleases != 0 {
		t.Fatalf("a nil-clock claim must not spend a churn unit, counter=%d", re.Status.Review.DispatchLostReleases)
	}
	if len(out) != 1 || out[0].Attempt != claim.Name {
		t.Fatalf("a nil-clock claim with green CI must converge via re-dispatch, got %d envelopes", len(out))
	}
}

// ── r38 F2 mutation kills: the memo × granular-wake combination is where
// the one-read discipline and the unknown-direction fallback live. ──

// memoRefusingHost returns a host whose PR fetch succeeds with the review
// label for the first `okFetches` calls and 500s afterwards; the
// conversation carries a REQUEST_CHANGES trailer at deadbeef123 so any
// full Evaluate refuses and memoises.
func memoRefusingHost(okFetches int32) *httptest.Server {
	var prFetches int32
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/reviews") && strings.Contains(req.URL.Path, "/pulls/"):
			// #749 Phase 3: the converge's thread listing (ListReviewThreads
			// reviews route). Serves an empty thread set — the budget models
			// Evaluate's PR-fetch reads, not the converge's.
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.Contains(req.URL.Path, "/pulls/"):
			if atomic.AddInt32(&prFetches, 1) <= okFetches {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": "open", "head": map[string]string{"sha": "deadbeef123"},
					"base":   map[string]string{"ref": "main"},
					"labels": []map[string]string{{"name": "needs-review"}},
				})
				return
			}
			http.Error(w, `{"message":"transient"}`, http.StatusInternalServerError)
		case strings.Contains(req.URL.Path, "/comments"):
			// Emulate the host's since-filter (the in-flight verdict-window
			// scan passes since=dispatchedAt): the trailer's updated_at is
			// BEFORE any test claim's dispatch, so window-scoped scans see
			// nothing (the verdict predates the flight — no consume) while
			// the memo's UNFILTERED ListCommentsAll still sees it — the
			// memo × live-claim coexistence the breaker test needs.
			if since := req.URL.Query().Get("since"); since != "" {
				if ts, err := time.Parse(time.RFC3339, since); err == nil &&
					ts.After(time.Date(2026, 9, 21, 0, 0, 0, 0, time.UTC)) {
					_ = json.NewEncoder(w).Encode([]any{})
					return
				}
			}
			_ = json.NewEncoder(w).Encode([]any{
				map[string]string{"body": "verdict\n\n<!-- pr-review: REQUEST_CHANGES @ deadbeef123 -->",
					"updated_at": "2026-09-21T00:00:00Z"},
			})
		case strings.HasSuffix(req.URL.Path, "/statuses"):
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"context": "ci / build-test (push)", "status": "success"},
			})
		case strings.Contains(req.URL.Path, "/branch_protections/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status_check_contexts": []string{}})
		default:
			http.NotFound(w, req)
		}
	}))
}

// Kills mutant A (r38 F2): dropping `cand.humanUnknown ||` in the memo
// block sends an UNRESOLVABLE granular direction back to the silent memo
// skip — "could not verify" presented as "no human asked" (#423). A
// label_updated wake at a memoised head whose PR fetch has started
// failing: the candidate must fall into Evaluate (waiting on the failed
// fetch), and the memo headline must NOT be the status answer.
func TestSweepMemoUnknownGranularDirectionFallsIntoEvaluate(t *testing.T) {
	clearTriggerEnv(t)
	srv := memoRefusingHost(1) // sweep 1's Evaluate fetch; everything later 500s
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "label_updated", "deadbeef123")

	// Sweep 1: the wake evaluates, refuses (verdict standing), memoises.
	if _, err := RunReviewGateWake(ctx, deps, wf); err != nil {
		t.Fatalf("sweep 1: %v", err)
	}
	if st.last.ReviewReady == nil || len(st.last.ReviewReady.Refusals) != 1 {
		t.Fatalf("sweep 1 must memoise the standing refusal, got %+v", st.last.ReviewReady)
	}

	// Sweep 2: memo hit, but the direction fetch now fails — unknown must
	// fall into Evaluate (waiting), never a blind memo skip.
	if _, err := RunReviewGateWake(ctx, deps, wf); err != nil {
		t.Fatalf("sweep 2: %v", err)
	}
	rr := st.last.ReviewReady
	if strings.Contains(rr.LastReason, "memo (#567)") {
		t.Fatalf("an unresolvable direction must not be answered with the memo headline: %q", rr.LastReason)
	}
	if rr.LastDecision != string(review.DecisionWaiting) {
		t.Fatalf("unknown direction must fall into Evaluate and wait on the failed fetch, got %s (%s)", rr.LastDecision, rr.LastReason)
	}
}

// Kills mutant B (r38 F2): deleting the carry-aware early return in
// humanOverride lets the breaker's supersede decision RE-FETCH and
// potentially disagree with the resolution the memo block already carried
// (r2 P1: two reads at two times must not decide one wake). One granular
// wake hitting BOTH the memo and the dead-dispatch breaker, on a host
// that fails every fetch after the second: the memo resolves present
// (fetch #2), the breaker must ride the CARRIED fact and supersede the
// dead-dispatched claim. With the early return gone, the breaker's
// refetch 500s → unknown → no supersede → the dispatched claim survives
// with its counter — the discriminating observable.
func TestSweepMemoAndBreakerShareOneDirectionRead(t *testing.T) {
	clearTriggerEnv(t)
	// Fetch accounting: #1 = sweep 1's Evaluate; #2 = sweep 2 section A's
	// in-flight re-evaluation of the dispatched claim; #3 = the memo block's
	// direction resolution (carried into the breaker); #4+ must fail — the
	// post-supersede Evaluate arms waiting, and a MUTANT breaker refetch
	// would also fail (unknown → no supersede), which is the discriminator.
	srv := memoRefusingHost(3)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "label_updated", "deadbeef123")

	// Sweep 1 memoises the standing refusal (Evaluate path, fetch #1).
	if _, err := RunReviewGateWake(ctx, deps, wf); err != nil {
		t.Fatalf("sweep 1: %v", err)
	}
	// A live DISPATCHED claim with two recorded dead dispatches — the
	// breaker's exact shape (same harness as the carried-resolution tests).
	for i := 0; i < 2; i++ {
		at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
			"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
		if err != nil {
			t.Fatalf("arm %d: %v", i+1, err)
		}
		_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")
		_, _, _ = attempt.ReleaseClaimDead(ctx, deps.Client, wf.Namespace, at.Name, "dispatch-lost")
	}
	at, err := attempt.ArmClaim(ctx, deps.Client, deps.Scheme, wf,
		"git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", "needs-review", false)
	if err != nil {
		t.Fatalf("live arm: %v", err)
	}
	_ = attempt.MarkClaimDispatched(ctx, deps.Client, wf.Namespace, at.Name, "job-x")

	// Sweep 2: memo hit → direction resolved present (fetch #2, carried) →
	// breaker supersede on the carried fact (no refetch) → re-arm; the
	// post-supersede Evaluate then fails its fetch → armed-waiting.
	if _, err := RunReviewGateWake(ctx, deps, wf); err != nil {
		t.Fatalf("sweep 2: %v", err)
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("exactly one live claim after the carried-resolution supersede, got %d (%v)", len(claims), err)
	}
	if claims[0].Status.Review.DeadDispatches != 0 {
		t.Fatalf("the carried resolution must supersede the dead-dispatched claim (counter resets), got %d", claims[0].Status.Review.DeadDispatches)
	}
	if claims[0].Status.Review.DispatchedAt != nil {
		t.Fatal("the revived claim is armed-waiting (Evaluate's fetch fails on the degraded host), not dispatched")
	}
}

// ── r38 F-B: the memo-skip standdown must land ONCE per refusal, per
// candidate — a workflow-level mute suppressed OTHER candidates' terminal
// standdowns and oscillated with multi-PR sweeps. These tests need a
// timeline writer that RECORDS, so the events themselves are assertable. ──

type recordedEvent struct {
	kind    string
	payload map[string]any
}

type recordingTL struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (r *recordingTL) Emit(_ context.Context, kind, node string, payload any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, _ := payload.(map[string]any)
	r.events = append(r.events, recordedEvent{kind: kind, payload: m})
	return nil
}

func (r *recordingTL) standdowns() []recordedEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]recordedEvent, 0, len(r.events))
	for _, e := range r.events {
		if e.kind == "gate.standdown" {
			out = append(out, e)
		}
	}
	return out
}

// twoRefusedPRsHost = refusedPRServer's world with TWO labeled PRs (99 and
// 100), both carrying a standing verdict trailer at their own heads.
func twoRefusedPRsHost(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	trailer := func(sha string) map[string]any {
		return map[string]any{
			"body":       "verdict\n\n<!-- pr-review: REQUEST_CHANGES @ " + sha + " -->",
			"updated_at": "2026-09-21T00:00:00Z",
		}
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/pulls"):
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"number": 99, "updated_at": "2026-09-21T00:00:00Z",
					"head":   map[string]string{"sha": "deadbeef123"},
					"labels": []map[string]string{{"name": "needs-review"}}},
				map[string]any{"number": 100, "updated_at": "2026-09-21T00:00:00Z",
					"head":   map[string]string{"sha": "cafe56789"},
					"labels": []map[string]string{{"name": "needs-review"}}},
			})
		case strings.Contains(req.URL.Path, "/pulls/99"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "deadbeef123"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{{"name": "needs-review"}},
			})
		case strings.Contains(req.URL.Path, "/pulls/100"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "cafe56789"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{{"name": "needs-review"}},
			})
		case strings.Contains(req.URL.Path, "/comments"):
			// Both conversations carry their own head's trailer; the
			// since-filter emulation keeps window-scoped scans empty.
			if since := req.URL.Query().Get("since"); since != "" {
				if ts, err := time.Parse(time.RFC3339, since); err == nil &&
					ts.After(time.Date(2026, 9, 21, 0, 0, 0, 0, time.UTC)) {
					_ = json.NewEncoder(w).Encode([]any{})
					return
				}
			}
			_ = json.NewEncoder(w).Encode([]any{trailer("deadbeef123"), trailer("cafe56789")})
		case strings.Contains(req.URL.Path, "/branch_protections/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status_check_contexts": []string{}})
		default:
			http.NotFound(w, req)
		}
	})
	return httptest.NewServer(mux)
}

// Pin 1+2: the FIRST refusal emits exactly one gate-standdown; repeat
// sweeps at the same head emit NO further standdown (the refusal record's
// Emitted marker is the per-candidate dedupe).
func TestMemoSkipEmitsStanddownOncePerRefusal(t *testing.T) {
	clearTriggerEnv(t)
	srv := refusedPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv.Server, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnv(t, wf, st)
	rec := &recordingTL{}
	deps.TL = rec

	// Sweep 1: the refusal is created and memoised — exactly ONE standdown.
	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep 1: %v", err)
	}
	if got := len(rec.standdowns()); got != 1 {
		t.Fatalf("the first refusal must emit exactly one standdown, got %d (%+v)", got, rec.events)
	}
	if ev := rec.standdowns()[0]; ev.payload["pr"] != 99 || ev.payload["repo"] != "git.rezus.cloud/tibrez/rhesadox" {
		t.Fatalf("the standdown must name its candidate, got %+v", ev.payload)
	}

	// Sweeps 2-3: the memo skip must not re-emit.
	for i := 2; i <= 3; i++ {
		if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
			t.Fatalf("sweep %d: %v", i, err)
		}
	}
	if got := len(rec.standdowns()); got != 1 {
		t.Fatalf("repeat sweeps at the same head must not re-emit (Emitted marker), got %d standdowns", got)
	}
	// The marker must be persisted on the workflow status.
	if len(st.last.ReviewReady.Refusals) != 1 || !st.last.ReviewReady.Refusals[0].Emitted {
		t.Fatalf("the Emitted marker must persist on the refusal record, got %+v", st.last.ReviewReady.Refusals)
	}
}

// Pin 3: a DIFFERENT PR's standdown in the same window still lands — the
// workflow-level mute this replaces suppressed it (r38 F-B).
func TestDistinctPRsStanddownsBothLand(t *testing.T) {
	clearTriggerEnv(t)
	srv := twoRefusedPRsHost(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnv(t, wf, st)
	rec := &recordingTL{}
	deps.TL = rec

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	sds := rec.standdowns()
	prs := map[any]bool{}
	for _, e := range sds {
		prs[e.payload["pr"]] = true
	}
	if len(sds) != 2 || !prs[99] || !prs[100] {
		t.Fatalf("each refused PR must get its own standdown event, got %d events covering %v", len(sds), prs)
	}
}

// The fallback leg of the memo-skip emit: a refusal recorded WITHOUT the
// Emitted marker (a pre-r38 status, or any producer that skipped the
// timeline) must still speak on its first memo skip — and the marker must
// then persist, so exactly one event lands for that refusal.
func TestMemoSkipEmitsForLegacyUnemittedRefusal(t *testing.T) {
	clearTriggerEnv(t)
	srv := refusedPRServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv.Server, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	// Seed a PRE-r38 refusal: no Emitted marker.
	st.last.ReviewReady = &v1alpha1.ReviewReadyStatus{
		Refusals: []v1alpha1.ReviewRefusal{{
			Repo: "git.rezus.cloud/tibrez/rhesadox", PR: 99, HeadSHA: "deadbeef123",
			Reason: "verdict standing at deadbeef123 (legacy record)",
		}},
	}
	deps, ctx := gateEnv(t, wf, st)
	rec := &recordingTL{}
	deps.TL = rec

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if got := len(rec.standdowns()); got != 1 {
		t.Fatalf("a legacy unemitted refusal must speak on its first memo skip, got %d standdowns", got)
	}
	if len(st.last.ReviewReady.Refusals) != 1 || !st.last.ReviewReady.Refusals[0].Emitted {
		t.Fatalf("the marker must persist after the fallback emit, got %+v", st.last.ReviewReady.Refusals)
	}

	// The next sweep stays silent (the marker now guards it).
	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep 2: %v", err)
	}
	if got := len(rec.standdowns()); got != 1 {
		t.Fatalf("the marker must hold: still exactly one standdown, got %d", got)
	}
}

// Kills the restored-mute mutant (r38 F-B, round 5): the deleted
// workflow-level standdown mute compared the PREVIOUS sweep's headline
// against this event's reason, and two closed labeled PRs produce the
// IDENTICAL prose ("pull request closed" — no PR in it). With the mute
// restored and the headline seeded, BOTH closures are suppressed and the
// timeline silently loses two terminal events. The per-candidate world
// must land both.
func TestClosedPRsStanddownsBothLandDespiteHeadlineMatch(t *testing.T) {
	clearTriggerEnv(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/pulls"):
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"number": 99, "updated_at": "2026-09-21T00:00:00Z",
					"labels": []map[string]string{{"name": "needs-review"}}},
				map[string]any{"number": 100, "updated_at": "2026-09-21T00:00:00Z",
					"labels": []map[string]string{{"name": "needs-review"}}},
			})
		case strings.Contains(req.URL.Path, "/pulls/99"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "closed", "head": map[string]string{"sha": "deadbeef123"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{{"name": "needs-review"}},
			})
		case strings.Contains(req.URL.Path, "/pulls/100"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "closed", "head": map[string]string{"sha": "cafe56789"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{{"name": "needs-review"}},
			})
		case strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.Contains(req.URL.Path, "/branch_protections/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status_check_contexts": []string{}})
		default:
			http.NotFound(w, req)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	// The poisoned headline: LAST sweep's standdown reason is the exact
	// prose both candidates will produce this sweep. The restored mute
	// suppresses BOTH events; the per-candidate world lands both.
	st.last.ReviewReady = &v1alpha1.ReviewReadyStatus{
		LastDecision: "standdown",
		LastReason:   "pull request closed",
	}
	deps, ctx := gateEnv(t, wf, st)
	rec := &recordingTL{}
	deps.TL = rec

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	sds := rec.standdowns()
	prs := map[any]bool{}
	for _, e := range sds {
		prs[e.payload["pr"]] = true
	}
	if len(sds) != 2 || !prs[99] || !prs[100] {
		t.Fatalf("identical-reason standdowns are per-candidate information — both must land, got %d events covering %v", len(sds), prs)
	}
}

// ── #629: the label-jam zombie minter. A waiting evaluation on a PR the
// evaluator could not confirm labeled (push wakes / removal-direction
// granular wakes on unlabeled PRs) must NOT arm: the claim could never
// dispatch (proceed requires label presence) and never release (the
// waiting shield) until the horizon — live, five arms over 15h minted
// five armed empty-status CRs for rhesadox#2463 while the PR carried no
// review label at all. The human-shaped exceptions stay: a GitHub
// `labeled` wake and a granular wake whose carried resolution said
// PRESENT still arm (their evidence beats the failed evaluator read). ──
func TestMultiArmUnlabeledWaitingWakeDoesNotArm(t *testing.T) {
	clearTriggerEnv(t)
	srv := noLabelServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()

	for _, action := range []string{"synchronize", "review_request_removed", "label_updated"} {
		st := &fakeStatus{}
		deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", action, "deadbeef123")
		var logs []string
		deps.Log = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }

		out, err := RunReviewGateWake(ctx, deps, wf)
		if err != nil {
			t.Fatalf("%s: wake: %v", action, err)
		}
		if len(out) != 0 {
			t.Fatalf("%s: an unlabeled waiting wake must not dispatch, got %d", action, len(out))
		}
		claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
		if err != nil || len(claims) != 0 {
			t.Fatalf("%s: the zombie minter is back — unlabeled waiting armed %d claims (%v)", action, len(claims), err)
		}
		joined := strings.Join(logs, "\n")
		if !strings.Contains(joined, "not arming") {
			t.Fatalf("%s: the no-arm must name itself, got:\n%s", action, joined)
		}
		if st.last.ReviewReady == nil || st.last.ReviewReady.LastDecision != "waiting" {
			t.Fatalf("%s: aggregates must still record waiting, got %+v", action, st.last.ReviewReady)
		}
	}
}

// The flip side: a LABELED waiting candidate still arms (the #379
// armed-queued machinery is for labeled PRs holding the pointer while CI
// runs) — the no-arm must never leak into the label-present path.
func TestMultiArmLabeledWaitingStillArms(t *testing.T) {
	clearTriggerEnv(t)
	// Label present + CI RED → waiting, label confirmed → arm, no dispatch.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(req.URL.Path, "/pulls/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "deadbeef123"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{{"name": "needs-review"}},
			})
		case strings.Contains(req.URL.Path, "/branch_protections/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status_check_contexts": []string{"ci / build-test (push)"}})
		case strings.HasSuffix(req.URL.Path, "/statuses"):
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"context": "ci / build-test (push)", "status": "failure"},
			})
		case strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnvW(t, wf, st, "git.rezus.cloud/tibrez/rhesadox#99", "synchronize", "deadbeef123")

	out, err := RunReviewGateWake(ctx, deps, wf)
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("a red-CI waiting arm must not dispatch, got %d", len(out))
	}
	claims, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(claims) != 1 {
		t.Fatalf("a labeled waiting candidate must still arm (the #379 hold), got %d (%v)", len(claims), err)
	}
}

// ── #633: the wedge, end to end. A queued claim armed at oldhead000; the
// PR's head moves to newhead111; CI at the new head is PENDING (the wedge
// shape — it never converges via the green-at-new-head proceed path).
// OLD semantics: the mismatch reset the horizon clock every poll, so the
// stale claim held the pointer forever while every new-head candidate
// dropped "already claimed" (rhesadox#2479: ~3h). NEW: sweep 1 releases
// the stale claim SUPERSEDED and re-arms at the new head IN THE SAME
// sweep; sweep 2 dispatches the new claim once CI turns green. ──
func TestMultiArmMovedHeadWedgeReleasesAndReArmsSameSweep(t *testing.T) {
	clearTriggerEnv(t)
	wf := gateWorkflow()
	st := &fakeStatus{}

	var ciState atomic.Value // "pending" | "success"
	ciState.Store("pending")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/pulls"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 99, "updated_at": "2026-09-28T00:00:00Z",
					"labels": []map[string]string{{"name": "needs-review"}}},
			})
		case strings.Contains(req.URL.Path, "/pulls/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "newhead111"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{{"name": "needs-review"}},
			})
		case strings.Contains(req.URL.Path, "/branch_protections/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status_check_contexts": []string{"ci / build-test (push)"}})
		case strings.HasSuffix(req.URL.Path, "/statuses"):
			status := ciState.Load().(string)
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"context": "ci / build-test (push)", "status": status},
			})
		case strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)

	armed := time.Now().Add(-30 * time.Minute)
	stale := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "oldhead000", armed, nil)
	deps, ctx := gateEnv(t, wf, st, stale) // poll sweep: no wake

	// Sweep 1: the wedge breaks — release + same-sweep re-arm, no dispatch
	// (CI pending at the new head).
	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep 1: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("CI pending at the new head must not dispatch, got %d", len(out))
	}
	var re v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: stale.Namespace, Name: stale.Name}, &re); err != nil {
		t.Fatalf("re-list stale claim: %v", err)
	}
	if !re.Status.Review.Released || re.Status.Review.ReleaseReason != v1alpha1.ReleaseReasonSuperseded {
		t.Fatalf("stale-head claim must release superseded, got released=%t reason=%q",
			re.Status.Review.Released, re.Status.Review.ReleaseReason)
	}
	live, err := attempt.LiveReviewClaims(ctx, deps.Client, wf)
	if err != nil || len(live) != 1 {
		t.Fatalf("the new head must be armed same-sweep, got %d live claims (%v)", len(live), err)
	}
	newName := live[0].Name
	if live[0].Status.Review.HeadSHA != "newhead111" {
		t.Fatalf("the live claim must stand at the new head, got %s", live[0].Status.Review.HeadSHA)
	}

	// Sweep 2: CI green at the new head — the claim the wedge used to
	// block now dispatches.
	ciState.Store("success")
	out, err = RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep 2: %v", err)
	}
	if len(out) != 1 || out[0].Attempt != newName || out[0].Envelope.HeadSHA != "newhead111" {
		t.Fatalf("green CI must dispatch the NEW claim, got %+v (want attempt=%s head=newhead111)", out, newName)
	}
}

// ciFlipServer: PR 99 labeled at head deadbeef123; the merge-rule context's
// status is whatever ciState holds ("failure"/"success") — the parked-then-
// green shape the hold-note lifecycle needs (park on red, dispatch + clear
// on green).
func ciFlipServer(t *testing.T, ciState *atomic.Value) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/reviews") && strings.Contains(req.URL.Path, "/pulls/"):
			// #749 Phase 3: the converge's thread listing (ListReviewThreads
			// reviews route). Serves an empty thread set — the budget models
			// Evaluate's PR-fetch reads, not the converge's.
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.Contains(req.URL.Path, "/pulls/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "deadbeef123"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{{"name": "needs-review"}},
			})
		case strings.Contains(req.URL.Path, "/branch_protections/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status_check_contexts": []string{"ci / build-test (push)"}})
		case strings.HasSuffix(req.URL.Path, "/statuses"):
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"context": "ci / build-test (push)", "status": ciState.Load().(string)},
			})
		case strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, req)
		}
	}))
}

// ── #user wall refactor: the parked claim's WHY travels on the claim. The
// armed-poll persists the waiting evaluation's reason as status.review.holdNote
// (write-on-change), so the wall's queued rows answer "in what status ARE
// they?" without a kubectl. Dispatch clears it. ──
func TestMultiArmWaitingPersistsHoldNoteOnClaim(t *testing.T) {
	clearTriggerEnv(t)
	// CI red at the head: the poll's waiting reason names it. The state
	// flips to success mid-test so the second sweep dispatches.
	var ciState atomic.Value
	ciState.Store("failure")
	srv := ciFlipServer(t, &ciState)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	armed := time.Now().Add(-10 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#99", "deadbeef123", armed, nil)

	deps, ctx := gateEnv(t, wf, st, claim)
	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: claim.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("re-list claim: %v", err)
	}
	if got.Status.Review == nil || got.Status.Review.HoldNote == "" {
		t.Fatalf("the parked claim must carry its why, got %+v", got.Status.Review)
	}
	if !strings.Contains(got.Status.Review.HoldNote, "ci red at head") {
		t.Errorf("hold note must be the gate's verbatim reason, got %q", got.Status.Review.HoldNote)
	}

	// CI turns green: the claim dispatches and the note clears.
	ciState.Store("success")
	outs, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep 2: %v", err)
	}
	if len(outs) != 1 {
		t.Fatalf("green CI must dispatch, got %d", len(outs))
	}
	var after v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: claim.Namespace, Name: claim.Name}, &after); err != nil {
		t.Fatalf("re-list claim 2: %v", err)
	}
	if after.Status.Review.HoldNote != "" {
		t.Errorf("dispatch must clear the hold note, got %q", after.Status.Review.HoldNote)
	}
}

// ── #697: a COMPLETED Job is a successful round, never a dead dispatch.
// Observed live 2026-10-17: four successful #2391 rounds released as
// dispatch-lost (verdict on the forge, Job complete, sweep beat the
// attempt resolution) — three would have tripped the breaker on a healthy
// head. The death pass must classify by fact: Complete = win, Failed =
// loss, absent = vanished. ──
func TestSweepCompletedJobNotCountedDead(t *testing.T) {
	clearTriggerEnv(t)
	srv := noLabelServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-3 * time.Minute) // past jobDeathGrace: eligible for the death pass
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#102", "deadbeef123", now.Add(-3*time.Minute), &disp)
	claim.Status.Phase = v1alpha1.AttemptPhaseReconciling
	completion := metav1.NewTime(now.Add(-1 * time.Minute))
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "attempt-" + claim.Name + "-done", Namespace: wf.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name": "harmostes",
				"harmostes.dev/workflow": wf.Name,
				v1alpha1.AttemptLabel:    claim.Name,
			},
		},
		Status: batchv1.JobStatus{
			CompletionTime: &completion,
			Conditions:     []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: "True"}},
			Succeeded:      1,
		},
	}
	deps, ctx := gateEnv(t, wf, st, claim, job)

	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("a completed round must not dispatch, got %d", len(out))
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	r := got.Status.Review
	if r.Released {
		t.Fatalf("a COMPLETED round must not be released, got reason %q", r.ReleaseReason)
	}
	if r.DeadDispatches != 0 {
		t.Fatalf("dead dispatches = %d, want 0 — a successful round counted dead burns breaker budget on a healthy head", r.DeadDispatches)
	}
	if got.Status.Phase == v1alpha1.AttemptPhaseFailed {
		t.Fatal("ledger finalized a failed phase for a successful round")
	}
}

// The negative control: a FAILED Job in the same position is still a dead
// dispatch — the classification keys on the failure fact, not on job
// existence.
func TestSweepFailedJobStillCountsDead(t *testing.T) {
	clearTriggerEnv(t)
	srv := noLabelServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-3 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#103", "deadbeef123", now.Add(-3*time.Minute), &disp)
	claim.Status.Phase = v1alpha1.AttemptPhaseReconciling
	failAt := metav1.NewTime(now.Add(-1 * time.Minute))
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "attempt-" + claim.Name + "-dead", Namespace: wf.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name": "harmostes",
				"harmostes.dev/workflow": wf.Name,
				v1alpha1.AttemptLabel:    claim.Name,
			},
		},
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: "True"}},
			Failed:     1,
		},
	}
	_ = failAt
	deps, ctx := gateEnv(t, wf, st, claim, job)

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	r := got.Status.Review
	if !r.Released || r.ReleaseReason != "dispatch-lost" {
		t.Fatalf("a FAILED job is a dead dispatch: released=%v reason=%q", r.Released, r.ReleaseReason)
	}
	if r.DeadDispatches != 1 {
		t.Fatalf("dead dispatches = %d, want 1", r.DeadDispatches)
	}
}

// ── #698 review F1: an attempt can carry TWO terminal Jobs (dispatch #1
// FAILED, dispatch #2 COMPLETED — the re-dispatch shape). The classification
// must let ANY completed Job win regardless of name order: a first-match
// scan is name-ordered, so the stale failure must not mask the newer
// success. Proven red on the first-match implementation. ──
func TestSweepCompletedJobWinsOverOlderFailedJob(t *testing.T) {
	clearTriggerEnv(t)
	srv := noLabelServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-3 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#104", "deadbeef123", now.Add(-3*time.Minute), &disp)
	claim.Status.Phase = v1alpha1.AttemptPhaseReconciling
	completion := metav1.NewTime(now.Add(-1 * time.Minute))
	labels := map[string]string{
		"app.kubernetes.io/name": "harmostes",
		"harmostes.dev/workflow": wf.Name,
		v1alpha1.AttemptLabel:    claim.Name,
	}
	// Name order pins the trap: the FAILED job sorts FIRST — a first-match
	// scan returns it and the caller rejects the whole attempt for its
	// failure, releasing the round that actually completed.
	failedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "a-" + claim.Name, Namespace: wf.Namespace, Labels: labels},
		Status:     batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: "True"}}, Failed: 1},
	}
	doneJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "z-" + claim.Name, Namespace: wf.Namespace, Labels: labels},
		Status:     batchv1.JobStatus{CompletionTime: &completion, Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: "True"}}, Succeeded: 1},
	}
	deps, ctx := gateEnv(t, wf, st, claim, failedJob, doneJob)

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	r := got.Status.Review
	if r.Released {
		t.Fatalf("a COMPLETED dispatch must win over a stale FAILED one, got reason %q", r.ReleaseReason)
	}
	if r.DeadDispatches != 0 {
		t.Fatalf("dead dispatches = %d, want 0", r.DeadDispatches)
	}
}

// ── #698 review F3: DeletionTimestamp is a liveness concern, not a
// classification one. A COMPLETED Job mid-foreground-delete (the janitor's
// DeletePropagationForeground, #667) still proves the run finished —
// skipping it re-opens #697 for exactly the shapes the janitor creates. ──
func TestSweepDeletingCompletedJobStillNotLoss(t *testing.T) {
	clearTriggerEnv(t)
	srv := noLabelServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-3 * time.Minute)
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#105", "deadbeef123", now.Add(-3*time.Minute), &disp)
	claim.Status.Phase = v1alpha1.AttemptPhaseReconciling
	completion := metav1.NewTime(now.Add(-1 * time.Minute))
	del := metav1.NewTime(now.Add(-30 * time.Second))
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "attempt-" + claim.Name + "-done", Namespace: wf.Namespace,
			Finalizers:        []string{"harmostes.dev/pin"},
			DeletionTimestamp: &del,
			Labels: map[string]string{
				"app.kubernetes.io/name": "harmostes",
				"harmostes.dev/workflow": wf.Name,
				v1alpha1.AttemptLabel:    claim.Name,
			},
		},
		Status: batchv1.JobStatus{
			CompletionTime: &completion,
			Conditions:     []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: "True"}},
			Succeeded:      1,
		},
	}
	deps, ctx := gateEnv(t, wf, st, claim, job)

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	r := got.Status.Review
	if r.Released {
		t.Fatalf("a deleting COMPLETED Job still proves the round finished, got reason %q", r.ReleaseReason)
	}
	if r.DeadDispatches != 0 {
		t.Fatalf("dead dispatches = %d, want 0", r.DeadDispatches)
	}
}

// ── #698 review F2 (polarity pin): a job-list failure must SKIP the death
// pass, never arm it. The single-snapshot latch makes the mid-pass blip
// impossible; this pins that the latch's error fails the destructive pass
// closed (mirrors the never-dispatched pass's r11 must-fix 3; the timer
// pass keeps its opposite, pinned contract on the same error). ──
func TestSweepDeathPassSkipsOnJobListError(t *testing.T) {
	clearTriggerEnv(t)
	srv := noLabelServer(t)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	now := time.Now()
	disp := now.Add(-3 * time.Minute) // past jobDeathGrace: the pass would fire
	claim := claimFixture(wf, "git.rezus.cloud/tibrez/rhesadox#106", "deadbeef123", now.Add(-3*time.Minute), &disp)
	claim.Status.Phase = v1alpha1.AttemptPhaseReconciling

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatalf("batchv1: %v", err)
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.Attempt{}).
		WithRuntimeObjects(claim).
		WithInterceptorFuncs(interceptor.Funcs{List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*batchv1.JobList); ok {
				return fmt.Errorf("api blip")
			}
			return cl.List(ctx, list, opts...)
		}}).
		Build()
	deps := GateDeps{Status: st, Client: cl, Scheme: scheme, FleetMaxConcurrent: 3, Log: t.Logf}
	ctx := context.Background()

	if _, err := RunReviewGateSweep(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	var got v1alpha1.Attempt
	if err := deps.Client.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: claim.Name}, &got); err != nil {
		t.Fatalf("get claim: %v", err)
	}
	if got.Status.Review.Released || got.Status.Review.DeadDispatches != 0 {
		t.Fatalf("a failed list must skip the destructive pass: released=%v dead=%d reason=%q",
			got.Status.Review.Released, got.Status.Review.DeadDispatches, got.Status.Review.ReleaseReason)
	}
}

// ── #749 Phase 3: the converge-side consume — a standing-verdict refusal
// removes the review label and sets pr-review/verdict from the decision +
// the open-root count (the gate math, worker-native). ──

func TestSweepConvergeConsumesStandingVerdict(t *testing.T) {
	type call struct {
		method, path, body string
	}
	var mu sync.Mutex
	var calls []call
	verdict := "<!-- pr-review: APPROVE @ deadbeef123 -->"
	threads := []any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, call{method: req.Method, path: req.URL.Path})
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == "DELETE" && strings.Contains(req.URL.Path, "/labels/"):
			w.WriteHeader(http.StatusNoContent)
		case req.Method == "POST" && strings.Contains(req.URL.Path, "/statuses/"):
			b, _ := io.ReadAll(req.Body)
			calls[len(calls)-1].body = string(b)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case strings.HasSuffix(req.URL.Path, "/reviews") && strings.Contains(req.URL.Path, "/pulls/"):
			_ = json.NewEncoder(w).Encode(threads)
		case strings.Contains(req.URL.Path, "/pulls/") && strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{
				map[string]string{"body": "verdict\n\n" + verdict, "updated_at": "2026-09-21T00:00:00Z"},
			})
		case strings.Contains(req.URL.Path, "/pulls/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "open", "head": map[string]string{"sha": "deadbeef123"},
				"base":   map[string]string{"ref": "main"},
				"labels": []map[string]string{{"name": "needs-review"}},
			})
		case strings.Contains(req.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{
				map[string]string{"body": "verdict\n\n" + verdict, "updated_at": "2026-09-21T00:00:00Z"},
			})
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	deps, ctx := gateEnvW(t, wf, &fakeStatus{}, "git.rezus.cloud/tibrez/rhesadox#99", "label_updated", "deadbeef123")
	if _, err := RunReviewGateWake(ctx, deps, wf); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var deleted, statusPosted bool
	var statusBody string
	mu.Lock()
	for _, c := range calls {
		if c.method == "DELETE" && strings.Contains(c.path, "/labels/needs-review") {
			deleted = true
		}
		if c.method == "POST" && strings.Contains(c.path, "/statuses/deadbeef123") {
			statusPosted = true
			statusBody = c.body
		}
	}
	mu.Unlock()
	if !deleted {
		t.Fatal("the standing verdict must CONSUME: label needs-review deleted (worker-native)")
	}
	if !statusPosted {
		t.Fatal("the standing verdict must set the pr-review/verdict merge status")
	}
	// APPROVE + zero open roots (the fixture serves no threads) → success.
	if !strings.Contains(statusBody, `"state":"success"`) || !strings.Contains(statusBody, "pr-review/verdict") {
		t.Fatalf("APPROVE with no open roots must post success on pr-review/verdict, got %s", statusBody)
	}

	// Second scenario: REQUEST_CHANGES → failure, regardless of roots.
	mu.Lock()
	calls = nil
	mu.Unlock()
	verdict = "<!-- pr-review: REQUEST_CHANGES @ deadbeef123 -->"
	if _, err := RunReviewGateWake(ctx, deps, wf); err != nil {
		t.Fatalf("sweep 2: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, c := range calls {
		if c.method == "POST" && strings.Contains(c.path, "/statuses/") {
			if !strings.Contains(c.body, `"state":"failure"`) {
				t.Fatalf("REQUEST_CHANGES must post failure, got %s", c.body)
			}
			return
		}
	}
	t.Fatal("expected a merge-status post for the REQUEST_CHANGES verdict")
}

// ── Fleet-wide AGENT SESSION cap (owner directive 2026-11-04) ──────────────
// The gate bound counts namespace-wide LIVE agent-session Jobs, NOT claims:
// two sessions elsewhere saturate the bound, and this sweep must arm nothing
// rather than mint claims the dispatcher cannot spawn (each arm would burn
// the churn budget on a dispatch that never happened). A plugin-only
// workflow consumes no slot and is not capped.
func sessionJobFixture(namespace, workflow, attempt, name string) *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":      "harmostes",
				"app.kubernetes.io/component": "attempt-runner",
				v1alpha1.WorkflowLabel:        workflow,
				v1alpha1.AttemptLabel:         attempt,
				v1alpha1.AgentSessionLabel:    "true",
			},
		},
	}
}

func TestGateFleetSessionCapStrandsAtBound(t *testing.T) {
	srv := labeledListServer(t, 99)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	j1 := sessionJobFixture(wf.Namespace, "other-wf", "attempt-a", "sess-1")
	j2 := sessionJobFixture(wf.Namespace, "other-wf2", "attempt-b", "sess-2")
	deps, ctx := gateEnv(t, wf, st, j1, j2)
	deps.FleetAgentSessionCap = 2
	deps.Wake = GateWake{PR: "git.rezus.cloud/tibrez/rhesadox#99", Action: "labeled", Revision: "deadbeef123"}
	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("session cap full must arm nothing, got %d dispatch(es)", len(out))
	}
	if st.last.ReviewReady == nil || st.last.ReviewReady.LastDecision != "waiting" {
		t.Fatalf("status must record the session-bound wait: %+v", st.last.ReviewReady)
	}
	if st.last.ReviewReady.LastReason == "" ||
		!strings.Contains(st.last.ReviewReady.LastReason, "session cap full") {
		t.Fatalf("status reason must name the BINDING dimension (the session cap, not per-workflow capacity): %q", st.last.ReviewReady.LastReason)
	}
}

func TestGateFleetSessionCapUnderBoundArms(t *testing.T) {
	srv := labeledListServer(t, 99)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	j1 := sessionJobFixture(wf.Namespace, "other-wf", "attempt-a", "sess-1")
	deps, ctx := gateEnv(t, wf, st, j1)
	deps.FleetAgentSessionCap = 2
	deps.Wake = GateWake{PR: "git.rezus.cloud/tibrez/rhesadox#99", Action: "labeled", Revision: "deadbeef123"}
	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("one free session slot must arm one claim, got %d", len(out))
	}
}

func TestGatePluginOnlyWorkflowNotSessionCapped(t *testing.T) {
	srv := labeledListServer(t, 99)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	disabled := false
	wf.Spec.Agent.Enabled = &disabled
	st := &fakeStatus{}
	j1 := sessionJobFixture(wf.Namespace, "other-wf", "attempt-a", "sess-1")
	j2 := sessionJobFixture(wf.Namespace, "other-wf2", "attempt-b", "sess-2")
	deps, ctx := gateEnv(t, wf, st, j1, j2)
	deps.FleetAgentSessionCap = 2
	deps.Wake = GateWake{PR: "git.rezus.cloud/tibrez/rhesadox#99", Action: "labeled", Revision: "deadbeef123"}
	out, err := RunReviewGateSweep(ctx, deps, wf)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("plugin-only workflow holds no session slot and must arm, got %d", len(out))
	}
}

func TestGateFleetSessionListFailureFailsClosed(t *testing.T) {
	srv := labeledListServer(t, 99)
	t.Cleanup(srv.Close)
	pinReviewAPI(t, srv, true)
	wf := gateWorkflow()
	st := &fakeStatus{}
	deps, ctx := gateEnv(t, wf, st)
	deps.FleetAgentSessionCap = 2
	deps.Wake = GateWake{PR: "git.rezus.cloud/tibrez/rhesadox#99", Action: "labeled", Revision: "deadbeef123"}
	// Force the session list to fail: a failed list must fail CLOSED (no
	// arming on an unknown session count — reading it as free slots would
	// over-dispatch past the fleet bound).
	deps.Client = fake.NewClientBuilder().WithScheme(innerScheme(t)).
		WithStatusSubresource(&v1alpha1.Attempt{}).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, isJob := list.(*batchv1.JobList); isJob {
					return fmt.Errorf("forced session-list failure")
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()
	_, err := RunReviewGateSweep(ctx, deps, wf)
	if err == nil {
		t.Fatal("a failed session list must fail closed (no arming on unknown capacity)")
	}
}

// innerScheme returns the test scheme (v1alpha1 + batchv1) for clients built
// inside a test that already has a fake client.
func innerScheme(t *testing.T) *runtime.Scheme {
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	if err := batchv1.AddToScheme(s); err != nil {
		t.Fatalf("batchv1 scheme: %v", err)
	}
	return s
}
