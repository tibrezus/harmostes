package attempt

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/tibrezus/harmostes/api/v1alpha1"
)

// ---- workflow builders ------------------------------------------------------

func wikiWorkflow() *v1alpha1.Workflow {
	return &v1alpha1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Name: "harmostes", Namespace: "harmostes", Labels: map[string]string{v1alpha1.OwnerLabel: "tibrez"}},
		Spec: v1alpha1.WorkflowSpec{
			Source: v1alpha1.SourceSpec{Repo: "tibrezus/harmostes"},
			Agent:  v1alpha1.AgentSpec{Gate: v1alpha1.GateRef{Plugin: v1alpha1.PluginRef{Name: "wiki-lint"}}},
		},
	}
}

func prReviewWorkflow() *v1alpha1.Workflow {
	wf := wikiWorkflow()
	wf.Name = "pr-review-harmostes"
	wf.Spec.Agent.Gate.Plugin.Name = "pr-review"
	return wf
}

func forkWorkflow() *v1alpha1.Workflow {
	wf := wikiWorkflow()
	wf.Name = "signoz"
	wf.Spec.Source = v1alpha1.SourceSpec{
		Repo: "signoz-upstream",
		Fork: &v1alpha1.ForkSource{URL: "git@github.com:rezuscloud/signoz.git", Branch: "rezus/main"},
	}
	wf.Spec.Agent.Gate.Plugin.Name = "fork-maintenance"
	return wf
}

// newFakeClient builds a controller-runtime fake client with the harmostes
// scheme and the Attempt status subresource enabled (so Status().Patch targets
// status only, mirroring the real API server).
func newFakeClient(t *testing.T) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	return fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.Attempt{}).
		Build()
}

func wfScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("scheme: %v", err)
	}
	return s
}

func getAttempt(t *testing.T, ctx context.Context, c client.Client, a *v1alpha1.Attempt) v1alpha1.Attempt {
	t.Helper()
	var got v1alpha1.Attempt
	if err := c.Get(ctx, types.NamespacedName{Namespace: a.Namespace, Name: a.Name}, &got); err != nil {
		t.Fatalf("get attempt: %v", err)
	}
	return got
}

func runPhase(runs []v1alpha1.RunRecord, name string) string {
	for _, r := range runs {
		if r.Name == name {
			return r.Phase
		}
	}
	return ""
}

// ===========================================================================
// DeriveKind
// ===========================================================================

