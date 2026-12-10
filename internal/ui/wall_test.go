package ui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	v1alpha1 "github.com/tibrezus/harmostes/api/v1alpha1"
)

func wallTestServer(t *testing.T, objs ...runtime.Object) *Server {
	t.Helper()
	s := newAttemptTestServer(t, objs...)
	s.dapr = &usageStubDapr{}
	return s
}

// usageStubDapr answers EXACTLY the durable usage:last key for the seeded
// workflow and counts everything else as a miss — a suffix match would mask
// a namespaced-vs-bare key regression (the lookup must normalize the ref).
type usageStubDapr struct {
	DaprClient
	reads int
}

func (d *usageStubDapr) GetStateFromStore(_ context.Context, _, key string, value any) (bool, error) {
	d.reads++
	if key != "pr-review-x:usage:last" {
		return false, nil
	}
	b, _ := json.Marshal(map[string]any{"input": 100, "output": 50, "attempts": 2})
	return true, json.Unmarshal(b, value)
}

func wallReviewAttempt(name, wf string) *v1alpha1.Attempt {
	now := metav1.Now()
	return &v1alpha1.Attempt{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "test-ns",
			Labels: map[string]string{
				v1alpha1.OwnerLabel:      "alice",
				"harmostes.dev/workflow": wf,
			},
			CreationTimestamp: now,
		},
		Spec: v1alpha1.AttemptSpec{
			// Production writes the namespaced ref (attempt/claim.go) — the
			// wall must normalize it to the bare CR name for cache/usage keys.
			WorkflowRef: "harmostes/" + wf,
			Objective:   v1alpha1.ObjectiveSpec{Kind: v1alpha1.ObjectiveKindPRReview},
		},
		Status: v1alpha1.AttemptStatus{
			Phase:     "running",
			LastRunAt: now,
			Runs:      []v1alpha1.RunRecord{{Name: name + "-run", Phase: "running", StartedAt: now}},
			Review:    &v1alpha1.ReviewClaimStatus{PR: "1710", HeadSHA: "abcdef1234567890", DispatchedAt: &now},
		},
	}
}

// The wall IS `/` now: real page (no redirect), grouped rollups with the
// deterministic facts — subject, phase/claim, head SHA, drill-down link.
func TestWallRendersGroups(t *testing.T) {
	att := wallReviewAttempt("attempt-pr-review-x-1", "pr-review-x")
	s := wallTestServer(t, att)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Authentik-Username", "alice")
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"wall-grid",
		"1710",                               // review subject
		"in flight",                          // claim state badge
		"abcdef1",                            // short head SHA
		"pr-review-x",                        // workflow ref
		`href="/runs/attempt-pr-review-x-1"`, // drill-down
		"EventSource('/api/wall/events')",    // the live wire
	} {
		if !strings.Contains(body, want) {
			t.Errorf("wall missing %q", want)
		}
	}
}

// The workflow-level usage cache is GONE (user-reported defect): it painted
// the workflow's LAST SESSION onto every payload-less row — six queued PRs
// showing one PR's numbers. Per-subject usage reads the subject's OWN
// attempt envelope or shows nothing, and the state store is never consulted
// for the wall.
func TestWallUsageIsPerSubjectOrNothing(t *testing.T) {
	// Payload-less attempt: NO tokens anywhere on its row, zero state-store
	// reads (the old fallback would have painted ↑100 ↓50 here).
	att := wallReviewAttempt("attempt-pr-review-x-1", "pr-review-x")
	s := wallTestServer(t, att)
	stub := s.dapr.(*usageStubDapr)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Authentik-Username", "alice")
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "↑100 ↓50") {
		t.Error("the workflow-cache fallback is back: a payload-less row painted the workflow's last session")
	}
	if stub.reads != 0 {
		t.Errorf("wall read the usage state store %d time(s) — the wall must not", stub.reads)
	}

	// With an envelope payload the row renders ITS OWN numbers.
	payload := json.RawMessage(`{"usage":{"input":1710,"output":42},"model":"demo/m1","turns":3}`)
	att.Status.NodeResults = []v1alpha1.NodeResultEnvelope{{
		NodeID: "agent", Status: "ok", Payload: payload,
	}}
	s2 := wallTestServer(t, att)
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.Header.Set("X-Authentik-Username", "alice")
	s2.Routes().ServeHTTP(rec2, req2)
	if !strings.Contains(rec2.Body.String(), "↑1710 ↓42") {
		t.Error("the subject's own envelope payload must render")
	}
}

