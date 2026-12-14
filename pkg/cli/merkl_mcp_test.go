package cli

import (
	"context"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/oku-trade/oku-cli/pkg/mcp"
)

func TestMerklMCPDispatchAndMutationGate(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	h.fake.routeReply = func(method string, _ map[string]any) (any, bool) {
		if method == "GetUserRewards" {
			return map[string]any{}, true
		}
		return nil, false
	}
	for _, allow := range []bool{false, true} {
		svc := testService(h)
		svc.AllowMutations(allow)
		cs := mcpSession(t, MCPBackend{S: svc}, allow)
		tools, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		listed := map[string]bool{}
		merklCount := 0
		for _, tool := range tools.Tools {
			listed[tool.Name] = true
			if strings.HasPrefix(tool.Name, mcp.ToolName("merkl")+"_") {
				merklCount++
			}
		}
		wantMerkl := 2
		if allow {
			wantMerkl = 4
		}
		if merklCount != wantMerkl {
			t.Errorf("mutations=%v: listed %d Merkl tools, want %d", allow, merklCount, wantMerkl)
		}
		for _, tc := range []struct {
			path string
			args map[string]any
			mut  bool
		}{
			{path: "merkl claim prepare"},
			{path: "merkl claim status", args: map[string]any{"intent": "missing"}},
			{path: "merkl claim submit", args: map[string]any{"intent": "missing", "digest": "missing"}, mut: true},
			{path: "merkl claim reconcile", args: map[string]any{"intent": "missing", "tx-hash": claimTxHash}, mut: true},
		} {
			name := mcp.ToolName(tc.path)
			if tc.mut && !allow {
				if listed[name] {
					t.Errorf("%s listed with mutations disabled", name)
				}
				if _, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: tc.args}); err == nil {
					t.Errorf("%s callable with mutations disabled", name)
				}
				if _, err := svc.Call(context.Background(), tc.path, Globals{}, tc.args, nil); err == nil || !strings.Contains(err.Error(), "mutation") {
					t.Errorf("service gate for %s: %v", name, err)
				}
				continue
			}
			if !listed[name] {
				t.Errorf("%s missing with mutations=%v", name, allow)
			}
			if tc.args == nil {
				tc.args = map[string]any{}
			}
			ok, env := callTool(t, cs, name, tc.args)
			failure, _ := env["error"].(map[string]any)
			if ok || failure["code"] != "NOT_FOUND" {
				t.Errorf("%s did not reach its handler: %v", name, env)
			}
		}
		if err := cs.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
