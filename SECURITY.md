# Security Policy

sp4rk is the **agent-engine layer** of the v0lka agent stack. Its security responsibility is deliberately split since the fl1nt extraction (c0wrk [ADR-140](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md)):

- **fl1nt** (`github.com/v0lka/fl1nt`, [SECURITY.md](https://github.com/v0lka/fl1nt/blob/main/SECURITY.md)) owns the deterministic security floor: path containment, planted-symlink-safe I/O, process containment, untrusted-content wrapping, structural tool-input validation, the symlink-detection primitives, and the flowsh C1–C10 shell analysis. Its review standard is stricter by construction (stdlib-only floor, fail-closed, tests mandatory).
- **sp4rk** (this repository) owns the **engine-side policy on top of that floor**: capability-group tool policies and confirmations, advisory/strict judge escalation, subagent tool budgets, the executor's circuit breakers and per-tool-call watchdog ceilings, and the framework-level wiring that turns the primitives into behavior.
- **c0wrk** (the desktop host) owns the host-side policy wiring (gate pipelines, judge provisioning, autonomy postures) — see its own SECURITY.md.

## Scope

- **In scope**: every sp4rk engine package that decides *whether* and *how* a primitive is applied — `agent` (executor, watchdog, subagents), `agent/router`, `agent/reflector`, `orchestration`, `planner`, the root package's public API, and `embedding`.
- **Out of scope**: the deterministic algorithms beneath (fl1nt), and host policy (c0wrk). A suspected bug in containment/wrapping/validation belongs in fl1nt; a wrong *decision* about escalation, budgets, or confirmations belongs here.

## Threat model (summary)

| Class | Examples | Standing assumption |
| --- | --- | --- |
| Untrusted | LLM/model output, tool results, MCP content, workspace files, skill/agent markdown | Bounded, validated, wrapped by fl1nt primitives; the engine never loosens a floor to keep a run alive |
| Trusted | operator configuration, provider credentials, the embedding application's own callbacks | Engine still verifies defensively (defense in depth) |

Full engine-side model: [specs/architecture/security-model.md](specs/architecture/security-model.md). Full host-side model: c0wrk's `SECURITY.md` (its Mechanism Ownership table is the authoritative per-mechanism split).

## Hard constraints for code changes (binding for AI agents)

1. **The floor is never weakened from the engine.** No engine change may bypass, duplicate, or relax a fl1nt containment/wrapping/validation primitive. An engine that needs different behavior from a floor primitive changes the primitive in fl1nt first (with its tests), never works around it here.
2. **Fail-closed decisions.** An unknown policy, an unresolvable escalation, or a judge that cannot run is a denial (or a forced confirmation), never a silent allow.
3. **No new dependencies without review.** Each third-party addition is a deliberate, pinned, CVE-reviewed decision recorded in an ADR (see `make vulncheck`).
4. **Public API is a trust boundary.** sp4rk is consumed by downstream hosts: every exported symbol is API — behavior changes to security-relevant exported semantics require an ADR/spec update in the same change.
5. **Tests ride with behavior.** Engine security behavior lands together with the tests that pin it; spec updates land in the same change (the "security does not drop" criterion of c0wrk ADR-140).

## Reporting a vulnerability

This repository is a private part of the v0lka agent stack. Report suspected vulnerabilities through the owner's private channel (a GitHub security advisory on the repository once it is public, or direct contact). Do not open public issues for suspected vulnerabilities.