// forkHealthFromAttempt — the #98 phase 3 projection: a plugin envelope
// carrying lag/drift/lockstep must become a readable line on the subject
// row, with the EMITTER's polarity preserved (an unconfigured axis and a
// registry outage are NOT drift; "unreleased-pending" is a pending state,
// not a failure). These are the rules that make the wall trustworthy — a
// chip that lies is worse than no chip, because an operator who has
// learned to discount it stops reading the whole channel.
func TestWallForkHealthRendersWithEmitterPolarity(t *testing.T) {
	cases := []struct {
		name     string
		payload  string
		wantText string // must appear
		wantChip string // chip class the state must paint
		wantNot  string // must NOT appear
	}{
		{"mismatch is the loud case",
			`{"lockstep":{"status":"mismatch","vendored_tag":"v17.0.1-rezus.2","fleet_image_tag":"18.0.0-dev.000001"}}`,
			"lockstep MISMATCH", "chip--fail", ""},
		{"in step is quiet-positive",
			`{"lockstep":{"status":"lockstep","vendored_tag":"v17.0.2-rezus.1","fleet_image_tag":"17.0.2-dev.000123"}}`,
			"in step", "chip--ok", "MISMATCH"},
		{"unreleased-pending is a pending, not a failure",
			`{"lockstep":{"status":"unreleased-pending","vendored_tag":"","fleet_image_tag":"17.0.2-dev.000123"}}`,
			"unreleased-pending", "chip--warn", "chip--fail"},
		{"a registry outage is not drift",
			`{"lockstep":{"status":"unknown","vendored_tag":"v17.0.2-rezus.1","fleet_image_tag":""}}`,
			"registry unreachable", "chip--warn", "MISMATCH"},
		{"fleet-ahead is the alarm: the pin runs what the line does not ship",
			`{"lockstep":{"status":"fleet-ahead","vendored_tag":"v17.0.2-rezus.1","fleet_image_tag":"v17.0.3-rezus.1"}}`,
			"fleet ahead of the line", "chip--fail", ""},
		{"fleet-behind is neutral: the policy catches up on its own cadence",
			`{"lockstep":{"status":"fleet-behind","vendored_tag":"v1.19.0-rezus.3","fleet_image_tag":"v1.19.0-rezus.2"}}`,
			"fleet on an older release", "chip--neutral", "ahead"},
		{"the pre-split spelling still renders (live records carry it)",
			`{"lockstep":{"status":"mismatch","vendored_tag":"v17.0.1-rezus.2","fleet_image_tag":"18.0.0-dev.000001"}}`,
			"lockstep MISMATCH", "chip--fail", ""},
		{"lost patch signature wins the state",
			`{"drift":{"signatures_lost":["services/pull/merge.go"]},"lockstep":{"status":"lockstep"}}`,
			"1 patch signature lost", "chip--fail", ""},
		{"lag alone is worth a line, and is a warn",
			`{"lag":{"identity_state":"behind","identity":"v17.0.1","remote_latest":"v17.0.2","trunk_commits_pending":7}}`,
			"upstream v17.0.1 → v17.0.2", "chip--warn", "0 commits"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			att := wallReviewAttempt("attempt-pr-review-h-1", "pr-review-h")
			att.Status.NodeResults = []v1alpha1.NodeResultEnvelope{{
				NodeID: "prepare", Status: "ok",
				Payload: json.RawMessage(c.payload),
			}}
			// goquery on the rendered page: assert the chip's class ON THE
			// HEALTH ELEMENT ITSELF. A bare contains() would pass on any
			// unrelated chip--ok elsewhere on the wall — the exact polarity
			// leak these cases exist to catch.
			doc := wallDoc(t, att)
			line := doc.Find(`[data-testid="wall-health"]`)
			if line.Length() == 0 {
				t.Error("no health line rendered for " + c.payload)
			}
			if !strings.Contains(line.Text(), c.wantText) {
				t.Errorf("health line lacks %q (got: %s)", c.wantText, line.Text())
			}
			if line.Find(`span.`+c.wantChip).Length() == 0 {
				t.Errorf("health chip is not %s", c.wantChip)
			}
			if c.wantNot != "" && strings.Contains(line.Text(), c.wantNot) {
				t.Errorf("polarity leak: %q in the health line for %s", c.wantNot, c.payload)
			}
			body := wallBody(t, att)
			// the identities ride the title attribute: a line that says
			// "MISMATCH" without saying WHICH TWO TAGS differ is not actionable.
			if c.wantText == "lockstep MISMATCH" {
				if !strings.Contains(body, "v17.0.1-rezus.2") || !strings.Contains(body, "18.0.0-dev.000001") {
					t.Error("mismatch line lacks the two tags that made it a mismatch")
				}
			}
		})
	}

	t.Run("an unconfigured def renders NOTHING", func(t *testing.T) {
		// lockstep not-configured + no drift + no lag = the record said
		// nothing. Rendering "not-configured" down every fork row would be
		// noise that trains the operator to ignore the column.
		att := wallReviewAttempt("attempt-pr-review-n-1", "pr-review-n")
		att.Status.NodeResults = []v1alpha1.NodeResultEnvelope{{
			NodeID: "prepare", Status: "ok",
			Payload: json.RawMessage(`{"lockstep":{"status":"not-configured","vendored_tag":"","fleet_image_tag":""}}`),
		}}
		if strings.Contains(wallBody(t, att), "wall-health") {
			t.Error("an unconfigured health record rendered a chip")
		}
	})

	t.Run("an agent envelope does not become a health line", func(t *testing.T) {
		// Selection must SKIP envelopes with no health block rather than
		// treating "no axes" as a rendered state — the usage payload case.
		att := wallReviewAttempt("attempt-pr-review-a-1", "pr-review-a")
		att.Status.NodeResults = []v1alpha1.NodeResultEnvelope{{
			NodeID: "agent", Status: "ok",
			Payload: json.RawMessage(`{"usage":{"input":10,"output":2},"model":"demo/m","turns":1}`),
		}}
		if strings.Contains(wallBody(t, att), "wall-health") {
			t.Error("an agent envelope produced a health line")
		}
	})

	t.Run("the newest record wins", func(t *testing.T) {
		// A retried run: the FIRST attempt mismatched, the walk that
		// converged is in step. Showing the stale one would leave a fork
		// that is healthy looking broken forever.
		att := wallReviewAttempt("attempt-pr-review-r-1", "pr-review-r")
		now := time.Now()
		att.Status.NodeResults = []v1alpha1.NodeResultEnvelope{
			{NodeID: "prepare", Status: "ok",
				ProducedAt: metav1.NewTime(now.Add(-time.Hour)),
				Payload:    json.RawMessage(`{"lockstep":{"status":"mismatch","vendored_tag":"v1","fleet_image_tag":"v9"}}`)},
			{NodeID: "prepare", Status: "ok",
				ProducedAt: metav1.NewTime(now),
				Payload:    json.RawMessage(`{"lockstep":{"status":"lockstep","vendored_tag":"v17.0.2-rezus.1","fleet_image_tag":"17.0.2-dev.1"}}`)},
		}
		body := wallBody(t, att)
		if strings.Contains(body, "MISMATCH") {
			t.Error("the stale (earlier) record won — newest must win")
		}
		if !strings.Contains(body, "in step") {
			t.Error("the newest record did not render")
		}
	})
}

