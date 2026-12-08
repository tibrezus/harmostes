package v1alpha1

import "testing"

// #1005: the Attempt objective derives its subject from the SAME scope-config
// seam the gate and the workspace plugin read. These tests pin the tolerant
// parse (empty/malformed fail soft, never error) and the two config shapes
// the fleet actually carries.

func TestWorkflowConfigRepos(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config string
		want   []string
	}{
		{"empty", "", nil},
		{"malformed", `{"repos": [`, nil},
		{"wrong shape", `{"label": "needs-review"}`, nil},
		{"repos", `{"repos":["git.rezus.cloud/tibrez/rhesadox","github.com/x/y"]}`,
			[]string{"git.rezus.cloud/tibrez/rhesadox", "github.com/x/y"}},
		{"fleet pr-review instance", `{"label":"needs-review","repoWiki":"ssh://git@git.rezus.cloud/tibrez/rhesadox.wiki.git","repos":["git.rezus.cloud/tibrez/rhesadox"],"wiki":"https://github.com/rezuscloud/llm-wiki.git"}`,
			[]string{"git.rezus.cloud/tibrez/rhesadox"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wf := &Workflow{}
			if tt.config != "" {
				wf.Spec.Config = []byte(tt.config)
			}
			got := WorkflowConfigRepos(wf)
			if len(got) != len(tt.want) {
				t.Fatalf("repos = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("repos[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestWorkflowConfigFork(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config string
		want   string
	}{
		{"empty", "", ""},
		{"malformed", `{"fork":`, ""},
		{"fork def name", `{"fork":"forgejo"}`, "forgejo"},
		{"repos only", `{"repos":["github.com/x/y"]}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wf := &Workflow{}
			if tt.config != "" {
				wf.Spec.Config = []byte(tt.config)
			}
			if got := WorkflowConfigFork(wf); got != tt.want {
				t.Fatalf("fork = %q, want %q", got, tt.want)
			}
		})
	}
}
