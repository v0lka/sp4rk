// Package tools provides the tool abstraction, registry, and core types for agent tool execution.
package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/pathutil"
)

// ToolPolicy defines the security policy for a tool.
type ToolPolicy int

const (
	// PolicyAlwaysAllow executes the tool without any confirmation or judge check.
	PolicyAlwaysAllow ToolPolicy = iota
	// PolicyAlwaysDeny blocks the tool from executing.
	PolicyAlwaysDeny
	// PolicyUserConfirm always requires user confirmation before executing.
	PolicyUserConfirm
)

// Tool is the unified interface for all tools (Core and MCP).
//
// The interface is deliberately minimal and stable: external tool implementors
// only need to implement the methods below. Capability-group metadata (see
// [ToolGroup]) is exposed through the OPTIONAL [GroupProvider] interface, not
// as a required method, so adding group awareness does not break existing
// tool implementations. Read a tool's group via [ToolGroupOf], which is
// fail-closed to the undeclared "" group when the tool does not implement
// [GroupProvider].
type Tool interface {
	Name() string
	Description() string
	InputSchema() json.RawMessage
	Execute(ctx context.Context, input json.RawMessage) (ToolResult, error)
	DefaultPolicy() ToolPolicy
	// IsUntrusted reports whether this tool returns external/untrusted data
	// (web, MCP, filesystem) that should be sanitized before LLM context.
	IsUntrusted() bool
}

// GroupProvider is the OPTIONAL interface a tool implements to declare its
// capability group (see [ToolGroup]). It is intentionally not part of [Tool]:
// tools that do not declare a group simply omit the method, and [ToolGroupOf]
// treats them as undeclared (""), which matches no group-based allow-list
// (fail-closed for group filtering).
type GroupProvider interface {
	// Group returns the tool's capability group.
	Group() ToolGroup
}

// ToolGroupOf returns the capability group of t, or "" when t does not
// implement [GroupProvider]. An empty group means the group was not declared
// and matches no group-based allow-list (fail-closed).
func ToolGroupOf(t Tool) ToolGroup {
	if gp, ok := t.(GroupProvider); ok {
		return gp.Group()
	}
	return ""
}

// ToolErrorKind classifies an error ToolResult (IsError=true) by what the
// MODEL must do about it, so emitters and hosts can distinguish "the call
// itself was wrong — fix the arguments" from "the call was fine and the work
// failed" without parsing prose. The zero value ("") means unspecified — the
// legacy behaviour of ErrorResult and of any ToolResult built before the
// field existed.
type ToolErrorKind string

const (
	// ToolErrorInvalidCall marks a result whose call violated its argument
	// contract, so the fix is on the caller's side — correct the arguments
	// and retry: a schema violation caught by the registry's pre-dispatch
	// validator or the batch pre-flight, an input the tool could not parse
	// (ParseInputError), a name that resolved to no tool (ToolNotFoundResult),
	// or a builtin's own contract check (InvalidCallResult), which may follow
	// a cheap look at the argument's referent (a path of the wrong kind for
	// the tool, an old_string that does not match the file). What makes a
	// result invalid_call is that remedy, not whether a syscall ran first;
	// an environmental failure after the arguments were accepted is
	// execution, never invalid_call.
	ToolErrorInvalidCall ToolErrorKind = "invalid_call"
	// ToolErrorExecution marks a result whose arguments were acceptable but
	// whose work failed: a tool that ran (or was dispatched) and reported an
	// error (a missing path or URL, permission denied, a timeout, a failed
	// write), or an executor-synthesised error that is not a call-shape
	// problem (a truncation interception, a HITL rejection, a user denial, a
	// repeat-circuit-breaker interception, or the batch path's
	// infrastructure-error conversion). The validation/parse breaker aborts
	// are call-shape problems and stamp invalid_call instead; a non-error
	// breaker nudge (the fruitless breaker) carries no class.
	ToolErrorExecution ToolErrorKind = "execution"
)

// ToolResult is the result of tool execution.
type ToolResult struct {
	Content string
	IsError bool
	// ErrorKind classifies the error when IsError is true (see
	// [ToolErrorKind]). The zero value is the legacy "unspecified" class:
	// [ErrorResult] keeps it, so a plain error result is indistinguishable
	// from a pre-field result by design. Constructors that know the failure
	// stage ([InvalidCallResult], [ParseInputError], [ToolNotFoundResult])
	// stamp it, and so do tools whose failure classification is part of
	// their published contract (e.g. web_fetch's image path stamps
	// [ToolErrorExecution] for its refusals — see
	// specs/domains/tool-system/builtins.md); everything else keeps the
	// zero legacy class.
	ErrorKind ToolErrorKind
	// Images carries optional visual content blocks (screenshots, rendered
	// previews) returned alongside the textual Content. Empty for every
	// text-only result — the zero value preserves the legacy behavior
	// byte-for-byte. Blocks must satisfy the [llm.ContentBlock] image
	// contract (MediaType + base64 ImageB64 without the "data:" prefix);
	// providers validate at the boundary. Images are NOT written to the
	// executor's textual ToolResultCache: they ride [agent.Step.Images]
	// into the LLM context only, so history eviction replaces them with a
	// re-call placeholder instead of a cache reference (see
	// memory.ContextWindow).
	Images []llm.ContentBlock
}

