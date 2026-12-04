# Security: Prompt Injection Defense

> **Moved to fl1nt.** This guide now lives in the fl1nt documentation set: [fl1nt/docs/security.md](https://github.com/v0lka/fl1nt/blob/main/docs/security.md).
>
> The packages it documents (`security`, `tools`, `tools/mcp`) are part of the `github.com/v0lka/fl1nt` module; sp4rk requires that module and re-exports only the historical spellings it keeps for source compatibility. This page is retained so existing links resolve.

The moved guide covers untrusted-content boundary wrapping, tag stripping and the default deny/cap rules behind the tool judges.

What stays in this repository: the framework-level consequence: `InjectionDefenseEnabled` is off by default, so a tool must call `security.WrapUntrustedContent` inside its own `Execute`. See [Getting started](getting-started.md).
