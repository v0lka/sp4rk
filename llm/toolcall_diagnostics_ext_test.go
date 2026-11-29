package llm_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools/builtins"
)

// TestFinalizeToolCallArguments_BareListDecodesIntoFactInputs pins quirk 4 at
// the sanitation boundary with the historical store_fact/search_facts burst
// payloads: the repaired arguments must reach dispatch and decode into the
// input structs the tools layer actually unmarshals. This test lives in the
// external package (see llm/export_test.go) because builtins imports llm.
func TestFinalizeToolCallArguments_BareListDecodesIntoFactInputs(t *testing.T) {
	var buf bytes.Buffer
	calls := []llm.ToolCall{
		{ID: "call_1", Name: "store_fact", Input: json.RawMessage(`{"keywords": sp4rk, inputvalidate, review, scope, git}`)},
		{ID: "call_2", Name: "search_facts", Input: json.RawMessage(`{"keywords": sp4rk, review}`)},
	}
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	llm.FinalizeToolCallArgumentsForTest(logger, "acme", "length", "test-model", calls)

	if want := `{"keywords": ["sp4rk","inputvalidate","review","scope","git"]}`; string(calls[0].Input) != want {
		t.Fatalf("store_fact input = %q, want %q", calls[0].Input, want)
	}
	var stored builtins.StoreFactInput
	if err := json.Unmarshal(calls[0].Input, &stored); err != nil {
		t.Fatalf("repaired store_fact input does not decode: %v", err)
	}
	if want := []string{"sp4rk", "inputvalidate", "review", "scope", "git"}; !reflect.DeepEqual(stored.Keywords, want) {
		t.Errorf("store_fact keywords = %v, want %v", stored.Keywords, want)
	}

	if want := `{"keywords": ["sp4rk","review"]}`; string(calls[1].Input) != want {
		t.Fatalf("search_facts input = %q, want %q", calls[1].Input, want)
	}
	var searched builtins.SearchFactsInput
	if err := json.Unmarshal(calls[1].Input, &searched); err != nil {
		t.Fatalf("repaired search_facts input does not decode: %v", err)
	}
	if want := []string{"sp4rk", "review"}; !reflect.DeepEqual(searched.Keywords, want) {
		t.Errorf("search_facts keywords = %v, want %v", searched.Keywords, want)
	}

	// Both repaired calls log at Warn with the pre-repair payload attached.
	s := buf.String()
	for _, want := range []string{"level=WARN", "repaired=true", "raw_arguments=",
		`raw_arguments="{\"keywords\": sp4rk`} {
		if !strings.Contains(s, want) {
			t.Errorf("log output missing %q: %s", want, s)
		}
	}
}
