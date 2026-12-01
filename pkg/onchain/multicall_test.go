package onchain

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
)

func TestTokenBalancesMulticall(t *testing.T) {
	contract, err := abi.JSON(strings.NewReader(aggregateABI))
	if err != nil {
		t.Fatal(err)
	}
	results, err := contract.Methods["aggregate3"].Outputs.Pack([]multicallOutput{{Success: true, ReturnData: big.NewInt(123456).FillBytes(make([]byte, 32))}, {Success: true, ReturnData: append(big.NewInt(32).FillBytes(make([]byte, 32)), append(big.NewInt(3).FillBytes(make([]byte, 32)), append([]byte("TOK"), make([]byte, 29)...)...)...)}, {Success: true, ReturnData: big.NewInt(6).FillBytes(make([]byte, 32))}})
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		calls++
		result := "0x2105"
		if request.Method == "eth_call" {
			result = "0x" + hex.EncodeToString(results)
		}
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
	}))
	defer server.Close()
	rpc := HTTPRPC{Getenv: func(string) string { return server.URL }}
	balances, err := rpc.TokenBalances(context.Background(), 8453, "0x0000000000000000000000000000000000000001", []string{"0x0000000000000000000000000000000000000002"})
	if err != nil {
		t.Fatal(err)
	}
	if len(balances) != 1 || balances[0].Int64() != 123456 || calls != 2 {
		t.Fatalf("balances=%v calls=%d", balances, calls)
	}
	details, err := rpc.TokenDetails(context.Background(), 8453, "0x0000000000000000000000000000000000000001", []string{"0x0000000000000000000000000000000000000002"})
	if err != nil || len(details) != 1 || details[0].Symbol != "TOK" || details[0].Decimals != 6 {
		t.Fatalf("details=%+v error=%v", details, err)
	}
	results, err = contract.Methods["aggregate3"].Outputs.Pack([]multicallOutput{{Success: true, ReturnData: make([]byte, 32)}, {Success: false}, {Success: false}})
	if err != nil {
		t.Fatal(err)
	}
	details, err = rpc.TokenDetails(context.Background(), 8453, "0x0000000000000000000000000000000000000001", []string{"0x0000000000000000000000000000000000000002"})
	if err != nil || len(details) != 0 {
		t.Fatalf("zero balance retained: %+v error=%v", details, err)
	}
}

func TestTokenDetailsWithoutMulticall3(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		result := "0x32"
		if request.Method == "eth_call" {
			var p struct{ To, Data string }
			json.Unmarshal(request.Params[0], &p)
			switch {
			case strings.EqualFold(p.To, multicall3):
				result = "0x"
			case strings.HasPrefix(p.Data, "0x70a08231"):
				result = "0x" + hex.EncodeToString(big.NewInt(777).FillBytes(make([]byte, 32)))
			case p.Data == "0x313ce567":
				result = "0x" + hex.EncodeToString(big.NewInt(6).FillBytes(make([]byte, 32)))
			default:
				json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "error": map[string]any{"code": 3, "message": "execution reverted"}})
				return
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
	}))
	defer server.Close()
	rpc := HTTPRPC{Getenv: func(string) string { return server.URL }}
	details, err := rpc.TokenDetails(context.Background(), 50, "0x0000000000000000000000000000000000000001", []string{"0x0000000000000000000000000000000000000002"})
	if err != nil || len(details) != 1 || details[0].Balance.Int64() != 777 || details[0].Decimals != 6 || details[0].Symbol != "" {
		t.Fatalf("details=%+v error=%v", details, err)
	}
}
