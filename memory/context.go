// Package memory provides working memory management, compaction strategies, and procedural memory for agent sessions.
package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync/atomic"

	sdkagent "github.com/v0lka/sp4rk/agent"
	"github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/prompt"
	"github.com/v0lka/sp4rk/security"
	"github.com/v0lka/sp4rk/strutil"
)

// CompactionThresholds configures when context compaction triggers.
type CompactionThresholds struct {
	PredictivePercent int // Context fill % that triggers predictive compaction
	WarningPercent    int // Context fill % that triggers warning-level compaction
	EmergencyPercent  int // Context fill % that triggers emergency compaction
}

// ToolOutputPruning configures selective pruning of old tool outputs.
type ToolOutputPruning struct {
	KeepLastN        int
	ProtectedTools   []string
	PlaceholderText  string
	ThresholdPercent float64      // Context fill % below which pruning is skipped (default: 50)
	Logger           *slog.Logger // Optional logger for pruning diagnostics
}

// HistoryMutation configures regular (non-emergency) mutation of step history
// to reduce O(n²) replay cost. Unlike emergency compaction (triggered by fill
// %), history mutation runs on every BuildPrompt call and replaces old tool
// results with cache references, evicts bookkeeping outputs, and deduplicates
// repeated reads. Information is preserved via ToolResultCache — the LLM can
// retrieve evicted content via tool_result_read.
type HistoryMutation struct {
	// ToolResultEvictionStep is the number of steps after which a tool result
	// is replaced with a cache reference. 0 disables eviction (full results
	// kept indefinitely, subject to pruning/compaction).
	ToolResultEvictionStep int
	// EvictStepStatus enables immediate eviction of update_checklist results
	// (pure bookkeeping, no information loss). Also matches the legacy
	// set_step_status name for old session history.
	EvictStepStatus bool
	// DedupRepeatedReads replaces duplicate file-read results (same path +
	// mtime) with a reference to the earlier result's cache hash.
	DedupRepeatedReads bool
	// CohortSize quantizes the boundary advance of age-based eviction (and
	// of the pruning KeepLastN window, which shares this knob) into
	// K-sized cohorts: steps cross the eviction/pruning threshold together
	// in batches of K instead of one per BuildPrompt, so the request prefix
	// stays byte-stable between cohort boundaries and provider auto
	// prompt-caching is not invalidated on every turn. At each cohort
	// boundary exactly K more steps cross together; their content remains
	// recoverable via ToolResultCache (eviction) and mutation-before-pruning
	// ordering and placeholder protection are unchanged. Same-build
	// mechanisms (EvictStepStatus, DedupRepeatedReads) are not affected —
	// they never age across builds. Values <= 1 (including the zero value,
	// i.e. unset) preserve the legacy per-step boundary advance. The host
	// config layer owns the production default (5); the package never
	// defaults the zero value.
	CohortSize int
	// Logger is an optional logger for mutation diagnostics.
	Logger *slog.Logger
}

// evictionReferenceText returns the placeholder text for an evicted tool result.
func evictionReferenceText(hash string) string {
	return fmt.Sprintf("[Result evicted to cache. Use tool_result_read(hash=%q, start_line=1, num_lines=N) to retrieve the full content.]", hash)
}

// imageEvictedText returns the placeholder appended to a tool message whose
// image content blocks were dropped by history mutation or pruning. Unlike
// text (recoverable from ToolResultCache via the cache hash), images are not
// cached, so the only recovery path is calling the tool again — the
// placeholder names it.
func imageEvictedText(toolName string) string {
	return "\n[image evicted — re-call " + toolName + "]"
}

// stepStatusEvictedText is the placeholder for evicted checklist results.
const stepStatusEvictedText = "[checklist update — evicted]"

// ContextWindow — managed representation of the LLM context window.
type ContextWindow struct {
	systemPrompt string
	taskContent  string // formatted task content (user message)
	// taskContentBlocks, when non-empty, carries structured content blocks
	// (text + images) for the task user message. When set, BuildPrompt emits
	// a Message with ContentBlocks; providers render the blocks and, if they
	// contain no text block, fall back to taskContent (via
	// llm.NormalizeContentBlocks). nil/empty preserves the legacy text-only
	// SetTask path (backward compatible).
	taskContentBlocks []llm.ContentBlock
	planContent       string // formatted plan content (system message)
	steps             []sdkagent.Step
	strategy          sdkagent.CompactionStrategy
	tracker           *llm.ContextTokenTracker
	modelMeta         llm.ModelMetadata
	thresholds        CompactionThresholds
	pruning           ToolOutputPruning
	mutation          HistoryMutation
	safetyMargin      int // percentage of context window reserved as safety margin (default: 5)

	// toolOverhead is a fixed token allowance reserved out of the context
	// budget for the per-request tool schemas the executor attaches to every
	// LLM call. Tool schemas are not counted by the conversation tracker
	// (which only estimates message history), so without this reserve the
	// fill estimate under-counts against local/self-hosted engines whose KV
	// cache overflows on the true wire size. Set via SetToolOverhead — at
	// RUN boundaries (executor.Run), not only during host setup — so it is
	// stored atomically: a host reading fill metrics
	// (EffectiveMax/FillPercent/AvailableTokens) from another goroutine
	// while a step's Run re-sets the reserve must not race on it.
	toolOverhead atomic.Int64

	// priorConversation holds messages from previous exchanges (prior
	// user/assistant turns) that should appear in the prompt before the
	// current task content. This lets a top-level agent (e.g. the Conductor)
	// see the dialogue context leading up to the current message — without
	// it, a follow-up like "implement variant a" has no referent.
	priorConversation []llm.Message

	// injectionDefenseEnabled gates the prompt injection defense wrapping (<untrusted-content> tags).
	injectionDefenseEnabled bool

	// compactedMessages stores the frozen prefix produced by the last Compact() call.
	// When non-nil, buildStepMessages prepends this instead of converting
	// steps[:compactedThroughIndex]. Steps appended after that point (the
	// "tail") are still rendered normally and combined with this prefix, so
	// that adding a step never forces a full reversion to the raw,
	// unbounded step history — see compactedThroughIndex.
	compactedMessages []llm.Message

	// compactedThroughIndex is the number of leading entries in steps that are
	// already represented by compactedMessages. Only steps[compactedThroughIndex:]
	// need to be converted on subsequent BuildPrompt calls, until the next Compact().
	compactedThroughIndex int

	// pendingUserInterjection is a one-shot user message appended as the FINAL
	// message after the seeded step history. It is used for resume-with-nudge:
	// when an execution is resumed from a checkpoint, the caller may attach a
	// user nudge (e.g. "try variant B instead") that must land next to the
	// pending tool result in the very next LLM call.
	//
	// BuildPrompt appends it on every call; it is NOT cleared here. The executor
	// retires the nudge via ConsumePendingUserInterjection after a successful
	// LLM response, so it survives a reactive-compaction retry without
	// duplicating across subsequent steps.
	pendingUserInterjection string

	// mutationEpoch counts prefix-invalidating history rewrites. It is bumped
	// when compaction freezes the prefix (Compact) and whenever the
	// eviction/pruning boundary moves between builds (advanceMutationEpoch).
	// Steps are stamped with the current epoch on AddStep/SeedSteps, and
	// buildAssistantMsg carriage renders ThinkingBlocks only for steps whose
	// epoch matches: a replayed thinking block's signature is bound to the
	// exact prefix it was generated against, so a block whose prefix was
	// mutated after generation must not go back on the wire.
	mutationEpoch int

	// lastEvictBoundary/lastPruneActive/lastPruneStart snapshot the
	// eviction/pruning boundary state observed by the previous BuildPrompt.
	// A change in any of the three means the rendered tool-result prefix
	// differs from the one the model last saw — mutationEpoch is bumped
	// before the new prefix is rendered. boundarySnapshotSet is false until
	// the first BuildPrompt (and reset by SeedSteps) so re-baselining after
	// a wholesale history replacement does not count as a mutation.
	lastEvictBoundary   int
	lastPruneActive     bool
	lastPruneStart      int
	boundarySnapshotSet bool
}

