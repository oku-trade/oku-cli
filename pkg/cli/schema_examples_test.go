package cli

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/oku-trade/oku-cli/pkg/uniswaplp"
)

// Schema examples are copied by agents into --input, so placeholder values
// must fit each field (OKU-10146).
func TestInputSchemaExamplesFitFields(t *testing.T) {
	for path, h := range (&App{}).commandTable() {
		if h.flags == nil {
			continue
		}
		s, err := InputSchema(path)
		if err != nil {
			continue
		}
		ex := s["examples"].([]any)[0].(map[string]any)
		for k, v := range ex {
			switch k {
			case "token", "token0", "token1", "amount-token", "vault":
				address, ok := v.(string)
				if !ok || !common.IsHexAddress(address) {
					t.Errorf("%s: invalid %s address %v", path, k, v)
				}
			}
			if v == "BTC" && k != "market" {
				t.Errorf("%s: %s example is %q", path, k, v)
			}
			if k == "chain" && v != "1" {
				t.Errorf("%s: chain example %v", path, v)
			}
		}
	}
}

// Exercise the same conditional checks as --input, without live chain reads.
func TestPrepareSchemaExamples(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	h.rpcChain, h.rpcURL = "1", h.srv.URL
	for _, path := range []string{"earn prepare", "borrow prepare", "loop open", "loop adjust", "loop unwind", "lp open prepare"} {
		t.Run(path, func(t *testing.T) {
			s, err := InputSchema(path)
			if err != nil {
				t.Fatal(err)
			}
			ex := s["examples"].([]any)[0].(map[string]any)
			flags, err := newMapFlags((&App{}).commands()[path], ex)
			if err != nil {
				t.Fatal(err)
			}
			e := &env{cmd: flags}
			// Range and adjust target are validated after fetching pool/position state.
			switch path {
			case "lp open prepare":
				_, err := lpRange(e, uniswaplp.Pool{TickSpacing: 10, SqrtPriceX96: new(big.Int).Lsh(big.NewInt(1), 96)})
				if err != nil {
					t.Fatal(err)
				}
				return
			case "loop adjust":
				_, err := (&App{}).loopAdjust(t.Context(), e, nil, loopState{collateral: new(big.Int)}, 0)
				if err == nil || !strings.Contains(err.Error(), "no collateral in this position") {
					t.Fatalf("expected empty position after target validation, got %v", err)
				}
			}
			b, err := json.Marshal(ex)
			if err != nil {
				t.Fatal(err)
			}
			h.stdin = string(b)
			r := h.run(append(strings.Fields(path), "--input", "-", "--json")...)
			if r.errCode() != "UPSTREAM_ERROR" {
				t.Fatalf("expected mock RPC failure after argument validation: %s %s", r.stdout, r.stderr)
			}
		})
	}
}
