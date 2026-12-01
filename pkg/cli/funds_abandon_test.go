package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/oku-trade/oku-cli/pkg/journal"
)

// A sequential swap whose approval confirmed but whose trade was never sent
// (live failure on Rootstock) stays "sending" forever. 'swap abandon' closes
// it only when the chain proves nothing else is in flight.
func TestSwapAbandonNeverBroadcastStep(t *testing.T) {
	for _, tc := range []struct {
		name            string
		age             time.Duration
		latest, pending string
		wantCode        string
		wantState       string
	}{
		{"closes when idle and no pending tx", time.Hour, "0xe", "0xe", "", "failed"},
		{"refuses with a pending tx", time.Hour, "0xe", "0xf", "INTENT_STATE", "sending"},
		{"refuses while recent", time.Minute, "0xe", "0xe", "INTENT_STATE", "sending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.enroll()
			approve := "0x" + fmt.Sprintf("%064x", 0xaa)
			rpc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string `json:"method"`
					Params []any  `json:"params"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				switch req.Method {
				case "eth_chainId":
					fmt.Fprint(w, `{"result":"0xa4b1"}`)
				case "eth_getTransactionReceipt":
					fmt.Fprintf(w, `{"result":{"status":"0x1","transactionHash":%q,"blockHash":"0x%064x","blockNumber":"0x10"}}`, approve, 1)
				case "eth_blockNumber":
					fmt.Fprint(w, `{"result":"0x100"}`)
				case "eth_getBlockByNumber":
					fmt.Fprintf(w, `{"result":{"hash":"0x%064x"}}`, 1)
				case "eth_getTransactionCount":
					if req.Params[1] == "pending" {
						fmt.Fprintf(w, `{"result":%q}`, tc.pending)
						return
					}
					fmt.Fprintf(w, `{"result":%q}`, tc.latest)
				default:
					fmt.Fprint(w, `{"result":null}`)
				}
			}))
			defer rpc.Close()
			h.rpcURL = rpc.URL
			p := &resolved{Name: "main", Network: "mainnet", Account: acct, APIURL: h.srv.URL}
			j, err := openJournal(p)
			if err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-tc.age).UTC().Format(time.RFC3339Nano)
			r, err := j.CreateOnchain(journal.OnchainIntent{ID: "stuck-swap", Kind: "swap", ChainID: 42161, Sender: h.fake.agentAddress, Recipient: h.fake.agentAddress, Token: "0x3333333333333333333333333333333333333333", Amount: "1", ExpiresAt: old, CreatedAt: old,
				Templates: []journal.OnchainTemplate{{ChainID: 42161, To: "0x3333333333333333333333333333333333333333", Data: "0x095ea7b3", Value: "0x0"}, {ChainID: 42161, To: okuRouter, Data: "0x01", Value: "0x0"}}})
			if err != nil {
				t.Fatal(err)
			}
			if err = j.BeginOnchain(r.ID, r.Digest, h.fake.agentAddress); err != nil {
				t.Fatal(err)
			}
			if err = j.AdvanceOnchain(r.ID, "sending", "sent", approve); err != nil {
				t.Fatal(err)
			}
			if err = j.AdvanceOnchain(r.ID, "sent", "sending", ""); err != nil {
				t.Fatal(err)
			}
			j.Close()
			h.now = func() time.Time { return time.Now().Add(tc.age) }
			out := h.run("swap", "abandon", "--intent", "stuck-swap", "--json")
			if out.errCode() != tc.wantCode {
				t.Fatalf("code %q want %q: %s", out.errCode(), tc.wantCode, out.stdout)
			}
			j, err = openJournal(p)
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			got, err := j.GetOnchain("stuck-swap")
			if err != nil || got.State != tc.wantState {
				t.Fatalf("state %v err %v", got, err)
			}
		})
	}
}