// noopCounter is a zero-cost TokenCounter used when no tracker is provided.
type noopCounter struct{}

func (n *noopCounter) Count(string) int                { return 0 }
func (n *noopCounter) CountMessages([]llm.Message) int { return 0 }

// ImageTokenEstimate reports 0 so AddImageDelta adds nothing: the tracker
// built on this counter keeps its "token accounting silently disabled"
// contract instead of counting only images.
func (n *noopCounter) ImageTokenEstimate() int { return 0 }

// defaultSafetyMargin is the default percentage of context window reserved as safety margin.
const defaultSafetyMargin = 5 // 5% of context window

// ContextWindowConfig configures a ContextWindow. Zero-value fields fall back
// to sensible defaults (see field comments); only ModelMeta is meaningfully
// required in practice.
type ContextWindowConfig struct {
	// SystemPrompt is the system prompt rendered at the start of every
	// prompt build. May contain a prompt.CacheBreakMarker.
	SystemPrompt string

	// ModelMeta describes the target model. If ContextWindow is 0 (unknown
	// model), a fallback of 128000 is used — a zero ContextWindow would
	// disable compaction entirely (EffectiveMax returns 0, CheckFill returns
	// "ok"), causing unbounded conversation growth until the API rejects the
	// request. If OutputLimit is 0, a fallback of 4096 is used.
	ModelMeta llm.ModelMetadata

	// Tracker counts tokens for fill tracking. nil disables token accounting
	// (compaction and fill warnings are silently disabled).
	Tracker *llm.ContextTokenTracker

	// Thresholds configures the compaction trigger percentages.
	Thresholds CompactionThresholds

	// Strategy is the compaction algorithm. nil disables compaction.
	Strategy sdkagent.CompactionStrategy

	// SafetyMarginPercent is the percentage of the context window reserved
	// as safety margin. Values <= 0 use the default (5).
	SafetyMarginPercent int

	// InjectionDefenseEnabled gates prompt-injection defense wrapping
	// (<untrusted-content> tags around tool outputs).
	InjectionDefenseEnabled bool

	// Pruning configures tool-output pruning. Zero value leaves pruning
	// disabled (ThresholdPercent 0) with a default placeholder text.
	Pruning ToolOutputPruning

	// MutationCohortSize seeds HistoryMutation.CohortSize — the K-sized
	// cohort quantization of the eviction/pruning boundary advance (see
	// HistoryMutation.CohortSize). Values <= 1 keep the legacy per-step
	// advance. A later SetHistoryMutation call replaces the whole mutation
	// struct, including this value.
	MutationCohortSize int
}

// NewContextWindow creates a new ContextWindow from the given config.
// Use SetHistoryMutation() to configure history mutation separately.
func NewContextWindow(cfg ContextWindowConfig) *ContextWindow {
	if cfg.ModelMeta.ContextWindow == 0 {
		cfg.ModelMeta.ContextWindow = 128000
	}
	if cfg.ModelMeta.OutputLimit == 0 {
		cfg.ModelMeta.OutputLimit = 4096
	}
	tracker := cfg.Tracker
	if tracker == nil {
		// Use a discard tracker to prevent nil dereference panics downstream.
		// Token accounting (compaction, fill warnings) will be silently disabled.
		tracker = llm.NewContextTokenTracker(&noopCounter{})
	}
	cw := &ContextWindow{
		systemPrompt:            cfg.SystemPrompt,
		modelMeta:               cfg.ModelMeta,
		tracker:                 tracker,
		thresholds:              cfg.Thresholds,
		strategy:                cfg.Strategy,
		injectionDefenseEnabled: cfg.InjectionDefenseEnabled,
		pruning:                 cfg.Pruning,
	}
	// Threshold fields default individually to sensible values when left
	// zero-valued, honoring the zero-value-falls-back contract documented on
	// ContextWindowConfig. Without this, a zero EmergencyPercent would make
	// CheckFill report "emergency" even at low fill (percent >= 0).
	def := DefaultCompactionThresholds()
	if cw.thresholds.PredictivePercent == 0 {
		cw.thresholds.PredictivePercent = def.PredictivePercent
	}
	if cw.thresholds.WarningPercent == 0 {
		cw.thresholds.WarningPercent = def.WarningPercent
	}
	if cw.thresholds.EmergencyPercent == 0 {
		cw.thresholds.EmergencyPercent = def.EmergencyPercent
	}
	safetyMarginPercent := cfg.SafetyMarginPercent
	if safetyMarginPercent <= 0 {
		safetyMarginPercent = defaultSafetyMargin
	}
	cw.safetyMargin = safetyMarginPercent
	if cw.pruning.PlaceholderText == "" {
		cw.pruning.PlaceholderText = "[Tool output pruned — not available in context. Use search_facts for stored findings, or re-read the file if needed. Do NOT fabricate content you cannot see.]"
	}
	// Pruning.ThresholdPercent is left at zero-value (disabled) unless
	// explicitly set. The config layer sets the default (e.g. 50%) via
	// config.yaml.
	// Seed the mutation cohort size from config so callers that build the
	// window purely from ContextWindowConfig get the quantized boundary
	// advance without a separate SetHistoryMutation call. A later
	// SetHistoryMutation replaces the whole struct, including this value.
	cw.mutation.CohortSize = cfg.MutationCohortSize
	return cw
}

// SetHistoryMutation configures regular history mutation (tool result eviction,
// step status eviction, dedup). Must be called before the first BuildPrompt.
func (cw *ContextWindow) SetHistoryMutation(m HistoryMutation) {
	cw.mutation = m
}

// EffectiveMax returns the effective maximum token count for the context window,
// accounting for output limit and safety margin.
//
// NOTE: This is the ongoing tracking formula used during the agent loop to manage
// context growth. It differs from Router.validateContextWindow (which is a
// last-chance guard before API submission) — the slight numeric divergence from
// integer vs float rounding is intentional and acceptable.
func (cw *ContextWindow) EffectiveMax() int {
	safetyMargin := cw.modelMeta.ContextWindow * cw.safetyMargin / 100
	return cw.modelMeta.ContextWindow - cw.modelMeta.OutputLimit - safetyMargin - int(cw.toolOverhead.Load())
}

// toolOverheadMaxReservePercent caps the tool-schema reserve at this share of
// the maximum reserve (ContextWindow − OutputLimit − safety margin). The cap
// guarantees EffectiveMax stays strictly positive no matter how large the
// estimated tool belt is: a reserve clamped to the full maxReserve would zero
// the budget, FillPercent would report 100%, and CheckFill would return
// "reject" with Max=0 on every step — deterministically aborting runs whose
// real requests still fit (the small-window local-model class this reserve
// exists for).
const toolOverheadMaxReservePercent = 80

