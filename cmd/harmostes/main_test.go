package main

// CLI dispatch tests: a fake-backed core injected through the same
// coreFactory seam main uses; output assertions on tables and JSON.

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/tibrezus/harmostes/api/v1alpha1"
	"github.com/tibrezus/harmostes/internal/ops"
)

// testCore builds the fake-backed core the CLI tests run against.
func testCore(t *testing.T) *ops.Core {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	wf := &v1alpha1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "wf-x",
			Namespace:         "fleet",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-3 * time.Hour)),
			Labels:            map[string]string{v1alpha1.OwnerLabel: "tib"},
		},
		Spec: v1alpha1.WorkflowSpec{
			TemplateRef: "fork-maintenance",
			Source:      v1alpha1.SourceSpec{Kind: "git"},
		},
		Status: v1alpha1.WorkflowStatus{GateStatus: "green", LastProcessedRevision: "manual-1"},
	}
	att := &v1alpha1.Attempt{
		ObjectMeta: metav1.ObjectMeta{Name: "att-x", Namespace: "fleet"},
		Spec:       v1alpha1.AttemptSpec{WorkflowRef: "fleet/wf-x", Objective: v1alpha1.ObjectiveSpec{Kind: "fork-sync"}},
		Status: v1alpha1.AttemptStatus{
			Phase: v1alpha1.AttemptPhaseValidated,
			Runs: []v1alpha1.RunRecord{
				{Name: "att-x-run1", Phase: "succeeded",
					StartedAt: metav1.NewTime(time.Now().Add(-time.Hour)),
					EndedAt:   metav1.NewTime(time.Now().Add(-30 * time.Minute))},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(wf, att).Build()
	return ops.NewWithClient(c, "fleet", &stubLogsOK{})
}

type stubLogsOK struct{}

func (stubLogsOK) Logs(context.Context, string, string, string, int64) (string, error) {
	return "hello from the run container\n", nil
}

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), args, &out, &errb, func(cfg ops.Config) (*ops.Core, error) {
		return testCore(t), nil
	})
	return code, out.String(), errb.String()
}

func TestUsageAndVersion(t *testing.T) {
	if code, _, err := runCLI(t); code != 2 || !strings.Contains(err, "Commands:") {
		t.Errorf("bare invocation: code=%d err=%q", code, err)
	}
	if code, out, _ := runCLI(t, "version"); code != 0 || !strings.Contains(out, "harmostes") {
		t.Errorf("version: code=%d out=%q", code, out)
	}
	if code, _, err := runCLI(t, "bogus"); code != 2 || !strings.Contains(err, "unknown command") {
		t.Errorf("unknown: code=%d err=%q", code, err)
	}
}

func TestWorkflowCommands(t *testing.T) {
	code, out, _ := runCLI(t, "workflow", "list")
	if code != 0 {
		t.Fatalf("workflow list: %d", code)
	}
	if !strings.Contains(out, "NAME") || !strings.Contains(out, "wf-x") {
		t.Errorf("table missing headers/name: %q", out)
	}

	code, out, _ = runCLI(t, "workflow", "list", "-o", "json")
	if code != 0 {
		t.Fatalf("workflow list json: %d", code)
	}
	var ws []ops.WorkflowSummary
	if err := json.Unmarshal([]byte(out), &ws); err != nil || len(ws) != 1 || ws[0].Name != "wf-x" {
		t.Errorf("json roundtrip: %v %+v", err, ws)
	}

	code, out, _ = runCLI(t, "workflow", "get", "wf-x")
	if code != 0 || !strings.Contains(out, "gate:") || !strings.Contains(out, "green") {
		t.Errorf("workflow get: code=%d out=%q", code, out)
	}

	code, _, err := runCLI(t, "workflow", "get", "missing")
	if code != 1 || !strings.Contains(err, "not found") {
		t.Errorf("missing workflow: code=%d err=%q", code, err)
	}

	code, out, _ = runCLI(t, "workflow", "trigger", "wf-x")
	if code != 0 || !strings.Contains(out, "trigger armed") || !strings.Contains(out, "manual-") {
		t.Errorf("trigger: code=%d out=%q", code, out)
	}
}

func TestAttemptCommands(t *testing.T) {
	code, out, _ := runCLI(t, "attempt", "list")
	if code != 0 || !strings.Contains(out, "att-x") || !strings.Contains(out, "wf-x") {
		t.Errorf("attempt list: code=%d out=%q", code, out)
	}

	code, out, _ = runCLI(t, "attempt", "get", "att-x")
	if code != 0 || !strings.Contains(out, "att-x-run1") || !strings.Contains(out, "validated") {
		t.Errorf("attempt get: code=%d out=%q", code, out)
	}

	// logs against an unrecorded run → clean not-found
	code, _, err := runCLI(t, "attempt", "logs", "att-x", "no-such-run")
	if code != 1 || !strings.Contains(err, "not recorded") {
		t.Errorf("forged run: code=%d err=%q", code, err)
	}

	// wait on a terminal attempt returns immediately
	code, out, _ = runCLI(t, "attempt", "wait", "att-x", "--timeout", "2s", "--interval", "10ms")
	if code != 0 || !strings.Contains(out, "att-x: validated") {
		t.Errorf("attempt wait: code=%d out=%q", code, out)
	}

	// wait on a missing attempt → not found
	code, _, err = runCLI(t, "attempt", "wait", "ghost", "--timeout", "100ms")
	if code != 1 || !strings.Contains(err, "not found") {
		t.Errorf("wait missing: code=%d err=%q", code, err)
	}
}

func TestTemplateList(t *testing.T) {
	code, out, _ := runCLI(t, "template", "list")
	if code != 0 || !strings.Contains(out, "NAME") {
		t.Errorf("template list: code=%d out=%q", code, out)
	}
}
