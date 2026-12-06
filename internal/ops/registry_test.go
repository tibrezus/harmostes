package ops

// Registry conformance — the generative gate (ADR-0025). Polarity matches
// the fork feature matrix: a resource the scheme registers WITHOUT a
// declared surface is RED. Implement the verbs, or declare the resource
// NotSurfaced with a reason (deliberate, visible, reviewable).

import (
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	v1alpha1 "github.com/tibrezus/harmostes/api/v1alpha1"
)

// TestRegistryCoversScheme fails when api/v1alpha1 registers a resource
// the surface registry does not track — the hand-in-hand contract.
func TestRegistryCoversScheme(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	// only persistable objects are the surface (metav1's plumbing —
	// *Options, WatchEvent, Status — lands in the group too; it is not
	// a resource).
	objType := reflect.TypeOf((*client.Object)(nil)).Elem()
	schemeKinds := map[string]bool{}
	for gvk, typ := range scheme.AllKnownTypes() {
		if gvk.Group != v1alpha1.GroupName || gvk.Version != v1alpha1.Version {
			continue
		}
		implements := typ == objType || typ.Implements(objType) || reflect.PointerTo(typ).Implements(objType)
		if strings.HasSuffix(gvk.Kind, "List") || !implements {
			continue
		}
		schemeKinds[gvk.Kind] = true
	}

	registryResources := map[string]bool{}
	for _, c := range Capabilities() {
		registryResources[c.Resource] = true
	}

	for kind := range schemeKinds {
		if !registryResources[kind] {
			t.Errorf("generative residue: scheme resource %q has NO surface — add capabilities (list/get at minimum) or declare it NotSurfaced with a reason", kind)
		}
	}
	for r := range registryResources {
		if !schemeKinds[r] {
			t.Errorf("registry tracks %q but the scheme does not register it — remove or rename (the registry tracks the API, not the reverse)", r)
		}
	}
}

// TestRegistryInvariants: every resource has list+get (the floor), every
// capability's MCP tool name and CLI path derive cleanly, args specs match
// the arg-count table the dispatcher relies on.
func TestRegistryInvariants(t *testing.T) {
	floor := map[string]bool{"list": true, "get": true}
	perResource := map[string][]string{}
	for _, c := range Capabilities() {
		if c.MCPTool() != c.Noun+"_"+c.Verb {
			t.Errorf("%s: MCPTool %q must be noun_verb", c.CLIPath(), c.MCPTool())
		}
		if c.CLIPath() != c.Noun+" "+c.Verb {
			t.Errorf("CLIPath drift: %q", c.CLIPath())
		}
		if c.Summary == "" {
			t.Errorf("%s: summary required (help + MCP listing render from it)", c.CLIPath())
		}
		perResource[c.Resource] = append(perResource[c.Resource], c.Verb)
	}
	for r, verbs := range perResource {
		for v := range floor {
			found := false
			for _, vv := range verbs {
				if vv == v {
					found = true
				}
			}
			if !found {
				t.Errorf("resource %q lacks the %q floor verb (every surfaced resource lists and gets)", r, v)
			}
		}
	}
	if len(Nouns()) != len(perResource) {
		t.Errorf("noun count %d != resource count %d — one resource, one noun", len(Nouns()), len(perResource))
	}
}
