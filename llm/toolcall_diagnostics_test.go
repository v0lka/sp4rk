package llm

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func newDebugLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestLogToolCallArguments_WarnsOnMalformedArguments(t *testing.T) {
	var buf bytes.Buffer
	logToolCallArguments(newDebugLogger(&buf), "acme", "max_tokens", "test-model", []ToolCall{
		{ID: "call_1", Name: "store_fact", Input: json.RawMessage(`{"keywords": [git, cache]}`)},
	}, nil)
	s := buf.String()
	for _, want := range []string{"level=WARN", "provider=acme", "tool=store_fact", "valid_json=false",
		"repaired=false", "dispatch_outcome=parse_error", "finish=max_tokens", "model=test-model"} {
		if !strings.Contains(s, want) {
			t.Errorf("log output missing %q: %s", want, s)
		}
	}
}

func TestLogToolCallArguments_DebugsWellFormedArguments(t *testing.T) {
	var buf bytes.Buffer
	logToolCallArguments(newDebugLogger(&buf), "acme", "", "", []ToolCall{
		{ID: "call_2", Name: "store_fact", Input: json.RawMessage(`{"keywords":["a","b","c"]}`)},
	}, nil)
	s := buf.String()
	if !strings.Contains(s, "level=DEBUG") || !strings.Contains(s, "valid_json=true") {
		t.Errorf("well-formed log = %q, want level=DEBUG valid_json=true", s)
	}
	if !strings.Contains(s, "repaired=false") || !strings.Contains(s, "dispatch_outcome=ok") {
		t.Errorf("well-formed log = %q, want repaired=false dispatch_outcome=ok", s)
	}
}

func TestLogToolCallArguments_NoCallsWritesNothing(t *testing.T) {
	var buf bytes.Buffer
	logToolCallArguments(newDebugLogger(&buf), "acme", "", "", nil, nil)
	if buf.Len() != 0 {
		t.Errorf("empty calls wrote %q, want nothing", buf.String())
	}
}

func TestLogToolCallArguments_TruncatesLongArguments(t *testing.T) {
	// An invalid (parse_error) payload rides the relaxed Warn cap: it logs in
	// full up to maxLoggedInvalidToolArgs and carries the cut marker beyond it.
	long := json.RawMessage(strings.Repeat("x", maxLoggedInvalidToolArgs+50))
	var buf bytes.Buffer
	logToolCallArguments(newDebugLogger(&buf), "acme", "", "", []ToolCall{{Name: "t", Input: long}}, nil)
	s := buf.String()
	if !strings.Contains(s, "level=WARN") || !strings.Contains(s, "dispatch_outcome=parse_error") {
		t.Errorf("oversize invalid payload must log at WARN parse_error")
	}
	if !strings.Contains(s, "...(truncated)") {
		t.Errorf("payload beyond the Warn cap was not truncated (log is %d bytes)", buf.Len())
	}
	if strings.Contains(s, strings.Repeat("x", maxLoggedInvalidToolArgs+1)) {
		t.Errorf("payload beyond the Warn cap leaked untruncated")
	}
}

func TestLogToolCallArguments_ValidDebugRecordCappedAt1KB(t *testing.T) {
	// A valid payload keeps the tight Debug cap even far below the relaxed
	// Warn cap: cut at maxLoggedToolArgs with the marker, full value absent.
	payload := []byte(`{"path":"` + strings.Repeat("x", 1200) + `"}`)
	var buf bytes.Buffer
	logToolCallArguments(newDebugLogger(&buf), "acme", "", "", []ToolCall{{Name: "t", Input: payload}}, nil)
	s := buf.String()
	if !strings.Contains(s, "level=DEBUG") || !strings.Contains(s, "valid_json=true") {
		t.Errorf("valid payload must log at DEBUG valid_json=true")
	}
	if !strings.Contains(s, "...(truncated)") {
		t.Errorf("valid payload beyond the Debug cap was not truncated")
	}
	if !strings.Contains(s, strings.Repeat("x", 1015)) {
		t.Errorf("Debug record lost the payload prefix up to the cap (want %d x's kept)", maxLoggedToolArgs-9)
	}
	if strings.Contains(s, strings.Repeat("x", 1200)) {
		t.Errorf("Debug record leaked the full %d-byte payload", len(payload))
	}
}

