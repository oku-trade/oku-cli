package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	v2 "github.com/oku-trade/oku-cli/pkg/gen/gfxcafe/oku/account/v2"
	"github.com/oku-trade/oku-cli/pkg/journal"
	"github.com/oku-trade/oku-cli/pkg/onchain"
	"google.golang.org/protobuf/types/known/structpb"
)

// This exercises the actual CLI, Privy RPC, allowance RPC, journal and backend
// relay. A transaction intent would fail because it requires OkuRouter calldata.
func TestSwapBridgeIntentSubmitAndHistory(t *testing.T) {
	for _, tc := range []struct {
		kind                  string
		sufficient, ambiguous bool
	}{{"swap", false, false}, {"bridge", false, false}, {"swap", true, false}, {"bridge", true, false}, {"swap", true, true}} {
		kind := tc.kind
		name := kind
		if tc.sufficient {
			name += "-sufficient-allowance"
		}
		if tc.ambiguous {
			name += "-ambiguous-relay"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.enroll()
			token := "0x3333333333333333333333333333333333333333"
			out := "0x2222222222222222222222222222222222222222"
			relayer := "0x4444444444444444444444444444444444444444"
			typed := map[string]any{"domain": map[string]any{"name": "CoW Protocol", "chainId": 42161}, "types": map[string]any{"Order": []any{map[string]any{"name": "sellToken", "type": "address"}}}, "primaryType": "Order", "message": map[string]any{"sellToken": token}}
			var relayCalls int
			h.fake.routeReply = func(method string, body map[string]any) (any, bool) {
				switch method {
				case "UpdateQuoteSelect":
					return map[string]any{"quoteId": "quote", "router": "route", "bridge": "route"}, true
				case "ConfirmQuoteSelect":
					return map[string]any{}, true
				case "GetQuotes":
					q := map[string]any{"intentBased": true, "signingRequest": map[string]any{"typedData": []any{map[string]any{"payload": typed}}}, "inToken": map[string]any{"address": token}, "outToken": map[string]any{"address": out}, "approvalsV2": []any{map[string]any{"type": "APPROVAL_TYPE_ERC20", "to": token, "functionName": "approve", "args": []string{"spender", "amount"}, "values": map[string]any{"spender": relayer, "amount": "1000000"}}}}
					if kind == "swap" {
						q["chainId"] = 42161
						q["isExactIn"] = true
						q["inAmountRaw"] = "1000000"
						q["minAmountOutRaw"] = "100"
						return map[string]any{"quotes": map[string]any{"route": map[string]any{"router": "route", "quoteId": "quote", "quote": q}}}, true
					}
					q["inChainId"] = 42161
					q["outChainId"] = 8453
					q["approvals"] = q["approvalsV2"]
					return map[string]any{"quotes": map[string]any{"route": map[string]any{"bridge": "route", "quoteId": "quote", "quote": q}}}, true
				case "GetExecutionInfo":
					relayCalls++
					request, _ := body["request"].(map[string]any)
					signing, _ := request["signingRequest"].(map[string]any)
					entries, _ := signing["typedData"].([]any)
					if len(entries) != 1 || entries[0].(map[string]any)["signature"] == "" {
						t.Errorf("relay missing signature: %v", body)
					}
					if tc.ambiguous {
						return map[string]any{}, true
					}
					return map[string]any{"info": map[string]any{"orderId": "solver-order"}}, true
				case "Ping":
					return map[string]any{"orderId": "order"}, true
				case "History":
					return map[string]any{"history": []any{map[string]any{"orderId": "solver-order", "status": "ORDER_STATUS_COMPLETED", "txHash": "0xabc", "dstTxHash": "0xdef", "metadata": map[string]string{"explorerUrl": "https://example.test/order", "okuOrderId": "order"}}}}, true
				}
				return nil, false
			}
			hash := "0x" + strings.Repeat("a", 64)
			rpc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string `json:"method"`
					Params []any  `json:"params"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				switch req.Method {
				case "eth_chainId":
					fmt.Fprint(w, `{"result":"0xa4b1"}`)
				case "eth_call":
					if tc.sufficient {
						fmt.Fprint(w, `{"result":"0xf4240"}`)
					} else {
						fmt.Fprint(w, `{"result":"0x0"}`)
					}
				case "eth_getBalance":
					fmt.Fprint(w, `{"result":"0xde0b6b3a7640000"}`)
				case "eth_gasPrice", "eth_maxPriorityFeePerGas":
					fmt.Fprint(w, `{"result":"0x1"}`)
				case "eth_feeHistory":
					fmt.Fprint(w, `{"result":{"baseFeePerGas":["0x1","0x1"]}}`)
				case "eth_estimateGas":
					fmt.Fprint(w, `{"result":"0x5208"}`)
				case "eth_blockNumber":
					fmt.Fprint(w, `{"result":"0x60"}`)
				case "eth_getBlockByNumber":
					fmt.Fprintf(w, `{"result":{"hash":%q}}`, hash)
				case "eth_getTransactionReceipt":
					fmt.Fprintf(w, `{"result":{"status":"0x1","transactionHash":%q,"blockHash":%q,"blockNumber":"0x45"}}`, hash, hash)
				default:
					t.Errorf("unexpected RPC %s", req.Method)
				}
			}))
			defer rpc.Close()
			h.rpcURL = rpc.URL
			p := &resolved{Name: "main", Network: "mainnet", Account: acct, APIURL: h.srv.URL}
			j, err := openJournal(p)
			if err != nil {
				t.Fatal(err)
			}
			dst := uint64(42161)
			if kind == "bridge" {
				dst = 8453
			}
			rec, err := j.CreateOnchain(journal.OnchainIntent{ID: kind + "-intent", Kind: kind, Intent: true, ChainID: 42161, OutChain: dst, Sender: h.fake.agentAddress, Recipient: h.fake.agentAddress, Token: token, OutToken: out, Amount: "1000000", OrderID: "order", QuoteID: "quote", Route: "route", MinOut: "100", ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)})
			if err != nil {
				t.Fatal(err)
			}
			j.Close()
			result := h.run(kind, "submit", "--intent", rec.ID, "--digest", rec.Digest, "--json")
			if !tc.ambiguous && (result.code != 0 || result.data()["state"] != "submitted") {
				t.Fatalf("submit: %s %s", result.stdout, result.stderr)
			}
			if tc.ambiguous {
				if result.code == 0 {
					t.Fatalf("empty relay reply accepted: %s", result.stdout)
				}
				j, err := openJournal(p)
				if err != nil {
					t.Fatal(err)
				}
				pending, err := j.GetOnchain(rec.ID)
				j.Close()
				if err != nil || pending.State != "unknown" {
					t.Fatalf("ambiguous relay not durable: %v %v", pending, err)
				}
			}
			wantTransactions := 1
			if tc.sufficient {
				wantTransactions = 0
			}
			if !tc.ambiguous && result.data()["backend_order_id"] != "solver-order" || relayCalls != 1 || len(h.privy.typedRequests) != 1 || len(h.privy.transactions) != wantTransactions || len(h.privy.batches) != 0 {
				t.Fatalf("unexpected intent execution: %v relay=%d typed=%d tx=%d batches=%d", result.data(), relayCalls, len(h.privy.typedRequests), len(h.privy.transactions), len(h.privy.batches))
			}
			retry := h.run(kind, "submit", "--intent", rec.ID, "--digest", rec.Digest, "--json")
			if retry.code == 0 || relayCalls != 1 {
				t.Fatalf("intent replay permitted: %s", retry.stdout)
			}
			status := h.run(kind, "status", "--intent", rec.ID, "--json")
			if status.code != 0 || status.data()["status"] != "filled" || status.data()["intent_order_id"] != "solver-order" || status.data()["explorer_url"] != "https://example.test/order" {
				t.Fatalf("intent history fill: %s %s", status.stdout, status.stderr)
			}
		})
	}
}

func TestIntentApprovalsTokenVerification(t *testing.T) {
	owner := "0x1111111111111111111111111111111111111111"
	inputToken := "0xAf88d065e77c8cC2239327C5EDb3A432268e5831"
	otherToken := "0x2222222222222222222222222222222222222222"
	permit2 := "0x000000000022D473030F116dDEE9F6B43aC78BA3"
	spender := "0x4444444444444444444444444444444444444444"

	rpcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "eth_chainId":
			fmt.Fprint(w, `{"result":"0xa4b1"}`)
		case "eth_call":
			fmt.Fprint(w, `{"result":"0x0"}`)
		default:
			t.Errorf("unexpected RPC %s", req.Method)
		}
	}))
	defer rpcSrv.Close()
	rpc := onchain.HTTPRPC{Client: rpcSrv.Client(), Getenv: func(k string) string {
		if k == "OKU_RPC_URL_42161" {
			return rpcSrv.URL
		}
		return ""
	}}

	erc20Approval := func(to string) *v2.ApprovalPayloadV2 {
		v, err := structpb.NewStruct(map[string]any{"spender": spender, "amount": "1000000"})
		if err != nil {
			t.Fatal(err)
		}
		return &v2.ApprovalPayloadV2{
			Type:         v2.ApprovalType_APPROVAL_TYPE_ERC20,
			To:           to,
			FunctionName: "approve",
			Args:         []string{"spender", "amount"},
			Values:       v,
		}
	}
	permit2Approval := func(token string) *v2.ApprovalPayloadV2 {
		v, err := structpb.NewStruct(map[string]any{"token": token, "spender": spender, "amount": "1000000", "expiration": "1800000000"})
		if err != nil {
			t.Fatal(err)
		}
		return &v2.ApprovalPayloadV2{
			Type:         v2.ApprovalType_APPROVAL_TYPE_PERMIT2,
			To:           permit2,
			FunctionName: "approve",
			Args:         []string{"token", "spender", "amount", "expiration"},
			Values:       v,
		}
	}

	// Matching ERC20 (different casing) passes.
	if templates, err := intentApprovals(context.Background(), rpc, 42161, owner, inputToken, []*v2.ApprovalPayloadV2{erc20Approval(strings.ToLower(inputToken))}); err != nil || len(templates) != 1 {
		t.Fatalf("matching ERC20 approval rejected: %v %+v", err, templates)
	}
	// Mismatched ERC20 token is rejected.
	if _, err := intentApprovals(context.Background(), rpc, 42161, owner, inputToken, []*v2.ApprovalPayloadV2{erc20Approval(otherToken)}); err == nil || !strings.Contains(err.Error(), "ERC20 intent approval token differs") {
		t.Fatalf("mismatched ERC20 approval token: got %v, want ERC20 token mismatch error", err)
	}
	// Matching Permit2 (different casing) passes.
	if templates, err := intentApprovals(context.Background(), rpc, 42161, owner, inputToken, []*v2.ApprovalPayloadV2{permit2Approval(strings.ToLower(inputToken))}); err != nil || len(templates) != 1 {
		t.Fatalf("matching Permit2 approval rejected: %v %+v", err, templates)
	}
	// Mismatched Permit2 token is rejected.
	if _, err := intentApprovals(context.Background(), rpc, 42161, owner, inputToken, []*v2.ApprovalPayloadV2{permit2Approval(otherToken)}); err == nil || !strings.Contains(err.Error(), "Permit2 intent approval token differs") {
		t.Fatalf("mismatched Permit2 approval token: got %v, want Permit2 token mismatch error", err)
	}
	// Native input with no approvals passes; with any approval is rejected.
	if templates, err := intentApprovals(context.Background(), rpc, 42161, owner, "native", nil); err != nil || len(templates) != 0 {
		t.Fatalf("native input without approvals rejected: %v %+v", err, templates)
	}
	if _, err := intentApprovals(context.Background(), rpc, 42161, owner, "native", []*v2.ApprovalPayloadV2{erc20Approval(inputToken)}); err == nil || !strings.Contains(err.Error(), "native input must not have intent approvals") {
		t.Fatalf("native input with ERC20 approval: got %v, want native approval error", err)
	}
	if _, err := intentApprovals(context.Background(), rpc, 42161, owner, "native", []*v2.ApprovalPayloadV2{permit2Approval(inputToken)}); err == nil || !strings.Contains(err.Error(), "native input must not have intent approvals") {
		t.Fatalf("native input with Permit2 approval: got %v, want native approval error", err)
	}
}

func TestIntentApprovalsZeroResetHandling(t *testing.T) {
	owner := "0x1111111111111111111111111111111111111111"
	inputToken := "0xdAC17F958D2ee523a2206206994597C13D831ec7"
	spender := "0x4444444444444444444444444444444444444444"
	addrWord := strings.Repeat("0", 24) + strings.ToLower(spender[2:])
	zeroData := "0x095ea7b3" + addrWord + strings.Repeat("0", 64)
	hundredData := "0x095ea7b3" + addrWord + fmt.Sprintf("%064x", 100)

	makeERC20 := func(amount string) *v2.ApprovalPayloadV2 {
		v, err := structpb.NewStruct(map[string]any{"spender": spender, "amount": amount})
		if err != nil {
			t.Fatal(err)
		}
		return &v2.ApprovalPayloadV2{
			Type:         v2.ApprovalType_APPROVAL_TYPE_ERC20,
			To:           inputToken,
			FunctionName: "approve",
			Args:         []string{"spender", "amount"},
			Values:       v,
		}
	}

	cases := []struct {
		name      string
		allowance string
		approvals []*v2.ApprovalPayloadV2
		wantData  []string
	}{
		{
			name:      "backend_emits_reset_and_amount_with_partial_allowance",
			allowance: "0x5",
			approvals: []*v2.ApprovalPayloadV2{makeERC20("0"), makeERC20("100")},
			wantData:  []string{zeroData, hundredData},
		},
		{
			name:      "backend_emits_amount_only_with_partial_allowance",
			allowance: "0x5",
			approvals: []*v2.ApprovalPayloadV2{makeERC20("100")},
			wantData:  []string{zeroData, hundredData},
		},
		{
			name:      "zero_allowance_skips_unnecessary_reset",
			allowance: "0x0",
			approvals: []*v2.ApprovalPayloadV2{makeERC20("0"), makeERC20("100")},
			wantData:  []string{hundredData},
		},
		{
			name:      "covered_allowance_skips_approval",
			allowance: "0xc8", // 200 >= 100
			approvals: []*v2.ApprovalPayloadV2{makeERC20("100")},
			wantData:  nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rpcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string `json:"method"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				switch req.Method {
				case "eth_chainId":
					fmt.Fprint(w, `{"result":"0x1"}`)
				case "eth_call":
					fmt.Fprintf(w, `{"result":%q}`, tc.allowance)
				default:
					t.Errorf("unexpected RPC %s", req.Method)
				}
			}))
			defer rpcSrv.Close()
			rpc := onchain.HTTPRPC{Client: rpcSrv.Client(), Getenv: func(k string) string {
				if k == "OKU_RPC_URL_1" {
					return rpcSrv.URL
				}
				return ""
			}}
			got, err := intentApprovals(context.Background(), rpc, 1, owner, inputToken, tc.approvals)
			if err != nil {
				t.Fatalf("intentApprovals: %v", err)
			}
			if len(got) != len(tc.wantData) {
				t.Fatalf("len = %d, want %d: %+v", len(got), len(tc.wantData), got)
			}
			for i, want := range tc.wantData {
				if !strings.EqualFold(got[i].To, inputToken) || got[i].Data != want || got[i].Value != "0x0" {
					t.Fatalf("template[%d] = %+v, want To=%s Data=%s", i, got[i], inputToken, want)
				}
			}
		})
	}
}
