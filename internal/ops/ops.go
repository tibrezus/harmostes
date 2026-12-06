// Package ops is the harmostes operations core: typed, kubeconfig-backed
// operations over Workflows, Attempts, and WorkflowTemplates (issue #996,
// ADR-0024).
//
// One implementation, three surfaces: the `harmostes` CLI renders these
// summaries as tables or JSON; the `harmostes mcp` server serves them as
// MCP tools; the agent skill documents both. The summaries — not the CRD
// structs — are the stable surface contract: CLI and MCP schemas stay put
// while the CRDs evolve.
//
// Bounds respected (AGENTS.md): the core adds no decision values (models,
// windows, budgets stay in k8s-config); it is kubeconfig-driven only —
// no Dapr, no timeline store, no in-cluster identity (a laptop tool
// reads what its kubeconfig can see, nothing more).
package ops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientcmd "k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/tibrezus/harmostes/api/v1alpha1"
	"github.com/tibrezus/harmostes/internal/k8s"
)

// ErrNotFound is returned (wrapped, with the object kind and name) when a
// named object does not exist. Callers match with errors.Is.
var ErrNotFound = errors.New("not found")

// Wait bounds for WaitAttempt. Interface defaults, not fleet decisions:
// the CLI flags --timeout/--interval override them per invocation.
const (
	DefaultWaitTimeout = 30 * time.Minute
	DefaultWaitPoll    = 3 * time.Second
)

// Config selects the cluster connection. Empty Kubeconfig/Context defer to
// the ambient kubeconfig ($KUBECONFIG, ~/.kube/config); empty Namespace
// defers to the context's namespace. Nothing is defaulted to a deployment
// value — the caller (or their kubeconfig) decides.
type Config struct {
	Kubeconfig string
	Context    string
	Namespace  string
}

// Core is the operations core. Construct with New (real cluster) or
// NewWithClient (tests / alternate transports).
type Core struct {
	c   client.Client
	ns  string
	log k8s.PodLogClient
}

// New builds a Core from the ambient kubeconfig (Config selects overrides)
// and a clientset-backed pod-log reader.
func New(cfg Config) (*Core, error) {
	loading := clientcmd.NewDefaultClientConfigLoadingRules() // $KUBECONFIG, then ~/.kube/config
	if cfg.Kubeconfig != "" {
		loading.ExplicitPath = cfg.Kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{CurrentContext: cfg.Context}
	kcc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loading, overrides)

	restCfg, err := kcc.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig: %w", err)
	}
	ns := cfg.Namespace
	if ns == "" {
		kubens, _, err := kcc.Namespace()
		if err != nil {
			return nil, fmt.Errorf("resolve namespace: %w", err)
		}
		ns = kubens
	}

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	c, err := client.New(restCfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("build client: %w", err)
	}

	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("build clientset: %w", err)
	}
	log := k8s.ClientsetPodLogs{GetLogs: func(ctx context.Context, namespace, podName, container string, tail int64) (string, error) {
		opts := &corev1.PodLogOptions{Container: container}
		if tail > 0 {
			opts.TailLines = &tail
		}
		out, err := cs.CoreV1().Pods(namespace).GetLogs(podName, opts).DoRaw(ctx)
		return string(out), err
	}}

	return &Core{c: c, ns: ns, log: log}, nil
}

// NewWithClient is the test/alternate-transport constructor: a Core over an
// explicit client (fake in unit tests) and log reader.
func NewWithClient(c client.Client, namespace string, log k8s.PodLogClient) *Core {
	return &Core{c: c, ns: namespace, log: log}
}

// Namespace is the namespace every un-namespaced operation runs against.
func (co *Core) Namespace() string { return co.ns }

// ---------------------------------------------------------------------------
// Summaries — the surface contract (CLI tables/JSON, MCP tool output).
// ---------------------------------------------------------------------------

