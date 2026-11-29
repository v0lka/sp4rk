package memory

import (
	"strings"
	"testing"

	sdkagent "github.com/v0lka/sp4rk/agent"
	"github.com/v0lka/sp4rk/llm"
)

func testImageBlocks(n int) []llm.ContentBlock {
	blocks := make([]llm.ContentBlock, 0, n)
	for i := 0; i < n; i++ {
		blocks = append(blocks, llm.ContentBlock{Type: "image", MediaType: "image/png", ImageB64: "iVBOR"})
	}
	return blocks
}

// TestContextWindow_BuildPrompt_ToolMessageWithImages verifies the live
// render: a step whose tool result carried images produces a tool-role
// message with ContentBlocks holding exactly those image blocks, with the
// observation as Content (NormalizeContentBlocks prepends it as a text block
// at the provider boundary).
func TestContextWindow_BuildPrompt_ToolMessageWithImages(t *testing.T) {
	cw := NewContextWindow(ContextWindowConfig{
		SystemPrompt: "System",
		ModelMeta:    testModelMeta(128000),
		Tracker:      llm.NewContextTokenTracker(llm.NewSimpleTokenCounter()),
		Thresholds:   testThresholds(),
	})

	step := makeStepWithTool("Thinking", "screenshot of the page", "screenshot", 1)
	step.Images = testImageBlocks(2)
	cw.AddStep(step)

	msgs := cw.BuildPrompt()
	var toolMsg *llm.Message
	for i := range msgs {
		if msgs[i].Role == "tool" && msgs[i].ToolCallID == "call_1" {
			toolMsg = &msgs[i]
			break
		}
	}
	if toolMsg == nil {
		t.Fatal("BuildPrompt: expected a tool message, got none")
	}
	if toolMsg.Content != "screenshot of the page" {
		t.Errorf("tool message Content = %q, want %q", toolMsg.Content, "screenshot of the page")
	}
	if len(toolMsg.ContentBlocks) != 2 {
		t.Fatalf("tool message ContentBlocks len = %d, want 2", len(toolMsg.ContentBlocks))
	}
	for i, blk := range toolMsg.ContentBlocks {
		if blk.Type != "image" || blk.MediaType != "image/png" || blk.ImageB64 != "iVBOR" {
			t.Errorf("tool message ContentBlocks[%d] = %+v, want image block", i, blk)
		}
	}
}

// TestContextWindow_BuildPrompt_ToolMessageWithoutImages pins the legacy
// invariant: a step with empty Images renders a tool message with NO
// ContentBlocks — byte-identical to the pre-image behavior.
func TestContextWindow_BuildPrompt_ToolMessageWithoutImages(t *testing.T) {
	cw := NewContextWindow(ContextWindowConfig{
		SystemPrompt: "System",
		ModelMeta:    testModelMeta(128000),
		Tracker:      llm.NewContextTokenTracker(llm.NewSimpleTokenCounter()),
		Thresholds:   testThresholds(),
	})
	cw.AddStep(makeStepWithTool("Thinking", "plain text result", "read_file", 1))

	msgs := cw.BuildPrompt()
	for i := range msgs {
		if msgs[i].Role == "tool" {
			if len(msgs[i].ContentBlocks) != 0 {
				t.Errorf("tool message ContentBlocks len = %d, want 0 (empty Images = legacy path)", len(msgs[i].ContentBlocks))
			}
			if msgs[i].Content != "plain text result" {
				t.Errorf("tool message Content = %q, want %q", msgs[i].Content, "plain text result")
			}
			return
		}
	}
	t.Fatal("BuildPrompt: expected a tool message, got none")
}