// SetToolOverhead reserves a fixed token allowance out of the context budget
// for the per-request tool schemas the executor attaches to every LLM call.
// Implements agent.ToolOverheadAware so the executor can report the size of
// the tool definitions it builds; the reserve is then subtracted from
// EffectiveMax so fill/compaction thresholds reflect the true wire usage
// (which includes tool schemas) instead of under-estimating it.
//
// The reserve never consumes the whole budget: it is clamped to
// toolOverheadMaxReservePercent of the usable window, so EffectiveMax stays
// positive even for an over-sized (or over-estimated) tool belt. When the
// clamp bites, the fill percentage under-reserves and degrades gracefully —
// compaction fires later than ideal — instead of permanently reporting the
// window as full. Negative input clears a previous reserve.
//
// The executor calls this at the start of every Run (including resumed runs
// and per-step conductor runs), so the store is atomic — concurrent fill
// readers on other goroutines never race the write.
func (cw *ContextWindow) SetToolOverhead(tokens int) {
	if tokens < 0 {
		tokens = 0
	}
	// Clamp the reserve to a fraction of the usable budget so EffectiveMax
	// never reaches zero (and thus never goes negative): the tool-schema
	// reserve must not consume the output-limit and safety-margin allowances.
	maxReserve := cw.modelMeta.ContextWindow - cw.modelMeta.OutputLimit - cw.modelMeta.ContextWindow*cw.safetyMargin/100
	if maxReserve < 0 {
		maxReserve = 0
	}
	if limit := maxReserve * toolOverheadMaxReservePercent / 100; tokens > limit {
		tokens = limit
	}
	cw.toolOverhead.Store(int64(tokens))
}

// ContextWindowSize returns the model's advertised context-window size.
// Implements agent.ContextWindowSizeProvider so the executor can warn when the
// real API-reported input tokens approach the server's KV-cache limit,
// independent of the budget-based fill percentage (which is a soft estimate).
func (cw *ContextWindow) ContextWindowSize() int {
	return cw.modelMeta.ContextWindow
}

// FillPercent returns the current fill percentage of the context window.
func (cw *ContextWindow) FillPercent() float64 {
	effectiveMax := cw.EffectiveMax()
	if effectiveMax <= 0 {
		return 100.0
	}
	return float64(cw.tracker.EstimateTotal()) / float64(effectiveMax) * 100
}

// OutputLimit returns the model's maximum output token limit.
func (cw *ContextWindow) OutputLimit() int {
	return cw.modelMeta.OutputLimit
}

// AvailableTokens returns the number of tokens remaining in the context window.
func (cw *ContextWindow) AvailableTokens() int {
	available := cw.EffectiveMax() - cw.tracker.EstimateTotal()
	if available < 0 {
		return 0
	}
	return available
}

// CheckFill returns the current fill status.
func (cw *ContextWindow) CheckFill() sdkagent.FillCheck {
	used := cw.tracker.EstimateTotal()
	effectiveMax := cw.EffectiveMax()

	// When the effective budget is non-positive (output limit + safety margin
	// consume the entire window), the window is overcommitted. Report it as
	// full/reject so compaction and pruning agree with FillPercent (which
	// returns 100% in the same case).
	if effectiveMax <= 0 {
		return sdkagent.FillCheck{Percent: 100, Status: "reject", Used: used, Max: effectiveMax}
	}

	percent := float64(used) / float64(effectiveMax) * 100

	status := "ok"
	switch {
	case percent >= 100:
		status = "reject"
	case percent >= float64(cw.thresholds.EmergencyPercent):
		status = "emergency"
	case percent >= float64(cw.thresholds.WarningPercent):
		status = "warning"
	case percent >= float64(cw.thresholds.PredictivePercent):
		status = "compact"
	}

	return sdkagent.FillCheck{Percent: percent, Status: status, Used: used, Max: effectiveMax}
}

// CorrectTokenCount updates the tracker with the actual API input token count.
func (cw *ContextWindow) CorrectTokenCount(apiInputTokens int) {
	cw.tracker.Correct(apiInputTokens)
}

// Tracker returns the underlying ContextTokenTracker.
func (cw *ContextWindow) Tracker() *llm.ContextTokenTracker {
	return cw.tracker
}

// ContextTracker returns the underlying ContextTokenTracker. It is the same
// accessor as [ContextWindow.Tracker] under the name required by the
// orchestration package's TrackerProvider capability interface, so
// *ContextWindow satisfies it and the Conductor can wire API-reported token
// usage from the LLM caller back into this window's fill accounting. (The
// method set is matched structurally — memory does not import orchestration.)
func (cw *ContextWindow) ContextTracker() *llm.ContextTokenTracker {
	return cw.tracker
}

// SetTask sets the task content (user message in prompt).
// The caller is responsible for formatting the task, including any criteria or context.
// SetTask reverts to the text-only prompt path: any content blocks set by a
// prior SetTaskWithBlocks call are cleared so BuildPrompt emits a plain text
// user message.
func (cw *ContextWindow) SetTask(task string) {
	cw.taskContent = task
	cw.taskContentBlocks = nil
}

// SetTaskWithBlocks sets the task content along with structured content blocks
// (e.g. text + images) for the user message. When blocks is non-empty,
// BuildPrompt emits a Message carrying ContentBlocks alongside the task text;
// providers render the blocks and, if they contain no text block, fall back to
// the task text (via llm.NormalizeContentBlocks) so the instruction always
// reaches the model. Pass nil or an empty slice to revert to the legacy
// text-only SetTask path. The caller is responsible for formatting the task
// text and encoding any image blocks (base64 without the "data:" prefix).
func (cw *ContextWindow) SetTaskWithBlocks(task string, blocks []llm.ContentBlock) {
	cw.taskContent = task
	cw.taskContentBlocks = blocks
}

// SetPlan sets the plan content (system message in prompt).
// The caller is responsible for formatting the plan text.
func (cw *ContextWindow) SetPlan(planText string) {
	cw.planContent = planText
}

// SetPriorConversation sets messages from previous exchanges that should
// appear in the prompt between the system message(s) and the current task
// content. This gives the agent dialogue context for follow-up messages.
// Pass nil or an empty slice to clear prior conversation.
func (cw *ContextWindow) SetPriorConversation(msgs []llm.Message) {
	cw.priorConversation = msgs
}

// SetPendingUserInterjection sets a one-shot user message that BuildPrompt
// appends as the FINAL message after the seeded step history. It is meant for
// resume-with-nudge: when resuming an execution from a checkpoint, the caller
// can attach a user nudge that lands next to the pending tool result in the
// very next LLM call.
//
// The nudge is appended on every BuildPrompt until the executor retires it via
// ConsumePendingUserInterjection (called only after a successful LLM
// response), so it survives a reactive-compaction retry rather than being
// dropped on a failed first attempt. Pass "" to clear manually.
func (cw *ContextWindow) SetPendingUserInterjection(msg string) {
	cw.pendingUserInterjection = msg
}

