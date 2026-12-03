package main

import (
	"testing"

	"github.com/v0lka/fl1nt/tools"
)

func TestCustomToolsDeclareCapabilityGroups(t *testing.T) {
	if got := tools.ToolGroupOf(newFetchWebpageTool()); got != tools.GroupRemoteRead {
		t.Fatalf("fetch_webpage group = %q, want %q", got, tools.GroupRemoteRead)
	}

	if got := tools.ToolGroupOf(newAppendLogTool(t.TempDir())); got != tools.GroupLocalWrite {
		t.Fatalf("append_log group = %q, want %q", got, tools.GroupLocalWrite)
	}
}
