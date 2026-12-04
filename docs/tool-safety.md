# Tool Safety & Execution Context

> **Moved to fl1nt.** This guide now lives in the fl1nt documentation set: [fl1nt/docs/tool-safety.md](https://github.com/v0lka/fl1nt/blob/main/docs/tool-safety.md).
>
> The packages it documents (`tools`) are part of the `github.com/v0lka/fl1nt` module; sp4rk requires that module and re-exports only the historical spellings it keeps for source compatibility. This page is retained so existing links resolve.

The moved guide covers the judge contract (`ToolJudger`, `JudgeOutcome`, `JudgeSeverity`, judge reason codes and the confirmation funnel), shell-command analysis, file coherence, environment info and symlink extraction. The LLM-backed judge that calls a model is host material — the module ships the contract, the path-locality helpers and the `judgeprompts` templates only.

What stays in this repository: how a host wires a confirmation funnel — `sp4rk.Config.ConfirmFunc`, HITL integration, and the executor circuit breakers that consume a judge escalation. See [Human-in-the-Loop](hitl.md) and [Agent Executor](agent-executor.md#circuit-breakers).