// ConsumePendingUserInterjection retires the one-shot pending user message so
// it no longer appears in subsequent BuildPrompt calls. The executor calls
// this after a successful LLM response (the nudge was delivered to the model),
// which decouples the nudge's lifetime from BuildPrompt: it persists across a
// reactive-compaction retry (a second BuildPrompt after the first LLM call
// fails with context-exceeded) instead of being silently dropped. A no-op when
// no nudge is pending.
func (cw *ContextWindow) ConsumePendingUserInterjection() {
	cw.pendingUserInterjection = ""
}

// AddStep appends a step to the history and updates the token tracker.
// The token estimate is approximate — it concatenates content strings without
// accounting for LLM message framing overhead (~4 tokens/message). The
// ContextTokenTracker.Correct() method compensates by adjusting delta based
// on actual API-reported token usage, so estimates converge over time.
func (cw *ContextWindow) AddStep(step sdkagent.Step) {
	// Stamp the step with the current mutation epoch: its thinking blocks (if
	// any) are bound to the prefix as rendered by the last BuildPrompt — the
	// next build renders them only while the epoch still matches (see
	// thinkingBlocksForStep).
	step.MutationEpoch = cw.mutationEpoch
	cw.steps = append(cw.steps, step)
	// NOTE: compactedMessages is intentionally left untouched here. It holds a
	// frozen prefix from the last Compact() call; buildStepMessages appends
	// messages for steps[compactedThroughIndex:] (which now includes this new
	// step) on top of that prefix. Clearing it on every step would force
	// BuildPrompt to reconvert the entire, ever-growing step history on the
	// very next call — which re-crosses the compaction threshold almost
	// immediately and causes Compact() to be re-triggered on every step.
	// Estimate tokens for this step and add to tracker delta
	stepText := fmt.Sprintf("%s %s %s %s", step.Thought, step.Action.Name, string(step.Action.Input), step.Observation)
	cw.tracker.AddDelta(stepText)
	// Image content blocks ride the step as Message.ContentBlocks, which the
	// text estimate above cannot see — charge the counter's per-image
	// estimate so fill accounting reflects the wire cost (765 default /
	// 85 Anthropic-family; see ContextTokenTracker.AddImageDelta).
	cw.tracker.AddImageDelta(len(step.Images))
}

// SeedSteps sets the step history directly, bypassing AddStep's per-step
// tracker delta. It performs a wholesale replacement of the window contents:
// the step history, compaction state, and token tracker are all reset, then
// the cumulative token delta is recalculated for the seeded batch so fill
// accounting stays approximately correct until the next CorrectTokenCount
// correction from the API.
//
// SeedSteps is used to resume an executor from a checkpoint: the seeded
// steps appear in BuildPrompt as proper assistant+tool messages, and a
// resumed executor's step counter continues from len(steps) instead of
// starting fresh. Any prior compaction state (compactedMessages/
// compactedThroughIndex) is cleared because the seeded history replaces the
// window contents wholesale.
//
// Passing nil or an empty slice clears any existing step history.
func (cw *ContextWindow) SeedSteps(steps []sdkagent.Step) {
	// Stamp the seeded history with the current epoch. SeedSteps replaces the
	// window contents wholesale — the rebuilt prefix is exactly the history
	// these steps were rendered in (faithful resume), so their thinking
	// blocks stay valid. Compaction state is reset below, so the frozen
	// prefix cannot contradict the seeded blocks either.
	for i := range steps {
		steps[i].MutationEpoch = cw.mutationEpoch
	}
	cw.steps = steps
	cw.compactedMessages = nil
	cw.compactedThroughIndex = 0
	// Re-baseline the mutation-boundary snapshot without counting the
	// wholesale replacement as a mutation: the seeded history restarts the
	// boundary timeline, so the first post-seed build must not strip the
	// seeded blocks.
	cw.boundarySnapshotSet = false
	// Reset the tracker so the wholesale replacement is reflected in fill
	// accounting. Without Reset the seeded steps' token delta would pile on
	// top of whatever the tracker already held, inflating FillPercent and
	// deflating AvailableTokens until the next CorrectTokenCount. On a
	// freshly-created window the tracker is already zero, so this is a
	// no-op there.
	cw.tracker.Reset()
	// Recalculate the tracker delta for the whole batch using the same
	// per-step estimate AddStep applies. On a freshly-created window the
	// tracker starts at zero, so pendingDelta converges on the seeded
	// history's token estimate; the next CorrectTokenCount call reconciles
	// it with the API-reported actual.
	for _, step := range steps {
		stepText := fmt.Sprintf("%s %s %s %s", step.Thought, step.Action.Name, string(step.Action.Input), step.Observation)
		cw.tracker.AddDelta(stepText)
		// Mirror AddStep: image blocks ride the seeded history as
		// Message.ContentBlocks and must join the batch estimate.
		cw.tracker.AddImageDelta(len(step.Images))
	}
}

// SetStrategy changes the compaction strategy.
func (cw *ContextWindow) SetStrategy(s sdkagent.CompactionStrategy) {
	cw.strategy = s
}

// BuildPrompt assembles the full prompt in priority order.
func (cw *ContextWindow) BuildPrompt() []llm.Message {
	var messages []llm.Message

	// 1. System message(s) with systemPrompt.
	// When the prompt contains a CacheBreakMarker, split into multiple system
	// messages so that providers can apply prompt caching to the stable parts.
	if cw.systemPrompt != "" {
		parts := prompt.SplitCacheBreak(cw.systemPrompt)
		for _, part := range parts {
			messages = append(messages, llm.Message{
				Role:    "system",
				Content: part,
			})
		}
	}

	// 2. Prior conversation (previous user/assistant exchanges).
	// Inserted before the current task so the agent sees the dialogue context
	// leading up to the current message. Without this, a follow-up like
	// "implement variant a" has no referent.
	messages = append(messages, cw.priorConversation...)

	// 3. User message with task content (pre-formatted by caller).
	// Hybrid mode: when taskContentBlocks is non-empty, emit a Message carrying
	// ContentBlocks alongside the task text. Providers render the blocks and,
	// if they contain no text block, fall back to the task text (via
	// llm.NormalizeContentBlocks) so the instruction always reaches the model.
	// Otherwise the legacy text-only path is used (backward compatible for
	// SetTask callers).
	if len(cw.taskContentBlocks) > 0 {
		messages = append(messages, llm.Message{
			Role:          "user",
			Content:       cw.taskContent,
			ContentBlocks: cw.taskContentBlocks,
		})
	} else if cw.taskContent != "" {
		messages = append(messages, llm.Message{
			Role:    "user",
			Content: cw.taskContent,
		})
	}

	// 4. System message with plan (pre-formatted by caller)
	if cw.planContent != "" {
		messages = append(messages, llm.Message{
			Role:    "system",
			Content: cw.planContent,
		})
	}

	// 5. Step history
	stepMessages := cw.buildStepMessages()
	messages = append(messages, stepMessages...)

	// 6. Pending user interjection (one-shot). Appended as the FINAL user
	// message after the seeded step history so a resume-with-nudge lands next
	// to the pending tool result in the very next LLM call. NOT cleared here:
	// the nudge is appended on every BuildPrompt until the executor retires it
	// via ConsumePendingUserInterjection (called only after a successful LLM
	// response). This decouples the nudge's lifetime from BuildPrompt so it
	// survives a reactive-compaction retry — which calls BuildPrompt a second
	// time after the first LLM call fails with context-exceeded — rather than
	// being silently dropped on the failed attempt. Empty → nothing appended
	// (BuildPrompt identical to the no-interjection path).
	if msg, ok := cw.buildNudgeMsg(cw.pendingUserInterjection); ok {
		messages = append(messages, msg)
	}

	return messages
}

