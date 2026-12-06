package ops

// Ops core tests: every operation against a fake k8s client, covering the
// contracts the surfaces rely on — sorting, trigger-pending semantics,
// not-found sentinels, recycled-pod log behavior, compaction math.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/tibrezus/harmostes/api/v1alpha1"
)

const testNS = "fleet"

// stubLogFetcher returns a canned log body; records requested tails.
type stubLogFetcher struct {
	text  string
	tails []int64
}

func (s *stubLogFetcher) Logs(_ context.Context, _, _, _ string, tail int64) (string, error) {
	s.tails = append(s.tails, tail)
	return s.text, nil
}

// fixture builds a fake-backed Core with: a consumed-trigger workflow, an
// armed-trigger workflow, a terminal attempt (with compaction), a
// reconciling attempt, a live run pod, and two templates.
func fixture(t *testing.T) *Core {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	objs := []client.Object{
		// consumed trigger: annotation gone, lastProcessedRevision recorded
		&v1alpha1.Workflow{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "wf-a",
				Namespace:         testNS,
				CreationTimestamp: metav1.NewTime(time.Now().Add(-48 * time.Hour)),
				Labels:            map[string]string{v1alpha1.OwnerLabel: "tib"},
			},
			Spec: v1alpha1.WorkflowSpec{
				TemplateRef: "fork-maintenance",
				Source:      v1alpha1.SourceSpec{Kind: "git"},
			},
			Status: v1alpha1.WorkflowStatus{
				GateStatus:            "green",
				LastProcessedRevision: "manual-111",
				LastRunAt:             metav1.NewTime(time.Now().Add(-2 * time.Hour)),
			},
		},

		// armed trigger: annotation still present; graph mode
		&v1alpha1.Workflow{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "wf-b",
				Namespace:         testNS,
				CreationTimestamp: metav1.NewTime(time.Now().Add(-1 * time.Hour)),
				Annotations:       map[string]string{v1alpha1.TriggerRevisionAnnotation: "manual-222"},
			},
			Spec: v1alpha1.WorkflowSpec{
				Source: v1alpha1.SourceSpec{Kind: "webhook"},
				Graph:  &v1alpha1.GraphSpec{},
			},
		},

		// attempt: terminal, with compaction history
		&v1alpha1.Attempt{
			ObjectMeta: metav1.ObjectMeta{Name: "att-old", Namespace: testNS},
			Spec: v1alpha1.AttemptSpec{
				WorkflowRef: testNS + "/wf-a",
				Owner:       "tib",
				Objective: v1alpha1.ObjectiveSpec{
					Kind:           "fork-sync",
					PrimarySubject: v1alpha1.Subject{Binding: "github", Object: "rezusforks/x"},
					DesiredOutcome: "row in sync",
					TargetedState:  "head=abc123",
				},
			},
			Status: v1alpha1.AttemptStatus{
				Phase:   v1alpha1.AttemptPhaseValidated,
				Message: "row synced",
				Runs: []v1alpha1.RunRecord{
					{Name: "att-old-run1", Phase: "succeeded",
						StartedAt: metav1.NewTime(time.Now().Add(-3 * time.Hour)),
						EndedAt:   metav1.NewTime(time.Now().Add(-2 * time.Hour))},
				},
				NodeResults: []v1alpha1.NodeResultEnvelope{
					{NodeID: "prepare", RunID: "att-old-run1", Status: "ok", Summary: "workspace ready"},
					{NodeID: "agent", RunID: "att-old-run1", Status: "ok", Summary: "sync validated"},
				},
				CompactedRuns:        4,
				CompactedNodeResults: 9,
				CompactedThrough:     metav1.NewTime(time.Now().Add(-30 * 24 * time.Hour)),
				LastRunAt:            metav1.NewTime(time.Now().Add(-2 * time.Hour)),
			},
		},

		// attempt: still reconciling, bare workflowRef (no namespace prefix)
		&v1alpha1.Attempt{
			ObjectMeta: metav1.ObjectMeta{Name: "att-live", Namespace: testNS},
			Spec: v1alpha1.AttemptSpec{
				WorkflowRef: "wf-b",
				Objective:   v1alpha1.ObjectiveSpec{Kind: "release"},
			},
			Status: v1alpha1.AttemptStatus{Phase: v1alpha1.AttemptPhaseReconciling},
		},

		// live pod for att-old-run1 (recycled-pod test relies on absence)
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "att-old-run1",
				Namespace: testNS,
				Labels:    map[string]string{v1alpha1.AttemptLabel: "att-old"},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{
				{Name: "sidecar", Image: "x"},
				{Name: "run", Image: "worker"},
			}},
			Status: corev1.PodStatus{
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "run",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						ExitCode: 3,
					}},
				}},
			},
		},

		// templates: deliberately unsorted by name
		&v1alpha1.WorkflowTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: "zebra-t", Namespace: testNS},
			Spec: v1alpha1.WorkflowTemplateSpec{
				Description: "later",
				Prepare:     v1alpha1.PrepareSpec{Plugin: v1alpha1.PluginRef{Name: "p-zebra"}},
				Agent:       v1alpha1.AgentSpec{Model: "litellm/test/m"},
			},
		},
		&v1alpha1.WorkflowTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-t", Namespace: testNS},
			Spec: v1alpha1.WorkflowTemplateSpec{
				Description: "first",
				Prepare:     v1alpha1.PrepareSpec{Plugin: v1alpha1.PluginRef{Name: "p-alpha"}},
				Agent:       v1alpha1.AgentSpec{Skill: "skills/sync/SKILL.md"},
				Deploy:      v1alpha1.DeploySpec{Plugin: v1alpha1.PluginRef{Name: "d-alpha"}},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return NewWithClient(c, testNS, &stubLogFetcher{text: "LOG LINE 1\nLOG LINE 2\n"})
}

