package cli

import (
	"context"
	"io"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/oku-trade/oku-cli/pkg/mcp"
)

// TestMCPAllowlistParity guards against drift between registered CLI commands,
// Service in-process allowlists, and MCP tool exposure.
func TestMCPAllowlistParity(t *testing.T) {
	// docs commands are served as MCP resources rather than tools (see pkg/mcp/mcp.go).
	mcpExcludedReads := map[string]bool{
		"docs list":     true,
		"docs show":     true,
		"docs search":   true,
		"docs commands": true,
	}
	// Standalone MCP tools that are not backed by a CLI command path.
	standaloneTools := map[string]bool{
		"drafts_repair": true,
	}

	app := NewApp("test")
	cmds := app.commands()

	byToolName := make(map[string]string, len(cmds))
	for path := range cmds {
		name := mcp.ToolName(path)
		if prev, dup := byToolName[name]; dup {
			t.Fatalf("duplicate MCP tool name %q for %q and %q", name, prev, path)
		}
		byToolName[name] = path
	}

	listTools := func(allow bool) map[string]*sdk.Tool {
		svc := NewService("test", io.Discard, func(string) string { return "" })
		svc.AllowMutations(allow)
		cs := mcpSession(t, MCPBackend{S: svc}, allow)
		res, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatalf("ListTools(allowMutations=%v): %v", allow, err)
		}
		out := make(map[string]*sdk.Tool, len(res.Tools))
		for _, tl := range res.Tools {
			out[tl.Name] = tl
		}
		return out
	}

	readOnlyTools := listTools(false)
	allTools := listTools(true)

	svcRead := NewService("test", io.Discard, func(string) string { return "" })
	svcMut := NewService("test", io.Discard, func(string) string { return "" })
	svcMut.AllowMutations(true)

	// 1. Every tool exposed by MCP tools/list must exist in CLI commands and
	// match Service's read/mutation classification.
	for name, tl := range readOnlyTools {
		if standaloneTools[name] {
			continue
		}
		path, ok := byToolName[name]
		if !ok {
			t.Errorf("read-only MCP tool %q has no registered CLI command", name)
			continue
		}
		h := cmds[path]
		if tl.Annotations == nil || !tl.Annotations.ReadOnlyHint {
			t.Errorf("read-only MCP tool %q (%q) missing ReadOnlyHint", name, path)
		}
		if !svcRead.allowed(path, h) {
			t.Errorf("read-only MCP tool %q (%q) is refused by Service without mutations", name, path)
		}
		if allTools[name] == nil {
			t.Errorf("read-only MCP tool %q missing when mutations are enabled", name)
		}
	}

	for name, tl := range allTools {
		if standaloneTools[name] {
			continue
		}
		path, ok := byToolName[name]
		if !ok {
			t.Errorf("MCP tool %q has no registered CLI command", name)
			continue
		}
		h := cmds[path]
		if readOnlyTools[name] != nil {
			continue
		}
		if tl.Annotations == nil || tl.Annotations.ReadOnlyHint {
			t.Errorf("mutation MCP tool %q (%q) must have ReadOnlyHint=false", name, path)
		}
		if svcRead.allowed(path, h) {
			t.Errorf("mutation MCP tool %q (%q) is unexpectedly allowed by Service without mutations", name, path)
		}
		if !svcMut.allowed(path, h) {
			t.Errorf("mutation MCP tool %q (%q) is refused by Service even with mutations enabled", name, path)
		}
		// Verify Service.Call reports a mutation gate error (not "not available in-process") when gated.
		if _, err := svcRead.Call(context.Background(), path, Globals{}, nil, nil); err == nil || !strings.Contains(err.Error(), "mutation") {
			t.Errorf("Service.Call(%q) with mutations off = %v, want mutation gate error", path, err)
		}
	}

	// 2. Every entry in ServiceReads and ServiceMutations must exist in CLI
	// commands, be disjoint, and match MCP exposure (except intentionally excluded docs).
	for path, enabled := range ServiceReads {
		if !enabled {
			continue
		}
		if ServiceMutations[path] {
			t.Errorf("%q is in both ServiceReads and ServiceMutations", path)
		}
		h, ok := cmds[path]
		if !ok {
			t.Errorf("ServiceReads contains nonexistent command %q", path)
			continue
		}
		if h.access != mcp.AccessUnspecified {
			t.Errorf("ServiceReads entry %q duplicates explicit handler access %v", path, h.access)
		}
		name := mcp.ToolName(path)
		if mcpExcludedReads[path] {
			if readOnlyTools[name] != nil || allTools[name] != nil {
				t.Errorf("intentionally excluded docs command %q was exposed as MCP tool %q", path, name)
			}
			continue
		}
		if readOnlyTools[name] == nil {
			t.Errorf("ServiceReads command %q is missing from read-only MCP tools/list", path)
		}
	}

	for path, enabled := range ServiceMutations {
		if !enabled {
			continue
		}
		h, ok := cmds[path]
		if !ok {
			t.Errorf("ServiceMutations contains nonexistent command %q", path)
			continue
		}
		if h.access != mcp.AccessUnspecified {
			t.Errorf("ServiceMutations entry %q duplicates explicit handler access %v", path, h.access)
		}
		name := mcp.ToolName(path)
		if readOnlyTools[name] != nil {
			t.Errorf("ServiceMutations command %q is exposed in read-only MCP tools/list", path)
		}
		if allTools[name] == nil {
			t.Errorf("ServiceMutations command %q is missing from MCP tools/list with mutations enabled", path)
		}
	}

	// 3. Explicit handler access and intentionally excluded docs entries must
	// match real MCP exposure and registered CLI commands.
	for path := range mcpExcludedReads {
		if !ServiceReads[path] || cmds[path] == nil {
			t.Errorf("mcpExcludedReads entry %q is not an active ServiceReads command", path)
		}
	}
	for path, h := range cmds {
		name := mcp.ToolName(path)
		switch h.access {
		case mcp.AccessRead:
			if readOnlyTools[name] == nil {
				t.Errorf("AccessRead command %q missing from read-only MCP tools/list", path)
			}
		case mcp.AccessMutation:
			if readOnlyTools[name] != nil {
				t.Errorf("AccessMutation command %q exposed in read-only MCP tools/list", path)
			}
			if allTools[name] == nil {
				t.Errorf("AccessMutation command %q missing from MCP tools/list with mutations enabled", path)
			}
		}
	}
}

func TestMCPSwapPnLInProcess(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	svc := testService(h)
	cs := mcpSession(t, MCPBackend{S: svc}, false)

	ok, env := callTool(t, cs, "swap_pnl", map[string]any{})
	if !ok {
		t.Fatalf("swap_pnl via MCP failed: %v", env)
	}
	data, _ := env["data"].(map[string]any)
	if data == nil || data["realized_includes_gas"] != true {
		t.Fatalf("unexpected swap_pnl payload: %v", env)
	}
	if _, err := svc.Call(context.Background(), "swap pnl", Globals{}, map[string]any{"token": "not-an-address"}, nil); err == nil || !strings.Contains(err.Error(), "--token") {
		t.Fatalf("swap pnl bad --token = %v, want --token validation error", err)
	}
}
