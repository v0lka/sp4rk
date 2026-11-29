package agent

import (
	"time"

	"github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

// Events defines universal agent lifecycle events.
// Any agent system (not just the host application) can implement this interface.
//
// Concurrency: when sub-agents run in parallel (RunSubAgentsParallel), each
// sub-agent goroutine invokes emitter methods concurrently. Implementations
// MUST be safe for concurrent use (e.g. guard shared state with a mutex).
//
// BREAKING CHANGE (v0.x): Finishing(stepNum int, summary string) was added;
// SubAgentPaused(stepID string, duration time.Duration) was added;
// SubAgentComplete gained an errMsg argument, becoming
// SubAgentComplete(stepID string, success bool, duration time.Duration, errMsg string);
// and SubAgentLaunch gained a model argument, becoming
// SubAgentLaunch(stepID, description, model string) — model is the host-rendered,
// display-only model identity carried verbatim into the event ("" when none); it
// does NOT pin the model (pinning is the caller's concern, ADR-012).
// All implementations of Events (and orchestration.Events, which embeds it)
// MUST implement these methods or fail to compile. A no-op stub is provided by
// NoopEvents for struct embedding convenience.
type Events interface {
	StepStart(stepNum int)
	Thought(stepNum int, content, reasoning string)
	ToolCall(stepNum, callIdx int, toolName, argsPreview, source string)
	ToolResult(stepNum, callIdx, resultLen int, preview string, isError bool)
	StepComplete(stepNum int, duration time.Duration)
	SubAgentLaunch(stepID, description, model string)
	// SubAgentComplete is emitted when a sub-agent finishes (or fails). success
	// reports whether the executor finished without error, and errMsg carries
	// the failure reason ("" on success) — the sub-agent counterpart of the
	// failure reason a host surfaces for a step that did not succeed.
	SubAgentComplete(stepID string, success bool, duration time.Duration, errMsg string)
	// SubAgentPaused is emitted instead of SubAgentComplete when the sub-agent
	// stopped via a cooperative pause checkpoint (executor.ErrPaused) rather
	// than finishing or failing. A pause is a recoverable checkpoint, not a
	// failure: the trajectory so far is preserved in the SubAgentResult and the
	// host may resume it later.
	SubAgentPaused(stepID string, duration time.Duration)
	AssistantChunk(content string)
	AssistantDone(content string, inputTokens, outputTokens int)
	ContextFill(fillPercent float64, usedTokens, maxTokens int, status string, stepID string)
	ContextCompaction(beforePercent, afterPercent float64, stepID string)

	Finishing(stepNum int, summary string)

	// ExecutorDiagnostic reports internal executor lifecycle events (nudges, circuit breakers,
	// truncation, compaction errors, parse errors). The event parameter identifies
	// what happened and details carries structured data.
	ExecutorDiagnostic(stepNum int, event string, details map[string]any)
}

// ToolCallIDEvents optionally lets an emitter return the ID it assigned to a
// call event. The executor threads this ID into only that call's tool context.
// An Events implementation without this method keeps its existing behavior.
type ToolCallIDEvents interface {
	ToolCallWithID(stepNum, callIdx int, toolName, argsPreview, source string) string
}

func emitToolCallWithID(emitter Events, stepNum, callIdx int, toolName, argsPreview, source string) string {
	if withID, ok := emitter.(ToolCallIDEvents); ok {
		return withID.ToolCallWithID(stepNum, callIdx, toolName, argsPreview, source)
	}
	emitter.ToolCall(stepNum, callIdx, toolName, argsPreview, source)
	return ""
}

// ToolResultKindEvents optionally lets an emitter receive the typed error
// class of a tool result (tools.ToolErrorKind — invalid_call vs execution,
// "" for an unclassified/legacy error or a non-error) alongside the base
// ToolResult payload, so a host can sort failures by stage without parsing
// the preview prose. The executor routes EVERY tool-result emission through
// emitToolResultWithKind: an Events implementation with this method receives
// ONLY the kind-bearing call for a result, one with the base Events alone
// keeps receiving the base ToolResult call exactly as before — the two are
// never both invoked for the same result.
type ToolResultKindEvents interface {
	ToolResultWithKind(stepNum, callIdx, resultLen int, preview string, isError bool, kind tools.ToolErrorKind)
}

// ToolResultImagesEvents optionally lets an emitter receive the image content
// blocks (tools.ToolResult.Images — screenshots, rendered previews) of a tool
// result alongside the base payload and the typed error class, so a host can
// render thumbnails or otherwise consume the visual result at emission time.
// Precedence mirrors ToolResultKindEvents: an Events implementation with this
// method receives ONLY the images-bearing call for a result (the kind rides
// its kind argument), one with ToolResultKindEvents alone keeps receiving the
// kind-bearing call, and a base-only emitter keeps receiving the base
// ToolResult call — exactly one of the three is invoked per result, never a
// combination. images is nil for every no-result path (rejections, parse
// errors, truncation) and for results that carried no image blocks.
type ToolResultImagesEvents interface {
	ToolResultWithImages(stepNum, callIdx, resultLen int, preview string, isError bool, kind tools.ToolErrorKind, images []llm.ContentBlock)
}

// emitToolResultFull is the single funnel behind every tool-result emission:
// it routes to the richest seam the emitter implements, exactly one call per
// result (Images > Kind > base).
func emitToolResultFull(emitter Events, stepNum, callIdx, resultLen int, preview string, isError bool, kind tools.ToolErrorKind, images []llm.ContentBlock) {
	if withImages, ok := emitter.(ToolResultImagesEvents); ok {
		withImages.ToolResultWithImages(stepNum, callIdx, resultLen, preview, isError, kind, images)
		return
	}
	if withKind, ok := emitter.(ToolResultKindEvents); ok {
		withKind.ToolResultWithKind(stepNum, callIdx, resultLen, preview, isError, kind)
		return
	}
	emitter.ToolResult(stepNum, callIdx, resultLen, preview, isError)
}

func emitToolResultWithKind(emitter Events, stepNum, callIdx, resultLen int, preview string, isError bool, kind tools.ToolErrorKind) {
	emitToolResultFull(emitter, stepNum, callIdx, resultLen, preview, isError, kind, nil)
}

// NoopEvents is a no-op implementation of Events.
type NoopEvents struct{}

var _ Events = (*NoopEvents)(nil)

// StepStart is a no-op.
func (n *NoopEvents) StepStart(_ int) {}

// Thought is a no-op.
func (n *NoopEvents) Thought(_ int, _, _ string) {}

// ToolCall is a no-op.
func (n *NoopEvents) ToolCall(_, _ int, _, _, _ string) {}

// ToolResult is a no-op.
func (n *NoopEvents) ToolResult(_, _, _ int, _ string, _ bool) {}

// StepComplete is a no-op.
func (n *NoopEvents) StepComplete(_ int, _ time.Duration) {}

// SubAgentLaunch is a no-op.
func (n *NoopEvents) SubAgentLaunch(_, _, _ string) {}

// SubAgentComplete is a no-op.
func (n *NoopEvents) SubAgentComplete(_ string, _ bool, _ time.Duration, _ string) {}

// SubAgentPaused is a no-op.
func (n *NoopEvents) SubAgentPaused(_ string, _ time.Duration) {}

// AssistantChunk is a no-op.
func (n *NoopEvents) AssistantChunk(_ string) {}

// AssistantDone is a no-op.
func (n *NoopEvents) AssistantDone(_ string, _, _ int) {}

// ContextFill is a no-op.
func (n *NoopEvents) ContextFill(_ float64, _, _ int, _, _ string) {}

// Finishing is a no-op.
func (n *NoopEvents) Finishing(_ int, _ string) {}

// ContextCompaction is a no-op.
func (n *NoopEvents) ContextCompaction(_, _ float64, _ string) {}

// ExecutorDiagnostic is a no-op.
func (n *NoopEvents) ExecutorDiagnostic(_ int, _ string, _ map[string]any) {}