// wallDoc — GET / and parse it, for the assertions that must be scoped
// to one element (a page-wide contains() cannot tell which chip leaked).
func wallDoc(t *testing.T, atts ...*v1alpha1.Attempt) *goquery.Document {
	t.Helper()
	objs := make([]runtime.Object, 0, len(atts))
	for _, a := range atts {
		objs = append(objs, a)
	}
	s := wallTestServer(t, objs...)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Authentik-Username", "alice")
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}
	doc, err := goquery.NewDocumentFromReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// wallBody — GET / for one attempt, as the other wall tests do. Extracted
// ONLY because this test's table drives it ten times.
func wallBody(t *testing.T, atts ...*v1alpha1.Attempt) string {
	t.Helper()
	// the wall server takes runtime.Object values; a []*Attempt does not
	// spread into that parameter, so the list is built explicitly.
	objs := make([]runtime.Object, 0, len(atts))
	for _, a := range atts {
		objs = append(objs, a)
	}
	s := wallTestServer(t, objs...)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Authentik-Username", "alice")
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	return rec.Body.String()
}

// The wall stream re-renders on lifecycle events and never touches the
// state store (cache-only fragments).
func TestWallSSEReRendersOnEvent(t *testing.T) {
	att := wallReviewAttempt("attempt-pr-review-x-1", "pr-review-x")
	s := wallTestServer(t, att)
	stub := s.dapr.(*usageStubDapr)

	srv := httptest.NewServer(s.Routes())
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/wall/events", nil)
	req.Header.Set("X-Authentik-Username", "alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("sse connect: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("content-type = %q, want text/event-stream", resp.Header.Get("Content-Type"))
	}

	reader := bufio.NewReader(resp.Body)
	var buf bytes.Buffer
	tmp := make([]byte, 8192)
	readUntil := func(marker string) {
		t.Helper()
		deadline, _ := ctx.Deadline()
		for time.Now().Before(deadline) {
			if strings.Contains(buf.String(), marker) {
				return
			}
			n, err := reader.Read(tmp)
			if n > 0 {
				buf.Write(tmp[:n])
			}
			if err != nil {
				t.Fatalf("sse stream ended while waiting for %q: %v", marker, err)
			}
		}
		t.Fatalf("deadline waiting for %q in stream", marker)
	}

	// Initial paint arrives before any event. (#554: the fragment no
	// longer carries a .wall-grid wrapper — the section marker is the
	// first paint's fingerprint.)
	readUntil(`data-testid="wall-section"`)

	// A lifecycle event through the REAL ingress (dapr → hub) must produce
	// a second fragment. (The old wall-cache population assertion died with
	// the cache: fragment CONTENT comes from the attempt store — per-subject
	// usage only.)
	evBody, _ := json.Marshal(map[string]any{
		"data": map[string]any{
			"event":    "node.completed",
			"pipeline": "pr-review-x",
			"nodeType": "agent",
			"outputs": map[string]any{
				"usage":    map[string]any{"input_tokens": 42, "output_tokens": 7},
				"model":    "test-model",
				"turns":    3,
				"attempts": 1,
			},
		},
	})
	pre := stub.reads
	post, err := http.Post(srv.URL+"/dapr/events", "application/json", bytes.NewReader(evBody))
	if err != nil {
		t.Fatalf("dapr event post: %v", err)
	}
	_ = post.Body.Close()
	if post.StatusCode != http.StatusOK {
		t.Fatalf("dapr event status = %d", post.StatusCode)
	}
	readUntil("event: wall") // the second fragment (the first painted above)
	if stub.reads != pre {
		t.Errorf("sse re-render read the state store %d time(s) — fragments must be attempt-only", stub.reads-pre)
	}
}