// advanceMutationEpoch bumps cw.mutationEpoch when the eviction/pruning
// boundary state changed since the previous build. A moved boundary means the
// rendered tool-result prefix differs from the prefix the model generated the
// current steps' thinking blocks against — replaying those blocks would bind
// signatures to a prefix they were never signed over. Called by
// buildStepMessages BEFORE any message is rendered, so the same build that
// crosses the boundary already drops stale blocks. The compaction path bumps
// the epoch separately (Compact replaces the prefix wholesale).
func (cw *ContextWindow) advanceMutationEpoch() {
	evictBoundary := 0
	if cw.mutation.ToolResultEvictionStep > 0 {
		evictBoundary = cw.evictionBoundary()
	}
	pruneActive := false
	pruneStart := 0
	if cw.pruning.KeepLastN > 0 {
		// Mirror computeProtectedIndices: ThresholdPercent <= 0 means pruning
		// is always active (no fill gate), otherwise it activates at/above
		// the threshold.
		pruneActive = cw.pruning.ThresholdPercent <= 0 || cw.FillPercent() >= cw.pruning.ThresholdPercent
	}
	if pruneActive {
		var toolResultCount int
		for i := range cw.steps {
			if cw.steps[i].Action.ID != "" {
				toolResultCount++
			}
		}
		pruneStart = cohortBoundary(toolResultCount-cw.pruning.KeepLastN, cw.mutation.CohortSize)
		if pruneStart < 0 {
			pruneStart = 0
		}
	}

	if cw.boundarySnapshotSet &&
		(evictBoundary != cw.lastEvictBoundary || pruneActive != cw.lastPruneActive || pruneStart != cw.lastPruneStart) {
		cw.mutationEpoch++
	}
	cw.lastEvictBoundary = evictBoundary
	cw.lastPruneActive = pruneActive
	cw.lastPruneStart = pruneStart
	cw.boundarySnapshotSet = true
}

// thinkingBlocksForStep returns the blocks to render for step: the step's
// own ThinkingBlocks when the step was created in the current mutation epoch
// (its blocks are still bound to the prefix as last rendered), or nil when a
// history rewrite since creation invalidated the binding — the Anthropic
// contract is to strip the thinking blocks from the edited turn on.
func (cw *ContextWindow) thinkingBlocksForStep(step sdkagent.Step) []llm.ThinkingBlock {
	if step.MutationEpoch != cw.mutationEpoch {
		return nil
	}
	return step.ThinkingBlocks
}

// buildStepMessages returns messages for the step history.
// If compaction has occurred, the frozen compactedMessages prefix is combined
// with freshly-built messages for the tail (steps[compactedThroughIndex:]) —
// i.e. everything added since the last Compact() call. Otherwise, all steps
// are converted directly.
func (cw *ContextWindow) buildStepMessages() []llm.Message {
	startIdx := 0
	var messages []llm.Message
	if cw.compactedMessages != nil {
		messages = append(messages, cw.compactedMessages...)
		startIdx = cw.compactedThroughIndex
	}

	// Bump the mutation epoch when the eviction/pruning boundaries moved since
	// the previous build — every block-carrying step rendered below is checked
	// against the post-bump epoch, so the very build that mutates the prefix
	// already strips the blocks bound to the pre-mutation prefix.
	cw.advanceMutationEpoch()

	// Determine which step indices have tool results and should be pruned
	protectedIndices := cw.computeProtectedIndices()

	if cw.pruning.Logger != nil && cw.pruning.KeepLastN > 0 {
		totalToolSteps := 0
		for _, step := range cw.steps {
			if step.Action.ID != "" {
				totalToolSteps++
			}
		}
		cw.pruning.Logger.Debug("tool output pruning summary",
			"totalSteps", len(cw.steps),
			"totalToolSteps", totalToolSteps,
			"protectedCount", len(protectedIndices),
			"prunedCount", totalToolSteps-len(protectedIndices),
			"keepLastN", cw.pruning.KeepLastN,
			"fillPercent", cw.FillPercent(),
			"thresholdPercent", cw.pruning.ThresholdPercent,
		)
	}

	for i := startIdx; i < len(cw.steps); {
		step := cw.steps[i]

		if step.ResponseGroup > 0 {
			messages = append(messages, cw.buildGroupedMessages(i, protectedIndices)...)
			i += cw.groupSize(i)
		} else {
			messages = append(messages, cw.buildStandaloneMessages(step, i, protectedIndices)...)
			i++
		}
	}
	return messages
}

// groupSize returns the number of consecutive steps with the same ResponseGroup
// starting at index start.
func (cw *ContextWindow) groupSize(start int) int {
	group := cw.steps[start].ResponseGroup
	end := start + 1
	for end < len(cw.steps) && cw.steps[end].ResponseGroup == group {
		end++
	}
	return end - start
}

// buildGroupedMessages builds assistant+tool+nudge messages for a ResponseGroup.
func (cw *ContextWindow) buildGroupedMessages(groupStart int, protectedIndices map[int]struct{}) []llm.Message {
	groupEnd := groupStart + cw.groupSize(groupStart)
	groupSteps := cw.steps[groupStart:groupEnd]

	// Build ONE assistant message with all tool calls
	var toolCalls []llm.ToolCall
	for _, gs := range groupSteps {
		if gs.Action.ID != "" {
			toolCalls = append(toolCalls, gs.Action)
		}
	}
	// Carriage gate: groupSteps[0] is the response's first materialized step;
	// its thinking blocks ride the group's assistant turn only while no
	// history mutation has invalidated their prefix binding (see
	// thinkingBlocksForStep).
	assistantMsg := cw.buildAssistantMsg(groupSteps[0].Thought, groupSteps[0].ReasoningContent, groupSteps[0].ReasoningItems, cw.thinkingBlocksForStep(groupSteps[0]), toolCalls)

	var out []llm.Message
	out = append(out, assistantMsg)

	// Add individual tool result messages
	for gi, gs := range groupSteps {
		idx := groupStart + gi
		if gs.Action.ID != "" {
			out = append(out, cw.buildToolMsg(gs, idx, protectedIndices))
		}
		// UserNudge only on last step of group
		if gi == len(groupSteps)-1 {
			if msg, ok := cw.buildNudgeMsg(gs.UserNudge); ok {
				out = append(out, msg)
			}
		}
	}

	return out
}