func TestLogToolCallArguments_ParseErrorKeepsPayloadUpTo64KB(t *testing.T) {
	// An invalid payload under the Warn cap logs IN FULL — the oversize
	// payload is the diagnostic the Warn record exists to capture.
	payload := []byte(strings.Repeat("x", 40_000)) // bare identifier: invalid JSON
	var buf bytes.Buffer
	logToolCallArguments(newDebugLogger(&buf), "acme", "", "", []ToolCall{{Name: "t", Input: payload}}, nil)
	s := buf.String()
	if !strings.Contains(s, "level=WARN") || !strings.Contains(s, "dispatch_outcome=parse_error") {
		t.Errorf("invalid payload must log at WARN parse_error")
	}
	if !strings.Contains(s, string(payload)) {
		t.Errorf("parse_error payload under the %d-byte cap was truncated", maxLoggedInvalidToolArgs)
	}
	if strings.Contains(s, "...(truncated)") {
		t.Errorf("parse_error payload under the Warn cap carries a cut marker")
	}
}

func TestLogToolCallArguments_ParseErrorExactlyAtWarnCap(t *testing.T) {
	payload := []byte(strings.Repeat("x", maxLoggedInvalidToolArgs))
	var buf bytes.Buffer
	logToolCallArguments(newDebugLogger(&buf), "acme", "", "", []ToolCall{{Name: "t", Input: payload}}, nil)
	s := buf.String()
	if !strings.Contains(s, "level=WARN") {
		t.Errorf("invalid payload must log at WARN")
	}
	if !strings.Contains(s, string(payload)) || strings.Contains(s, "...(truncated)") {
		t.Errorf("payload exactly at the Warn cap must log in full without a marker")
	}
}

func TestLogToolCallArguments_RepairedRawArgumentsAtRaisedCap(t *testing.T) {
	// A repaired call's Warn record carries BOTH the repaired dispatch
	// projection (arguments) and the pre-repair original (raw_arguments) in
	// full at the raised cap — a ~2 KB raw payload is far past the old 1 KB
	// cap and must arrive untruncated.
	raw := []byte(`{"timeout": 120s, "note": "` + strings.Repeat("a", 2000) + `"}`)
	calls := []ToolCall{{ID: "call_1", Name: "bash", Input: json.RawMessage(append([]byte(nil), raw...))}}
	san := sanitizeToolCallArguments(calls)
	if !san.repaired[0] {
		t.Fatalf("duration-key payload must be repaired")
	}
	var buf bytes.Buffer
	logToolCallArguments(newDebugLogger(&buf), "acme", "", "", calls, san)
	s := buf.String()
	if !strings.Contains(s, "level=WARN") || !strings.Contains(s, "repaired=true") {
		t.Errorf("repaired payload must log at WARN repaired=true")
	}
	if n := strings.Count(s, strings.Repeat("a", 2000)); n != 2 {
		t.Errorf("a-run appears %d times in the record, want 2 (arguments + raw_arguments both full at the raised cap)", n)
	}
	if strings.Contains(s, "...(truncated)") {
		t.Errorf("repaired record under the Warn cap carries a cut marker")
	}
}

func TestLogToolCallArguments_RepairedRawArgumentsTruncatedBeyond64KB(t *testing.T) {
	raw := []byte(`{"timeout": 120s, "note": "` + strings.Repeat("a", 70_000) + `"}`)
	calls := []ToolCall{{ID: "call_1", Name: "bash", Input: json.RawMessage(append([]byte(nil), raw...))}}
	san := sanitizeToolCallArguments(calls)
	if !san.repaired[0] {
		t.Fatalf("duration-key payload must be repaired")
	}
	var buf bytes.Buffer
	logToolCallArguments(newDebugLogger(&buf), "acme", "", "", calls, san)
	s := buf.String()
	if n := strings.Count(s, "...(truncated)"); n != 2 {
		t.Errorf("record carries %d cut markers, want 2 (arguments and raw_arguments both beyond the Warn cap)", n)
	}
	if !strings.Contains(s, strings.Repeat("a", 65_000)) {
		t.Errorf("Warn record kept less than the raised cap of the payload (want ~65 KB prefix)")
	}
	if strings.Contains(s, strings.Repeat("a", 70_000)) {
		t.Errorf("record leaked the full %d-byte payload untruncated", len(raw))
	}
}