// Nav shrinks to the three confirmed surfaces; killed destinations stay dead.
func TestNavIsFourEntries(t *testing.T) {
	s := wallTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Authentik-Username", "alice")
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	body := rec.Body.String()

	// #538: Templates joined the nav (Live / Runs / Workflows / Templates) —
	// definitions are first-class beside executions (donor pattern); the
	// #290 three-entry shrink is deliberately superseded.
	for _, want := range []string{`href="/"`, `href="/runs"`, `href="/workflows"`, `href="/templates"`} {
		if !strings.Contains(body, `class="ds-sidebar-link`) || !strings.Contains(body, want) {
			t.Errorf("nav missing %q", want)
		}
	}
	for _, gone := range []string{`href="/map"`, `href="/timeline"`, `href="/metrics"`, `href="/sessions"`} {
		if strings.Contains(body, gone) {
			t.Errorf("nav still links %q", gone)
		}
	}
}

// Standalone destinations whose engines were absorbed (#290 kill list) 404.
// /metrics left the kill list in #418: the route is back, deliberately, as
// the UI's own Prometheus endpoint (harmostes_ui_writes_total, #436) —
// different purpose, same path; pinned by TestMetricsServesWritesCounter.
func TestStandaloneDestinationsRemoved(t *testing.T) {
	s := wallTestServer(t)
	for _, path := range []string{
		"/map", "/timeline", "/sessions", "/api/metrics",
		"/api/timeline/events",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Authentik-Username", "alice")
		rec := httptest.NewRecorder()
		s.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, rec.Code)
		}
	}
}

// relTime: the wall's coarse relative ages.
func TestRelTime(t *testing.T) {
	now := time.Now()
	cases := []struct {
		rfc  string
		want string
	}{
		{now.Format(time.RFC3339), "now"},
		{now.Add(-5 * time.Minute).Format(time.RFC3339), "5m ago"},
		{now.Add(-3 * time.Hour).Format(time.RFC3339), "3h ago"},
		{now.Add(-2 * 24 * time.Hour).Format(time.RFC3339), "2d ago"},
		{"", ""},
		{"not-a-time", ""},
	}
	for _, c := range cases {
		if got := relTime(c.rfc, now); got != c.want {
			t.Errorf("relTime(%q) = %q, want %q", c.rfc, got, c.want)
		}
	}
}

