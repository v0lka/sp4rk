# Memory Management

> **Moved to fl1nt.** This guide now lives in the fl1nt documentation set: [fl1nt/docs/memory.md](https://github.com/v0lka/fl1nt/blob/main/docs/memory.md).
>
> The packages it documents (`memory`) are part of the `github.com/v0lka/fl1nt` module; sp4rk requires that module and re-exports only the historical spellings it keeps for source compatibility. This page is retained so existing links resolve.

The moved guide covers `ContextWindow`, fill tracking, the compaction strategies, pruning and history mutation.

What stays in this repository: how the framework builds and drives a context window per run — fill checks, compaction events and resume seeding. See [Agent Executor](agent-executor.md) and [Orchestration](orchestration.md).
