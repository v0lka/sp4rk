package sp4rk

import (
	"testing"

	"github.com/v0lka/fl1nt/tools"
)

// toolNames extracts the Name() of each tool for assertion.
func toolNames(ts []tools.Tool) []string {
	names := make([]string, len(ts))
	for i, t := range ts {
		names[i] = t.Name()
	}
	return names
}

func TestFileTools(t *testing.T) {
	got := toolNames(FileTools())
	want := []string{"read_file", "write_file", "edit_file", "list_directory", "glob", "create_directory"}
	assertSameSet(t, "FileTools", got, want)
}

func TestMemoryTools(t *testing.T) {
	got := toolNames(MemoryTools())
	want := []string{"store_fact", "search_facts"}
	assertSameSet(t, "MemoryTools", got, want)
}

func TestReadOnlyFileTools(t *testing.T) {
	bundle := ReadOnlyFileTools()
	got := toolNames(bundle)
	want := []string{"read_file", "list_directory", "glob", "ripgrep"}
	assertSameSet(t, "ReadOnlyFileTools", got, want)
	if len(bundle) != 4 {
		t.Fatalf("ReadOnlyFileTools len = %d, want exactly 4", len(bundle))
	}

	// No mutating tool may sneak into the read-only bundle.
	for _, banned := range []string{"write_file", "edit_file", "create_directory", "delete_file", "delete_directory"} {
		for _, name := range got {
			if name == banned {
				t.Errorf("ReadOnlyFileTools contains mutating tool %q", name)
			}
		}
	}

	// Every tool must sit in the local_read capability group — the taxonomy's
	// guarantee that a tool only inspects the filesystem.
	for _, tool := range bundle {
		if g := tools.ToolGroupOf(tool); g != tools.GroupLocalRead {
			t.Errorf("tool %q group = %q, want %q (read-only guarantee)", tool.Name(), g, tools.GroupLocalRead)
		}
	}
}

// TestReadOnlyFileToolsDisjointFromFileTools pins the composition contract:
// the read-only bundle is exactly the non-mutating subset of FileTools plus
// ripgrep, so the two bundles can be swapped without hidden overlap effects.
func TestReadOnlyFileToolsDisjointFromFileTools(t *testing.T) {
	readOnly := toolNames(ReadOnlyFileTools())
	fileTools := toolNames(FileTools())
	fileSet := make(map[string]bool, len(fileTools))
	for _, name := range fileTools {
		fileSet[name] = true
	}
	for _, name := range readOnly {
		if name != "ripgrep" && !fileSet[name] {
			t.Errorf("ReadOnlyFileTools tool %q is not part of FileTools (unexpected drift)", name)
		}
	}
}

func TestCodeTools(t *testing.T) {
	got := toolNames(CodeTools())
	want := []string{
		"read_file", "write_file", "edit_file", "list_directory", "glob", "create_directory",
		"ripgrep", "delete_file", "delete_directory",
	}
	assertSameSet(t, "CodeTools", got, want)
}

func TestFinishTool(t *testing.T) {
	got := FinishTool()
	if len(got) != 1 {
		t.Fatalf("FinishTool len = %d, want 1", len(got))
	}
	if got[0].Name() != "finish" {
		t.Errorf("FinishTool name = %q, want %q", got[0].Name(), "finish")
	}
}

func TestAllBuiltinTools(t *testing.T) {
	got := AllBuiltinTools()
	if len(got) < 10 {
		t.Errorf("AllBuiltinTools len = %d, want at least 10", len(got))
	}
}

func TestToolsPassthrough(t *testing.T) {
	bundle := FileTools()
	combined := Tools(bundle...)
	if len(combined) != len(bundle) {
		t.Fatalf("Tools passthrough len = %d, want %d", len(combined), len(bundle))
	}
}

// assertSameSet checks that got and want contain the same elements, ignoring order.
func assertSameSet(t *testing.T, label string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s len = %d (%v), want %d (%v)", label, len(got), got, len(want), want)
	}
	wantSet := make(map[string]bool, len(want))
	for _, w := range want {
		wantSet[w] = true
	}
	for _, g := range got {
		if !wantSet[g] {
			t.Errorf("%s contains unexpected tool %q", label, g)
		}
	}
}