// Repeated dispatch-losses — the signal that motivated the alert line —
// aggregate into ONE banner instead of repeating as indistinguishable rows.
// A single lost dispatch stays quiet.
func TestWallAlertAggregatesDispatchLosses(t *testing.T) {
	lost := func(name, wf, pr string) *v1alpha1.Attempt {
		att := wallReviewAttempt(name, wf)
		att.Status.Review = &v1alpha1.ReviewClaimStatus{
			PR:            pr,
			Released:      true,
			ReleaseReason: "dispatch-lost",
		}
		return att
	}

	t.Run("two losses collapse into one alert", func(t *testing.T) {
		s := wallTestServer(t,
			lost("attempt-pr-review-a-1", "pr-review-a", "1700"),
			lost("attempt-pr-review-b-1", "pr-review-b", "1701"),
		)
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Authentik-Username", "alice")
		rec := httptest.NewRecorder()
		s.Routes().ServeHTTP(rec, req)

		body := rec.Body.String()
		if !strings.Contains(body, "data-testid=\"wall-alert\"") {
			t.Error("wall missing the dispatch-loss alert line")
		}
		if got := strings.Count(body, `>dispatch lost</span>`); got != 2 {
			t.Errorf("dispatch-lost chips = %d, want 2 (one per subject, no more) — the state-summary counts text also says 'dispatch lost' and must not be counted", got)
		}
	})

	t.Run("one loss stays quiet", func(t *testing.T) {
		s := wallTestServer(t, lost("attempt-pr-review-a-1", "pr-review-a", "1700"))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Authentik-Username", "alice")
		rec := httptest.NewRecorder()
		s.Routes().ServeHTTP(rec, req)

		if strings.Contains(rec.Body.String(), "data-testid=\"wall-alert\"") {
			t.Error("a single loss must not raise the alert line")
		}
	})
}

// wallSteps — the strip math. Widths ∝ wall-clock share, pending nodes as
// slots (bounded when timing exists, equal shares when nothing has run),
// dependency order left to right, externals omitted. Mutating any of these
// rules must fail here, not on prod.
func TestWallStepsProportionalToDuration(t *testing.T) {
	now := metav1.Now()
	latest := map[string]v1alpha1.NodeResultEnvelope{
		"prepare": {NodeID: "prepare", Status: "ok", ProducedAt: now, DurationMs: 1000},
		"agent":   {NodeID: "agent", Status: "ok", ProducedAt: now, DurationMs: 8000},
		"gate":    {NodeID: "gate", Status: "ok", ProducedAt: now, DurationMs: 1000},
	}
	views := []graphNodeView{
		{ID: "agent", Label: "agent", Status: graphStateOK, StatusText: "✓ ok"},
		{ID: "deploy", Label: "deploy", Status: graphStatePending, StatusText: "· pending"},
		{ID: "gate", Label: "gate", Status: graphStateOK, StatusText: "✓ ok"},
		{ID: "prepare", Label: "prepare", Status: graphStateOK, StatusText: "✓ ok"},
		{ID: "trigger", Label: "trigger", Status: graphStateExternal},
	}
	gs := v1alpha1.GraphSpec{
		Nodes: []v1alpha1.NodeSpec{
			{ID: "prepare", Type: "plugin"}, {ID: "agent", Type: "agent"},
			{ID: "gate", Type: "plugin"}, {ID: "deploy", Type: "plugin"},
		},
		Edges: []v1alpha1.EdgeSpec{
			{From: "prepare", To: "agent"}, {From: "agent", To: "gate"}, {From: "gate", To: "deploy"},
		},
	}
	steps, w := wallSteps(views, gs, latest, 140)
	if len(steps) != 4 {
		t.Fatalf("steps = %d, want 4 (externals omitted)", len(steps))
	}
	if w != 140 {
		t.Errorf("strip width = %d, want exactly 140 (no ragged svg boxes)", w)
	}
	// Dependency order: prepare, agent, gate, deploy.
	wantOrder := []string{"prepare", "agent", "gate", "deploy"}
	for i, want := range wantOrder {
		if steps[i].ID != want {
			t.Fatalf("step %d = %s, want %s", i, steps[i].ID, want)
		}
	}
	// Left to right.
	for i := 1; i < len(steps); i++ {
		if steps[i].X <= steps[i-1].X {
			t.Errorf("segment %s (x=%d) not right of %s (x=%d)", steps[i].ID, steps[i].X, steps[i-1].ID, steps[i-1].X)
		}
	}
	// The agent holds ~80% of timed wall clock — it must dominate the
	// timed width (pending slots take a bounded 30% budget).
	byID := map[string]wallStep{}
	for _, s := range steps {
		byID[s.ID] = s
	}
	if byID["agent"].Width <= byID["gate"].Width {
		t.Errorf("agent width %d must exceed gate width %d (8s vs 1s)", byID["agent"].Width, byID["gate"].Width)
	}
	if byID["deploy"].Width == 0 || byID["deploy"].Width > 140*3/10 {
		t.Errorf("pending slot width %d outside the bounded budget", byID["deploy"].Width)
	}
	if byID["deploy"].Status != graphStatePending {
		t.Errorf("envelope-less node status = %q, want pending", byID["deploy"].Status)
	}
	// Titles carry label + humanized duration + state glyph.
	if !strings.Contains(byID["agent"].Title, "agent") || !strings.Contains(byID["agent"].Title, "8.0s") {
		t.Errorf("agent title %q missing label/duration", byID["agent"].Title)
	}
}