// buildStandaloneMessages builds assistant+tool+nudge messages for a single step.
func (cw *ContextWindow) buildStandaloneMessages(step sdkagent.Step, i int, protectedIndices map[int]struct{}) []llm.Message {
	var toolCalls []llm.ToolCall
	if step.Action.ID != "" {
		toolCalls = []llm.ToolCall{step.Action}
	}
	// Carriage gate: blocks ride the standalone assistant turn only while
	// their prefix binding is intact (see thinkingBlocksForStep).
	thinkingBlocks := cw.thinkingBlocksForStep(step)
	assistantMsg := cw.buildAssistantMsg(step.Thought, step.ReasoningContent, step.ReasoningItems, thinkingBlocks, toolCalls)

	var out []llm.Message

	// Nudge-only steps (no thought, no reasoning, no action, non-empty nudge)
	// emit only the user message — mirroring stepsToMessages. Without this the
	// empty assistant slot would render as a spurious "(proceeding)" placeholder
	// between the pending tool result and the user correction. Blocks whose
	// carriage was gated off do not count: they render to nothing, so a
	// stale-epoch nudge-only step stays nudge-only.
	thought := strings.TrimRight(step.Thought, strutil.InvisibleTrimSet)
	nudgeOnly := thought == "" && step.ReasoningContent == "" && len(step.ReasoningItems) == 0 &&
		len(thinkingBlocks) == 0 && step.Action.ID == "" && strutil.HasVisibleContent(step.UserNudge)

	if !nudgeOnly {
		out = append(out, assistantMsg)
	}

	if step.Action.ID != "" {
		out = append(out, cw.buildToolMsg(step, i, protectedIndices))
	}

	if msg, ok := cw.buildNudgeMsg(step.UserNudge); ok {
		out = append(out, msg)
	}

	return out
}

// buildAssistantMsg creates a normalized assistant message from thought, reasoning,
// the Responses-API reasoning items, the Anthropic thinking blocks, and tool calls.
// Empty content is replaced with a "(proceeding)" placeholder only when there are
// also no tool calls — a message carrying tool_calls is already valid for
// OpenAI-compatible APIs, and adding the placeholder would pollute the visible
// history. This mirrors stepsToMessages.
func (cw *ContextWindow) buildAssistantMsg(thought, reasoningContent string, reasoningItems []llm.ReasoningItem, thinkingBlocks []llm.ThinkingBlock, toolCalls []llm.ToolCall) llm.Message {
	msg := llm.Message{
		Role:             "assistant",
		Content:          strings.TrimRight(thought, strutil.InvisibleTrimSet),
		ReasoningContent: reasoningContent,
		ReasoningItems:   reasoningItems,
		ThinkingBlocks:   thinkingBlocks,
		ToolCalls:        toolCalls,
	}
	if msg.Content == "" && len(msg.ToolCalls) == 0 {
		msg.Content = "(proceeding)"
	}
	return msg
}

// buildToolMsg creates a tool-role message with history mutation, pruning,
// and injection defense applied. History mutation (eviction to cache reference,
// step-status eviction, dedup) runs first, then pruning (fill-based placeholder),
// then injection defense wrapping.
//
// Image content blocks (step.Images) ride the message as Message.ContentBlocks
// while the step's LIVE observation is rendered; providers render the blocks
// and NormalizeContentBlocks prepends the observation text as a text block.
// When history mutation or pruning replaced the content, the images are
// dropped and an "[image evicted — re-call <tool>]" note is appended instead:
// images are not stored in the textual ToolResultCache, so the cache
// reference covers only the text and a re-call is the only image recovery
// path. A step with empty Images renders exactly as before (byte-identical
// legacy behavior).
func (cw *ContextWindow) buildToolMsg(step sdkagent.Step, idx int, protectedIndices map[int]struct{}) llm.Message {
	observation := strings.TrimRight(step.Observation, strutil.InvisibleTrimSet)
	if observation == "" {
		observation = "(no output)"
	}

	// Apply history mutation first (age-based, preserves info via cache).
	// Skip mutation for protected indices (they are explicitly kept).
	mutated := false
	if _, protected := protectedIndices[idx]; !protected {
		original := observation
		observation = cw.applyHistoryMutation(step, idx, observation)
		mutated = observation != original
	}

	// Apply pruning: use placeholder for non-protected tool outputs.
	// Skip pruning when history mutation already replaced the content with
	// a cache reference or step-status eviction text — those are compact
	// placeholders that preserve recoverability (the cache hash lets the LLM
	// retrieve evicted content via tool_result_read). Overwriting them with
	// the generic pruning placeholder would destroy the hash and break the
	// information-preservation guarantee of history mutation.
	pruned := false
	if _, protected := protectedIndices[idx]; !protected && cw.pruning.KeepLastN > 0 && !mutated {
		observation = cw.pruning.PlaceholderText
		pruned = true
	}

	// Images survive only while the live observation is rendered. On any
	// eviction (mutation or pruning) they are dropped from the wire and the
	// re-call note is appended so the model knows the visuals are gone.
	imagesKept := len(step.Images) > 0 && !mutated && !pruned
	if len(step.Images) > 0 && !imagesKept {
		observation += imageEvictedText(step.Action.Name)
	}

	// Apply prompt injection defense: wrap untrusted tool output. The same
	// verdict flags the message so the providers carry the boundary onto the
	// degraded tool-image turns (Message.Untrusted): the images ride a
	// synthetic user turn OUTSIDE this fenced message on the text-only
	// protocols, and must not reach the model unfenced through the trusted
	// user channel.
	untrusted := cw.injectionDefenseEnabled && step.IsUntrusted
	if untrusted {
		observation = security.WrapUntrustedContent(observation, step.Action.Name, nil)
	}

	msg := llm.Message{
		Role:       "tool",
		Content:    observation,
		ToolCallID: step.Action.ID,
		Untrusted:  untrusted,
	}
	if imagesKept {
		msg.ContentBlocks = step.Images
	}
	return msg
}

// applyHistoryMutation replaces old tool results with cache references,
// evicts bookkeeping outputs, and deduplicates repeated reads.
// Returns the (possibly mutated) observation string.
func (cw *ContextWindow) applyHistoryMutation(step sdkagent.Step, idx int, observation string) string {
	// Protected tools are exempt from mutation.
	if cw.isProtectedTool(step.Action.Name) {
		return observation
	}

	toolName := step.Action.Name

	// Evict update_checklist results immediately (pure bookkeeping).
	// Also matches the legacy set_step_status name for old session history.
	if cw.mutation.EvictStepStatus && (toolName == "update_checklist" || toolName == "set_step_status") {
		return stepStatusEvictedText
	}

	// Age-based eviction: replace old tool results with cache reference.
	// The boundary is cohort-quantized (see evictionBoundary): steps cross
	// the threshold together in CohortSize-sized batches so the rendered
	// prefix is byte-stable between cohort boundaries.
	if cw.mutation.ToolResultEvictionStep > 0 && step.CacheHash != "" && idx < cw.evictionBoundary() {
		if cw.mutation.Logger != nil {
			cw.mutation.Logger.Debug("tool result evicted to cache reference",
				"stepIndex", idx, "age", len(cw.steps)-idx, "tool", toolName, "hash", step.CacheHash,
			)
		}
		return evictionReferenceText(step.CacheHash)
	}

	// Dedup repeated reads: if the same file (path+mtime) was read earlier,
	// replace this result with a reference. Detection is via cache hash —
	// identical content produces the same hash, so a repeated read of an
	// unchanged file will have the same CacheHash as the earlier step.
	if cw.mutation.DedupRepeatedReads && step.CacheHash != "" && cw.isEarlierDuplicateHash(idx, step.CacheHash) {
		if cw.mutation.Logger != nil {
			cw.mutation.Logger.Debug("duplicate tool result replaced with reference",
				"stepIndex", idx, "tool", toolName, "hash", step.CacheHash,
			)
		}
		return evictionReferenceText(step.CacheHash)
	}

	return observation
}