func TestDeriveKind(t *testing.T) {
	cases := []struct {
		name string
		wf   *v1alpha1.Workflow
		want string
	}{
		{"wiki gate → documentation-sync", wikiWorkflow(), v1alpha1.ObjectiveKindDocumentationSync},
		{"review gate → pr-review", prReviewWorkflow(), v1alpha1.ObjectiveKindPRReview},
		{"fork gate → fork-sync", forkWorkflow(), v1alpha1.ObjectiveKindForkSync},
		{"fork source forces fork-sync even with wiki gate", func() *v1alpha1.Workflow {
			wf := wikiWorkflow()
			wf.Spec.Source.Fork = &v1alpha1.ForkSource{URL: "git@x:y/z.git"}
			return wf
		}(), v1alpha1.ObjectiveKindForkSync},
		{"unknown gate → documentation-sync default", func() *v1alpha1.Workflow {
			wf := wikiWorkflow()
			wf.Spec.Agent.Gate.Plugin.Name = "mystery-gate"
			return wf
		}(), v1alpha1.ObjectiveKindDocumentationSync},
		{"review-ready configured with EMPTY gate name → pr-review (#584: the GitOps instances carry name:'')", func() *v1alpha1.Workflow {
			wf := prReviewWorkflow()
			wf.Spec.Agent.Gate.Plugin.Name = ""
			wf.Spec.ReviewReady = &v1alpha1.ReviewReadySpec{}
			return wf
		}(), v1alpha1.ObjectiveKindPRReview},
		{"fork source still forces fork-sync even with review-ready configured", func() *v1alpha1.Workflow {
			wf := prReviewWorkflow()
			wf.Spec.Source.Fork = &v1alpha1.ForkSource{URL: "git@x:y/z.git"}
			wf.Spec.ReviewReady = &v1alpha1.ReviewReadySpec{}
			return wf
		}(), v1alpha1.ObjectiveKindForkSync},
		{"review-ready nil + empty gate name → documentation-sync fallback (non-review workflows unchanged)", func() *v1alpha1.Workflow {
			wf := wikiWorkflow()
			wf.Spec.Agent.Gate.Plugin.Name = ""
			return wf
		}(), v1alpha1.ObjectiveKindDocumentationSync},
	}
	for _, c := range cases {
		if got := DeriveKind(c.wf); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// ===========================================================================
// DeriveTargetedState
// ===========================================================================

func TestDeriveTargetedState(t *testing.T) {
	wf := wikiWorkflow()
	if got := DeriveTargetedState(wf, TriggerContext{Revision: "abc123", Source: "webhook"}); got != "abc123" {
		t.Errorf("webhook: got %q, want abc123", got)
	}
	wf.Spec.Source.Revision = "pinned-rev"
	if got := DeriveTargetedState(wf, TriggerContext{Source: "schedule"}); got != "pinned-rev" {
		t.Errorf("pinned: got %q, want pinned-rev", got)
	}
	if got := DeriveTargetedState(wf, TriggerContext{Revision: "abc123", Source: "webhook"}); got != "abc123" {
		t.Errorf("webhook-over-pin: got %q, want abc123", got)
	}
	wf.Spec.Source.Revision = ""
	if got := DeriveTargetedState(wf, TriggerContext{Source: "schedule"}); got != "head" {
		t.Errorf("none: got %q, want head", got)
	}
}

// ===========================================================================
// DeriveObjective — subjects + targeted state together
// ===========================================================================

func TestDeriveObjective_DocumentationSync(t *testing.T) {
	obj := DeriveObjective(wikiWorkflow(), TriggerContext{Revision: "deadbeef", Source: "webhook"})
	if obj.Kind != v1alpha1.ObjectiveKindDocumentationSync {
		t.Errorf("kind = %q", obj.Kind)
	}
	if obj.PrimarySubject.Binding != "source" || obj.PrimarySubject.Object != "tibrezus/harmostes" {
		t.Errorf("primary subject = %+v", obj.PrimarySubject)
	}
	if obj.TargetedState != "deadbeef" {
		t.Errorf("targeted = %q", obj.TargetedState)
	}
	if len(obj.RelatedSubjects) != 0 || obj.DesiredOutcome == "" {
		t.Errorf("documentation-sync: related=%d outcome=%q", len(obj.RelatedSubjects), obj.DesiredOutcome)
	}
}

func TestDeriveObjective_ForkSync(t *testing.T) {
	obj := DeriveObjective(forkWorkflow(), TriggerContext{Source: "schedule"})
	if obj.Kind != v1alpha1.ObjectiveKindForkSync {
		t.Errorf("kind = %q", obj.Kind)
	}
	// Primary subject is the FORK; upstream is a related subject.
	if obj.PrimarySubject.Binding != "fork" || obj.PrimarySubject.Object != "rezuscloud/signoz" {
		t.Errorf("fork primary subject = %+v, want rezuscloud/signoz", obj.PrimarySubject)
	}
	if len(obj.RelatedSubjects) != 1 || obj.RelatedSubjects[0].Object != "signoz-upstream" {
		t.Errorf("related subjects = %+v, want signoz-upstream", obj.RelatedSubjects)
	}
	if obj.TargetedState != "head" {
		t.Errorf("schedule fork targeted = %q, want head", obj.TargetedState)
	}
}

// ===========================================================================
// DeriveObjective — the scope-config subject seam (#1005)
// ===========================================================================

// prReviewInstance1005 builds the fleet's ACTUAL pr-review instance shape: no
// Source.Repo (the template's spec.source is the template-repo locator), the
// repos in scope config. Live shapes: spec.config = {label, repoWiki, repos,
// wiki}; reviewReady carried on the instance; gate.plugin.name empty until
// the template merges.
func prReviewInstance1005() *v1alpha1.Workflow {
	wf := wikiWorkflow()
	wf.Name = "pr-review-rhesadox"
	wf.Spec.Source = v1alpha1.SourceSpec{Kind: "webhook"}
	wf.Spec.Config = []byte(`{"label":"needs-review","repoWiki":"ssh://git@git.rezus.cloud/tibrez/rhesadox.wiki.git","repos":["git.rezus.cloud/tibrez/rhesadox","github.com/rezuscloud/llm-wiki"],"wiki":"https://github.com/rezuscloud/llm-wiki.git"}`)
	wf.Spec.ReviewReady = &v1alpha1.ReviewReadySpec{}
	wf.Spec.Agent.Gate.Plugin.Name = ""
	return wf
}

// forkInstance1005 builds the fleet's fork-maintenance instance shape: the
// fork as a DEFINITION NAME in scope config (it keys the fork-defs ConfigMap
// the engine mounts), no Source.Fork, gate plugin name empty until merge.
func forkInstance1005() *v1alpha1.Workflow {
	wf := wikiWorkflow()
	wf.Name = "fork-maintenance-forgejo-v17"
	wf.Spec.Source = v1alpha1.SourceSpec{Kind: "webhook"}
	wf.Spec.Config = []byte(`{"fork":"forgejo"}`)
	wf.Spec.Agent.Gate.Plugin.Name = ""
	return wf
}

func TestDeriveKind_ConfigForkMarker(t *testing.T) {
	// #1005: unresolved instances (gate.plugin.name empty, Source.Fork unset)
	// minted documentation-sync — the resolved template's gate plugin is
	// noop, which the gate map also mislabels. The config marker is the
	// fork-maintenance intent marker on thin instances.
	if got := DeriveKind(forkInstance1005()); got != v1alpha1.ObjectiveKindForkSync {
		t.Fatalf("config-fork instance kind = %q, want fork-sync", got)
	}
	// ReviewReady still outranks the config marker (the gate IS the
	// archetype, ADR-0006).
	wf := forkInstance1005()
	wf.Spec.ReviewReady = &v1alpha1.ReviewReadySpec{}
	if got := DeriveKind(wf); got != v1alpha1.ObjectiveKindPRReview {
		t.Fatalf("review-ready outranks config fork: got %q, want pr-review", got)
	}
}

func TestDeriveObjective_PrReviewInstanceSubject(t *testing.T) {
	obj := DeriveObjective(prReviewInstance1005(), TriggerContext{Revision: "b3f0479", Source: "webhook"})
	if obj.Kind != v1alpha1.ObjectiveKindPRReview {
		t.Fatalf("kind = %q, want pr-review", obj.Kind)
	}
	// Primary = the FIRST configured repo VERBATIM (subject must match the
	// gate's repoInScope comparison); the rest ride as related subjects.
	if obj.PrimarySubject.Binding != "source" || obj.PrimarySubject.Object != "git.rezus.cloud/tibrez/rhesadox" {
		t.Fatalf("primary subject = %+v, want git.rezus.cloud/tibrez/rhesadox", obj.PrimarySubject)
	}
	if len(obj.RelatedSubjects) != 1 || obj.RelatedSubjects[0].Object != "github.com/rezuscloud/llm-wiki" {
		t.Fatalf("related subjects = %+v, want github.com/rezuscloud/llm-wiki (verbatim)", obj.RelatedSubjects)
	}
}

func TestDeriveObjective_ForkInstanceSubject(t *testing.T) {
	obj := DeriveObjective(forkInstance1005(), TriggerContext{Revision: "00bdaf3a", Source: "webhook"})
	if obj.Kind != v1alpha1.ObjectiveKindForkSync {
		t.Fatalf("kind = %q, want fork-sync", obj.Kind)
	}
	if obj.PrimarySubject.Binding != "fork" || obj.PrimarySubject.Object != "forgejo" {
		t.Fatalf("primary subject = %+v, want fork/forgejo", obj.PrimarySubject)
	}
	if len(obj.RelatedSubjects) != 0 {
		t.Fatalf("related subjects = %+v, want none (the upstream URL lives in the fork def, off-CR)", obj.RelatedSubjects)
	}
}

func TestDeriveObjective_SourceRepoOverridesConfig(t *testing.T) {
	// The explicit Source fields stay overrides: a workflow with both a
	// Source.Repo and config.repos derives its subject from the explicit
	// field (identity stability for installs that predate the config seam).
	wf := prReviewInstance1005()
	wf.Spec.Source.Repo = "github.com/tibrezus/harmostes"
	obj := DeriveObjective(wf, TriggerContext{Revision: "x", Source: "webhook"})
	if obj.PrimarySubject.Object != "github.com/tibrezus/harmostes" {
		t.Fatalf("primary subject = %+v, want the explicit Source.Repo verbatim", obj.PrimarySubject)
	}
	if len(obj.RelatedSubjects) != 0 {
		t.Fatalf("related subjects = %+v, want none (explicit Source.Repo short-circuits config.repos)", obj.RelatedSubjects)
	}
}

func TestDeriveObjective_MalformedConfigYieldsEmptySubject(t *testing.T) {
	wf := prReviewInstance1005()
	wf.Spec.Config = []byte(`{"repos": [`)
	obj := DeriveObjective(wf, TriggerContext{Revision: "x", Source: "webhook"})
	if obj.PrimarySubject.Object != "" {
		t.Fatalf("primary subject = %+v, want empty (fail-soft; the wall renders unattributed)", obj.PrimarySubject)
	}
}

func TestRecordRunOutcome_ValidatedPhase(t *testing.T) {
	ctx := context.Background()
	c := newFakeClient(t)
	wf := wikiWorkflow()
	obj := DeriveObjective(wf, TriggerContext{Revision: "abc"})
	opts := ResolveOptions{Namespace: "harmostes", Owner: wf, Scheme: wfScheme(t)}
	a, _, _ := ResolveOrCreate(ctx, c, obj, opts)
	_ = RecordRunStarted(ctx, c, "harmostes", a.Name, "run-1")

	// A succeeded run carrying a deterministically-validated claim (ADR-0004
	// promotion) → AttemptPhaseValidated: the targeted state was confirmed by
	// a validator, completing the objective's reconciliation.
	env := v1alpha1.NodeResultEnvelope{
		NodeID: "gate-wiki", Status: v1alpha1.NodeResultStatusOK,
		Claims: []v1alpha1.Claim{{
			Type: "wiki.page.updated", Binding: "wiki", ExternalID: "Home",
			TrustClass: v1alpha1.ClaimTrustValidated, ValidatedBy: "gate-wiki",
		}},
	}
	_ = RecordRunOutcome(ctx, c, "harmostes", a.Name, RunOutcome{
		RunName: "run-1", Phase: "succeeded", Envelopes: []v1alpha1.NodeResultEnvelope{env},
	})
	got := getAttempt(t, ctx, c, a)
	if got.Status.Phase != v1alpha1.AttemptPhaseValidated {
		t.Errorf("succeeded + validated claim: phase = %q, want validated", got.Status.Phase)
	}
	if len(got.Status.NodeResults) != 1 || len(got.Status.NodeResults[0].Claims) != 1 {
		t.Errorf("validated claim envelope not recorded: %+v", got.Status.NodeResults)
	}
}

func TestRepoID(t *testing.T) {
	cases := map[string]string{
		"git@github.com:rezuscloud/signoz.git": "rezuscloud/signoz",
		"https://github.com/x/y":               "x/y",
		"https://github.com/x/y.git":           "x/y",
		"signoz-upstream":                      "signoz-upstream",
		"":                                     "",
	}
	for in, want := range cases {
		if got := RepoID(in); got != want {
			t.Errorf("RepoID(%q) = %q, want %q", in, got, want)
		}
	}
}

// ===========================================================================
// Identity + AttemptName — determinism + DNS-safety
// ===========================================================================

func TestIdentity_Deterministic(t *testing.T) {
	wf := wikiWorkflow()
	o1 := DeriveObjective(wf, TriggerContext{Revision: "abc"})
	o2 := DeriveObjective(wf, TriggerContext{Revision: "abc"})
	if Identity(o1) != Identity(o2) {
		t.Error("same input should yield same identity")
	}
	o3 := DeriveObjective(wf, TriggerContext{Revision: "def"})
	if Identity(o1) == Identity(o3) {
		t.Error("different targeted state should yield different identity")
	}
}

func TestAttemptName_DNSSafeAndDeterministic(t *testing.T) {
	wf := wikiWorkflow()
	obj := DeriveObjective(wf, TriggerContext{Revision: "abc"})
	name := AttemptName(wf.Name, Identity(obj))

	if len(name) > 63 {
		t.Errorf("name too long (%d): %s", len(name), name)
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			t.Errorf("name %q contains non-DNS char %q", name, r)
		}
	}
	if !strings.HasPrefix(name, "attempt-harmostes-") {
		t.Errorf("name should start with attempt-harmostes-: %s", name)
	}
	if got := AttemptName(wf.Name, Identity(obj)); got != name {
		t.Errorf("AttemptName not deterministic: %q vs %q", got, name)
	}
	obj2 := DeriveObjective(wf, TriggerContext{Revision: "def"})
	if AttemptName(wf.Name, Identity(obj2)) == name {
		t.Error("different identity should yield different name")
	}
}

// ===========================================================================
// ResolveOrCreate — new vs continue (dedup/merge)
// ===========================================================================

func TestResolveOrCreate_NewThenContinue(t *testing.T) {
	ctx := context.Background()
	c := newFakeClient(t)
	wf := wikiWorkflow()
	obj := DeriveObjective(wf, TriggerContext{Revision: "abc", Source: "webhook"})
	opts := ResolveOptions{Namespace: "harmostes", WorkflowRef: "harmostes/harmostes", Owner: wf, Scheme: wfScheme(t)}

	a1, created, err := ResolveOrCreate(ctx, c, obj, opts)
	if err != nil {
		t.Fatalf("first resolve: %v", err)
	}
	if !created {
		t.Error("first resolve should create")
	}
	if a1.Status.Phase != v1alpha1.AttemptPhaseReconciling {
		t.Errorf("new attempt phase = %q, want reconciling", a1.Status.Phase)
	}
	// A second trigger for the SAME objective continues the same Attempt.
	a2, created2, err := ResolveOrCreate(ctx, c, obj, opts)
	if err != nil {
		t.Fatalf("second resolve: %v", err)
	}
	if created2 {
		t.Error("second resolve should CONTINUE (not create)")
	}
	if a2.Name != a1.Name {
		t.Errorf("continue should return same attempt: %q vs %q", a2.Name, a1.Name)
	}
	// A different targeted state → a DISTINCT attempt.
	obj2 := DeriveObjective(wf, TriggerContext{Revision: "def", Source: "webhook"})
	a3, created3, _ := ResolveOrCreate(ctx, c, obj2, opts)
	if !created3 {
		t.Error("different objective should create a new attempt")
	}
	if a3.Name == a1.Name {
		t.Error("distinct objective must have a distinct name")
	}
}

// ===========================================================================
// RecordRunStarted + RecordRunOutcome
// ===========================================================================

func TestRecordRunStarted_UpsertsRun(t *testing.T) {
	ctx := context.Background()
	c := newFakeClient(t)
	wf := wikiWorkflow()
	obj := DeriveObjective(wf, TriggerContext{Revision: "abc"})
	opts := ResolveOptions{Namespace: "harmostes", Owner: wf, Scheme: wfScheme(t)}
	a, _, _ := ResolveOrCreate(ctx, c, obj, opts)

	if err := RecordRunStarted(ctx, c, "harmostes", a.Name, "harmostes-harmostes-abc"); err != nil {
		t.Fatalf("record started: %v", err)
	}
	got := getAttempt(t, ctx, c, a)
	if len(got.Status.Runs) != 1 || got.Status.Runs[0].Phase != "running" {
		t.Fatalf("expected one running run, got %+v", got.Status.Runs)
	}
	// Idempotent re-schedule of the same run updates, not duplicates.
	_ = RecordRunStarted(ctx, c, "harmostes", a.Name, "harmostes-harmostes-abc")
	got = getAttempt(t, ctx, c, a)
	if len(got.Status.Runs) != 1 {
		t.Errorf("re-schedule should upsert, got %d runs", len(got.Status.Runs))
	}
}

// #907: a deterministic attempt that already reached validated (its previous
// episode completed) must be RE-OPENED when a new episode of the same objective
// identity starts — the standing schedule attempt (fork weeklies) is the live
// shape. Without the re-open, a validated attempt could be GC'd out from under a
// run in flight, and the wall would render a running sync as done.
func TestRecordRunStarted_ReopensTerminalDeterministicAttempt(t *testing.T) {
	ctx := context.Background()
	c := newFakeClient(t)
	wf := wikiWorkflow()
	obj := DeriveObjective(wf, TriggerContext{Revision: "head"})
	opts := ResolveOptions{Namespace: "harmostes", Owner: wf, Scheme: wfScheme(t)}
	a, _, _ := ResolveOrCreate(ctx, c, obj, opts)

	_ = RecordRunStarted(ctx, c, "harmostes", a.Name, "run-1")
	if err := RecordRunOutcome(ctx, c, "harmostes", a.Name, RunOutcome{RunName: "run-1", Phase: "succeeded"}); err != nil {
		t.Fatalf("outcome: %v", err)
	}
	got := getAttempt(t, ctx, c, a)
	if got.Status.Phase != v1alpha1.AttemptPhaseValidated {
		t.Fatalf("episode 1 should land validated, got %q", got.Status.Phase)
	}

	_ = RecordRunStarted(ctx, c, "harmostes", a.Name, "run-2")
	got = getAttempt(t, ctx, c, a)
	if got.Status.Phase != v1alpha1.AttemptPhaseReconciling {
		t.Errorf("a new episode must re-open the phase: got %q, want reconciling", got.Status.Phase)
	}
	if got.Status.Runs[1].Phase != "running" {
		t.Errorf("episode 2 must record a running run: %+v", got.Status.Runs)
	}
	// And its outcome closes it again.
	_ = RecordRunOutcome(ctx, c, "harmostes", a.Name, RunOutcome{RunName: "run-2", Phase: "succeeded"})
	got = getAttempt(t, ctx, c, a)
	if got.Status.Phase != v1alpha1.AttemptPhaseValidated {
		t.Errorf("episode 2 should land validated again, got %q", got.Status.Phase)
	}
}

// A run that ended WITHOUT a terminal outcome (worker loss mid-run) stays
// "running" in the ledger. The reap's run-evidence clock (#874) is what bounds
// such a wedge — a never-ended run whose evidence ages past the window still
// reaps on its own clock.
func TestRecordRunStarted_RunningRunKeepsAttemptOpen(t *testing.T) {
	ctx := context.Background()
	c := newFakeClient(t)
	wf := wikiWorkflow()
	obj := DeriveObjective(wf, TriggerContext{Revision: "head"})
	opts := ResolveOptions{Namespace: "harmostes", Owner: wf, Scheme: wfScheme(t)}
	a, _, _ := ResolveOrCreate(ctx, c, obj, opts)

	_ = RecordRunStarted(ctx, c, "harmostes", a.Name, "run-1")
	_ = RecordRunOutcome(ctx, c, "harmostes", a.Name, RunOutcome{RunName: "run-1", Phase: "succeeded"})
	_ = RecordRunStarted(ctx, c, "harmostes", a.Name, "run-2") // episode 2 dies before its outcome lands
	got := getAttempt(t, ctx, c, a)
	if got.Status.Phase != v1alpha1.AttemptPhaseReconciling {
		t.Fatalf("a run in flight must keep the attempt open, got %q", got.Status.Phase)
	}
	if runPhase(got.Status.Runs, "run-2") != "running" {
		t.Fatalf("the wedged run must stay 'running' in the ledger: %+v", got.Status.Runs)
	}
	// Bounded: the reap still collects it once its evidence ages.
	if err := c.Get(ctx, client.ObjectKey{Namespace: "harmostes", Name: a.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.LastRunAt.IsZero() {
		t.Fatal("LastRunAt must carry the evidence clock the reap reads")
	}
}

// The reap's release leg is era-scoped: a gate era is released before the
// phase lands failed (the slot must not strand), a dispatch edge is not an era
// and gets no release stamp. #907: the fork class's Review is the edge.
func TestReapStuckAttemptsEraScopedRelease(t *testing.T) {
	ctx := context.Background()
	c := newFakeClient(t)
	const ns = "default"
	old := metav1.NewTime(time.Now().Add(-8 * 24 * time.Hour))
	mk := func(name string, claim *v1alpha1.ReviewClaimStatus) *v1alpha1.Attempt {
		at := &v1alpha1.Attempt{ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: ns, CreationTimestamp: old,
			Labels: map[string]string{"harmostes.dev/workflow": "wf"},
		}, Status: v1alpha1.AttemptStatus{Phase: v1alpha1.AttemptPhaseReconciling}}
		if claim != nil {
			at.Status.Review = claim
		}
		return at
	}
	now := metav1.Now()
	for _, at := range []*v1alpha1.Attempt{
		mk("gate-era", &v1alpha1.ReviewClaimStatus{PR: "github.com/tibrez/rhesadox#1", HeadSHA: "abc", ArmedSince: &now}),
		mk("edge-only", &v1alpha1.ReviewClaimStatus{DispatchedAt: &now, DispatchedJob: "job-1"}),
	} {
		if err := c.Create(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ReapStuckAttempts(ctx, c, ns, 7*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	var era, edge v1alpha1.Attempt
	if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "gate-era"}, &era); err != nil {
		t.Fatal(err)
	}
	if era.Status.Review == nil || !era.Status.Review.Released {
		t.Fatalf("a reaped GATE era must release its claim (slot hygiene), got %+v", era.Status.Review)
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "edge-only"}, &edge); err != nil {
		t.Fatal(err)
	}
	if edge.Status.Phase != v1alpha1.AttemptPhaseFailed {
		t.Fatalf("edge-only attempt must still land failed, got %q", edge.Status.Phase)
	}
	if edge.Status.Review != nil && edge.Status.Review.Released {
		t.Fatalf("the dispatch EDGE is not a claim — the reap must not stamp it released: %+v", edge.Status.Review)
	}
}

// A wake that decided not to run records phase "skipped" — the objective stays
// open. Terminalizing on a skip would close an objective nothing ever executed
// (the gate-waiting class, main.go's standdown path).
func TestRecordRunOutcome_SkippedKeepsAttemptOpen(t *testing.T) {
	ctx := context.Background()
	c := newFakeClient(t)
	wf := wikiWorkflow()
	obj := DeriveObjective(wf, TriggerContext{Revision: "abc"})
	opts := ResolveOptions{Namespace: "harmostes", Owner: wf, Scheme: wfScheme(t)}
	a, _, _ := ResolveOrCreate(ctx, c, obj, opts)
	_ = RecordRunStarted(ctx, c, "harmostes", a.Name, "run-1")
	if err := RecordRunOutcome(ctx, c, "harmostes", a.Name, RunOutcome{RunName: "run-1", Phase: "skipped", Message: "review-ready: waiting or stood down"}); err != nil {
		t.Fatalf("skipped outcome: %v", err)
	}
	got := getAttempt(t, ctx, c, a)
	if got.Status.Phase != v1alpha1.AttemptPhaseReconciling {
		t.Errorf("skipped run: phase = %q, want reconciling (nothing ran — nothing validated)", got.Status.Phase)
	}
	if runPhase(got.Status.Runs, "run-1") != "skipped" {
		t.Errorf("run record must carry the skip: %+v", got.Status.Runs)
	}
}

func TestRecordRunOutcome_PhaseMapping(t *testing.T) {
	ctx := context.Background()
	c := newFakeClient(t)
	wf := wikiWorkflow()
	obj := DeriveObjective(wf, TriggerContext{Revision: "abc"})
	opts := ResolveOptions{Namespace: "harmostes", Owner: wf, Scheme: wfScheme(t)}
	a, _, _ := ResolveOrCreate(ctx, c, obj, opts)
	_ = RecordRunStarted(ctx, c, "harmostes", a.Name, "run-1")

	// Failed run → attempt phase failed.
	_ = RecordRunOutcome(ctx, c, "harmostes", a.Name, RunOutcome{RunName: "run-1", Phase: "failed", Message: "gate red"})
	got := getAttempt(t, ctx, c, a)
	if got.Status.Phase != v1alpha1.AttemptPhaseFailed {
		t.Errorf("failed run: phase = %q, want failed", got.Status.Phase)
	}
	if runPhase(got.Status.Runs, "run-1") != "failed" {
		t.Errorf("failed run record phase wrong: %+v", got.Status.Runs)
	}

	// A later succeeded NON-review run → the attempt finalizes validated
	// (#907): the deterministic graph finished green; the singleton schedule
	// attempt must not read "reconciling" forever.
	_ = RecordRunOutcome(ctx, c, "harmostes", a.Name, RunOutcome{RunName: "run-2", Phase: "succeeded"})
	got = getAttempt(t, ctx, c, a)
	if got.Status.Phase != v1alpha1.AttemptPhaseValidated {
		t.Errorf("succeeded non-review run: phase = %q, want validated (#907)", got.Status.Phase)
	}
	if runPhase(got.Status.Runs, "run-2") != "succeeded" {
		t.Errorf("succeeded run record phase wrong: %+v", got.Status.Runs)
	}
}

// #907 the other half: the REVIEW class keeps its claimless successes at
// reconciling — the gate's claim release owns the terminal phase (a consumed
// verdict stamps validated, #569). Only the non-review class finalizes on its
// own runs.
func TestRecordRunOutcome_ReviewClassKeepsReconciling(t *testing.T) {
	ctx := context.Background()
	c := newFakeClient(t)
	wf := prReviewWorkflow()
	obj := DeriveObjective(wf, TriggerContext{Revision: "abc"})
	opts := ResolveOptions{Namespace: "harmostes", Owner: wf, Scheme: wfScheme(t)}
	a, _, _ := ResolveOrCreate(ctx, c, obj, opts)
	_ = RecordRunStarted(ctx, c, "harmostes", a.Name, "run-1")

	_ = RecordRunOutcome(ctx, c, "harmostes", a.Name, RunOutcome{RunName: "run-1", Phase: "succeeded", ReviewClass: true})
	got := getAttempt(t, ctx, c, a)
	if got.Status.Phase != v1alpha1.AttemptPhaseReconciling {
		t.Errorf("succeeded review-class run without a validated claim: phase = %q, want reconciling (the gate owns the terminal phase)", got.Status.Phase)
	}
}

func TestRecordRunOutcome_AppendsEnvelopesAndEvidence(t *testing.T) {
	ctx := context.Background()
	c := newFakeClient(t)
	wf := wikiWorkflow()
	obj := DeriveObjective(wf, TriggerContext{Revision: "abc"})
	opts := ResolveOptions{Namespace: "harmostes", Owner: wf, Scheme: wfScheme(t)}
	a, _, _ := ResolveOrCreate(ctx, c, obj, opts)

	env := v1alpha1.NodeResultEnvelope{
		NodeID: "deploy", Status: v1alpha1.NodeResultStatusOK,
		References: []v1alpha1.EvidenceReference{{Binding: "repo", Kind: "commit", Identifier: "sha1"}},
	}
	_ = RecordRunOutcome(ctx, c, "harmostes", a.Name, RunOutcome{RunName: "run-1", Phase: "succeeded", Envelopes: []v1alpha1.NodeResultEnvelope{env}})

	got := getAttempt(t, ctx, c, a)
	if len(got.Status.NodeResults) != 1 {
		t.Errorf("expected 1 envelope, got %d", len(got.Status.NodeResults))
	}
	if len(got.Status.Evidence) != 1 || got.Status.Evidence[0].Identifier != "sha1" {
		t.Errorf("evidence not appended: %+v", got.Status.Evidence)
	}
	// Re-recording the same evidence should not duplicate.
	_ = RecordRunOutcome(ctx, c, "harmostes", a.Name, RunOutcome{RunName: "run-2", Phase: "succeeded", Envelopes: []v1alpha1.NodeResultEnvelope{env}})
	got = getAttempt(t, ctx, c, a)
	if len(got.Status.Evidence) != 1 {
		t.Errorf("evidence should be deduped, got %d", len(got.Status.Evidence))
	}
}
