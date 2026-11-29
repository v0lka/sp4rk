package llm

import "testing"

// capabilitylessCounter is a TokenCounter that does NOT implement
// ImageTokenEstimator — AddImageDelta must charge it the conservative default
// (estimatedTokensPerImage).
type capabilitylessCounter struct{}

func (capabilitylessCounter) Count(text string) int       { return len(text) / 4 }
func (capabilitylessCounter) CountMessages([]Message) int { return 0 }

// disabledCounter implements ImageTokenEstimator with a zero estimate —
// AddImageDelta must add nothing (the "accounting disabled" contract).
type disabledCounter struct{}

func (disabledCounter) Count(string) int            { return 0 }
func (disabledCounter) CountMessages([]Message) int { return 0 }
func (disabledCounter) ImageTokenEstimate() int     { return 0 }

// TestImageTokenEstimator pins the per-image estimates each counter exposes:
// 765 for the OpenAI-oriented defaults (Simple and tiktoken), 85 for the
// Anthropic-family override selected by NewTokenCounter.
func TestImageTokenEstimator(t *testing.T) {
	if got := NewSimpleTokenCounter().ImageTokenEstimate(); got != estimatedTokensPerImage {
		t.Errorf("SimpleTokenCounter.ImageTokenEstimate() = %d, want %d", got, estimatedTokensPerImage)
	}
	tkm, err := NewTiktokenCounter("o200k_base")
	if err != nil {
		t.Fatalf("NewTiktokenCounter: unexpected error: %v", err)
	}
	if got := tkm.ImageTokenEstimate(); got != estimatedTokensPerImage {
		t.Errorf("TiktokenCounter.ImageTokenEstimate() = %d, want %d", got, estimatedTokensPerImage)
	}
	anthropic, err := NewTokenCounter("anthropic-api")
	if err != nil {
		t.Fatalf("NewTokenCounter(anthropic-api): unexpected error: %v", err)
	}
	est, ok := anthropic.(ImageTokenEstimator)
	if !ok {
		t.Fatal("anthropic-api counter does not implement ImageTokenEstimator")
	}
	if got := est.ImageTokenEstimate(); got != estimatedAnthropicTokensPerImage {
		t.Errorf("anthropic-api ImageTokenEstimate() = %d, want %d", got, estimatedAnthropicTokensPerImage)
	}
}

// TestContextTokenTracker_AddImageDelta verifies the image-delta accounting:
// n images add n × (counter's per-image estimate) to the pending delta,
// capability-less counters are charged the default, zero-estimate counters add
// nothing, and n <= 0 is a no-op.
func TestContextTokenTracker_AddImageDelta(t *testing.T) {
	t.Run("simple counter charges 765 per image", func(t *testing.T) {
		tracker := NewContextTokenTracker(NewSimpleTokenCounter())
		tracker.AddImageDelta(2)
		if got, want := tracker.EstimateTotal(), 2*estimatedTokensPerImage; got != want {
			t.Errorf("EstimateTotal() = %d, want %d", got, want)
		}
	})

	t.Run("anthropic counter charges 85 per image", func(t *testing.T) {
		counter, err := NewTokenCounter("anthropic-api")
		if err != nil {
			t.Fatalf("NewTokenCounter(anthropic-api): unexpected error: %v", err)
		}
		tracker := NewContextTokenTracker(counter)
		tracker.AddImageDelta(1)
		if got, want := tracker.EstimateTotal(), estimatedAnthropicTokensPerImage; got != want {
			t.Errorf("EstimateTotal() = %d, want %d", got, want)
		}
	})

	t.Run("capability-less counter falls back to the default", func(t *testing.T) {
		tracker := NewContextTokenTracker(capabilitylessCounter{})
		tracker.AddImageDelta(1)
		if got, want := tracker.EstimateTotal(), estimatedTokensPerImage; got != want {
			t.Errorf("EstimateTotal() = %d, want %d", got, want)
		}
	})

	t.Run("zero-estimate counter adds nothing", func(t *testing.T) {
		tracker := NewContextTokenTracker(disabledCounter{})
		tracker.AddImageDelta(3)
		if got := tracker.EstimateTotal(); got != 0 {
			t.Errorf("EstimateTotal() = %d, want 0 (disabled estimator)", got)
		}
	})

	t.Run("non-positive count is a no-op", func(t *testing.T) {
		tracker := NewContextTokenTracker(NewSimpleTokenCounter())
		tracker.AddImageDelta(0)
		tracker.AddImageDelta(-2)
		if got := tracker.EstimateTotal(); got != 0 {
			t.Errorf("EstimateTotal() = %d, want 0", got)
		}
	})
}