// TestContextWindow_ToolImages_EvictedToRecallPlaceholder verifies cohort
// eviction of image-carrying steps: the text observation is replaced by the
// usual cache reference, the image blocks are dropped from ContentBlocks, and
// an "[image evicted — re-call <tool>]" note is appended (images are not in
// the textual cache, so a re-call is the only recovery path).
func TestContextWindow_ToolImages_EvictedToRecallPlaceholder(t *testing.T) {
	cw := newCohortTestWindow(t, HistoryMutation{
		ToolResultEvictionStep: 2,
		CohortSize:             1, // legacy per-step advance for deterministic assertions
	}, ToolOutputPruning{})

	imgStep := makeStepWithCacheHash("Look at it", "the screenshot", "screenshot", "hash_img", 1)
	imgStep.Images = testImageBlocks(1)
	cw.AddStep(imgStep)
	cw.AddStep(makeStepWithCacheHash("T2", "obs 2", "read_file", "hash_2", 2))
	cw.AddStep(makeStepWithCacheHash("T3", "obs 3", "read_file", "hash_3", 3))

	msgs := cw.BuildPrompt()
	var toolMsg *llm.Message
	for i := range msgs {
		if msgs[i].Role == "tool" && msgs[i].ToolCallID == "call_1" {
			toolMsg = &msgs[i]
			break
		}
	}
	if toolMsg == nil {
		t.Fatal("BuildPrompt: expected a tool message for step 1, got none")
	}
	if len(toolMsg.ContentBlocks) != 0 {
		t.Errorf("evicted tool message ContentBlocks len = %d, want 0 (images dropped)", len(toolMsg.ContentBlocks))
	}
	if !strings.Contains(toolMsg.Content, evictionReferenceText("hash_img")) {
		t.Errorf("evicted tool message Content = %q, want the cache reference", toolMsg.Content)
	}
	wantNote := imageEvictedText("screenshot")
	if !strings.Contains(toolMsg.Content, wantNote) {
		t.Errorf("evicted tool message Content = %q, want the re-call note %q", toolMsg.Content, wantNote)
	}

	// The still-live step (idx 2, inside the window) keeps its blocks.
	var liveMsg *llm.Message
	for i := range msgs {
		if msgs[i].Role == "tool" && msgs[i].ToolCallID == "call_3" {
			liveMsg = &msgs[i]
			break
		}
	}
	if liveMsg == nil {
		t.Fatal("BuildPrompt: expected a tool message for step 3, got none")
	}
	if len(liveMsg.ContentBlocks) != 0 {
		t.Errorf("live text-only step ContentBlocks len = %d, want 0", len(liveMsg.ContentBlocks))
	}
	if liveMsg.Content != "obs 3" {
		t.Errorf("live tool message Content = %q, want %q", liveMsg.Content, "obs 3")
	}
}

// TestContextWindow_ToolImages_EvictedStepKeepsBlocksWhileLive verifies the
// boundary: the same image step renders its blocks on the FIRST build (nothing
// evicted yet) and only loses them when the cohort boundary crosses it.
func TestContextWindow_ToolImages_EvictedStepKeepsBlocksWhileLive(t *testing.T) {
	cw := newCohortTestWindow(t, HistoryMutation{
		ToolResultEvictionStep: 2,
		CohortSize:             1,
	}, ToolOutputPruning{})

	imgStep := makeStepWithCacheHash("Look at it", "the screenshot", "screenshot", "hash_img", 1)
	imgStep.Images = testImageBlocks(1)
	cw.AddStep(imgStep)

	msgs := cw.BuildPrompt()
	for i := range msgs {
		if msgs[i].Role == "tool" && msgs[i].ToolCallID == "call_1" {
			if len(msgs[i].ContentBlocks) != 1 {
				t.Fatalf("first build: live image step ContentBlocks len = %d, want 1", len(msgs[i].ContentBlocks))
			}
			if strings.Contains(msgs[i].Content, "[image evicted") {
				t.Errorf("first build: live image step must not carry the eviction note, got %q", msgs[i].Content)
			}
			return
		}
	}
	t.Fatal("BuildPrompt: expected a tool message, got none")
}

// TestContextWindow_ToolImages_PrunedToRecallPlaceholder verifies that
// output pruning (KeepLastN) drops image blocks from pruned steps and appends
// the re-call note — same contract as mutation eviction, different trigger.
func TestContextWindow_ToolImages_PrunedToRecallPlaceholder(t *testing.T) {
	cw := newCohortTestWindow(t, HistoryMutation{}, ToolOutputPruning{
		KeepLastN:        1,
		ThresholdPercent: 0, // always active
	})

	imgStep := makeStepWithTool("Look", "the screenshot", "screenshot", 1)
	imgStep.Images = testImageBlocks(1)
	cw.AddStep(imgStep)
	cw.AddStep(makeStepWithTool("T2", "obs 2", "read_file", 2))

	msgs := cw.BuildPrompt()
	var prunedMsg *llm.Message
	for i := range msgs {
		if msgs[i].Role == "tool" && msgs[i].ToolCallID == "call_1" {
			prunedMsg = &msgs[i]
			break
		}
	}
	if prunedMsg == nil {
		t.Fatal("BuildPrompt: expected a pruned tool message, got none")
	}
	if len(prunedMsg.ContentBlocks) != 0 {
		t.Errorf("pruned tool message ContentBlocks len = %d, want 0 (images dropped)", len(prunedMsg.ContentBlocks))
	}
	if prunedMsg.Content != cw.pruning.PlaceholderText+imageEvictedText("screenshot") {
		t.Errorf("pruned tool message Content = %q, want placeholder + re-call note", prunedMsg.Content)
	}
}