// No envelopes at all → the strip is the workflow's SHAPE: equal shares,
// still dependency-ordered. A shape must render even before timing exists.
func TestWallStepsUntimedRendersShape(t *testing.T) {
	views := []graphNodeView{
		{ID: "agent", Label: "agent", Status: graphStateRunning, StatusText: "↻ running"},
		{ID: "deploy", Label: "deploy", Status: graphStatePending},
		{ID: "prepare", Label: "prepare", Status: graphStateOK, StatusText: "✓ ok"},
	}
	gs := v1alpha1.GraphSpec{
		Nodes: []v1alpha1.NodeSpec{{ID: "prepare"}, {ID: "agent"}, {ID: "deploy"}},
		Edges: []v1alpha1.EdgeSpec{{From: "prepare", To: "agent"}, {From: "agent", To: "deploy"}},
	}
	steps, w := wallSteps(views, gs, map[string]v1alpha1.NodeResultEnvelope{}, 140)
	if len(steps) != 3 {
		t.Fatalf("steps = %d, want 3", len(steps))
	}
	if steps[0].ID != "prepare" || steps[1].ID != "agent" || steps[2].ID != "deploy" {
		t.Fatalf("order = %s,%s,%s — dependency order required", steps[0].ID, steps[1].ID, steps[2].ID)
	}
	// The strip tiles exactly.
	if w != 140 {
		t.Errorf("strip width = %d, want 140", w)
	}
	share := (140 - 4) / 3 // 2 gaps of 2px
	for i, s := range steps {
		// Equal shares; the last segment absorbs the rounding remainder
		// so the strip tiles exactly.
		want := share
		if i == len(steps)-1 {
			want = 140 - 4 - 2*share
		}
		if s.Width != want {
			t.Errorf("untimed step %s width = %d, want %d", s.ID, s.Width, want)
		}
	}
}

// The wall is LIVE (live is not history): active work — in flight, queued,
// failed — always shows; terminal verdicts linger only wallVerdictGrace;
// superseded never shows. The live columns name the executing node and its
// elapsed time for in-flight groups.
func TestWallLiveOnlySelection(t *testing.T) {
	now := time.Now()
	mk := func(name, subject string, phase string, age time.Duration) *v1alpha1.Attempt {
		a := wallReviewAttempt(name, "pr-review-x")
		a.Spec.Objective.PrimarySubject.Object = subject
		a.Status.Phase = phase
		a.Status.LastRunAt = metav1.NewTime(now.Add(-age))
		a.CreationTimestamp = metav1.NewTime(now.Add(-age))
		// Distinct subjects: the review grouping keys on Status.Review.PR.
		a.Status.Review = &v1alpha1.ReviewClaimStatus{PR: subject, HeadSHA: "abcdef1234567890"}
		return a
	}
	inflight := mk("attempt-pr-review-x-1", "demo/x#1", "reconciling", 2*time.Hour)
	disp := metav1.NewTime(now.Add(-30 * time.Minute))
	inflight.Status.Review.DispatchedAt = &disp
	// prepare done; agent executing — the live position.
	inflight.Status.NodeResults = []v1alpha1.NodeResultEnvelope{{
		NodeID: "prepare", Status: "ok", ProducedAt: metav1.NewTime(now.Add(-10 * time.Minute)),
	}}
	inflight.Status.Runs = []v1alpha1.RunRecord{
		{Name: "pr-review-x-1-prepare", StartedAt: metav1.NewTime(now.Add(-11 * time.Minute)), EndedAt: metav1.NewTime(now.Add(-10 * time.Minute)), Phase: "succeeded"},
		{Name: "pr-review-x-1-agent", StartedAt: metav1.NewTime(now.Add(-9 * time.Minute)), Phase: "running"},
	}
	freshVerdict := mk("attempt-pr-review-x-2", "demo/x#2", "validated", 5*time.Minute)
	freshVerdict.Status.Review.Released = true
	freshVerdict.Status.Review.ReleaseReason = "consumed"
	oldVerdict := mk("attempt-pr-review-x-3", "demo/x#3", "validated", 2*time.Hour)
	oldVerdict.Status.Review.Released = true
	oldVerdict.Status.Review.ReleaseReason = "consumed"
	failedOld := mk("attempt-pr-review-x-4", "demo/x#4", "failed", 2*time.Hour)
	superseded := mk("attempt-pr-review-x-5", "demo/x#5", "superseded", 5*time.Minute)
	superseded.Status.Review.Released = true
	superseded.Status.Review.ReleaseReason = "superseded"

	wf := graphSeedWorkflow("pr-review-x")
	s := wallTestServer(t, wf, inflight, freshVerdict, oldVerdict, failedOld, superseded)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Authentik-Username", "alice")
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}
	doc, err := goquery.NewDocumentFromReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	doc.Find(`[data-testid="wall-card"]`).Each(func(_ int, sel *goquery.Selection) {
		seen[sel.AttrOr("data-subject", "")] = true
	})
	if !seen["demo/x#1"] {
		t.Error("in-flight subject must show (active work, however old)")
	}
	if !seen["demo/x#2"] {
		t.Error("fresh verdict must show (within grace)")
	}
	if seen["demo/x#3"] {
		t.Error("verdict past grace must age out to Runs")
	}
	if !seen["demo/x#4"] {
		t.Error("failed must show however old (needs attention)")
	}
	if seen["demo/x#5"] {
		t.Error("superseded must never show (pure history)")
	}

	// Live columns on the in-flight row: the executing node (first
	// envelope-less executable node) and its elapsed time.
	cur := doc.Find(`[data-testid="wall-current"]`).FilterFunction(func(_ int, sel *goquery.Selection) bool {
		return strings.Contains(sel.Text(), "agent")
	})
	if cur.Length() != 1 {
		t.Errorf("live Now cells naming the agent node = %d, want 1", cur.Length())
	}
}

