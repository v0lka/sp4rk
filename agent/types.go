package agent

import (
	"context"
	"encoding/json"

	"github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

// Step — single iteration of the ReAct loop.
type Step struct {
	Thought          string `json:"thought"`
	ReasoningContent string `json:"reasoning_content,omitempty"` // chain-of-thought from reasoning models (DeepSeek)
	// ReasoningItems carries reasoning output items from the OpenAI Responses API.
	// Each item has an ID required for round-tripping to the API to maintain the
	// reasoning chain across ReAct iterations. Populated only by the Responses API
	// provider; mirrors llm.Message.ReasoningItems so it survives the Step boundary.
	ReasoningItems []llm.ReasoningItem `json:"reasoning_items,omitempty"`
	// ThinkingBlocks carries the Anthropic extended-thinking blocks
	// (thinking + redacted_thinking, with their signatures) the provider
	// returned for this step. Mirrors llm.Message.ThinkingBlocks so they
	// survive the Step boundary: the Anthropic Messages API rejects a
	// thinking-enabled continuation whose assistant turns lack their original
	// thinking blocks, so these must round-trip through BuildPrompt back onto
	// the wire byte-for-byte (the signature covers the exact thinking text).
	ThinkingBlocks []llm.ThinkingBlock `json:"thinking_blocks,omitempty"`
	// Action is the tool call requested by the model in this step.
	Action llm.ToolCall `json:"action"`
	// Observation is the tool result (possibly truncated) fed back to the model.
	Observation string `json:"observation"`
	// IsError is true when the tool execution returned an error result
	// (ToolResult.IsError). Used by the mutation gate to avoid counting failed
	// mutating tools (e.g. a write_file that errored) as successful mutations.
	IsError bool `json:"is_error,omitempty"`
	// ErrorKind classifies the error when IsError is true, carrying the typed
	// class of the ToolResult the step was built from (tools.ToolErrorInvalidCall
	// for a malformed call — schema/parse/lookup rejection; execution for a
	// tool that ran and failed or an executor-synthesised error) so hosts can
	// tell a fix-your-arguments failure from a genuine execution failure
	// without parsing Observation. "" when the step is not an error or the
	// producing result was unclassified (ErrorResult keeps the zero kind).
	ErrorKind  tools.ToolErrorKind `json:"error_kind,omitempty"`
	TokensUsed int                 `json:"tokens_used"`
	// UserNudge is an optional user message injected into the context (e.g., step limit nudges).
	// When set, this is added as a user message after the step's normal messages.
	UserNudge string `json:"user_nudge,omitempty"`
	// ResponseGroup links steps from the same LLM response when multiple tool calls were returned.
	// Steps with the same non-zero ResponseGroup value came from one response and should be
	// rendered as one assistant message with multiple tool_calls in BuildPrompt().
	// Zero means standalone step (single tool call).
	ResponseGroup int64 `json:"response_group,omitempty"`
	// IsUntrusted indicates the Observation came from an untrusted external source
	// (web, MCP, filesystem) and should be wrapped in <untrusted-content> tags
	// before entering the LLM context as a prompt injection defense.
	IsUntrusted bool `json:"is_untrusted,omitempty"`
	// CacheHash holds the short (abbreviated) hash of the full (pre-truncation)
	// tool result stored in ToolResultCache — a git-style prefix of the SHA256,
	// unique within the session. Empty for non-cacheable tools or when the cache
	// is disabled. Used by ContextWindow to replace old tool results with a
	// cache reference (regular history mutation), reducing O(n²) replay cost.
	CacheHash string `json:"cache_hash,omitempty"`
	// Images carries the visual content blocks (screenshots, rendered
	// previews) the tool returned in this step's result (mirrors
	// tools.ToolResult.Images). They ride the tool-role message built by
	// memory.ContextWindow (as Message.ContentBlocks) while the step's live
	// observation is rendered; when history mutation or pruning replaces the
	// content, the images are dropped and a
	// "[image evicted — re-call <tool>]" note is appended instead (images
	// are not in the textual ToolResultCache). Compaction flattens them to
	// "[image attached]". Empty for text-only results — the zero value
	// preserves the legacy behavior byte-for-byte.
	Images []llm.ContentBlock `json:"images,omitempty"`
	// MutationEpoch records the ContextWindow history-mutation epoch the step
	// was created in. The window bumps its epoch counter whenever a history
	// rewrite invalidates the request prefix (tool-result eviction or output
	// pruning crossing a new boundary, or compaction freezing the prefix), and
	// BuildPrompt renders ThinkingBlocks only for steps whose epoch matches
	// the current one: an Anthropic thinking block's signature is bound to the
	// exact prefix it was generated against, so replaying it over a mutated
	// prefix is rejected by the API (or silently dropped). Steps created after
	// the mutation keep carrying (valid) blocks; steps created before it stop
	// — the "strip the thinking blocks from the edited turn on" contract.
	// Stamped by the ContextWindow on AddStep/SeedSteps; hosts that rebuild
	// history from their own persistence leave the zero value, which renders
	// blocks against a fresh window's epoch 0 (faithful rebuilds keep them
	// valid).
	MutationEpoch int `json:"mutation_epoch,omitempty"`
}

// ExecutorResult — result of Executor.Run.
type ExecutorResult struct {
	Output   string `json:"output"`
	Steps    []Step `json:"steps"`
	Finished bool   `json:"finished"` // true if finish action, false if budget exhausted
	// AbortReason carries a short, structured cause when the run did not finish
	// (Finished=false) but Output holds a meaningful answer rather than an abort
	// message (e.g. the mutation gate rejecting a finish). Empty when Output
	// already carries the abort reason, or when the run finished.
	AbortReason string `json:"abort_reason,omitempty"`
	// Summary carries the model's own final text (the assistant message for the
	// response that ended the run) when the run terminated on a host-designated
	// stop tool (see Executor.SetStopTools) rather than the inline finish tool.
	// A stop tool has no `answer` argument, so Output alone holds only the tool's
	// short confirmation; Summary preserves the turn's modeled output for callers
	// that need it (e.g. the goal loop seeding the independent verifier). Always
	// empty for runs that do not end on a stop tool.
	Summary string `json:"summary,omitempty"`
}

// SubAgentResult — result from a SubAgent.
type SubAgentResult struct {
	StepID string `json:"step_id"`
	Output string `json:"output"`
	Error  error  `json:"-"`
	Steps  []Step `json:"steps,omitempty"` // actual executor steps (tool calls + observations)
	// Summary carries the model's own final text when the subagent terminated
	// on a host-designated stop tool (see Executor.SetStopTools) rather than the
	// inline finish tool. Output then holds only the stop tool's short
	// confirmation; Summary preserves the turn's modeled output. Empty for runs
	// that did not end on a stop tool. Mirrors ExecutorResult.Summary.
	Summary string `json:"summary,omitempty"`
}

// FillCheck represents the result of a context window fill check.
type FillCheck struct {
	Percent float64
	Status  string // "ok", "compact", "warning", "emergency", "reject"
	Used    int
	Max     int
}

// ToolResultBudget — tool result truncation config.
type ToolResultBudget struct {
	HardCapTokens   int
	MaxFillFraction float64
}

// ToolTruncationConfig — per-tool truncation defaults for Stage 1 (line/byte-based).
// Applied before the token-based ToolResultBudget (Stage 2).
type ToolTruncationConfig struct {
	MaxLines int // 0 = no line-based truncation
	MaxBytes int // 0 = no byte-based truncation
}

// CircuitBreakerConfig — circuit breaker thresholds for executor protection.
type CircuitBreakerConfig struct {
	RepeatNudgeThreshold     int // consecutive identical tool calls before nudge
	RepeatAbortThreshold     int // consecutive identical tool calls before abort
	TruncationAbortThreshold int // consecutive truncated responses before abort
	ParseErrorAbortThreshold int // consecutive parse errors on same tool before abort

	// Schema-validation rejection detector: catches consecutive tool inputs
	// rejected by schema validation (registry pre-dispatch, batch pre-flight).
	// Not keyed per tool — the measured failure ("cannot produce schema-valid
	// input") is tool-agnostic.
	ValidationErrorAbortThreshold int // consecutive schema-validation rejections before abort

	// Builtin contract-rejection detector: catches consecutive invalid_call
	// results on the same tool that are neither parse errors nor
	// schema-validation rejections — a builtin's own argument contract
	// rejecting the input (update_checklist's format validation, edit_file's
	// old_string mismatch). Keyed per tool like parse errors: the failing
	// contract belongs to one tool, and interleaved failures of DIFFERENT
	// tools are separate streaks, not one escalating loop.
	ContractRejectAbortThreshold int // consecutive contract rejections on the same tool before abort

	// Fruitless result detector: catches consecutive minimal-result calls
	FruitlessNudgeThreshold int // consecutive minimal-result calls before nudge (default: 4)
	FruitlessAbortThreshold int // consecutive minimal-result calls before abort (default: 6)
	FruitlessMaxResultLen   int // result length at or below which a call is "fruitless" (default: 32)

	// Same-tool repetition detector: catches same tool with varied args but similar results
	SameToolRepeatNudgeThreshold int // same tool with varied args, similar results (default: 6)
	SameToolRepeatAbortThreshold int // abort threshold (default: 10)
	SameToolResultSizeDelta      int // max result length difference to consider "similar" (default: 64)
}

// LLMCaller is the interface Executor needs from the LLM layer.
type LLMCaller interface {
	Call(ctx context.Context, req llm.ChatRequest) (resp *llm.ChatResponse, err error)
}

// ToolExecutor is the interface Executor needs from the tools layer.
type ToolExecutor interface {
	Execute(ctx context.Context, name string, input json.RawMessage) (result tools.ToolResult, err error)
	// GetToolSource returns the source of a tool (e.g., "core", "mcp:<server>").
	// Returns empty string if the tool is not found.
	GetToolSource(name string) string
	// IsToolUntrusted reports whether a tool's output is from an untrusted external source.
	// Returns true for MCP-sourced tools and tools with IsUntrusted() == true.
	IsToolUntrusted(name string) bool
	// CacheStrategy reports the cache mode the executor should use for a tool's
	// result. The default (tools.CacheModeDefault) keeps the existing heuristic.
	// A read tool may opt into tools.CacheModeContentBacked by implementing
	// tools.ContentBackedReader, so a transformed view of a file (e.g. a decoded
	// or converted representation) is cached in memory instead of being streamed
	// from the raw bytes on disk.
	CacheStrategy(ctx context.Context, name string, input json.RawMessage) tools.CacheMode
}

// batchInputValidator is the optional ToolExecutor capability the batch
// meta-tool's pre-flight uses: validate a tool input against its declared
// schema without executing anything, mirroring exactly what the tool source's
// Execute will enforce per call. *tools.ToolRegistry implements it; sources
// without schema access (test fakes) simply omit the method and the batch
// pre-flight is skipped fail-open — per-call validation remains the only
// gate, exactly as before the pre-flight existed.
type batchInputValidator interface {
	ValidateInput(name string, input json.RawMessage) error
}

// CompactionStrategy defines an algorithm for compressing step history.
type CompactionStrategy interface {
	Compact(ctx context.Context, steps []Step, budgetTokens int) []llm.Message
}

// CompactionResult holds before/after fill percentages from a compaction operation.
type CompactionResult struct {
	BeforePercent float64
	AfterPercent  float64
}

// VulnerableOutput describes a tool output that will be pruned on the next pruning cycle.
type VulnerableOutput struct {
	ToolName  string // name of the tool that produced the output
	InputHint string // human-readable summary of tool input (file path, pattern, etc.)
}

// ContextManager is the interface Executor needs for context window management.
// NOTE: This is the sp4rk-level interface WITHOUT SetTask (the host application adds that).
type ContextManager interface {
	BuildPrompt() []llm.Message
	AddStep(step Step)
	Compact(ctx context.Context) *CompactionResult
	SetStrategy(strategy CompactionStrategy)
	CheckFill() FillCheck
	CorrectTokenCount(apiInputTokens int)
	FillPercent() float64
	AvailableTokens() int
	OutputLimit() int
	VulnerableOutputs() []VulnerableOutput
}

// InterjectionConsumer is an optional capability interface for
// ContextManager implementations that hold a one-shot pending user message
// (set via the orchestration.InterjectionAware capability by the Conductor).
// The executor calls ConsumePendingUserInterjection after a successful LLM
// response so the nudge — which BuildPrompt appends on every call until
// consumed — is retired after exactly one successful LLM call.
//
// Decoupling the nudge's lifetime from BuildPrompt lets it survive a
// reactive-compaction retry: callLLMWithReactiveCompaction calls BuildPrompt a
// second time after the first LLM call fails with context-exceeded, and
// without an explicit consume-on-success the nudge would be silently dropped
// on the failed first attempt. A ContextManager that does not implement this
// interface simply keeps re-appending a pending nudge until the host clears it
// (graceful degradation). sp4rk's memory.ContextWindow implements it.
type InterjectionConsumer interface {
	ConsumePendingUserInterjection()
}

// ToolOverheadAware is an optional capability interface for ContextManager
// implementations that can reserve a fixed token allowance for the per-request
// tool schemas the executor attaches to every LLM call. The executor estimates
// the size of the tool definitions it builds and reports it once via
// SetToolOverhead; the window then subtracts that reserve from EffectiveMax so
// compaction/fill thresholds reflect the true wire usage (which includes tool
// schemas) instead of under-estimating it. Implementations that do not declare
// this interface skip the reserve (graceful degradation). sp4rk's
// memory.ContextWindow implements it.
type ToolOverheadAware interface {
	SetToolOverhead(tokens int)
}

// ContextWindowSizeProvider is an optional capability interface exposing the
// model's advertised context-window size. The executor uses it to signal when
// the real API-reported input tokens approach the server's KV-cache limit,
// independent of the budget-based fill percentage (a soft estimate that
// excludes tool schemas and framing). Implementations that do not declare this
// interface skip the signal (graceful degradation). sp4rk's memory.ContextWindow
// implements it.
type ContextWindowSizeProvider interface {
	ContextWindowSize() int
}

// StepLimitResponse represents the user's decision when the agent's step limit is reached.
type StepLimitResponse string

const (
	// StepLimitAllowOnce grants exactly one additional iteration.
	StepLimitAllowOnce StepLimitResponse = "allow_once"
	// StepLimitAllowMore grants a full batch of additional iterations equal to
	// the agent's configured step budget (maxSteps), letting execution run for
	// another complete round beyond the current limit.
	//
	// This budget extension applies only at the step-limit boundary. When a
	// circuit breaker (truncation, repeated or identical tool calls, fruitless
	// results, or parse errors) reaches the limit instead, AllowMore is treated
	// as a reprieve equivalent to StepLimitAllowOnce: the breaker's consecutive
	// counter is reset so the loop can continue within its remaining budget, but
	// no additional iterations are granted.
	StepLimitAllowMore StepLimitResponse = "allow_more"
	// StepLimitAllowAlways removes the step limit for the remainder of this execution.
	StepLimitAllowAlways StepLimitResponse = "allow_always"
	// StepLimitDeny terminates execution (current behavior).
	StepLimitDeny StepLimitResponse = "deny"
)

// TrajectoryStore is a mutable holder for the executor's current trajectory.
// The executor syncs its step history to the store at each loop iteration so
// tools (e.g. reflect) can access the trajectory via context.
//
// Concurrency: the executor calls Sync/Steps from the ReAct loop goroutine.
// When sub-agents run in parallel, each has its own executor and thus its own
// store, so cross-goroutine access is uncommon — but tools reading the store
// via TrajectoryStoreFromContext may run on a different goroutine. Implementations
// that share state across goroutines MUST be safe for concurrent use.
type TrajectoryStore interface {
	Sync(steps []Step)
	Steps() []Step
}

type trajectoryStoreKey struct{}

// WithTrajectoryStore injects a TrajectoryStore into the context.
func WithTrajectoryStore(ctx context.Context, store TrajectoryStore) context.Context {
	return context.WithValue(ctx, trajectoryStoreKey{}, store)
}

// TrajectoryStoreFromContext extracts the TrajectoryStore from the context, or returns nil.
func TrajectoryStoreFromContext(ctx context.Context) TrajectoryStore {
	if v, ok := ctx.Value(trajectoryStoreKey{}).(TrajectoryStore); ok {
		return v
	}
	return nil
}