// ToolSourceCategory classifies a tool's origin for routing and display.
type ToolSourceCategory string

const (
	// SourceCategoryCore marks tools built into sp4rk.
	SourceCategoryCore ToolSourceCategory = "core"
	// SourceCategoryMCP marks tools provided by MCP servers.
	SourceCategoryMCP ToolSourceCategory = "mcp"
)

// ToolDescriptor — describes a tool for Planner/Executor (metadata only, no execution).
type ToolDescriptor struct {
	Name           string             `json:"name"`
	Description    string             `json:"description"`
	InputSchema    json.RawMessage    `json:"input_schema"`
	Source         string             `json:"source"` // "core" or the MCP server name for MCP-sourced tools
	SourceCategory ToolSourceCategory `json:"-"`      // cached category for fast checks
	// Group is the tool's capability group (see [ToolGroup]). It is the
	// grouping key for group-based toolset selection (subagent delegation,
	// verification passes). A tool whose group is not declared (zero value
	// "") matches no group-based allow-list — fail-closed by design.
	Group ToolGroup `json:"-"`
}

// ParseToolPolicy converts a policy string to a ToolPolicy constant.
func ParseToolPolicy(s string) ToolPolicy {
	switch s {
	case "always_allow":
		return PolicyAlwaysAllow
	case "always_deny":
		return PolicyAlwaysDeny
	case "user_confirm":
		return PolicyUserConfirm
	default:
		return PolicyUserConfirm
	}
}

// ErrorResult creates a ToolResult with IsError=true and the UNSPECIFIED
// (zero) ErrorKind — the legacy class for a call whose arguments were
// acceptable but whose work failed (rendered as execution). Use
// [InvalidCallResult] instead when the failure is a call the model must
// correct rather than retry.
func ErrorResult(format string, args ...any) ToolResult {
	return ToolResult{Content: fmt.Sprintf(format, args...), IsError: true}
}

// InvalidCallResult creates a ToolResult with IsError=true and
// ErrorKind=ToolErrorInvalidCall: the call violated the tool's argument
// contract (a contract/validation check the tool enforces on its input,
// possibly after a cheap look at the argument's referent — a path of the
// wrong kind, a non-matching old_string), so the model must fix the
// arguments rather than retry the same call. Builtins use it for their own
// argument checks; the registry, ParseInputError and ToolNotFoundResult
// produce the same class for schema, parse and lookup failures. An
// environmental failure (I/O error, permission denied, timeout) is never
// invalid_call — use ErrorResult for those.
func InvalidCallResult(format string, args ...any) ToolResult {
	return ToolResult{Content: fmt.Sprintf(format, args...), IsError: true, ErrorKind: ToolErrorInvalidCall}
}

// ParseInputError returns a standard parse-error ToolResult, classified as
// an invalid call: the input JSON did not decode into the tool's parameters.
func ParseInputError(err error) (ToolResult, error) {
	return InvalidCallResult("failed to parse input: %v", err), nil
}

// BaseTool provides default implementations of Name, Description, InputSchema,
// DefaultPolicy, IsUntrusted, and Group so concrete tools only need to
// implement Execute.
type BaseTool struct {
	ToolName        string
	ToolDescription string
	Schema          json.RawMessage
	Policy          ToolPolicy
	Untrusted       bool      // marks tool output as external/untrusted data for prompt injection defense
	ToolGroup       ToolGroup // capability group; every tool must declare one (see [ToolGroup])
}

// Name returns the tool name.
func (b *BaseTool) Name() string { return b.ToolName }

// Description returns the tool description.
func (b *BaseTool) Description() string { return b.ToolDescription }

// InputSchema returns the tool's JSON input schema.
func (b *BaseTool) InputSchema() json.RawMessage { return b.Schema }

// DefaultPolicy returns the tool's default security policy.
func (b *BaseTool) DefaultPolicy() ToolPolicy { return b.Policy }

// IsUntrusted returns whether this tool produces external/untrusted data.
func (b *BaseTool) IsUntrusted() bool { return b.Untrusted }

