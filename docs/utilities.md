# Utilities

> **Moved to fl1nt.** This guide now lives in the fl1nt documentation set: [fl1nt/docs/utilities.md](https://github.com/v0lka/fl1nt/blob/main/docs/utilities.md).
>
> The packages it documents (`pathutil`, `safeio`, `strutil`, `sysproc`, `ignore`, `appendcodec`) are part of the `github.com/v0lka/fl1nt` module; sp4rk requires that module and re-exports only the historical spellings it keeps for source compatibility. This page is retained so existing links resolve.

The moved guide covers path containment and resolution, hardened non-blocking file I/O, UTF-8 truncation, child-process containment, multi-root ignore rules and append-safe compression codecs.

What stays in this repository: nothing framework-specific: these packages are used by sp4rk internally and configured through the components that call them.