func TestListWorkflowsSortedAndPending(t *testing.T) {
	core := fixture(t)
	ws, err := core.ListWorkflows(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 2 || ws[0].Name != "wf-a" || ws[1].Name != "wf-b" {
		t.Fatalf("want sorted [wf-a wf-b], got %+v", names(ws))
	}
	if ws[0].TriggerPending {
		t.Error("wf-a consumed its trigger: pending must be false")
	}
	if !ws[1].TriggerPending {
		t.Error("wf-b carries an armed annotation: pending must be true")
	}
	if ws[0].Mode != "declarative" || ws[1].Mode != "graph" {
		t.Errorf("mode: got %q / %q, want declarative / graph", ws[0].Mode, ws[1].Mode)
	}
}

func TestTriggerWorkflow(t *testing.T) {
	core := fixture(t)
	ctx := context.Background()
	rev1, err := core.TriggerWorkflow(ctx, "wf-a")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rev1, "manual-") {
		t.Fatalf("revision %q lacks the manual- prefix", rev1)
	}
	rev2, err := core.TriggerWorkflow(ctx, "wf-a")
	if err != nil {
		t.Fatal(err)
	}
	if rev1 == rev2 {
		t.Fatalf("two triggers in quick succession must differ, got %q twice", rev1)
	}
	// the annotation must actually be on the object
	w, err := core.GetWorkflow(ctx, "wf-a")
	if err != nil {
		t.Fatal(err)
	}
	if !w.TriggerPending {
		t.Error("freshly triggered workflow must show triggerPending")
	}
	// trigger a missing workflow → sentinel
	if _, err := core.TriggerWorkflow(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestListAttemptsFilterAndOrder(t *testing.T) {
	core := fixture(t)
	ctx := context.Background()
	all, err := core.ListAttempts(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("want 2 attempts, got %d", len(all))
	}
	if all[0].Name != "att-old" {
		t.Errorf("newest activity first: got %s first", all[0].Name)
	}
	if all[0].TotalRuns != 5 { // 1 live + 4 compacted
		t.Errorf("total runs must include compacted: got %d, want 5", all[0].TotalRuns)
	}
	// bare workflowRef resolves without a namespace prefix
	if all[1].Workflow != "wf-b" {
		t.Errorf("bare ref: got workflow %q, want wf-b", all[1].Workflow)
	}
	filtered, err := core.ListAttempts(ctx, "wf-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 1 || filtered[0].Name != "att-old" {
		t.Fatalf("filter by workflow: got %+v", filtered)
	}
}

func TestGetAttemptDetailAndCompaction(t *testing.T) {
	core := fixture(t)
	d, err := core.GetAttempt(context.Background(), "att-old")
	if err != nil {
		t.Fatal(err)
	}
	if d.PrimarySubject != "github/rezusforks/x" {
		t.Errorf("primary subject: got %q", d.PrimarySubject)
	}
	if len(d.Runs) != 1 || len(d.Nodes) != 2 || d.Evidence != 0 {
		t.Errorf("runs/nodes/evidence: %d/%d/%d", len(d.Runs), len(d.Nodes), d.Evidence)
	}
	if d.CompactedNote == "" {
		t.Error("compacted history must be disclosed, not silently dropped")
	}
	if _, err := core.GetAttempt(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestWaitAttempt(t *testing.T) {
	core := fixture(t)
	ctx := context.Background()

	// terminal attempt: returns immediately
	d, err := core.WaitAttempt(ctx, "att-old", time.Second, time.Millisecond)
	if err != nil || d.Phase != v1alpha1.AttemptPhaseValidated {
		t.Fatalf("terminal wait: %v %s", err, d.Phase)
	}

	// non-terminal: timeout carries the phase, is an error
	_, err = core.WaitAttempt(ctx, "att-live", 30*time.Millisecond, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "reconciling") {
		t.Fatalf("timeout must name the stuck phase, got %v", err)
	}
}

func TestAttemptLogs(t *testing.T) {
	core := fixture(t)
	log := core.log.(*stubLogFetcher)
	ctx := context.Background()

	lr, err := core.AttemptLogs(ctx, "att-old", "att-old-run1", 200)
	if err != nil {
		t.Fatal(err)
	}
	if lr.PodGone {
		t.Error("live pod: podGone must be false")
	}
	if lr.Container != "run" {
		t.Errorf("container resolution: got %q, want run", lr.Container)
	}
	if lr.ExitCode == nil || *lr.ExitCode != 3 {
		t.Errorf("exit code: got %v, want 3", lr.ExitCode)
	}
	if !strings.Contains(lr.Text, "LOG LINE 2") {
		t.Errorf("log text missing: %q", lr.Text)
	}
	if len(log.tails) != 1 || log.tails[0] != 200 {
		t.Errorf("tail must reach the log client: %+v", log.tails)
	}

	// forged run name never reaches pod logs
	_, err = core.AttemptLogs(ctx, "att-old", "att-forged", 10)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("forged run: want ErrNotFound, got %v", err)
	}

	// att-live has no recorded runs — AttemptLogs requires the run to be
	// recorded on the attempt (TestAttemptLogsRecycledPod covers pod-gone).
}

func TestAttemptLogsRecycledPod(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	att := &v1alpha1.Attempt{
		ObjectMeta: metav1.ObjectMeta{Name: "att-gone", Namespace: testNS},
		Spec:       v1alpha1.AttemptSpec{WorkflowRef: testNS + "/wf-a"},
		Status: v1alpha1.AttemptStatus{
			Phase: v1alpha1.AttemptPhaseValidated,
			Runs: []v1alpha1.RunRecord{
				{Name: "gone-run", Phase: "succeeded",
					StartedAt: metav1.NewTime(time.Now().Add(-time.Hour)),
					EndedAt:   metav1.NewTime(time.Now().Add(-50 * time.Minute))},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(att).Build()
	core := NewWithClient(c, testNS, &stubLogFetcher{text: "should not be read"})

	lr, err := core.AttemptLogs(context.Background(), "att-gone", "gone-run", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !lr.PodGone || lr.Note == "" {
		t.Errorf("recycled pod: want podGone+note, got %+v", lr)
	}
	if lr.Text != "" {
		t.Errorf("no pod → no log text, got %q", lr.Text)
	}
}

func TestListTemplates(t *testing.T) {
	core := fixture(t)
	ts, err := core.ListTemplates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 2 || ts[0].Name != "alpha-t" {
		t.Fatalf("templates sorted by name: %+v", ts)
	}
	if ts[0].Agent != "skills/sync/SKILL.md" {
		t.Errorf("skill preferred for agent identity: got %q", ts[0].Agent)
	}
	if ts[1].Agent != "litellm/test/m" {
		t.Errorf("model fallback for agent identity: got %q", ts[1].Agent)
	}
}

func names(ws []WorkflowSummary) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.Name
	}
	return out
}

func TestWaitFailedTerminal(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	att := &v1alpha1.Attempt{
		ObjectMeta: metav1.ObjectMeta{Name: "att-fail", Namespace: testNS},
		Spec:       v1alpha1.AttemptSpec{WorkflowRef: testNS + "/wf-a"},
		Status: v1alpha1.AttemptStatus{
			Phase:   v1alpha1.AttemptPhaseFailed,
			Message: "gate red after max fixes",
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(att).Build()
	core := NewWithClient(c, testNS, &stubLogFetcher{})

	d, err := core.WaitAttempt(context.Background(), "att-fail", time.Second, time.Millisecond)
	if err != nil || d.Phase != v1alpha1.AttemptPhaseFailed {
		t.Fatalf("failed must be terminal: err=%v phase=%s", err, d.Phase)
	}
}

func TestAttemptLogsSelectsNamedRun(t *testing.T) {
	// an attempt can carry several run pods over its life; the requested
	// run's OWN pod must be selected — a wrong run's exit code (or logs)
	// is a lie the operator repeats.
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	mkPod := func(name string, exit int32) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: testNS,
				Labels:    map[string]string{v1alpha1.AttemptLabel: "att-multi"},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "run", Image: "worker"}}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
				Name:  "run",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exit}},
			}}},
		}
	}
	att := &v1alpha1.Attempt{
		ObjectMeta: metav1.ObjectMeta{Name: "att-multi", Namespace: testNS},
		Spec:       v1alpha1.AttemptSpec{WorkflowRef: testNS + "/wf-a"},
		Status: v1alpha1.AttemptStatus{
			Phase: v1alpha1.AttemptPhaseFailed,
			Runs: []v1alpha1.RunRecord{
				{Name: "multi-run0", Phase: "failed"},
				{Name: "multi-run1", Phase: "failed"},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(att, mkPod("multi-run0", 0), mkPod("multi-run1", 7)).Build()
	core := NewWithClient(c, testNS, &stubLogFetcher{})

	lr, err := core.AttemptLogs(context.Background(), "att-multi", "multi-run1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if lr.Pod != "multi-run1" {
		t.Fatalf("selected pod %q, want multi-run1 (the named run's OWN pod)", lr.Pod)
	}
	if lr.ExitCode == nil || *lr.ExitCode != 7 {
		t.Fatalf("exit code from the named run's pod: got %v, want 7", lr.ExitCode)
	}
}
