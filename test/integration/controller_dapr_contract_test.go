package integration

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// The controller's dapr contract is ONE contract, and it is NOT optional
// (#965): the controller publishes every trigger through its daprd sidecar
// (localhost:3500), so the sidecar annotations and the #613 startup-guard
// requirement (HARMOSTES_DAPR_REQUIRED) render together, ALWAYS. Each half
// alone is a known incident:
//   - requirement without sidecar → the guard self-heal-deletes the pod every
//     ~30s, zero dispatches (harmostes-dev on 1.5.0);
//   - sidecar-less controller without the guard → every publish hits
//     "connection refused" SILENTLY, reviews never dispatch (prod
//     2026-11-28: 28 attempts never started). The old default-false
//     observability.controllerSidecar gate made this the prod posture.
//
// This probe renders the chart under helm for the default values and with
// the retired knob forced either way — neither can turn a half off. Helm
// must be on PATH (CI installs the pinned version; locally /tmp/helm or any
// v4.2.x).
func TestControllerDaprRequiredMatchesSidecar(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		if _, serr := os.Stat("/tmp/helm"); serr == nil {
			helm = "/tmp/helm"
		} else {
			t.Skip("helm not on PATH (CI installs the pinned version)")
		}
	}

	type envEntry struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	type deployment struct {
		Spec struct {
			Template struct {
				Metadata struct {
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
				Spec struct {
					Containers []struct {
						Env []envEntry `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}

	render := func(t *testing.T, set string) *deployment {
		t.Helper()
		// golden-values.yaml supplies the deployment-decision fields the
		// 10-25 contract marks `required` (pr-review model) — the probe
		// only varies the dapr gate.
		args := []string{"template", "harmostes", "../../chart", "-f", "../../chart/ci/golden-values.yaml", "--set", "namespace=harmostes"}
		if set != "" {
			args = append(args, "--set", set)
		}
		out, err := exec.Command(helm, args...).Output()
		if err != nil {
			t.Fatalf("helm template (set %q): %v", set, err)
		}
		for _, doc := range strings.Split(string(out), "\n---") {
			var d deployment
			if err := yaml.Unmarshal([]byte(doc), &d); err != nil {
				continue
			}
			if strings.Contains(strings.ToLower(doc), "kind: deployment") && strings.Contains(doc, "controller") && d.Spec.Template.Spec.Containers != nil {
				for _, c := range d.Spec.Template.Spec.Containers {
					for _, e := range c.Env {
						if e.Name == "HARMOSTES_ATTEMPT_RETENTION" {
							return &d // the controller deployment (its env signature)
						}
					}
				}
			}
		}
		t.Fatalf("helm template (set %q): no controller deployment in render", set)
		return nil
	}

	assertPairing := func(t *testing.T, d *deployment, wantSidecar bool) {
		t.Helper()
		_, hasEnabled := d.Spec.Template.Metadata.Annotations["dapr.io/enabled"]
		required := false
		for _, c := range d.Spec.Template.Spec.Containers {
			for _, e := range c.Env {
				if e.Name == "HARMOSTES_DAPR_REQUIRED" {
					required = true
				}
			}
		}
		if hasEnabled != wantSidecar {
			t.Fatalf("dapr.io/enabled = %v, want %v", hasEnabled, wantSidecar)
		}
		if required != wantSidecar {
			t.Fatalf("HARMOSTES_DAPR_REQUIRED = %v, want %v — the #613 requirement and the sidecar annotations are ONE contract; arming the requirement without the injection boot-loops the controller (dev 1.5.0 incident)", required, wantSidecar)
		}
	}

	t.Run("default: annotations AND requirement", func(t *testing.T) {
		assertPairing(t, render(t, ""), true)
	})
	// The retired knob must not resurrect either incident shape: forcing it
	// false cannot strip the annotations (that was the silent sidecar-less
	// controller), and forcing it true is the same default render.
	for _, set := range []string{"observability.controllerSidecar=false", "observability.controllerSidecar=true"} {
		t.Run(set+": still annotations AND requirement", func(t *testing.T) {
			assertPairing(t, render(t, set), true)
		})
	}
}