// Group returns the tool's declared capability group. Constructors embedding
// BaseTool must set the ToolGroup field; an empty value means the group was
// not declared and matches no group-based allow-list (fail-closed for group
// filtering).
func (b *BaseTool) Group() ToolGroup { return b.ToolGroup }

// workspacePathKey is the context key for the session workspace path.
type workspacePathKey struct{}

// WithWorkspacePath returns a new context with the session workspace path
// attached. It also probes the filesystem at the workspace root (via
// [pathutil.DetectCaseInsensitive]) to auto-attach the session-wide
// case-folding flag, so path-containment checks correctly treat case-insensitive
// filesystems (macOS APFS, Windows NTFS) and case-sensitive ones (Linux ext4)
// according to their actual behaviour rather than a hardcoded assumption.
//
// The probe climbs to the nearest existing ancestor when the workspace does
// not exist yet, and fails safe to case-sensitive when detection is impossible.
// Its result is memoized per directory for the process lifetime, so repeated
// calls never re-create the temporary probe file — but hosts that attach a
// workspace on every request should still prefer resolving the flag once and
// using [WithWorkspacePathNoProbe] plus [WithCaseInsensitivePaths].
// Hosts may override the auto-detected value with [WithCaseInsensitivePaths]
// after this call (last-writer-wins).
func WithWorkspacePath(ctx context.Context, path string) context.Context {
	ctx = context.WithValue(ctx, workspacePathKey{}, path)
	if path != "" {
		ctx = WithCaseInsensitivePaths(ctx, pathutil.DetectCaseInsensitive(path))
	}
	return ctx
}

// WithWorkspacePathNoProbe attaches the session workspace path WITHOUT probing
// the filesystem for case-sensitivity. Use this when the caller has already
// determined (or wishes to override) case-sensitivity via
// [WithCaseInsensitivePaths], to avoid the one-time probe cost. Equivalent to
// attaching the raw value as in earlier versions.
func WithWorkspacePathNoProbe(ctx context.Context, path string) context.Context {
	return context.WithValue(ctx, workspacePathKey{}, path)
}

// WorkspacePathFrom extracts the session workspace path from the context.
// Returns an empty string if not found.
func WorkspacePathFrom(ctx context.Context) string {
	if v, ok := ctx.Value(workspacePathKey{}).(string); ok {
		return v
	}
	return ""
}

// tempDirKey is the context key for the temporary directory path.
type tempDirKey struct{}

// WithTempDir returns a new context with the temporary directory path attached.
func WithTempDir(ctx context.Context, path string) context.Context {
	return context.WithValue(ctx, tempDirKey{}, path)
}

// TempDirFrom extracts the temporary directory path from the context.
// Returns an empty string if not found.
func TempDirFrom(ctx context.Context) string {
	if v, ok := ctx.Value(tempDirKey{}).(string); ok {
		return v
	}
	return ""
}

// allowedRootsKey is the context key for additional containment roots
// (auxiliary working directories) that are treated as peers of the workspace
// and temp directory by every path-containment check. Roots must be absolute.
type allowedRootsKey struct{}

// WithAllowedRoots attaches additional containment roots (auxiliary working
// directories) to the context. Operations inside any of these roots are
// treated the same as the workspace and temp directory (auto-allow in the
// judge fast-path, no confirmation for path-local AlwaysAllow tools). Roots
// must be absolute paths.
func WithAllowedRoots(ctx context.Context, roots []string) context.Context {
	return context.WithValue(ctx, allowedRootsKey{}, roots)
}

// AllowedRootsFrom extracts the additional containment roots. Returns nil if none set.
func AllowedRootsFrom(ctx context.Context) []string {
	if v, ok := ctx.Value(allowedRootsKey{}).([]string); ok {
		return v
	}
	return nil
}

// IgnoreChecker reports whether an absolute path is ignored by the ignore
// rules (.gitignore / .aiignore) of the root that contains it. It is satisfied
// structurally by github.com/v0lka/sp4rk/ignore.Resolver and ignore.Multi, so
// it is plumbed through tool context without the tools package taking a direct
// dependency on the ignore package. Read-style tools (glob, ripgrep) consult
// it to honour ignore rules for both the workspace and any work-directory root.
type IgnoreChecker interface {
	Ignored(absPath string, isDir bool) bool
}

// ignoreCheckerKey is the context key for the session ignore checker.
type ignoreCheckerKey struct{}

// WithIgnoreChecker returns a new context with the ignore checker attached.
// Passing a nil checker is equivalent to not attaching one: downstream tools
// treat a missing checker as "no ignore filtering" and preserve their default
// behaviour.
func WithIgnoreChecker(ctx context.Context, checker IgnoreChecker) context.Context {
	return context.WithValue(ctx, ignoreCheckerKey{}, checker)
}