func TestRepairToolCallInput(t *testing.T) {
	// Quirk-4 fixtures: the token-cap and span-cap boundaries are built
	// programmatically — the shapes are long and uniform.
	thirtyTwo := make([]string, maxRepairableListTokens)
	for i := range thirtyTwo {
		thirtyTwo[i] = "w" + strconv.Itoa(i+1)
	}
	thirtyThree := append(append([]string{}, thirtyTwo...), "w33")
	longExact := strings.Repeat("a", maxRepairableListSpan)
	longOver := strings.Repeat("a", maxRepairableListSpan+1)
	quotedJoin := func(toks []string) string {
		parts := make([]string, len(toks))
		for i, tok := range toks {
			parts[i] = `"` + tok + `"`
		}
		return strings.Join(parts, ",")
	}
	tests := []struct {
		name  string
		input string
		want  string // expected repaired payload when ok; ignored otherwise
		ok    bool
	}{
		{"unquoted duration in timeout key", `{"timeout": 120s}`, `{"timeout": "120s"}`, true},
		{"no surrounding whitespace", `{"timeout":120s}`, `{"timeout":"120s"}`, true},
		{"fractional duration", `{"timeout": 1.5ms}`, `{"timeout": "1.5ms"}`, true},
		{"microseconds", `{"timeout": 750µs}`, `{"timeout": "750µs"}`, true},
		{"hours with trailing space", `{"timeout": 2h }`, `{"timeout": "2h" }`, true},
		{"trailing comma in object", `{"a": 1,}`, `{"a": 1}`, true},
		{"trailing comma in array", `["a",]`, `["a"]`, true},
		{"duration and trailing comma", `{"timeout": 30s,}`, `{"timeout": "30s"}`, true},
		{"nested known key", `{"opts":{"timeout":5s}}`, `{"opts":{"timeout":"5s"}}`, true},
		{"trailing comma after unitless number", `{"timeout": 120,}`, `{"timeout": 120}`, true},
		// Quirk 3: raw \n, \r, \t bytes inside string values — DeepSeek-shaped
		// multi-line command payloads from the 11-10 burst.
		{"raw newline in string value", "{\"command\": \"echo a\necho b\"}", `{"command": "echo a\necho b"}`, true},
		{"raw CRLF and tab in string value", "{\"command\": \"make test\r\n\tmake lint\"}", `{"command": "make test\r\n\tmake lint"}`, true},
		{"raw newline plus trailing comma", "{\"content\": \"line1\nline2\",}", `{"content": "line1\nline2"}`, true},
		{"raw newline plus unquoted duration", "{\"timeout\": 30s, \"note\": \"see\nbelow\"}", `{"timeout": "30s", "note": "see\nbelow"}`, true},
		{"raw newline in string key", "{\"my\nkey\": 1}", `{"my\nkey": 1}`, true},
		// Fail-closed boundaries for quirk 3.
		{"raw newline outside strings is valid JSON", "{\"a\": 1,\n\"b\": 2}", "", false},
		{"escaped newline untouched", `{"a": "x\ny"}`, "", false},
		{"other raw control char stays unrepaired", "{\"a\": \"x\v y\"}", "", false},
		{"unterminated string with raw newline stays unrepaired", "{\"a\": \"bc\n", "", false},
		{"garbage stays unrepaired", "not json", "", false},
		{"unclosed object stays unrepaired", `{"timeout": 120s`, "", false},
		{"unclosed string stays unrepaired", `{"a": "bc`, "", false},
		{"compound duration stays unrepaired", `{"timeout": 1h30m}`, "", false},
		{"unknown key stays unrepaired", `{"delay": 5s}`, "", false},
		{"suffixed unit stays unrepaired", `{"timeout": 120seconds}`, "", false},
		{"uppercase unit stays unrepaired", `{"timeout": 120S}`, "", false},
		{"split unit stays unrepaired", `{"timeout": 120 s}`, "", false},
		{"negative duration stays unrepaired", `{"timeout": -5s}`, "", false},
		{"already-quoted duration untouched", `{"timeout": "120s"}`, "", false},
		{"unitless number untouched", `{"timeout": 120}`, "", false},
		{"arbitrary valid object untouched", `{"keywords":["a","b"]}`, "", false},
		// Quirk 4: unquoted comma-separated bare list under the known key
		// `keywords` — the store_fact/search_facts burst shape.
		{"single bare keyword", `{"keywords": sp4rk}`, `{"keywords": ["sp4rk"]}`, true},
		{"bare keyword list", `{"keywords": sp4rk, inputvalidate, review, scope, git}`, `{"keywords": ["sp4rk","inputvalidate","review","scope","git"]}`, true},
		{"bare list without whitespace", `{"keywords":a,b}`, `{"keywords":["a","b"]}`, true},
		{"bare list with newline between tokens", "{\"keywords\": a,\n\tb}", `{"keywords": ["a","b"]}`, true},
		{"digits and underscores in tokens", `{"keywords": w_1, w2b}`, `{"keywords": ["w_1","w2b"]}`, true},
		{"bare list in nested object", `{"opts":{"keywords": a, b}}`, `{"opts":{"keywords": ["a","b"]}}`, true},
		{"bare list after duration quirk", `{"timeout": 5s, "keywords": a, b}`, `{"timeout": "5s", "keywords": ["a","b"]}`, true},
		{"32 tokens at the cap", `{"keywords": ` + strings.Join(thirtyTwo, ", ") + `}`, `{"keywords": [` + quotedJoin(thirtyTwo) + `]}`, true},
		{"8 KB span at the cap", `{"keywords": ` + longExact + `}`, `{"keywords": ["` + longExact + `"]}`, true},
		{"bracketed trailing comma stays quirk-2", `{"keywords": ["a","b",]}`, `{"keywords": ["a","b"]}`, true},
		// Fail-closed boundaries for quirk 4.
		{"trailing comma inside the list aborts", `{"keywords": a, b,}`, "", false},
		{"empty token aborts", `{"keywords": a,,b}`, "", false},
		{"quoted key after the list aborts", `{"keywords": a, b, "limit": 5}`, "", false},
		{"invalid byte in token aborts", `{"keywords": a, b-c}`, "", false},
		{"other bare-list key untouched", `{"tags": a, b}`, "", false},
		{"33 tokens over the cap", `{"keywords": ` + strings.Join(thirtyThree, ", ") + `}`, "", false},
		{"span over the 8 KB cap", `{"keywords": ` + longOver + `}`, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := repairToolCallInput([]byte(tt.input))
			if ok != tt.ok {
				t.Fatalf("repairToolCallInput(%q) ok = %v, want %v (got %q)", tt.input, ok, tt.ok, got)
			}
			if !ok {
				return
			}
			if string(got) != tt.want {
				t.Errorf("repairToolCallInput(%q) = %q, want %q", tt.input, got, tt.want)
			}
			if !json.Valid(got) {
				t.Errorf("repaired payload %q is not valid JSON", got)
			}
		})
	}
}