// WorkflowSummary is one Workflow instance as the surfaces show it.
type WorkflowSummary struct {
	Name        string `json:"name"`
	Owner       string `json:"owner,omitempty"`
	TemplateRef string `json:"templateRef,omitempty"`
	Source      string `json:"source,omitempty"`
	Mode        string `json:"mode"` // graph | declarative
	GateStatus  string `json:"gateStatus,omitempty"`
	Message     string `json:"message,omitempty"`
	LastRunAt   string `json:"lastRunAt,omitempty"` // RFC3339, empty if never run
	// TriggerPending is true while a trigger-revision annotation sits on the
	// Workflow unconsumed — the "did my trigger land?" answer without
	// scraping annotations by hand.
	TriggerPending bool   `json:"triggerPending"`
	LastRevision   string `json:"lastProcessedRevision,omitempty"`
	Age            string `json:"age"`
}

// AttemptSummary is one Attempt as the surfaces show it in lists.
type AttemptSummary struct {
	Name          string `json:"name"`
	Workflow      string `json:"workflow"` // bare name (namespace lives in Core)
	Phase         string `json:"phase,omitempty"`
	ObjectiveKind string `json:"objectiveKind,omitempty"`
	TargetedState string `json:"targetedState,omitempty"`
	Message       string `json:"message,omitempty"`
	TotalRuns     int    `json:"totalRuns"` // live tail + compacted (#289)
	LastRunAt     string `json:"lastRunAt,omitempty"`
	CreatedAt     string `json:"createdAt,omitempty"`
}

// AttemptDetail is an Attempt with its recorded runs and node envelopes.
type AttemptDetail struct {
	AttemptSummary
	Owner          string        `json:"owner,omitempty"`
	DesiredOutcome string        `json:"desiredOutcome,omitempty"`
	PrimarySubject string        `json:"primarySubject,omitempty"` // binding/object
	Runs           []RunSummary  `json:"runs,omitempty"`
	Nodes          []NodeSummary `json:"nodes,omitempty"`
	Evidence       int           `json:"evidence"`
	CompactedNote  string        `json:"compactedNote,omitempty"`
}

// RunSummary is one recorded run of an attempt.
type RunSummary struct {
	Name      string `json:"name"`
	Phase     string `json:"phase,omitempty"`
	StartedAt string `json:"startedAt,omitempty"`
	EndedAt   string `json:"endedAt,omitempty"`
}

