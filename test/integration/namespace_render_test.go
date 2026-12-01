//go:build integration

package integration

// Namespace render gate + keep policy (#975/#969). The rendered Namespace
// lands in the Helm release MANIFEST, and helm treats it two ways:
//
//  1. UNINSTALL: helm waits for every manifest object (StatusWatcherStrategy,
//     spec.timeout-bounded). A namespace that cannot terminate until the
//     HelmRelease inside it is gone — whose finalizer only clears after the
//     uninstall returns — is a CIRCULAR WAIT burning the full timeout on every
//     teardown (harmostes#969: goroutine dump + controlled A/B, 10m01s vs 16s).
//     helm v4's filterManifestsToKeep excludes resource-policy: keep manifests
//     from the delete/wait list — the annotation breaks the circle.
//
//  2. UPGRADE PRUNE: helm's upgrade runs Update(originals, targets) and deletes
//     originals.Difference(targets). Removing the Namespace from the new
//     manifest prunes the LIVE namespace — the dev incident 2026-12-01, every
//     object inside the namespace cascaded. The prune path reads the LIVE
//     object's annotations and skips keep-policy resources, so the annotation
//     protects the transition.
//
// The annotation is the invariant; namespaceCreate (declared true in
// values.yaml) only declares who renders the object. This tier pins both.

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func helmPathNS(t *testing.T) string {
	t.Helper()
	for _, c := range []string{"/tmp/linux-amd64/helm", "/tmp/helm", "helm"} {
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
	}
	t.Skip("helm not on PATH (CI installs the pinned version)")
	return ""
}

func renderNS(t *testing.T, extra ...string) string {
	t.Helper()
	args := []string{"template", "harmostes", "../../chart",
		"-f", "../../chart/ci/golden-values.yaml", "--set", "namespace=harmostes-ci"}
	args = append(args, extra...)
	out, err := exec.Command(helmPathNS(t), args...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template %v: %v\n%s", extra, err, out)
	}
	return string(out)
}

// parseDocs parses a multi-doc render into objects.
func parseDocs(t *testing.T, render string) []map[string]interface{} {
	t.Helper()
	var objs []map[string]interface{}
	for _, doc := range strings.Split(render, "\n---") {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		var obj map[string]interface{}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Fatalf("render doc is not YAML: %v\n%s", err, doc)
		}
		objs = append(objs, obj)
	}
	return objs
}

func namespaceDocs(t *testing.T, render string) []map[string]interface{} {
	t.Helper()
	var found []map[string]interface{}
	for _, obj := range parseDocs(t, render) {
		if obj["kind"] == "Namespace" {
			found = append(found, obj)
		}
	}
	return found
}

func docName(t *testing.T, obj map[string]interface{}) string {
	t.Helper()
	md, ok := obj["metadata"].(map[string]interface{})
	if !ok {
		t.Fatalf("doc without metadata: %v", obj)
	}
	name, _ := md["name"].(string)
	return name
}

func docAnnotations(t *testing.T, obj map[string]interface{}) map[string]string {
	t.Helper()
	md, ok := obj["metadata"].(map[string]interface{})
	if !ok {
		t.Fatalf("doc without metadata: %v", obj)
	}
	out := map[string]string{}
	if ann, ok := md["annotations"].(map[string]interface{}); ok {
		for k, v := range ann {
			if sv, ok := v.(string); ok {
				out[k] = sv
			}
		}
	}
	return out
}

func kindCensus(t *testing.T, render string) map[string]int {
	t.Helper()
	c := map[string]int{}
	for _, obj := range parseDocs(t, render) {
		if k, ok := obj["kind"].(string); ok {
			c[k]++
		}
	}
	return c
}