func TestSanitizeToolCallArguments(t *testing.T) {
	calls := []ToolCall{
		{ID: "call_1", Name: "bash", Input: json.RawMessage(`{"timeout": 120s}`)},
		{ID: "call_2", Name: "read", Input: json.RawMessage(`{"path":"x"}`)},
		{ID: "call_3", Name: "junk", Input: json.RawMessage(`total garbage`)},
	}
	san := sanitizeToolCallArguments(calls)

	if !san.repaired[0] {
		t.Errorf("call_1 not repaired: %v", san.repaired)
	}
	if string(calls[0].Input) != `{"timeout": "120s"}` {
		t.Errorf("call_1 input = %q, want repaired payload", calls[0].Input)
	}
	if string(san.originals[0]) != `{"timeout": 120s}` {
		t.Errorf("call_1 original = %q, want the pre-repair payload", san.originals[0])
	}
	if san.repaired[1] {
		t.Errorf("call_2 (valid JSON) was flagged repaired")
	}
	if string(calls[1].Input) != `{"path":"x"}` {
		t.Errorf("call_2 input changed: %q", calls[1].Input)
	}
	if san.originals[1] != nil {
		t.Errorf("call_2 original recorded: %q", san.originals[1])
	}
	if san.repaired[2] {
		t.Errorf("call_3 (unrepairable garbage) was flagged repaired")
	}
	if string(calls[2].Input) != `total garbage` {
		t.Errorf("call_3 input changed: %q", calls[2].Input)
	}
}