// TestContextWindow_ToolImages_TokenDelta verifies that AddStep and SeedSteps
// charge the per-image token estimate for image-carrying steps: two windows
// identical except for Images differ by exactly 765 tokens per image with the
// default counter and 85 with the Anthropic-family counter.
func TestContextWindow_ToolImages_TokenDelta(t *testing.T) {
	newWindow := func(counter llm.TokenCounter) *ContextWindow {
		return NewContextWindow(ContextWindowConfig{
			SystemPrompt: "System",
			ModelMeta:    testModelMeta(128000),
			Tracker:      llm.NewContextTokenTracker(counter),
			Thresholds:   testThresholds(),
		})
	}
	textStep := func() sdkagent.Step {
		return makeStepWithTool("Thinking", "the screenshot", "screenshot", 1)
	}

	t.Run("default counter charges 765 per image", func(t *testing.T) {
		plain := newWindow(llm.NewSimpleTokenCounter())
		plain.AddStep(textStep())
		base := plain.Tracker().EstimateTotal()

		withImages := newWindow(llm.NewSimpleTokenCounter())
		step := textStep()
		step.Images = testImageBlocks(2)
		withImages.AddStep(step)

		if got := withImages.Tracker().EstimateTotal() - base; got != 2*llmEstimatedTokensPerImageDefault(t) {
			t.Errorf("image delta = %d, want %d", got, 2*llmEstimatedTokensPerImageDefault(t))
		}
	})

	t.Run("anthropic counter charges 85 per image", func(t *testing.T) {
		counter, err := llm.NewTokenCounter("anthropic-api")
		if err != nil {
			t.Fatalf("NewTokenCounter(anthropic-api): unexpected error: %v", err)
		}
		estimator, ok := counter.(llm.ImageTokenEstimator)
		if !ok {
			t.Fatal("anthropic-api counter does not implement ImageTokenEstimator")
		}
		perImage := estimator.ImageTokenEstimate()
		plain := newWindow(counter)
		plain.AddStep(textStep())
		base := plain.Tracker().EstimateTotal()

		withImages := newWindow(counter)
		step := textStep()
		step.Images = testImageBlocks(1)
		withImages.AddStep(step)

		if got := withImages.Tracker().EstimateTotal() - base; got != perImage {
			t.Errorf("anthropic image delta = %d, want %d", got, perImage)
		}
	})

	t.Run("SeedSteps mirrors AddStep", func(t *testing.T) {
		withImages := newWindow(llm.NewSimpleTokenCounter())
		step := textStep()
		step.Images = testImageBlocks(1)
		withImages.SeedSteps([]sdkagent.Step{step})
		if got := withImages.Tracker().EstimateTotal(); got <= 0 {
			t.Errorf("SeedSteps image delta missing: EstimateTotal = %d, want > 0", got)
		}
	})

	t.Run("nil tracker keeps accounting disabled", func(t *testing.T) {
		cw := NewContextWindow(ContextWindowConfig{
			SystemPrompt: "System",
			ModelMeta:    testModelMeta(128000),
			Thresholds:   testThresholds(),
		})
		step := textStep()
		step.Images = testImageBlocks(3)
		cw.AddStep(step)
		if got := cw.Tracker().EstimateTotal(); got != 0 {
			t.Errorf("noop tracker EstimateTotal = %d, want 0 (accounting silently disabled)", got)
		}
	})
}

// llmEstimatedTokensPerImageDefault exposes the llm package's default
// per-image estimate to this test via a probe counter.
func llmEstimatedTokensPerImageDefault(t *testing.T) int {
	t.Helper()
	var counter llm.TokenCounter = llm.NewSimpleTokenCounter()
	est, ok := counter.(llm.ImageTokenEstimator)
	if !ok {
		t.Fatal("SimpleTokenCounter does not implement ImageTokenEstimator")
	}
	return est.ImageTokenEstimate()
}

// TestStepsToMessages_ToolImagesFlattened verifies the compaction-side
// flattening: stepsToMessages renders tool images as "[image attached]"
// appended to the observation (one per image, mirroring userMessageText) and
// carries no ContentBlocks on the message.
func TestStepsToMessages_ToolImagesFlattened(t *testing.T) {
	step := makeStepWithTool("Thinking", "the screenshot", "screenshot", 1)
	step.Images = testImageBlocks(2)

	msgs := stepsToMessages([]sdkagent.Step{step})
	var toolMsg *llm.Message
	for i := range msgs {
		if msgs[i].Role == "tool" {
			toolMsg = &msgs[i]
			break
		}
	}
	if toolMsg == nil {
		t.Fatal("stepsToMessages: expected a tool message, got none")
	}
	if len(toolMsg.ContentBlocks) != 0 {
		t.Errorf("compacted tool message ContentBlocks len = %d, want 0 (flattened)", len(toolMsg.ContentBlocks))
	}
	if toolMsg.Content != "the screenshot[image attached][image attached]" {
		t.Errorf("compacted tool message Content = %q, want %q", toolMsg.Content, "the screenshot[image attached][image attached]")
	}
}

