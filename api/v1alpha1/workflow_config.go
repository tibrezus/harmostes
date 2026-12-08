package v1alpha1

import "encoding/json"

// The scope-config seam. Thin instances (ADR-0011) carry their per-instance
// scope as raw JSON in spec.config — repos for the review class, a fork-
// definition name for the fork-maintenance class — and the plugins read it
// as HARMOSTES_SPEC at run time. The Attempt objective (ADR-0005) derives
// from the SAME seam (v1alpha1.WorkflowConfigRepos / WorkflowConfigFork) so
// identity and plugin navigation cannot disagree (#1005: the derivation
// read Source.Repo — set by nobody in the fleet — and every Attempt CR
// minted with an empty Primary Subject).

// WorkflowConfigRepos lists the repo pointers the instance's scope config
// declares (spec.config.repos) — the same list the review gate's scope check
// and the workspace plugin consume. Empty or malformed config yields nil
// rather than an error: a subject is derived from what is legible, and the
// wall renders the remainder honestly as "unattributed".
func WorkflowConfigRepos(wf *Workflow) []string {
	if wf == nil || len(wf.Spec.Config) == 0 {
		return nil
	}
	var cfg struct {
		Repos []string `json:"repos"`
	}
	if err := json.Unmarshal(wf.Spec.Config, &cfg); err != nil {
		return nil
	}
	return cfg.Repos
}

// WorkflowConfigFork returns the fork-definition name the instance's scope
// config names (spec.config.fork) — the marker of fork-maintenance intent on
// a thin instance. The name keys the fork-defs ConfigMap the engine mounts;
// it identifies the fork within the deployment (the full URL lives in the
// def, off-CR). Empty or malformed config → "".
func WorkflowConfigFork(wf *Workflow) string {
	if wf == nil || len(wf.Spec.Config) == 0 {
		return ""
	}
	var cfg struct {
		Fork string `json:"fork"`
	}
	if err := json.Unmarshal(wf.Spec.Config, &cfg); err != nil {
		return ""
	}
	return cfg.Fork
}