// The membership contract: default → exactly one Namespace named after
// values.namespace; explicit false → none; explicit true → one again.
func TestNamespaceCreateGateControlsManifestMembership(t *testing.T) {
	def := namespaceDocs(t, renderNS(t))
	if len(def) != 1 {
		t.Fatalf("default render: want exactly 1 Namespace in the manifest, got %d", len(def))
	}
	if got := docName(t, def[0]); got != "harmostes-ci" {
		t.Fatalf("default render: Namespace name %q, want values.namespace ('harmostes-ci')", got)
	}

	offRender := renderNS(t, "--set", "namespaceCreate=false")
	if got := namespaceDocs(t, offRender); len(got) != 0 {
		t.Fatalf("namespaceCreate=false: the Namespace must NOT be in the release manifest, got %d", len(got))
	}

	if got := namespaceDocs(t, renderNS(t, "--set", "namespaceCreate=true")); len(got) != 1 {
		t.Fatalf("namespaceCreate=true: want exactly 1 Namespace, got %d", len(got))
	}

	// The object-set delta: turning the gate off must remove EXACTLY the
	// Namespace and nothing else. A future edit that gated a workload (or
	// accidentally wrapped the whole template) shows here, not in production.
	onCensus := kindCensus(t, renderNS(t))
	offCensus := kindCensus(t, offRender)
	if onCensus["Namespace"] != 1 || offCensus["Namespace"] != 0 {
		t.Fatalf("Namespace census wrong: on=%d off=%d", onCensus["Namespace"], offCensus["Namespace"])
	}
	keys := map[string]bool{}
	for k := range onCensus {
		keys[k] = true
	}
	for k := range offCensus {
		keys[k] = true
	}
	for k := range keys {
		wantOn := offCensus[k]
		if k == "Namespace" {
			wantOn = 1
		}
		if onCensus[k] != wantOn {
			t.Fatalf("gate-off changed %s count: on=%d off=%d — the gate must drop only the Namespace", k, onCensus[k], offCensus[k])
		}
	}
}

// The documented default is DECLARED in values.yaml, not a template fallback:
// `| default true` renders the Namespace even for an explicit false (Helm
// treats false as empty — the #402 r2 P3 class). The default must be a literal
// values key and the template must test that key.
func TestNamespaceCreateDefaultIsDeclaredTrue(t *testing.T) {
	raw, err := os.ReadFile("../../chart/values.yaml")
	if err != nil {
		t.Fatalf("read values.yaml: %v", err)
	}
	if !strings.Contains(string(raw), "namespaceCreate: true") {
		t.Fatalf("values.yaml must declare namespaceCreate: true — the documented default is a values key, not a template fallback")
	}

	tmpl, err := os.ReadFile("../../chart/templates/namespace.yaml")
	if err != nil {
		t.Fatalf("read namespace template: %v", err)
	}
	// Strip {{- /* ... */}} comment blocks so the explanatory prose about
	// `| default` is not mistaken for executable template code.
	code := string(tmpl)
	for {
		start := strings.Index(code, "{{- /*")
		if start < 0 {
			break
		}
		end := strings.Index(code[start:], "*/}}")
		if end < 0 {
			t.Fatalf("namespace template: unterminated {{- /* comment block")
		}
		code = code[:start] + code[start+end+4:]
	}
	if strings.Contains(code, "| default") {
		t.Fatalf("namespace template uses `| default` in executable template code — an explicit false would be treated as empty and the namespace would render (the #402 r2 P3 class)")
	}
	if !strings.Contains(code, "if .Values.namespaceCreate") {
		t.Fatalf("namespace template must test .Values.namespaceCreate (the declared key)")
	}
}

// The keep policy is the load-bearing invariant, and it is UNCONDITIONAL:
// the namespace object must carry helm.sh/resource-policy: keep on every
// path where it renders (default and explicit true). Without it, an upgrade
// that drops the namespace from the manifest prunes the live namespace
// (originals.Difference(targets) — the dev incident) and an uninstall waits
// on it forever (the circular wait).
func TestNamespaceCarriesHelmKeepPolicy(t *testing.T) {
	for _, extra := range [][]string{nil, {"--set", "namespaceCreate=true"}} {
		docs := namespaceDocs(t, renderNS(t, extra...))
		if len(docs) != 1 {
			t.Fatalf("render with %v: want exactly 1 Namespace, got %d", extra, len(docs))
		}
		ann := docAnnotations(t, docs[0])
		if got := ann["helm.sh/resource-policy"]; got != "keep" {
			t.Fatalf("Namespace must carry helm.sh/resource-policy: keep (got %q) — without it upgrade prune deletes the live namespace and uninstall waits on it", got)
		}
	}

	// The gate-off render must NOT emit the Namespace; nothing to annotate.
	if got := namespaceDocs(t, renderNS(t, "--set", "namespaceCreate=false")); len(got) != 0 {
		t.Fatalf("namespaceCreate=false: the Namespace must not be in the manifest, got %d", len(got))
	}
}