// TestSanitizeToolCallArguments_EscapesRawNewline pins the quirk-3 repair at
// the sanitation step with a DeepSeek-shaped payload from the 11-10 burst: a
// multi-line shell command emitted with a literal newline inside the string
// value. The repaired payload must replace the raw one in the call, the
// original must be recorded for the log, and a second call with the SAME
// payload already escaped must dispatch untouched.
func TestSanitizeToolCallArguments_EscapesRawNewline(t *testing.T) {
	raw := []byte("{\"command\": \"echo a\necho b\"}")
	calls := []ToolCall{
		{ID: "call_1", Name: "bash", Input: json.RawMessage(append([]byte(nil), raw...))},
		{ID: "call_2", Name: "bash", Input: json.RawMessage(`{"command": "echo a\necho b"}`)},
	}
	san := sanitizeToolCallArguments(calls)

	if !san.repaired[0] {
		t.Fatalf("raw-newline payload must be repaired, repaired=%v", san.repaired)
	}
	if string(calls[0].Input) != `{"command": "echo a\necho b"}` {
		t.Errorf("call_1 input = %q, want the escaped payload", calls[0].Input)
	}
	if string(san.originals[0]) != string(raw) {
		t.Errorf("call_1 original = %q, want the pre-repair payload %q", san.originals[0], raw)
	}
	if !json.Valid(calls[0].Input) {
		t.Errorf("repaired call_1 input %q is not valid JSON", calls[0].Input)
	}
	if san.repaired[1] {
		t.Errorf("already-escaped payload must not be flagged repaired")
	}
	if san.originals[1] != nil {
		t.Errorf("call_2 original recorded: %q", san.originals[1])
	}
}

func TestFinalizeToolCallArguments_RepairedArgsDispatchWithWarn(t *testing.T) {
	var buf bytes.Buffer
	calls := []ToolCall{
		{ID: "call_1", Name: "bash", Input: json.RawMessage(`{"timeout": 120s}`)},
	}
	finalizeToolCallArguments(newDebugLogger(&buf), "acme", "length", "gpt-test", calls)

	if string(calls[0].Input) != `{"timeout": "120s"}` {
		t.Fatalf("input = %q, want the repaired payload that reaches dispatch", calls[0].Input)
	}
	if !json.Valid(calls[0].Input) {
		t.Errorf("repaired input %q is not valid JSON", calls[0].Input)
	}
	s := buf.String()
	for _, want := range []string{"level=WARN", "valid_json=true", "repaired=true", "dispatch_outcome=ok", "raw_arguments=", "finish=length", "model=gpt-test"} {
		if !strings.Contains(s, want) {
			t.Errorf("log output missing %q: %s", want, s)
		}
	}
}

func TestFinalizeToolCallArguments_SanitizesEvenWhenLoggingDisabled(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError}))
	calls := []ToolCall{
		{ID: "call_1", Name: "bash", Input: json.RawMessage(`{"timeout": 120s}`)},
	}
	finalizeToolCallArguments(logger, "acme", "", "", calls)
	if string(calls[0].Input) != `{"timeout": "120s"}` {
		t.Errorf("input = %q, want repaired payload despite logging being disabled", calls[0].Input)
	}
	if buf.Len() != 0 {
		t.Errorf("error-level logger wrote tool-call diagnostics: %s", buf.String())
	}
}

func TestTruncateArgsForLog_CutsOnRuneBoundary(t *testing.T) {
	// 341 three-byte runes occupy exactly 1023 bytes, so byte offset
	// maxLoggedToolArgs (1024) falls mid-rune in the 342nd: the cut must back
	// off to the rune boundary instead of splitting it.
	s := strings.Repeat("日", 341) + "日" + strings.Repeat("x", 64)
	if len(s) <= maxLoggedToolArgs {
		t.Fatalf("test payload is %d bytes, want more than maxLoggedToolArgs=%d", len(s), maxLoggedToolArgs)
	}
	got := truncateArgsForLog(s, maxLoggedToolArgs)
	if !strings.HasSuffix(got, "...(truncated)") {
		t.Fatalf("truncated payload lost its cut marker: %q", got)
	}
	prefix := strings.TrimSuffix(got, "...(truncated)")
	if !utf8.ValidString(prefix) {
		t.Errorf("truncated prefix is not valid UTF-8 (a multi-byte rune was split at the cut): %q", prefix)
	}
	if want := 3 * 341; len(prefix) != want {
		t.Errorf("truncated prefix is %d bytes, want %d (cut backed off to the rune boundary)", len(prefix), want)
	}
}

