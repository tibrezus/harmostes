#!/usr/bin/env python3
"""L1 guard for the git-push credential contract (.github/workflows/**).

A step that runs `git push` needs a CREDENTIAL SOURCE, or the remote answers
with a username prompt and git dies in the runner: "could not read Username
for 'https://github.com': No such device or address", exit 128. Nothing in
YAML — and nothing in review — forces that source to exist, so an unrelated
hygiene change to a step near the TOP of a file silently breaks a push 50
lines DOWN. That is exactly what happened in #1023: #838's
`persist-credentials: false` left skills-freshness's `git push`
unauthenticated, and the bump bot failed EVERY scheduled run that had a
bump to make (2026-11-08 → 2026-12-08). Scheduled-workflow failures alert
nothing, which is why it sat unnoticed 29 runs deep.

The contract, evaluated PER JOB:

  1. the job checks out WITH credentials persisted (an `actions/checkout`
     step whose inputs do NOT set `persist-credentials: false`), OR
  2. the job states an explicit credential source — a git credential helper
     (`credential.helper=`) or a token-bearing URL (`x-access-token:`).

Both may hold at once (skills-freshness persists nothing — its private-submodule
clone must not inherit the default token — and authenticates only its push:
least privilege, per #838). A job satisfying NEITHER is a failure scheduled
on someone's cron, so it fails HERE instead.

SCOPE BOUNDARY (deliberate): the guard reads pushes performed by THIS repo's
workflow text. A push performed by a tool cloned in at runtime — arch.yml's
`wiki` job shells out to `push-to-wiki.sh` from the llm-wiki tooling — is that
tool's contract, not this repo's, and cannot be read from here. Fuzzy-matching
script NAMES would invent coverage the guard cannot verify.

Parsed with a real YAML parser (the same PyYAML the chart job installs): a
regex-over-text version mis-attributes steps to jobs, and a guard that mis
reports is worse than none — its warnings get ignored. Stdlib + PyYAML only.
"""
import sys
from pathlib import Path

import yaml

WORKFLOWS = Path(__file__).resolve().parent.parent / ".github" / "workflows"

PUSH = "git push"
CHECKOUT = "actions/checkout"
HELPER = "credential.helper="
TOKEN_URL = "x-access-token:"


def step_text(step: object) -> str:
    """The step's EXECUTABLE text. YAML comments are gone for free (never part
    of a parsed scalar), but a `run: |` block scalar keeps its `#` lines — those
    are SHELL comments, and they still carry prose: skills-freshness explains
    the #1023 fix in one, so a guard that reads it is satisfied by the EXPLANATION
    and passes a push that has no credentials at all. Strip them."""
    if not isinstance(step, dict):
        return ""
    raw = "\n".join(str(step.get(k, "")) for k in ("run", "script"))
    return "\n".join(l for l in raw.splitlines() if not l.lstrip().startswith("#"))


def checkout_persists(steps: list) -> bool:
    """True when the job checks out with credentials persisted (the action's
    default). `persist-credentials: false` is the only opt-out the contract
    honours."""
    for step in steps:
        if not isinstance(step, dict):
            continue
        if not str(step.get("uses", "")).startswith(CHECKOUT):
            continue
        inputs = step.get("with") or {}
        if inputs.get("persist-credentials") is False:
            return False
        return True
    return False


def job_has_explicit_source(steps: list) -> bool:
    """True when ANY step of the job carries an explicit credential source.
    A helper may sit on the same git command as the push (`git -c
    'credential.helper=…' push …`) or on an earlier git command in the job —
    either way git has a credential at the moment the push asks."""
    return any(HELPER in t or TOKEN_URL in t for t in map(step_text, steps))


def main() -> int:
    failures = 0
    for path in sorted(WORKFLOWS.glob("*.yml")):
        try:
            doc = yaml.safe_load(path.read_text())
        except yaml.YAMLError as exc:
            print(f"::error file={path}::unparseable workflow — {exc}")
            return 1
        jobs = (doc or {}).get("jobs") or {}
        for job_name, job in jobs.items():
            steps = (job or {}).get("steps") or []
            if PUSH not in "\n".join(map(step_text, steps)):
                continue
            if checkout_persists(steps) or job_has_explicit_source(steps):
                continue
            failures += 1
            print(
                f"::error file={path}::job `{job_name}` runs `git push` with NO "
                "credential source — its checkout persists none "
                "(`persist-credentials: false`) and no step carries a git "
                "credential helper or token URL. The push will die on "
                "\"could not read Username for 'https://github.com'\" in the runner. "
                "Authenticate the git command, e.g. "
                "`git -c 'credential.helper=!f() { echo username=x-access-token; "
                "echo \"password=${GH_TOKEN}\"; }; f' push …`, or let the checkout "
                "persist credentials."
            )
    if failures:
        print(f"ci-credential-guard: {failures} violation(s)")
        return 1
    print("ci-credential-guard: clean — every `git push` job carries a credential source")
    return 0


if __name__ == "__main__":
    sys.exit(main())