// livePosition: label of the first envelope-less executable node + the
// running run's elapsed; graceful empty on unknown graphs.
func TestLivePosition(t *testing.T) {
	att := wallReviewAttempt("attempt-pr-review-x-1", "pr-review-x")
	att.Status.NodeResults = []v1alpha1.NodeResultEnvelope{{
		NodeID: "prepare", Status: "ok", ProducedAt: metav1.NewTime(time.Now().Add(-5 * time.Minute)),
	}}
	att.Status.Runs = []v1alpha1.RunRecord{
		{Name: "pr-review-x-1-prepare", StartedAt: metav1.NewTime(time.Now().Add(-6 * time.Minute)), EndedAt: metav1.NewTime(time.Now().Add(-5 * time.Minute)), Phase: "succeeded"},
		{Name: "pr-review-x-1-agent", StartedAt: metav1.NewTime(time.Now().Add(-4 * time.Minute)), Phase: "running"},
	}
	resolved := graphSeedWorkflow("pr-review-x")
	node, elapsed := livePosition(resolved, att)
	if node != "agent" {
		t.Errorf("live node = %q, want agent", node)
	}
	if elapsed == "" {
		t.Error("elapsed must be set when a run is executing")
	}
}

// The wall's token column streams the executing run's live usage: the
// attempt's Progress window (fresh samples only — a crashed run's last
// write lingers) renders with the live marker and turn count; stale or
// absent progress falls back to the envelope/cache numbers.
func TestWallLiveTokens(t *testing.T) {
	now := time.Now()
	mk := func(name string, progress *v1alpha1.RunProgress) *v1alpha1.Attempt {
		a := wallReviewAttempt(name, "pr-review-x")
		a.Spec.Objective.PrimarySubject.Object = "demo/x"
		a.Status.Phase = "reconciling"
		a.Status.Review = &v1alpha1.ReviewClaimStatus{PR: "demo/x", HeadSHA: "abcdef1234567890"}
		disp := metav1.NewTime(now.Add(-30 * time.Minute))
		a.Status.Review.DispatchedAt = &disp
		a.Status.NodeResults = []v1alpha1.NodeResultEnvelope{{
			NodeID: "prepare", Status: "ok", ProducedAt: metav1.NewTime(now.Add(-10 * time.Minute)),
		}}
		a.Status.Runs = []v1alpha1.RunRecord{
			{Name: name + "-agent", StartedAt: metav1.NewTime(now.Add(-9 * time.Minute)), Phase: "running"},
		}
		a.Status.Progress = progress
		return a
	}
	wf := graphSeedWorkflow("pr-review-x")
	fresh := mk("attempt-pr-review-x-live", &v1alpha1.RunProgress{
		Turn: 3, Turns: 4, TokensIn: 2140, TokensOut: 388,
		Model: "demo/llm/night-window", UpdatedAt: &metav1.Time{Time: now.Add(-2 * time.Minute)},
	})
	stale := mk("attempt-pr-review-x-stale", &v1alpha1.RunProgress{
		Turn: 3, Turns: 4, TokensIn: 9999, TokensOut: 9999, UpdatedAt: &metav1.Time{Time: now.Add(-2 * time.Hour)},
	})
	none := mk("attempt-pr-review-x-none", nil)
	s := wallTestServer(t, wf, fresh, stale, none)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Authentik-Username", "alice")
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}
	doc, err := goquery.NewDocumentFromReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]string{}
	doc.Find(`[data-testid="wall-live-tokens"]`).EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		card := sel.Closest(`[data-testid="wall-card"]`)
		live[card.AttrOr("data-subject", "")] = sel.Text()
		return true
	})
	if got, ok := live["demo/x"]; !ok || got == "" {
		t.Fatalf("live tokens cell missing; cells=%v", live)
	} else if !strings.Contains(got, "2140") || !strings.Contains(got, "388") || !strings.Contains(got, "↻") {
		t.Errorf("live tokens cell = %q, want ↻ + 2140/388", got)
	}
	// The live row names the model the RUN pinned (#494) — never the cache.
	model := doc.Find(`[data-testid="wall-live-tokens"]`).Parent().Find(".wall-usage-model").Text()
	if model != "demo/llm/night-window" {
		t.Errorf("live model = %q, want the run-pinned id", model)
	}
	title, _ := doc.Find(`[data-testid="wall-live-tokens"]`).Attr("title")
	if !strings.Contains(title, "demo/llm/night-window") || !strings.Contains(title, "4 turns") {
		t.Errorf("live title = %q, want model + turns", title)
	}
	if n := len(live); n != 1 {
		t.Errorf("live tokens cells = %d (%v), want exactly 1 (stale/absent progress show the dash or envelope)",
			n, live)
	}
}