func TestTruncateArgsForLog_CutsOnRuneBoundaryAtWarnCap(t *testing.T) {
	// The same rune-boundary backoff at the relaxed Warn cap: 21846 three-byte
	// runes occupy 65538 bytes, so byte offset maxLoggedInvalidToolArgs (65536)
	// falls mid-rune in the 21846th — the cut must back off to 65535.
	s := strings.Repeat("日", 21846)
	if len(s) != maxLoggedInvalidToolArgs+2 {
		t.Fatalf("test payload is %d bytes, want %d", len(s), maxLoggedInvalidToolArgs+2)
	}
	got := truncateArgsForLog(s, maxLoggedInvalidToolArgs)
	if !strings.HasSuffix(got, "...(truncated)") {
		t.Fatalf("truncated payload lost its cut marker")
	}
	prefix := strings.TrimSuffix(got, "...(truncated)")
	if !utf8.ValidString(prefix) {
		t.Errorf("truncated prefix is not valid UTF-8 (a multi-byte rune was split at the cut)")
	}
	if want := 3 * 21845; len(prefix) != want {
		t.Errorf("truncated prefix is %d bytes, want %d (cut backed off to the rune boundary)", len(prefix), want)
	}
}

func TestTruncateArgsForLog_CapBoundaries(t *testing.T) {
	// Debug cap: exactly-at passes through untouched, one-over truncates at
	// the cap boundary.
	validAtCap := `{"p":"` + strings.Repeat("x", 1016) + `"}`
	if len(validAtCap) != maxLoggedToolArgs {
		t.Fatalf("test payload is %d bytes, want exactly maxLoggedToolArgs=%d", len(validAtCap), maxLoggedToolArgs)
	}
	if got := truncateArgsForLog(validAtCap, maxLoggedToolArgs); got != validAtCap {
		t.Errorf("payload exactly at the Debug cap was altered: %d bytes vs %d", len(got), len(validAtCap))
	}
	validOver := `{"p":"` + strings.Repeat("x", 1017) + `"}`
	if len(validOver) != maxLoggedToolArgs+1 {
		t.Fatalf("test payload is %d bytes, want maxLoggedToolArgs+1", len(validOver))
	}
	got := truncateArgsForLog(validOver, maxLoggedToolArgs)
	if !strings.HasSuffix(got, "...(truncated)") {
		t.Errorf("payload one byte over the Debug cap was not truncated")
	}
	if prefix := strings.TrimSuffix(got, "...(truncated)"); len(prefix) != maxLoggedToolArgs {
		t.Errorf("truncated prefix is %d bytes, want exactly %d", len(prefix), maxLoggedToolArgs)
	}

	// Warn cap: the same boundary semantics one order of magnitude up.
	invalidAtCap := strings.Repeat("x", maxLoggedInvalidToolArgs)
	if got := truncateArgsForLog(invalidAtCap, maxLoggedInvalidToolArgs); got != invalidAtCap {
		t.Errorf("payload exactly at the Warn cap was altered: %d bytes vs %d", len(got), len(invalidAtCap))
	}
	invalidOver := strings.Repeat("x", maxLoggedInvalidToolArgs+1)
	got = truncateArgsForLog(invalidOver, maxLoggedInvalidToolArgs)
	if !strings.HasSuffix(got, "...(truncated)") {
		t.Errorf("payload one byte over the Warn cap was not truncated")
	}
	if prefix := strings.TrimSuffix(got, "...(truncated)"); len(prefix) != maxLoggedInvalidToolArgs {
		t.Errorf("truncated prefix is %d bytes, want exactly %d", len(prefix), maxLoggedInvalidToolArgs)
	}
}