// IgnoreCheckerFrom extracts the ignore checker from the context. Returns nil
// when none is attached; callers MUST then skip ignore filtering and keep
// their pre-ignore behaviour (graceful, no regression).
func IgnoreCheckerFrom(ctx context.Context) IgnoreChecker {
	if v, ok := ctx.Value(ignoreCheckerKey{}).(IgnoreChecker); ok {
		return v
	}
	return nil
}

// SessionRoots returns the deduplicated, non-empty union of the workspace
// path, the temp directory, and any additional allowed roots. This is the
// canonical list consulted by ALL path-containment checks.
func SessionRoots(ctx context.Context) []string {
	seen := make(map[string]struct{})
	var roots []string
	add := func(r string) {
		if r == "" {
			return
		}
		if _, ok := seen[r]; ok {
			return
		}
		seen[r] = struct{}{}
		roots = append(roots, r)
	}
	add(WorkspacePathFrom(ctx))
	add(TempDirFrom(ctx))
	for _, r := range AllowedRootsFrom(ctx) {
		add(r)
	}
	return roots
}

// caseInsensitivePathsKey is the context key for the session-wide flag that
// selects whether path-containment checks fold letter case. When true, a path
// that differs from a session root only by casing (e.g. "/ws/Project" vs
// "/ws/project") is treated as local — matching case-insensitive filesystems
// (macOS APFS, Windows NTFS). When false (the default, fail-safe), containment
// is case-sensitive so distinct-cased siblings on a case-sensitive filesystem
// (Linux ext4/tmpfs) are never conflated.
type caseInsensitivePathsKey struct{}

// WithCaseInsensitivePaths attaches the session-wide case-folding flag to the
// context. All path-containment checks that consult [IsWithinRoot] read it.
//
// Hosts do not normally need to call this directly: [WithWorkspacePath] probes
// the filesystem at the workspace root via [pathutil.DetectCaseInsensitive] and
// sets the flag automatically. Call this only to override the auto-detected
// value (e.g. to force case-sensitive semantics on a case-insensitive volume,
// or to avoid the one-time probe cost). Last-writer-wins: a later call
// overrides an earlier auto-detection.
func WithCaseInsensitivePaths(ctx context.Context, caseInsensitive bool) context.Context {
	return context.WithValue(ctx, caseInsensitivePathsKey{}, caseInsensitive)
}

// CaseInsensitivePathsFrom reports whether path-containment checks should fold
// letter case for the session. Returns false (case-sensitive, fail-safe) when
// no flag is attached.
func CaseInsensitivePathsFrom(ctx context.Context) bool {
	if v, ok := ctx.Value(caseInsensitivePathsKey{}).(bool); ok {
		return v
	}
	return false
}

// IsWithinRoot is the canonical path-containment check for the tools layer. It
// reports whether path lies within root, resolving symlinks through the longest
// existing prefix of both paths, and folding letter case when the session flag
// ([CaseInsensitivePathsFrom]) is set.
//
// Case folding is gated on the detected filesystem case-sensitivity rather
// than applied unconditionally: on a case-sensitive filesystem (Linux ext4/
// tmpfs), distinct-cased siblings such as "/ws/Project" and "/ws/project" are
// genuinely different directories and must NOT be treated as local. This
// prevents an authorization-bypass where a path-locality auto-approve would
// accept a non-local sibling whose name only differs by case.
//
// Fails closed: returns false on any error (empty root, paths on different
// volumes, or Rel failure). Callers that need to distinguish "not contained"
// from "errored" should call pathutil.IsWithinPath/IsWithinPathFold directly.
func IsWithinRoot(ctx context.Context, root, path string) bool {
	if root == "" {
		return false
	}
	within, err := isWithinPath(ctx, root, path)
	if err != nil {
		return false
	}
	return within
}

// isWithinPath selects the case-sensitive or case-insensitive pathutil
// primitive based on the session flag, resolving the error/containment result.
func isWithinPath(ctx context.Context, root, path string) (bool, error) {
	if CaseInsensitivePathsFrom(ctx) {
		return pathutil.IsWithinPathFold(root, path)
	}
	return pathutil.IsWithinPath(root, path)
}

// taskContextKey is the context key for passing task context through Go's context.Context.
type taskContextKey struct{}

// WithTaskContext returns a new context with the task description attached.
func WithTaskContext(ctx context.Context, desc string) context.Context {
	return context.WithValue(ctx, taskContextKey{}, desc)
}

// TaskContextFrom extracts the task description from the context.
// Returns an empty string if not found.
func TaskContextFrom(ctx context.Context) string {
	if v, ok := ctx.Value(taskContextKey{}).(string); ok {
		return v
	}
	return ""
}