// evictionBoundary returns the step-index boundary for age-based eviction:
// steps with a lower index are replaced with cache references. The legacy
// boundary (len(steps) - ToolResultEvictionStep) advances one step per
// BuildPrompt, invalidating the provider's prompt cache on every turn;
// cohortBoundary quantizes that advance into HistoryMutation.CohortSize-sized
// jumps so the rendered prefix stays byte-stable between cohort boundaries.
// During warm-up (fewer steps than ToolResultEvictionStep) the legacy
// position is negative while nothing can be evicted; it is clamped to 0 —
// the same clamp the pruning boundary applies in advanceMutationEpoch — so
// the boundary is byte-stable across warm-up builds. Returned raw, the
// negative position would advance on every warm-up build and bump the
// mutation epoch despite a byte-identical render, stripping thinking blocks
// that are still bound to an unmutated prefix.
func (cw *ContextWindow) evictionBoundary() int {
	boundary := cohortBoundary(len(cw.steps)-cw.mutation.ToolResultEvictionStep, cw.mutation.CohortSize)
	if boundary < 0 {
		return 0
	}
	return boundary
}

// cohortBoundary quantizes a legacy boundary position into K-sized cohorts.
// pos is the number of leading entries (in the boundary's own ordinal space)
// that have crossed their threshold under the legacy per-step advance; the
// returned boundary only advances when pos reaches the next multiple of k,
// so exactly k entries cross together at each cohort boundary and the
// request prefix is byte-stable in between. k <= 1 (unset or per-step)
// returns pos unchanged — the legacy per-step advance.
func cohortBoundary(pos, k int) int {
	if k <= 1 || pos <= 0 {
		return pos
	}
	return (pos / k) * k
}

// isProtectedTool checks if the tool name is in the pruning ProtectedTools list.
func (cw *ContextWindow) isProtectedTool(toolName string) bool {
	for _, t := range cw.pruning.ProtectedTools {
		if t == toolName {
			return true
		}
	}
	return false
}

// isEarlierDuplicateHash checks if a step before idx has the same CacheHash.
// Uses a map for O(N) lookup per call, avoiding the previous O(N²) linear scan.
func (cw *ContextWindow) isEarlierDuplicateHash(idx int, hash string) bool {
	if hash == "" {
		return false
	}
	seen := make(map[string]struct{}, idx)
	for i := 0; i < idx; i++ {
		if cw.steps[i].CacheHash != "" {
			seen[cw.steps[i].CacheHash] = struct{}{}
		}
	}
	_, ok := seen[hash]
	return ok
}

// buildNudgeMsg creates a user message for step-limit/retry nudges.
// Returns the message and true if the nudge has non-empty visible content.
func (cw *ContextWindow) buildNudgeMsg(nudge string) (llm.Message, bool) {
	if !strutil.HasVisibleContent(nudge) {
		return llm.Message{}, false
	}
	content := strings.TrimRight(nudge, strutil.InvisibleTrimSet)
	return llm.Message{Role: "user", Content: content}, true
}

// computeProtectedIndices returns a set of step indices that should NOT be pruned.
// Protected indices include:
//   - The last KeepLastN steps that have tool results (the window start is
//     cohort-quantized via cohortBoundary — see HistoryMutation.CohortSize)
//   - Any step whose tool name is in ProtectedTools
//   - All steps in a ResponseGroup if any step in the group is protected
func (cw *ContextWindow) computeProtectedIndices() map[int]struct{} {
	protected := make(map[int]struct{})

	if cw.pruning.KeepLastN <= 0 {
		return protected // No pruning, nothing is protected (everything is kept)
	}

	// Skip pruning when context fill is below threshold — all tool outputs preserved.
	if cw.pruning.ThresholdPercent > 0 && cw.FillPercent() < cw.pruning.ThresholdPercent {
		if cw.pruning.Logger != nil {
			cw.pruning.Logger.Debug("pruning skipped: context fill below threshold",
				"fillPercent", cw.FillPercent(),
				"thresholdPercent", cw.pruning.ThresholdPercent,
			)
		}
		for i, step := range cw.steps {
			if step.Action.ID != "" {
				protected[i] = struct{}{}
			}
		}
		return protected
	}

	// First pass: collect indices of steps with tool results
	var toolResultIndices []int
	for i, step := range cw.steps {
		if step.Action.ID != "" {
			toolResultIndices = append(toolResultIndices, i)
		}
	}

	// Build protected set from last KeepLastN tool-result steps. The window
	// start is cohort-quantized with the shared HistoryMutation.CohortSize
	// so the pruning boundary advances in K-sized jumps instead of one tool
	// result per build — the same prefix byte-stability contract as
	// age-based eviction.
	start := cohortBoundary(len(toolResultIndices)-cw.pruning.KeepLastN, cw.mutation.CohortSize)
	if start < 0 {
		start = 0
	}
	for _, idx := range toolResultIndices[start:] {
		protected[idx] = struct{}{}
	}

	// Add protected tools (always keep these regardless of position)
	protectedToolSet := make(map[string]struct{})
	for _, tool := range cw.pruning.ProtectedTools {
		protectedToolSet[tool] = struct{}{}
	}
	for i, step := range cw.steps {
		if step.Action.ID != "" {
			if _, isProtected := protectedToolSet[step.Action.Name]; isProtected {
				protected[i] = struct{}{}
			}
		}
	}

	// Protect entire response groups: if any step in a group is protected, protect all.
	// This prevents partial pruning which would produce malformed API messages
	// (assistant message with N tool_calls but fewer tool results).
	groupProtection := make(map[int64]bool)
	for i, step := range cw.steps {
		if step.ResponseGroup > 0 {
			if _, isProtected := protected[i]; isProtected {
				groupProtection[step.ResponseGroup] = true
			}
		}
	}
	for i, step := range cw.steps {
		if step.ResponseGroup > 0 && groupProtection[step.ResponseGroup] {
			protected[i] = struct{}{}
		}
	}

	return protected
}

// VulnerableOutputs returns the list of tool outputs that will be pruned on the
// next pruning cycle. These are non-protected outputs outside the KeepLastN window.
// Returns nil when pruning is inactive (KeepLastN <= 0, below threshold, or no steps).
func (cw *ContextWindow) VulnerableOutputs() []sdkagent.VulnerableOutput {
	if cw.pruning.KeepLastN <= 0 || len(cw.steps) == 0 {
		return nil
	}

	// If fill is below pruning threshold, nothing is vulnerable.
	if cw.pruning.ThresholdPercent > 0 && cw.FillPercent() < cw.pruning.ThresholdPercent {
		return nil
	}

	protected := cw.computeProtectedIndices()

	var vulnerable []sdkagent.VulnerableOutput
	for i, step := range cw.steps {
		if step.Action.ID == "" {
			continue // not a tool-result step
		}
		if _, isProtected := protected[i]; isProtected {
			continue
		}
		vulnerable = append(vulnerable, sdkagent.VulnerableOutput{
			ToolName:  step.Action.Name,
			InputHint: extractInputHint(step.Action.Input),
		})
	}
	return vulnerable
}

