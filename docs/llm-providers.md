# LLM Providers

> **Moved to fl1nt.** This guide now lives in the fl1nt documentation set: [fl1nt/docs/llm-providers.md](https://github.com/v0lka/fl1nt/blob/main/docs/llm-providers.md).
>
> The packages it documents (`llm`) are part of the `github.com/v0lka/fl1nt` module; sp4rk requires that module and re-exports only the historical spellings it keeps for source compatibility. This page is retained so existing links resolve.

The moved guide covers providers (Anthropic, OpenAI Chat Completions and Responses, Google generateContent), the `Router`, the model registry, token counting, purpose-aware sampling defaults, retries and the truncation signal.

What stays in this repository: how the framework configures providers and models — `sp4rk.Config.LLM`, `LLMConfig.Providers`, and switching the active model at runtime. See [Getting started](getting-started.md) and [Fluent API](fluent-api.md).
