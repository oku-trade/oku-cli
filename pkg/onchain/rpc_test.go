package onchain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/oku-trade/oku-cli/pkg/journal"
)

func TestHTTPRPCRejectsUnverifiedReceiptsAndTransactions(t *testing.T) {
	var receipt string
	chain := "0xa4b1"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		switch req.Method {
		case "eth_chainId":
			fmt.Fprintf(w, `{"result":%q}`, chain)
		case "eth_getTransactionReceipt":
			fmt.Fprintf(w, `{"result":%s}`, receipt)
		case "eth_blockNumber":
			fmt.Fprint(w, `{"result":"0x30"}`)
		case "eth_getBlockByNumber":
			fmt.Fprintf(w, `{"result":{"hash":%q}}`, hash)
		case "eth_getTransactionByHash":
			fmt.Fprintf(w, `{"result":{"hash":%q,"from":%q,"to":%q,"value":"0x1","input":"0x"}}`, hash, agent, master)
		default:
			t.Errorf("unexpected RPC method %s", req.Method)
		}
	}))
	defer server.Close()
	rpc := HTTPRPC{Client: server.Client(), Getenv: func(key string) string {
		if key == "OKU_RPC_URL_42161" {
			return server.URL
		}
		return ""
	}}
	receipt = `{"status":"0x1"}`
	if _, err := rpc.Receipt(context.Background(), 42161, hash); err == nil {
		t.Fatal("status-only receipt accepted")
	}
	receipt = fmt.Sprintf(`{"status":"0x1","transactionHash":%q,"blockHash":%q,"blockNumber":"0x10"}`, strings.Replace(hash, "aa", "bb", 1), hash)
	if _, err := rpc.Receipt(context.Background(), 42161, hash); err == nil {
		t.Fatal("wrong transaction hash accepted")
	}
	receipt = fmt.Sprintf(`{"status":"0x1","transactionHash":%q,"blockHash":%q,"blockNumber":"0x10"}`, hash, hash)
	chain = "0x1"
	if _, err := rpc.Receipt(context.Background(), 42161, hash); err == nil {
		t.Fatal("wrong RPC chain accepted")
	}
	chain = "0xa4b1"
	ok, err := rpc.Receipt(context.Background(), 42161, hash)
	if err != nil || ok == nil || !*ok {
		t.Fatalf("verified receipt: %v %v", ok, err)
	}
	if err := rpc.VerifyTransaction(context.Background(), 42161, hash, agent, journal.OnchainTemplate{ChainID: 42161, To: master, Value: "0x1"}); err != nil {
		t.Fatalf("valid recovered tx: %v", err)
	}
	if err := rpc.VerifyTransaction(context.Background(), 42161, hash, agent, journal.OnchainTemplate{ChainID: 42161, To: master, Value: "0x2"}); err == nil {
		t.Fatal("mismatched recovered value accepted")
	}
}

// An approve-then-swap intent cannot simulate the swap until the approval is
// mined (live failure: "ERC20: transfer amount exceeds allowance"). The reserve
// must cover the swap with a conservative limit, but a reverting first step
// is still a real error.
func TestEstimateReservesDependentStepsThatCannotSimulateYet(t *testing.T) {
	firstFails := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string           `json:"method"`
			Params []map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "eth_chainId":
			fmt.Fprint(w, `{"result":"0xa4b1"}`)
		case "eth_gasPrice":
			fmt.Fprint(w, `{"result":"0x1"}`)
		case "eth_feeHistory":
			fmt.Fprint(w, `{"error":{"message":"unsupported"}}`)
		case "eth_estimateGas":
			if req.Params[0]["to"] == "0xrouter" || firstFails {
				fmt.Fprint(w, `{"error":{"message":"execution reverted: ERC20: transfer amount exceeds allowance"}}`)
				return
			}
			fmt.Fprint(w, `{"result":"0x64"}`)
		default:
			t.Errorf("unexpected RPC method %s", req.Method)
		}
	}))
	defer server.Close()
	rpc := HTTPRPC{Client: server.Client(), Getenv: func(string) string { return server.URL }}
	steps := []journal.OnchainTemplate{{ChainID: 42161, To: "0xtoken", Value: "0x0", Data: "0x095ea7b3"}, {ChainID: 42161, To: "0xrouter", Value: "0x0", Data: "0x48430c16"}}
	reserve, err := rpc.Estimate(context.Background(), 42161, agent, steps)
	if err != nil {
		t.Fatalf("dependent swap step must not fail the reserve: %v", err)
	}
	// 130% of 100 for the approval plus 130% of the fallback limit, at 1 wei/gas.
	if want := int64(130 + dependentStepGas*13/10); reserve.Int64() != want {
		t.Fatalf("reserve = %s, want %d", reserve, want)
	}
	firstFails = true
	if _, err := rpc.Estimate(context.Background(), 42161, agent, steps); err == nil {
		t.Fatal("a reverting first step must fail preflight")
	}
}