// The header tally counts the whole live selection pre-budget (kestra's
// execution-tab counts): in flight, queued, failed — but never aged-out
// history or superseded rows.
func TestWallCounts(t *testing.T) {
	now := time.Now()
	mk := func(name, subject, phase string, age time.Duration, released bool, reason string) *v1alpha1.Attempt {
		a := wallReviewAttempt(name, "pr-review-x")
		a.Status.Phase = phase
		a.Status.Review = &v1alpha1.ReviewClaimStatus{PR: subject, HeadSHA: "abcdef1234567890"}
		if released {
			a.Status.Review.Released = true
			a.Status.Review.ReleaseReason = reason
		} else {
			a.Status.Review.DispatchedAt = &metav1.Time{Time: now.Add(-1 * time.Minute)}
		}
		a.Status.LastRunAt = metav1.NewTime(now.Add(-age))
		a.CreationTimestamp = metav1.NewTime(now.Add(-age))
		return a
	}
	wf := graphSeedWorkflow("pr-review-x")
	attempts := []*v1alpha1.Attempt{
		mk("attempt-pr-review-x-a", "demo/x#1", "reconciling", 2*time.Hour, false, ""),
		mk("attempt-pr-review-x-b", "demo/x#2", "reconciling", 2*time.Hour, false, ""),
		// queued: armed but not dispatched
		func() *v1alpha1.Attempt {
			a := mk("attempt-pr-review-x-c", "demo/x#3", "reconciling", 2*time.Hour, false, "")
			a.Status.Review.DispatchedAt = nil
			return a
		}(),
		mk("attempt-pr-review-x-d", "demo/x#4", "validated", 5*time.Minute, true, "consumed"),
		// verdict past grace: history — not counted
		mk("attempt-pr-review-x-e", "demo/x#5", "validated", 2*time.Hour, true, "consumed"),
	}
	objs := []runtime.Object{wf}
	for _, a := range attempts {
		objs = append(objs, a)
	}
	s := wallTestServer(t, objs...)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Authentik-Username", "alice")
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}
	doc, err := goquery.NewDocumentFromReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	counts := doc.Find(`[data-testid="wall-counts"]`).Text()
	for _, want := range []string{"in flight 2", "queued 1", "verdict 1"} {
		if !strings.Contains(counts, want) {
			t.Errorf("counts = %q, missing %q", counts, want)
		}
	}
	if strings.Contains(counts, "failed") {
		t.Errorf("counts = %q, failed bucket must be absent when nothing failed", counts)
	}
}