// extractInputHint extracts a human-readable summary from tool input JSON.
// Tries common parameter names, falls back to first short string value.
func extractInputHint(input json.RawMessage) string {
	if len(input) == 0 {
		return ""
	}

	var m map[string]any
	if err := json.Unmarshal(input, &m); err != nil {
		return ""
	}

	// Try common parameter names in priority order.
	for _, key := range []string{"path", "file_path", "file", "pattern", "query", "command", "url"} {
		if v, ok := m[key]; ok {
			s := fmt.Sprint(v)
			if len(s) > 60 {
				// TruncateUTF8 avoids splitting a multi-byte rune at the
				// byte boundary, which would produce invalid UTF-8.
				return strutil.TruncateUTF8(s, 60)
			}
			return s
		}
	}

	// Fallback: first short string value (sorted for determinism).
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" && len(s) <= 60 {
			return s
		}
	}
	return ""
}

// CompactionResult is an alias for sdkagent.CompactionResult.
type CompactionResult = sdkagent.CompactionResult

// Compact compresses the step history using the configured strategy.
// Returns a CompactionResult with before/after fill percentages, or nil if no compaction occurred.
func (cw *ContextWindow) Compact(ctx context.Context) *CompactionResult {
	if cw.strategy == nil || len(cw.steps) == 0 {
		return nil
	}

	beforeFill := cw.CheckFill()

	// Use effective max as the budget for compaction
	budgetTokens := cw.EffectiveMax()

	// Compact steps using the strategy.
	// Steps are preserved after compaction so that diagnostics (VulnerableOutputs,
	// computeProtectedIndices) remain functional. compactedMessages becomes the
	// frozen prefix that buildStepMessages combines with any steps added
	// afterward (see compactedThroughIndex), so re-compaction is only needed
	// once the new tail grows the fill back past the threshold — not on every
	// subsequent step.
	cw.compactedMessages = cw.strategy.Compact(ctx, cw.steps, budgetTokens)
	cw.compactedThroughIndex = len(cw.steps)

	// Strip the thinking blocks from the frozen prefix and bump the mutation
	// epoch. Compaction rewrites history: a thinking block's signature is
	// bound to the exact prefix it was generated against, so NO surviving
	// block — not the ones the strategies carried into the frozen prefix, and
	// not the ones on the still-live tail steps — is valid against the
	// compacted prefix ("strip the thinking blocks from the edited turn on").
	// The epoch bump makes every pre-compaction step stale for the carriage
	// gate (thinkingBlocksForStep); steps added afterwards are stamped with
	// the new epoch and keep carrying (valid) blocks. With no block on the
	// final assistant turn, the provider's fail-safe disables thinking for
	// the next request — degraded output instead of a guaranteed HTTP 400.
	for i := range cw.compactedMessages {
		cw.compactedMessages[i].ThinkingBlocks = nil
	}
	cw.mutationEpoch++

	// Re-apply the prompt-injection boundary to untrusted tool messages in
	// the frozen prefix. The strategies build verbatim tool messages via
	// stepsToMessages, which (unlike buildToolMsg) does NOT apply the
	// injection-defense wrap — so without this, previously-fenced untrusted
	// tool output (web/MCP/filesystem) would re-enter LLM context raw after
	// compaction, bypassing the security model's untrusted-content boundary.
	cw.wrapUntrustedInFrozenPrefix()

	// Estimate after-compaction fill
	effectiveMax := cw.EffectiveMax()
	afterPercent := float64(0)
	baseTokens := cw.tracker.EstimateMessages([]llm.Message{
		{Role: "system", Content: cw.systemPrompt},
		{Role: "user", Content: cw.taskContent, ContentBlocks: cw.taskContentBlocks},
	})
	if cw.planContent != "" {
		baseTokens += cw.tracker.EstimateMessages([]llm.Message{
			{Role: "system", Content: cw.planContent},
		})
	}
	if len(cw.priorConversation) > 0 {
		baseTokens += cw.tracker.EstimateMessages(cw.priorConversation)
	}
	compactedTokens := cw.tracker.EstimateMessages(cw.compactedMessages)
	estimatedTotal := baseTokens + compactedTokens
	if effectiveMax > 0 {
		afterPercent = float64(estimatedTotal) / float64(effectiveMax) * 100
	}

	// Sync the tracker with the post-compaction estimate so that CheckFill()
	// immediately reflects the reduced context size instead of the stale
	// pre-compaction value (lastKnownUsed from the last API call plus any
	// pendingDelta accumulated since). Without this, callers checking fill
	// right after Compact() (e.g. reactive/emergency compaction handling)
	// would see the old fill and could falsely conclude the context is still
	// full or re-trigger compaction. Correct() overwrites lastKnownUsed and
	// resets pendingDelta; the next real API-reported usage will overwrite
	// this estimate through the normal correction path.
	cw.tracker.Correct(estimatedTotal)

	return &CompactionResult{
		BeforePercent: beforeFill.Percent,
		AfterPercent:  afterPercent,
	}
}

// wrapUntrustedInFrozenPrefix re-applies the prompt-injection boundary to tool
// messages in cw.compactedMessages whose source step was flagged IsUntrusted.
//
// The compaction strategies (SlidingWindow/Summarization/Hierarchical) build
// verbatim tool messages via the standalone stepsToMessages helper, which reads
// step.Observation raw and — unlike buildToolMsg — does NOT apply the
// injection-defense wrap. Once compaction fires, compactedMessages becomes the
// frozen prefix prepended verbatim by buildStepMessages, so without this
// post-processing previously-fenced untrusted content (web/MCP/filesystem tool
// output) would re-enter LLM context without the <untrusted-content> boundary
// the security model guarantees. Summary/system messages produced by the
// strategies are LLM-distilled (not raw tool output) and are left untouched.
func (cw *ContextWindow) wrapUntrustedInFrozenPrefix() {
	if !cw.injectionDefenseEnabled || len(cw.compactedMessages) == 0 {
		return
	}
	// Map the tool-call IDs of untrusted steps to their source tool name, so
	// verbatim tool messages can be matched back to their originating step.
	type untrustedMeta struct{ source string }
	untrusted := make(map[string]untrustedMeta)
	for _, s := range cw.steps {
		if s.IsUntrusted && s.Action.ID != "" {
			untrusted[s.Action.ID] = untrustedMeta{source: s.Action.Name}
		}
	}
	if len(untrusted) == 0 {
		return
	}
	for i, msg := range cw.compactedMessages {
		if msg.Role != "tool" || msg.ToolCallID == "" {
			continue
		}
		meta, ok := untrusted[msg.ToolCallID]
		if !ok {
			continue
		}
		// Wrap unconditionally. step.Observation is stored raw (stepsToMessages
		// reads it verbatim), so it is never already wrapped here. Crucially, a
		// content-based "already wrapped?" heuristic must NOT be used: if an
		// untrusted observation happens to contain the literal boundary-tag text
		// (e.g. a web page or file that discusses prompt-injection defenses), such
		// a guard would skip the wrap and let that observation re-enter LLM context
		// WITHOUT the security boundary — a prompt-injection bypass. WrapUntrustedContent
		// is self-sanitizing (it calls the idempotent StripUntrustedTags, which
		// escapes any literal <untrusted-content sequences to &lt;), so wrapping
		// unconditionally is always safe even for already-wrapped content.
		cw.compactedMessages[i].Content = security.WrapUntrustedContent(msg.Content, meta.source, nil)
	}
}