// Submit's receipt wait must outlast the confirmation depth: Polygon's 64
// blocks at ~2.5s exceed the old fixed 2 minutes, which returned
// OUTCOME_UNKNOWN for successful transactions.
func TestReceiptWaitCoversConfirmationDepth(t *testing.T) {
	none := func(string) string { return "" }
	for _, chain := range []uint64{1, 137, 56, 42161} {
		need := time.Duration(float64(confirmationDepth(chain))*blockSeconds(chain)) * time.Second
		if got := ReceiptWait(chain, none); got <= need || got < 2*time.Minute {
			t.Fatalf("chain %d: wait %s does not cover %s", chain, got, need)
		}
	}
	deep := func(k string) string {
		if k == "OKU_RPC_CONFIRMATIONS_42161" {
			return "300"
		}
		return ""
	}
	if ReceiptWait(42161, deep) <= ReceiptWait(42161, none) {
		t.Fatal("a confirmation override must lengthen the wait")
	}
}

func TestHTTPRPCRedactsURLSecretsInErrors(t *testing.T) {
	secrets := []string{"rpcuser", "rpcpass", "secret-path-key", "secret-query-key"}
	assertRedacted := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		msg := err.Error()
		for _, secret := range secrets {
			if strings.Contains(msg, secret) {
				t.Fatalf("error leaked secret %q: %s", secret, msg)
			}
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			for _, secret := range secrets {
				if strings.Contains(ue.URL, secret) {
					t.Fatalf("url.Error.URL leaked secret %q: %s", secret, ue.URL)
				}
			}
		}
	}

	t.Run("dial failure", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		rawURL := "http://rpcuser:rpcpass@" + addr + "/v2/secret-path-key?api_key=secret-query-key"
		rpc := HTTPRPC{Getenv: func(string) string { return rawURL }}
		_, err = rpc.Balance(context.Background(), 42161, agent)
		assertRedacted(t, err)
		if !strings.Contains(err.Error(), "http://"+addr+"/<redacted>") {
			t.Fatalf("expected redacted host in error, got: %v", err)
		}
	})

	t.Run("malformed URL", func(t *testing.T) {
		rawURL := "https://rpcuser:rpcpass@rpc.example.com/v2/secret-path-key\x7f?api_key=secret-query-key"
		rpc := HTTPRPC{Getenv: func(string) string { return rawURL }}
		_, err := rpc.Balance(context.Background(), 42161, agent)
		assertRedacted(t, err)
	})

	t.Run("canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rawURL := "https://rpcuser:rpcpass@rpc.example.com/v2/secret-path-key?api_key=secret-query-key"
		rpc := HTTPRPC{Getenv: func(string) string { return rawURL }}
		_, err := rpc.Balance(ctx, 42161, agent)
		assertRedacted(t, err)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got: %v", err)
		}
	})

	t.Run("wire error full URL and bare URI echo", func(t *testing.T) {
		var wireMsg string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Method == "eth_chainId" {
				fmt.Fprint(w, `{"result":"0xa4b1"}`)
				return
			}
			fmt.Fprintf(w, `{"error":{"message":%q}}`, wireMsg)
		}))
		defer server.Close()

		host := strings.TrimPrefix(server.URL, "http://")
		rawURL := "http://rpcuser:rpcpass@" + host + "/v2/secret-path-key?api_key=secret-query-key"
		rpc := HTTPRPC{Client: server.Client(), Getenv: func(string) string { return rawURL }}

		for name, msg := range map[string]string{
			"full URL":        "forbidden for " + rawURL,
			"bare path+query": "POST /v2/secret-path-key?api_key=secret-query-key: unauthorized",
			"bare path":       "POST /v2/secret-path-key: unauthorized",
		} {
			t.Run(name, func(t *testing.T) {
				wireMsg = msg
				_, err := rpc.Balance(context.Background(), 42161, agent)
				assertRedacted(t, err)
				if !strings.Contains(err.Error(), "/<redacted>") {
					t.Fatalf("expected redacted marker in error, got: %v", err)
				}
			})
		}
	})

	t.Run("wrapped url.Error hides raw URL via errors.As", func(t *testing.T) {
		rawURL := "https://rpcuser:rpcpass@rpc.example.com/v2/secret-path-key?api_key=secret-query-key"
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("upstream proxy failed: %w", &url.Error{Op: "Post", URL: rawURL, Err: context.DeadlineExceeded})
		})}
		rpc := HTTPRPC{Client: client, Getenv: func(string) string { return rawURL }}
		_, got := rpc.Balance(context.Background(), 42161, agent)
		assertRedacted(t, got)
		if !errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got: %v", got)
		}
		var outer *url.Error
		if !errors.As(got, &outer) {
			t.Fatalf("expected outer *url.Error, got: %v", got)
		}
		var inner *url.Error
		if !errors.As(outer.Err, &inner) {
			t.Fatalf("expected inner *url.Error, got: %v", outer.Err)
		}
		if inner.URL != "https://rpc.example.com/<redacted>" {
			t.Fatalf("inner.URL = %q, want redacted", inner.URL)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
