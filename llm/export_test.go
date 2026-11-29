package llm

import "log/slog"

// FinalizeToolCallArgumentsForTest exposes finalizeToolCallArguments to the
// external test package (toolcall_diagnostics_ext_test.go, package llm_test).
// That test decodes repaired payloads into github.com/v0lka/sp4rk/tools/
// builtins input types — builtins imports llm, so an in-package test import
// would form an import cycle.
func FinalizeToolCallArgumentsForTest(logger *slog.Logger, provider, finishReason, model string, calls []ToolCall) {
	finalizeToolCallArguments(logger, provider, finishReason, model, calls)
}