// TestStepsToMessages_ToolImagesFlattenedInGroup verifies the group arm of
// stepsToMessages flattens each group step's images the same way.
func TestStepsToMessages_ToolImagesFlattenedInGroup(t *testing.T) {
	step1 := makeStepWithTool("Thinking", "obs 1", "screenshot", 1)
	step1.ResponseGroup = 7
	step1.Images = testImageBlocks(1)
	step2 := makeStepWithTool("", "obs 2", "read_file", 2)
	step2.ResponseGroup = 7

	msgs := stepsToMessages([]sdkagent.Step{step1, step2})
	toolMsgs := 0
	for i := range msgs {
		if msgs[i].Role == "tool" {
			toolMsgs++
			if len(msgs[i].ContentBlocks) != 0 {
				t.Errorf("grouped tool message %d ContentBlocks len = %d, want 0", toolMsgs, len(msgs[i].ContentBlocks))
			}
		}
	}
	if toolMsgs != 2 {
		t.Fatalf("expected 2 tool messages, got %d", toolMsgs)
	}
	if !strings.Contains(msgs[1].Content, "obs 1[image attached]") {
		t.Errorf("grouped tool message 1 Content = %q, want flattened image", msgs[1].Content)
	}
	if msgs[2].Content != "obs 2" {
		t.Errorf("grouped tool message 2 Content = %q, want %q (no images)", msgs[2].Content, "obs 2")
	}
}

// TestConversationBlockText_ToolBlocksFlattened verifies the conversation
// compaction path flattens tool-role image blocks the same way as user blocks.
func TestConversationBlockText_ToolBlocksFlattened(t *testing.T) {
	msgs := []llm.Message{
		{Role: "tool", ToolCallID: "call_1", Content: "the screenshot", ContentBlocks: testImageBlocks(1)},
		{Role: "tool", ToolCallID: "call_2", Content: "plain result"},
	}
	text := conversationBlockText(msgs, 0)
	if !strings.Contains(text, "tool: the screenshot[image attached]\n") {
		t.Errorf("conversationBlockText = %q, want flattened tool image", text)
	}
	if !strings.Contains(text, "tool: plain result\n") {
		t.Errorf("conversationBlockText = %q, want the plain tool result untouched", text)
	}
}

// The untrusted verdict must ride the tool message (Message.Untrusted) under
// the exact condition the observation text is fenced: injection defense
// enabled AND an untrusted source. The providers use the flag to carry the
// boundary onto the degraded tool-image turns, which sit OUTSIDE the fenced
// tool message.
func TestContextWindow_BuildPrompt_ToolMessageUntrustedFlag(t *testing.T) {
	newCW := func(defense bool) *ContextWindow {
		return NewContextWindow(ContextWindowConfig{
			SystemPrompt:            "System",
			ModelMeta:               testModelMeta(128000),
			Tracker:                 llm.NewContextTokenTracker(llm.NewSimpleTokenCounter()),
			Thresholds:              testThresholds(),
			InjectionDefenseEnabled: defense,
		})
	}
	untrustedStep := func() sdkagent.Step {
		step := makeStepWithTool("Thinking", "hostile page text", "webfetch", 1)
		step.IsUntrusted = true
		step.Images = testImageBlocks(1)
		return step
	}

	t.Run("defense on + untrusted source → flagged", func(t *testing.T) {
		cw := newCW(true)
		cw.AddStep(untrustedStep())
		msg := findToolMessage(t, cw.BuildPrompt())
		if !msg.Untrusted {
			t.Fatal("tool message must carry Untrusted when the observation was wrapped")
		}
	})

	t.Run("defense off → not flagged even for an untrusted source", func(t *testing.T) {
		cw := newCW(false)
		cw.AddStep(untrustedStep())
		msg := findToolMessage(t, cw.BuildPrompt())
		if msg.Untrusted {
			t.Error("tool message must not carry Untrusted when injection defense is disabled")
		}
	})

	t.Run("defense on + trusted source → not flagged", func(t *testing.T) {
		cw := newCW(true)
		step := makeStepWithTool("Thinking", "local file content", "read_file", 1)
		step.Images = testImageBlocks(1)
		cw.AddStep(step)
		msg := findToolMessage(t, cw.BuildPrompt())
		if msg.Untrusted {
			t.Error("a trusted tool's message must not carry Untrusted")
		}
	})
}

// findToolMessage returns the single tool-role message of a prompt.
func findToolMessage(t *testing.T, msgs []llm.Message) *llm.Message {
	t.Helper()
	for i := range msgs {
		if msgs[i].Role == "tool" {
			return &msgs[i]
		}
	}
	t.Fatal("no tool-role message in the prompt")
	return nil
}