// NodeSummary is one node-result envelope (the CR ledger tail — ADR-0005).
type NodeSummary struct {
	NodeID  string `json:"nodeID"`
	RunID   string `json:"runID,omitempty"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
}

// TemplateSummary is one WorkflowTemplate as the surfaces show it.
type TemplateSummary struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Prepare     string `json:"prepare,omitempty"`
	Agent       string `json:"agent,omitempty"`
	Deploy      string `json:"deploy,omitempty"`
	Age         string `json:"age"`
}

// LogResult is a run-log snapshot. A recycled pod (the normal terminal
// state under Job-per-attempt) yields PodGone — the session transcript
// persists in the state store, so the note points there.
type LogResult struct {
	Attempt   string `json:"attempt"`
	Run       string `json:"run"`
	Pod       string `json:"pod,omitempty"`
	Container string `json:"container,omitempty"`
	Tail      int64  `json:"tail"`
	Text      string `json:"text,omitempty"`
	PodGone   bool   `json:"podGone"`
	ExitCode  *int32 `json:"exitCode,omitempty"`
	Note      string `json:"note,omitempty"`
}

// ---------------------------------------------------------------------------
// Workflows
// ---------------------------------------------------------------------------

// ListWorkflows lists Workflow instances in the core's namespace, sorted
// by name.
func (co *Core) ListWorkflows(ctx context.Context) ([]WorkflowSummary, error) {
	var list v1alpha1.WorkflowList
	if err := co.c.List(ctx, &list, client.InNamespace(co.ns)); err != nil {
		return nil, fmt.Errorf("list workflows: %w", err)
	}
	out := make([]WorkflowSummary, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, workflowSummary(&list.Items[i]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetWorkflow returns one Workflow's summary.
func (co *Core) GetWorkflow(ctx context.Context, name string) (*WorkflowSummary, error) {
	var wf v1alpha1.Workflow
	if err := co.c.Get(ctx, client.ObjectKey{Namespace: co.ns, Name: name}, &wf); err != nil {
		return nil, co.wrapNotFound("workflow", name, err)
	}
	s := workflowSummary(&wf)
	return &s, nil
}

// TriggerWorkflow arms a manual trigger: it patches the controller's
// trigger-revision annotation with a fresh unique value (UnixNano — two
// triggers in the same second must still both fire). The controller
// consumes the annotation (wakes, records the revision, deletes it), so
// WorkflowSummary.TriggerPending clears when the wake has landed.
func (co *Core) TriggerWorkflow(ctx context.Context, name string) (string, error) {
	revision := fmt.Sprintf("manual-%d", time.Now().UnixNano())
	err := retryPatch(ctx, co.c, co.ns, name, func(wf *v1alpha1.Workflow) {
		if wf.Annotations == nil {
			wf.Annotations = map[string]string{}
		}
		wf.Annotations[v1alpha1.TriggerRevisionAnnotation] = revision
	})
	if err != nil {
		return "", err
	}
	return revision, nil
}

// ---------------------------------------------------------------------------
// Attempts
// ---------------------------------------------------------------------------

// ListAttempts lists attempts in the core's namespace, newest activity
// first. Empty workflow selects all.
func (co *Core) ListAttempts(ctx context.Context, workflow string) ([]AttemptSummary, error) {
	var list v1alpha1.AttemptList
	if err := co.c.List(ctx, &list, client.InNamespace(co.ns)); err != nil {
		return nil, fmt.Errorf("list attempts: %w", err)
	}
	out := make([]AttemptSummary, 0, len(list.Items))
	for i := range list.Items {
		att := &list.Items[i]
		if workflow != "" && attemptWorkflow(att) != workflow {
			continue
		}
		out = append(out, attemptSummary(att))
	}
	sort.Slice(out, func(i, j int) bool {
		ti, tj := out[i].LastRunAt, out[j].LastRunAt
		if ti != tj {
			return ti > tj // RFC3339 sorts lexically
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// GetAttempt returns one attempt with runs and node envelopes.
func (co *Core) GetAttempt(ctx context.Context, name string) (*AttemptDetail, error) {
	var att v1alpha1.Attempt
	if err := co.c.Get(ctx, client.ObjectKey{Namespace: co.ns, Name: name}, &att); err != nil {
		return nil, co.wrapNotFound("attempt", name, err)
	}
	d := AttemptDetail{AttemptSummary: attemptSummary(&att)}
	d.Owner = att.Spec.Owner
	d.DesiredOutcome = att.Spec.Objective.DesiredOutcome
	if s := att.Spec.Objective.PrimarySubject; s.Binding != "" || s.Object != "" {
		d.PrimarySubject = s.Binding + "/" + s.Object
	}
	for _, r := range att.Status.Runs {
		d.Runs = append(d.Runs, RunSummary{
			Name:      r.Name,
			Phase:     r.Phase,
			StartedAt: rfc3339(r.StartedAt),
			EndedAt:   rfc3339(r.EndedAt),
		})
	}
	for _, n := range att.Status.NodeResults {
		d.Nodes = append(d.Nodes, NodeSummary{NodeID: n.NodeID, RunID: n.RunID, Status: n.Status, Summary: oneLine(n.Summary)})
	}
	d.Evidence = len(att.Status.Evidence)
	if n := att.Status.CompactedRuns; n > 0 {
		d.CompactedNote = fmt.Sprintf("history compacted: %d run(s), %d node envelope(s) before %s — the timeline store bridges ~7 days beyond it (ADR-0005)",
			n, att.Status.CompactedNodeResults, rfc3339(att.Status.CompactedThrough))
	}
	return &d, nil
}

// WaitAttempt polls until the attempt reaches a terminal phase (validated,
// superseded, failed) or the timeout elapses. Returns the final detail.
func (co *Core) WaitAttempt(ctx context.Context, name string, timeout, poll time.Duration) (*AttemptDetail, error) {
	if poll <= 0 {
		poll = DefaultWaitPoll
	}
	if timeout <= 0 {
		timeout = DefaultWaitTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		d, err := co.GetAttempt(ctx, name)
		if err != nil {
			return nil, err
		}
		if v1alpha1.AttemptTerminalPhase(d.Phase) {
			return d, nil
		}
		if time.Now().After(deadline) {
			return d, fmt.Errorf("attempt %q still %q after %s (poll %s)", name, d.Phase, timeout, poll)
		}
		select {
		case <-ctx.Done():
			return d, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// AttemptLogs snapshots a run's log tail. A run without a live pod is a
// recycled pod (Job-per-attempt GC): PodGone=true, and the note points at
// the durable session transcript.
func (co *Core) AttemptLogs(ctx context.Context, attempt, run string, tail int64) (*LogResult, error) {
	res := &LogResult{Attempt: attempt, Run: run, Tail: tail}
	var att v1alpha1.Attempt
	if err := co.c.Get(ctx, client.ObjectKey{Namespace: co.ns, Name: attempt}, &att); err != nil {
		return nil, co.wrapNotFound("attempt", attempt, err)
	}
	known := false
	for _, r := range att.Status.Runs {
		if r.Name == run {
			known = true
			break
		}
	}
	if !known {
		return nil, fmt.Errorf("%w: run %q is not recorded on attempt %q (forged names never reach pod logs)", ErrNotFound, run, attempt)
	}
	pod, err := k8s.AttemptPod(ctx, co.c, co.ns, attempt, run)
	if err != nil {
		return nil, err
	}
	if pod == nil {
		res.PodGone = true
		res.Note = "pod recycled (Job-per-attempt GC); the session transcript persists in the state store — use the UI run drawer to read it"
		return res, nil
	}
	res.Pod = pod.Name
	res.Container = k8s.ResolveContainer(pod)
	res.ExitCode = k8s.PodExitCode(pod)
	text, err := co.log.Logs(ctx, co.ns, pod.Name, res.Container, tail)
	if err != nil {
		return nil, fmt.Errorf("fetch logs for pod %s: %w", pod.Name, err)
	}
	res.Text = text
	return res, nil
}

// ---------------------------------------------------------------------------
// Templates
// ---------------------------------------------------------------------------

// ListTemplates lists WorkflowTemplates in the core's namespace, sorted by
// name.
func (co *Core) ListTemplates(ctx context.Context) ([]TemplateSummary, error) {
	var list v1alpha1.WorkflowTemplateList
	if err := co.c.List(ctx, &list, client.InNamespace(co.ns)); err != nil {
		return nil, fmt.Errorf("list templates: %w", err)
	}
	out := make([]TemplateSummary, 0, len(list.Items))
	for i := range list.Items {
		t := &list.Items[i]
		out = append(out, TemplateSummary{
			Name:        t.Name,
			Description: t.Spec.Description,
			Prepare:     t.Spec.Prepare.Plugin.Name,
			Agent:       agentLabel(t.Spec.Agent),
			Deploy:      t.Spec.Deploy.Plugin.Name,
			Age:         age(time.Since(t.CreationTimestamp.Time)),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ---------------------------------------------------------------------------
// Internals
// ---------------------------------------------------------------------------

func workflowSummary(wf *v1alpha1.Workflow) WorkflowSummary {
	s := WorkflowSummary{
		Name:           wf.Name,
		Owner:          wf.Labels[v1alpha1.OwnerLabel],
		TemplateRef:    wf.Spec.TemplateRef,
		Source:         wf.Spec.Source.Kind,
		Mode:           "declarative",
		GateStatus:     wf.Status.GateStatus,
		Message:        wf.Status.Message,
		LastRunAt:      rfc3339(wf.Status.LastRunAt),
		TriggerPending: wf.Annotations[v1alpha1.TriggerRevisionAnnotation] != "",
		LastRevision:   wf.Status.LastProcessedRevision,
		Age:            age(time.Since(wf.CreationTimestamp.Time)),
	}
	if wf.Spec.Graph != nil {
		s.Mode = "graph"
	}
	return s
}

func attemptSummary(att *v1alpha1.Attempt) AttemptSummary {
	return AttemptSummary{
		Name:          att.Name,
		Workflow:      attemptWorkflow(att),
		Phase:         att.Status.Phase,
		ObjectiveKind: att.Spec.Objective.Kind,
		TargetedState: att.Spec.Objective.TargetedState,
		Message:       att.Status.Message,
		TotalRuns:     att.Status.TotalRuns(),
		LastRunAt:     rfc3339(att.Status.LastRunAt),
		CreatedAt:     rfc3339(att.CreationTimestamp),
	}
}

// attemptWorkflow strips the namespace prefix from spec.workflowRef
// ("namespace/name" → "name").
func attemptWorkflow(att *v1alpha1.Attempt) string {
	ref := att.Spec.WorkflowRef
	if slash := strings.LastIndex(ref, "/"); slash >= 0 {
		return ref[slash+1:]
	}
	return ref
}

// oneLine flattens a node summary for table cells: newlines become
// spaces, and the tail truncates with an ellipsis (the full text stays
// in the CR and the UI).
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 72 {
		return s[:69] + "…"
	}
	return s
}

// agentLabel renders the agent spec's identity for the template table:
// the skill path when set, else the model id, else —no agent—.
func agentLabel(a v1alpha1.AgentSpec) string {
	switch {
	case a.Skill != "":
		return a.Skill
	case a.Model != "":
		return a.Model
	default:
		return "—no agent—"
	}
}

func rfc3339(t metav1.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// wrapNotFound marks not-found API errors with the ErrNotFound sentinel.
func (co *Core) wrapNotFound(kind, name string, err error) error {
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: %s %q in namespace %q", ErrNotFound, kind, name, co.ns)
	}
	return err
}

// retryPatch applies mutate to the object, retrying on write conflict
// (another actor patched between our read and write — re-read, re-apply).
func retryPatch(ctx context.Context, c client.Client, ns, name string, mutate func(*v1alpha1.Workflow)) error {
	const tries = 3
	var lastErr error
	for i := 0; i < tries; i++ {
		var wf v1alpha1.Workflow
		if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &wf); err != nil {
			if apierrors.IsNotFound(err) {
				return fmt.Errorf("%w: workflow %q in namespace %q", ErrNotFound, name, ns)
			}
			return err
		}
		base := wf.DeepCopy() // snapshot BEFORE mutating — MergeFrom diffs against it
		mutate(&wf)
		if err := c.Patch(ctx, &wf, client.MergeFrom(base)); err != nil && apierrors.IsConflict(err) {
			lastErr = err
			continue
		} else if err != nil {
			return fmt.Errorf("patch workflow %s: %w", name, err)
		}
		return nil
	}
	return fmt.Errorf("patch workflow %s: %d conflict retries exhausted: %w", name, tries, lastErr)
}

// ---------------------------------------------------------------------------
// ConnectionProfile + AgentProfile — fleet introspection (registry arc,
// ADR-0025: every scheme resource is surfaced; credentials never are).
// ---------------------------------------------------------------------------

// ConnectionProfileSummary is one external-system profile as the surfaces
// show it. Secrets appear only as ref NAMES — values live in the store.
type ConnectionProfileSummary struct {
	Name           string `json:"name"`
	HostFamily     string `json:"hostFamily,omitempty"`
	APIBaseURL     string `json:"apiBaseUrl,omitempty"`
	WebBaseURL     string `json:"webBaseUrl,omitempty"`
	AuthTransport  string `json:"authTransport,omitempty"`
	WebhookVerify  string `json:"webhookVerify,omitempty"`
	WebhookSecret  string `json:"webhookSecret,omitempty"` // secret NAME, never contents
	Age            string `json:"age"`
}

// AgentProfileSummary is one agent environment as the surfaces show it.
type AgentProfileSummary struct {
	Name       string `json:"name"`
	Harness    string `json:"harness,omitempty"`
	Extensions int    `json:"extensions"`
	Models     int    `json:"models"`
	Age        string `json:"age"`
}

// ListConnectionProfiles lists profiles, sorted by name.
func (co *Core) ListConnectionProfiles(ctx context.Context) ([]ConnectionProfileSummary, error) {
	var list v1alpha1.ConnectionProfileList
	if err := co.c.List(ctx, &list, client.InNamespace(co.ns)); err != nil {
		return nil, fmt.Errorf("list connectionprofiles: %w", err)
	}
	out := make([]ConnectionProfileSummary, 0, len(list.Items))
	for i := range list.Items {
		p := &list.Items[i]
		secret := ""
		if p.Spec.WebhookSecretRef != nil {
			secret = p.Spec.WebhookSecretRef.Name
		}
		out = append(out, ConnectionProfileSummary{
			Name:          p.Name,
			HostFamily:    p.Spec.HostFamily,
			APIBaseURL:    p.Spec.APIBaseURL,
			WebBaseURL:    p.Spec.WebBaseURL,
			AuthTransport: p.Spec.AuthTransport,
			WebhookVerify: p.Spec.WebhookVerify,
			WebhookSecret: secret,
			Age:           age(time.Since(p.CreationTimestamp.Time)),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetConnectionProfile returns one profile's summary.
func (co *Core) GetConnectionProfile(ctx context.Context, name string) (*ConnectionProfileSummary, error) {
	var p v1alpha1.ConnectionProfile
	if err := co.c.Get(ctx, client.ObjectKey{Namespace: co.ns, Name: name}, &p); err != nil {
		return nil, co.wrapNotFound("connectionprofile", name, err)
	}
	secret := ""
	if p.Spec.WebhookSecretRef != nil {
		secret = p.Spec.WebhookSecretRef.Name
	}
	s := ConnectionProfileSummary{
		Name:          p.Name,
		HostFamily:    p.Spec.HostFamily,
		APIBaseURL:    p.Spec.APIBaseURL,
		WebBaseURL:    p.Spec.WebBaseURL,
		AuthTransport: p.Spec.AuthTransport,
		WebhookVerify: p.Spec.WebhookVerify,
		WebhookSecret: secret,
		Age:           age(time.Since(p.CreationTimestamp.Time)),
	}
	return &s, nil
}

// ListAgentProfiles lists agent profiles, sorted by name.
func (co *Core) ListAgentProfiles(ctx context.Context) ([]AgentProfileSummary, error) {
	var list v1alpha1.AgentProfileList
	if err := co.c.List(ctx, &list, client.InNamespace(co.ns)); err != nil {
		return nil, fmt.Errorf("list agentprofiles: %w", err)
	}
	out := make([]AgentProfileSummary, 0, len(list.Items))
	for i := range list.Items {
		a := &list.Items[i]
		out = append(out, AgentProfileSummary{
			Name:       a.Name,
			Harness:    a.Spec.Harness.Runtime,
			Extensions: len(a.Spec.Extensions),
			Models:     len(a.Spec.Models),
			Age:        age(time.Since(a.CreationTimestamp.Time)),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetAgentProfile returns one agent profile's summary.
func (co *Core) GetAgentProfile(ctx context.Context, name string) (*AgentProfileSummary, error) {
	var a v1alpha1.AgentProfile
	if err := co.c.Get(ctx, client.ObjectKey{Namespace: co.ns, Name: name}, &a); err != nil {
		return nil, co.wrapNotFound("agentprofile", name, err)
	}
	s := AgentProfileSummary{
		Name:       a.Name,
		Harness:    a.Spec.Harness.Runtime,
		Extensions: len(a.Spec.Extensions),
		Models:     len(a.Spec.Models),
		Age:        age(time.Since(a.CreationTimestamp.Time)),
	}
	return &s, nil
}

// TemplateDetail is one template in full — description plus its declared
// scope (the instance-config surface the UI form renders from).
type TemplateDetail struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Scope       []ScopeParamOut `json:"scope,omitempty"`
	Prepare     string          `json:"prepare,omitempty"`
	Agent       string          `json:"agent,omitempty"`
	Deploy      string          `json:"deploy,omitempty"`
	Age         string          `json:"age"`
}

// ScopeParamOut is one declared scope parameter.
type ScopeParamOut struct {
	Name        string `json:"name"`
	Kind        string `json:"kind,omitempty"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
}

// GetTemplate returns one template's detail.
func (co *Core) GetTemplate(ctx context.Context, name string) (*TemplateDetail, error) {
	var t v1alpha1.WorkflowTemplate
	if err := co.c.Get(ctx, client.ObjectKey{Namespace: co.ns, Name: name}, &t); err != nil {
		return nil, co.wrapNotFound("template", name, err)
	}
	d := &TemplateDetail{
		Name:        t.Name,
		Description: t.Spec.Description,
		Prepare:     t.Spec.Prepare.Plugin.Name,
		Agent:       agentLabel(t.Spec.Agent),
		Deploy:      t.Spec.Deploy.Plugin.Name,
		Age:         age(time.Since(t.CreationTimestamp.Time)),
	}
	for _, sp := range t.Spec.Scope {
		d.Scope = append(d.Scope, ScopeParamOut{
			Name: sp.Name, Kind: sp.Kind, Label: sp.Label, Description: sp.Description,
		})
	}
	return d, nil
}
