# Tools

> **Moved to fl1nt.** This guide now lives in the fl1nt documentation set: [fl1nt/docs/tools.md](https://github.com/v0lka/fl1nt/blob/main/docs/tools.md).
>
> The packages it documents (`tools`, `tools/builtins`, `tools/builtins/websearch`, `tools/judgeprompts`) are part of the `github.com/v0lka/fl1nt` module; sp4rk requires that module and re-exports only the historical spellings it keeps for source compatibility. This page is retained so existing links resolve.

The moved guide covers the `Tool` interface, `BaseTool`, capability groups, the thread-safe `ToolRegistry`, `ToolPolicy`, schema sanitization and the built-in tool catalog.

What stays in this repository: how the framework exposes the registry (`fw.ToolRegistry()`), which built-ins it registers for you, and how a subagent's tool budget is applied. See [Subagent Profiles](agents.md#subagent-profiles-in-the-execution-layer) and [Fluent API](fluent-api.md).
