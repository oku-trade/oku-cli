package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	v2 "github.com/oku-trade/oku-cli/pkg/gen/gfxcafe/oku/account/v2"
	"github.com/oku-trade/oku-cli/pkg/journal"
	"github.com/oku-trade/oku-cli/pkg/onchain"
	"github.com/oku-trade/oku-cli/pkg/onchain/onchaintest"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

type testWarrant struct {
	Nonce           *big.Int
	ValidBefore     *big.Int
	ValidAfter      *big.Int
	VerifyingSigner common.Address
	Signature       []byte
}

func TestRouteExecutionAuthorization(t *testing.T) {
	parsed, err := abi.JSON(strings.NewReader(routerABI))
	if err != nil {
		t.Fatal(err)
	}
	token := common.HexToAddress("0x1111111111111111111111111111111111111111")
	output := common.HexToAddress("0x2222222222222222222222222222222222222222")
	recipient := common.HexToAddress("0x4444444444444444444444444444444444444444")
	target := common.HexToAddress("0x5555555555555555555555555555555555555555")
	warrant := testWarrant{big.NewInt(0), big.NewInt(0), big.NewInt(0), common.Address{}, []byte{}}
	amount := big.NewInt(10000000)
	pack := func(method string, args ...any) string {
		t.Helper()
		data, e := parsed.Pack(method, args...)
		if e != nil {
			t.Fatal(e)
		}
		return fmt.Sprintf("0x%x", data)
	}
	data := pack("fillQuoteTokenToToken", token, output, target, target, []byte{1, 2}, amount, big.NewInt(0), recipient, warrant)
	in := journal.OnchainIntent{Kind: "swap", ChainID: 42161, OutChain: 42161, Token: token.Hex(), OutToken: output.Hex(), Recipient: recipient.Hex(), Target: okuRouter, Spender: okuRouter, Amount: amount.String(), MinOut: "100"}
	approval := func(spender string) *v2.ApprovalPayloadV2 {
		v, e := structpb.NewStruct(map[string]any{"spender": spender, "amount": amount.String()})
		if e != nil {
			t.Fatal(e)
		}
		return &v2.ApprovalPayloadV2{To: token.Hex(), FunctionName: "approve", Values: v}
	}
	tx := &v2.TransactionPayload{ChainId: 42161, To: okuRouter, Value: "0x0", Data: data}
	info := &v2.ExecutionInformation{Trade: tx}
	if templates, e := verifyExecution(in, "100", info, []*v2.ApprovalPayloadV2{approval(okuRouter)}); e != nil || len(templates) != 2 || !strings.EqualFold(templates[0].To, token.Hex()) || templates[0].Data[:10] != "0x095ea7b3" {
		t.Fatalf("verified token swap: %v %+v", e, templates)
	}
	tests := []struct {
		name   string
		mutate func(*journal.OnchainIntent, *v2.TransactionPayload, **v2.ApprovalPayloadV2)
	}{
		{"wrong router", func(i *journal.OnchainIntent, tx *v2.TransactionPayload, a **v2.ApprovalPayloadV2) {
			tx.To = target.Hex()
		}},
		{"wrong recipient", func(i *journal.OnchainIntent, tx *v2.TransactionPayload, a **v2.ApprovalPayloadV2) {
			tx.Data = pack("fillQuoteTokenToToken", token, output, target, target, []byte{1}, amount, big.NewInt(0), target, warrant)
		}},
		{"wrong amount", func(i *journal.OnchainIntent, tx *v2.TransactionPayload, a **v2.ApprovalPayloadV2) {
			tx.Data = pack("fillQuoteTokenToToken", token, output, target, target, []byte{1}, big.NewInt(10000001), big.NewInt(0), recipient, warrant)
		}},
		{"aggregator approval", func(i *journal.OnchainIntent, tx *v2.TransactionPayload, a **v2.ApprovalPayloadV2) {
			*a = approval(target.Hex())
		}},
		{"permit selector", func(i *journal.OnchainIntent, tx *v2.TransactionPayload, a **v2.ApprovalPayloadV2) {
			signature := "fillQuoteTokenToTokenWithPermit(address,address,address,address,bytes,uint256,uint256,address,(uint256,uint256,uint256,uint8,uint8,bytes32,bytes32),(uint160,uint48,uint48,address,bytes))"
			tx.Data = fmt.Sprintf("0x%x", crypto.Keccak256([]byte(signature))[:4]) + data[10:]
		}},
		{"chain mismatch", func(i *journal.OnchainIntent, tx *v2.TransactionPayload, a **v2.ApprovalPayloadV2) { tx.ChainId = 8453 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			copyIntent := in
			copyTx := proto.Clone(tx).(*v2.TransactionPayload)
			ap := approval(okuRouter)
			tc.mutate(&copyIntent, copyTx, &ap)
			if _, err := verifyExecution(copyIntent, "100", &v2.ExecutionInformation{Trade: copyTx}, []*v2.ApprovalPayloadV2{ap}); err == nil {
				t.Fatal("unsafe swap accepted")
			}
		})
	}
	eth := in
	eth.Token = "native"
	eth.Spender = ""
	eth.Amount = "10000000"
	ethTx := &v2.TransactionPayload{ChainId: 42161, To: okuRouter, Value: "0x989680", Data: pack("fillQuoteEthToToken", output, target, []byte{1}, big.NewInt(0), recipient, warrant)}
	if templates, err := verifyExecution(eth, "100", &v2.ExecutionInformation{Trade: ethTx}, nil); err != nil || len(templates) != 1 {
		t.Fatalf("ETH swap refused: %v %+v", err, templates)
	}
}

func TestSwapImpactExcludesInputOkuFee(t *testing.T) {
	withFee := &v2.SimpleSwapQuote{
		InAmountRaw: "1000000", InUsdValue: 1, OutUsdValue: 0.74,
		PriceImpact: 0.26,
		FeeInfo:     &v2.FeeInfo{InputTokenFeeInfo: &v2.TokenFeeInfo{AmountRaw: "250000"}},
	}
	if !acceptableSwapImpact(withFee) {
		t.Fatal("market price unchanged after a 25% Oku fee must pass")
	}
	withFee.OutUsdValue = 0.60
	if acceptableSwapImpact(withFee) {
		t.Fatal("20% market shortfall must fail even after removing Oku fee")
	}
	withFee.FeeInfo = nil
	if acceptableSwapImpact(withFee) {
		t.Fatal("unknown fee must retain upstream impact guard")
	}
	withFee.PriceImpact = math.Inf(-1)
	if acceptableSwapImpact(withFee) {
		t.Fatal("infinite impact must fail")
	}
}

func TestNativeSwapTokenMatch(t *testing.T) {
	for _, quoted := range []string{"native", "0x0000000000000000000000000000000000000000"} {
		if !bridgeTokenMatches(quoted, "native") {
			t.Fatalf("native representation %q rejected", quoted)
		}
	}
}

func TestSwapMarketSelectionAndLegacyApproval(t *testing.T) {
	if !acceptablePriceImpact(-0.0039) || acceptablePriceImpact(math.NaN()) || acceptablePriceImpact(0.16) {
		t.Fatal("favourable price impact rejected or unsafe impact accepted")
	}
	markets := supportedMarkets([]*v2.MarketStatus{{Name: "zeroex", Active: true, SupportedChainIds: []int32{42161}}, {Name: "inactive", SupportedChainIds: []int32{42161}}, {Name: "other", Active: true, SupportedChainIds: []int32{8453}}}, 42161)
	if len(markets) != 1 || markets[0] != "zeroex" {
		t.Fatalf("enabled markets for Arbitrum: %v", markets)
	}
	values, err := structpb.NewStruct(map[string]any{"spender": okuRouter, "amount": "1000000"})
	if err != nil {
		t.Fatal(err)
	}
	modern := []*v2.ApprovalPayloadV2{{To: arbitrumUSDC, FunctionName: "approve", Values: values}}
	legacy := []*v2.ApprovalPayload{{ChainId: 42161, Address: arbitrumUSDC, Approvee: okuRouter, Amount: "1000000"}}
	if !consistentSwapApprovals(legacy, modern, 42161, arbitrumUSDC, "1000000") {
		t.Fatal("matching legacy and v2 approval rejected")
	}
	legacy[0].Approvee = "0x1111111111111111111111111111111111111111"
	if consistentSwapApprovals(legacy, modern, 42161, arbitrumUSDC, "1000000") {
		t.Fatal("divergent legacy spender accepted")
	}
}

// Routers come from the shared chain-config package, not a local table:
// chains with their own deployment resolve to it, and deprecated or
// router-less chains (zkSync, Blast) are refused rather than defaulted.
func TestRouterForUsesChainConfig(t *testing.T) {
	for chain, want := range map[uint64]string{
		42161:  okuRouter,
		5000:   "0x86d61277970685075a0BF66023c219dc4A6e3F6d", // Mantle
		1329:   "0x7B060A98BA242Ae42D6027a60937787eBe33DEBe", // Sei
		30:     "0x0906896E8564c61F40778E2B7A46E1269Aaa681e", // Rootstock
		324:    "",                                           // zkSync: deprecated, no router
		81457:  "",                                           // Blast: deprecated
		1:      okuRouter,
		999999: "",
	} {
		if got := routerFor(chain); !strings.EqualFold(got, want) {
			t.Fatalf("chain %d: router %q, want %q", chain, got, want)
		}
	}
}

func TestSwapMinOutDerivesWithOrWithoutSimulation(t *testing.T) {
	q := &v2.SimpleSwapQuote{OutAmountRaw: "1000000", SlippagePpm: 5000, Simulation: &v2.SimulationResult{AmountOutRaw: "999000"}}
	if m, err := swapMinOut(q, 5000); err != nil || m.String() != "995000" {
		t.Fatalf("derived %v %v", m, err)
	}
	if _, err := swapMinOut(&v2.SimpleSwapQuote{OutAmountRaw: "1000000", SlippagePpm: 30000}, 5000); err == nil || !strings.Contains(err.Error(), "missing minimum output") {
		t.Fatalf("must reject derived slippage above requested maxSlippagePpm: %v", err)
	}
	q.Simulation.AmountOutRaw = "990000" // simulation below derived minimum
	if _, err := swapMinOut(q, 5000); err == nil || !strings.Contains(err.Error(), "simulation below derived minimum") {
		t.Fatalf("must reject simulation below minimum: %v", err)
	}
	q.Simulation = &v2.SimulationResult{Error: "execution reverted"}
	if _, err := swapMinOut(q, 5000); err == nil || !strings.Contains(err.Error(), "missing minimum output") {
		t.Fatalf("must reject a failed simulation: %v", err)
	}
	q.Simulation = nil // market never simulates (filecoin usor)
	if m, err := swapMinOut(q, 5000); err != nil || m.String() != "995000" {
		t.Fatalf("no-simulation derived %v %v", m, err)
	}
	q = &v2.SimpleSwapQuote{OutAmountRaw: "1000000", MinAmountOutRaw: "990000"}
	if m, err := swapMinOut(q, 10_000); err != nil || m.String() != "990000" {
		t.Fatalf("explicit within 100 bps %v %v", m, err)
	}
	if _, err := swapMinOut(q, 5000); err == nil || !strings.Contains(err.Error(), "slippage floor") {
		t.Fatalf("must reject explicit minAmountOutRaw below 50 bps slippage floor: %v", err)
	}
	q = &v2.SimpleSwapQuote{OutAmountRaw: "1000000", MinAmountOutRaw: "995000"}
	if m, err := swapMinOut(q, 5000); err != nil || m.String() != "995000" {
		t.Fatalf("explicit at 50 bps boundary %v %v", m, err)
	}
}

func TestNativeTokenAliasOnlyCelo(t *testing.T) {
	if nativeTokenAlias(42220) != "0x471EcE3750Da237f93B8E339c536989b8978a438" || nativeTokenAlias(8453) != "" {
		t.Fatal("unexpected native alias")
	}
}

func TestSwapLossFlagsBrokenPoolsWithoutHardReject(t *testing.T) {
	broken := &v2.SimpleSwapQuote{InAmountRaw: "1000000000000000000", InUsdValue: 7.4, OutUsdValue: 0.022, PriceImpact: -0.997}
	loss, ok := swapLoss(broken)
	if !ok || loss < 0.99 || !usableImpact(broken) {
		t.Fatalf("broken pool must be usable but flagged: loss %v ok %v", loss, ok)
	}
	nan := &v2.SimpleSwapQuote{InAmountRaw: "1", PriceImpact: math.NaN()}
	if usableImpact(nan) {
		t.Fatal("unpriced quote must not be selectable")
	}
}

func TestSwapImpactRejectsBrokenPools(t *testing.T) {
	broken := &v2.SimpleSwapQuote{InAmountRaw: "1000000000000000000", InUsdValue: 7.4, OutUsdValue: 0.022, PriceImpact: -0.997}
	if acceptableSwapImpact(broken) {
		t.Fatal("-99% route accepted")
	}
	fair := &v2.SimpleSwapQuote{InAmountRaw: "1000000000000000000", InUsdValue: 2.39, OutUsdValue: 2.38, PriceImpact: -0.004}
	if !acceptableSwapImpact(fair) {
		t.Fatal("fair route rejected")
	}
}

func TestMispricedOnlyLossesAndClamp(t *testing.T) {
	if !mispriced(501, 0.05) || mispriced(500, 0.05) || mispriced(280, float64(defaultMaxLossBps)/10_000) {
		t.Fatal("loss threshold (default 5%)")
	}
	if mispriced(-26922, 0.05) || mispriced(-317, 0.05) {
		t.Fatal("priced gains never flag")
	}
	if mispriced(9999, math.Inf(1)) {
		t.Fatal("override disables guardrail")
	}
	if lossBps(math.Inf(-1)) != -1_000_000 || lossBps(math.NaN()) != 0 {
		t.Fatal("clamp")
	}
}

func TestResolveRouteTokenRejectsChainOutsideInt32(t *testing.T) {
	var a App
	if _, err := a.resolveRouteToken(context.Background(), nil, 1<<32, "USDC"); err == nil {
		t.Fatal("expected chain ID outside int32 range to be rejected")
	}
}

func TestCompactAddressesCaseInsensitiveDedup(t *testing.T) {
	aUpper := "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48"
	bMid := "0xB000000000000000000000000000000000000000"
	aLower := strings.ToLower(aUpper)

	got := compactAddresses([]string{aUpper, bMid, aLower})
	if len(got) != 2 || got[0] != aUpper || got[1] != bMid {
		t.Fatalf("mixed-case dedup with intervening address: got %v", got)
	}
	single1 := compactAddresses([]string{aLower, aUpper})
	single2 := compactAddresses([]string{aUpper, aLower})
	if len(single1) != 1 || len(single2) != 1 || single1[0] != aUpper || single2[0] != aUpper {
		t.Fatalf("duplicate casings should collapse deterministically to %s: got %v / %v", aUpper, single1, single2)
	}
}

func TestSwapQuoteRejectsSameTokenDifferentCaseAndCeloAlias(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	h.rpcURL = decimalsRPC(t)
	tokenUpper := "0xAf88d065e77c8cC2239327C5EDb3A432268e5831"
	tokenLower := strings.ToLower(tokenUpper)
	r := h.run("swap", "quote", "--chain", "42161", "--from", tokenUpper, "--to", tokenLower, "--amount", "1", "--json")
	if r.errCode() != "INVALID_ARGUMENT" || !strings.Contains(r.stdout, "input and output token must differ") {
		t.Fatalf("mixed-case same token must be rejected: %s", r.stdout)
	}

	h.rpcChain = "42220"
	celoAlias := strings.ToLower(nativeTokenAlias(42220))
	for _, args := range [][]string{
		{"swap", "quote", "--chain", "42220", "--from", "native", "--to", celoAlias, "--amount", "1", "--json"},
		{"swap", "quote", "--chain", "42220", "--from", celoAlias, "--to", "native", "--amount", "1", "--json"},
	} {
		res := h.run(args...)
		if res.errCode() != "INVALID_ARGUMENT" || !strings.Contains(res.stdout, "input and output token must differ") {
			t.Fatalf("Celo native/alias same token %v must be rejected: %s", args, res.stdout)
		}
	}
}

func TestSwapAndBridgeRejectHyperliquidBridge2Recipient(t *testing.T) {
	for _, recipient := range []string{hyperliquidBridge2, strings.ToLower(hyperliquidBridge2)} {
		for _, tc := range []struct {
			name string
			args []string
		}{
			{"swap_quote", []string{"swap", "quote", "--chain", "42161", "--from", "native", "--to", arbitrumUSDC, "--amount", "0.1", "--recipient", recipient, "--json"}},
			{"swap_prepare", []string{"swap", "prepare", "--chain", "42161", "--from", "native", "--to", arbitrumUSDC, "--amount", "0.1", "--recipient", recipient, "--json"}},
			{"bridge_quote", []string{"bridge", "quote", "--chain", "42161", "--destination-chain", "8453", "--from", "native", "--to", "native", "--amount", "0.1", "--recipient", recipient, "--json"}},
			{"bridge_prepare", []string{"bridge", "prepare", "--chain", "42161", "--destination-chain", "8453", "--from", "native", "--to", "native", "--amount", "0.1", "--recipient", recipient, "--json"}},
		} {
			t.Run(tc.name+"_"+recipient[:6], func(t *testing.T) {
				h := newHarness(t)
				h.enroll()
				h.rpcURL = decimalsRPC(t)
				r := h.run(tc.args...)
				if r.errCode() != "INVALID_ARGUMENT" || !strings.Contains(r.stdout, "Hyperliquid deposit contract") || h.privy.rpcCalls != 0 {
					t.Fatalf("%s accepted Hyperliquid Bridge2 recipient %s: %s", tc.name, recipient, r.stdout)
				}
			})
		}
	}
}

func TestRouteSubmitRejectsHyperliquidBridge2Recipient(t *testing.T) {
	for _, kind := range []string{"swap", "bridge"} {
		for _, recipient := range []string{hyperliquidBridge2, strings.ToLower(hyperliquidBridge2)} {
			t.Run(kind+"_"+recipient[:6], func(t *testing.T) {
				h := newHarness(t)
				h.enroll()
				p := &resolved{Name: "main", Network: "mainnet", Account: acct, APIURL: h.srv.URL}
				j, err := openJournal(p)
				if err != nil {
					t.Fatal(err)
				}
				dst := uint64(42161)
				if kind == "bridge" {
					dst = 8453
				}
				rec, err := j.CreateOnchain(journal.OnchainIntent{
					ID:        kind + "-bridge2",
					Kind:      kind,
					ChainID:   42161,
					OutChain:  dst,
					Sender:    h.fake.agentAddress,
					Recipient: recipient,
					Token:     "native",
					OutToken:  arbitrumUSDC,
					Amount:    "1000000",
					OrderID:   "order",
					QuoteID:   "quote",
					Route:     "route",
					Target:    okuRouter,
					MinOut:    "100",
					CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
					ExpiresAt: time.Now().Add(3 * time.Minute).UTC().Format(time.RFC3339Nano),
					Templates: []journal.OnchainTemplate{{ChainID: 42161, To: okuRouter, Value: "0x0"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				j.Close()
				r := h.run(kind, "submit", "--intent", rec.ID, "--digest", rec.Digest, "--json")
				if r.errCode() != "PAYLOAD_MISMATCH" || !strings.Contains(r.stdout, "Hyperliquid deposit contract") || h.privy.rpcCalls != 0 {
					t.Fatalf("%s submit accepted Bridge2 recipient: %s", kind, r.stdout)
				}
			})
		}
	}
}

func TestSwapPrepareEnforcesSlippageBps(t *testing.T) {
	input := "0x3333333333333333333333333333333333333333"
	output := "0x2222222222222222222222222222222222222222"

	cases := []struct {
		name  string
		quote map[string]any
		ok    bool
	}{
		{
			name: "reject_explicit_min_out_below_50bps",
			quote: map[string]any{
				"chainId": 42161, "isExactIn": true, "inAmountRaw": "10000000",
				"outAmountRaw": "1000000", "minAmountOutRaw": "500000",
				"netUsdValue": 10, "inUsdValue": 10, "outUsdValue": 10, "priceImpact": 0,
				"inToken": map[string]any{"address": input}, "outToken": map[string]any{"address": output},
				"simulation": map[string]any{"amountOutRaw": "1000000"},
			},
			ok: false,
		},
		{
			name: "reject_missing_min_out_with_30000ppm_slippage",
			quote: map[string]any{
				"chainId": 42161, "isExactIn": true, "inAmountRaw": "10000000",
				"outAmountRaw": "1000000", "slippagePpm": 30000,
				"netUsdValue": 10, "inUsdValue": 10, "outUsdValue": 10, "priceImpact": 0,
				"inToken": map[string]any{"address": input}, "outToken": map[string]any{"address": output},
				"simulation": map[string]any{"amountOutRaw": "1000000"},
			},
			ok: false,
		},
		{
			name: "accept_explicit_min_out_at_50bps",
			quote: map[string]any{
				"chainId": 42161, "isExactIn": true, "inAmountRaw": "10000000",
				"outAmountRaw": "1000000", "minAmountOutRaw": "995000",
				"netUsdValue": 10, "inUsdValue": 10, "outUsdValue": 10, "priceImpact": 0,
				"inToken": map[string]any{"address": input}, "outToken": map[string]any{"address": output},
				"simulation": map[string]any{"amountOutRaw": "1000000"},
			},
			ok: true,
		},
		{
			name: "accept_missing_min_out_at_5000ppm_slippage",
			quote: map[string]any{
				"chainId": 42161, "isExactIn": true, "inAmountRaw": "10000000",
				"outAmountRaw": "1000000", "slippagePpm": 5000,
				"netUsdValue": 10, "inUsdValue": 10, "outUsdValue": 10, "priceImpact": 0,
				"inToken": map[string]any{"address": input}, "outToken": map[string]any{"address": output},
				"simulation": map[string]any{"amountOutRaw": "1000000"},
			},
			ok: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.enroll()
			h.rpcURL = decimalsRPC(t)
			h.fake.routeReply = func(method string, _ map[string]any) (any, bool) {
				switch method {
				case "GetSupportedMarkets":
					return map[string]any{"markets": []any{map[string]any{"name": "zeroex", "active": true, "supportedChainIds": []int{42161}}}}, true
				case "Create":
					return map[string]any{"orderId": "01a15585-427e-70f2-a7e4-7457069b9c0c", "timeline": 1}, true
				case "GetFlowstreamQuotes":
					return map[string]any{"timeline": 1, "quotes": map[string]any{"zeroex": map[string]any{"router": "zeroex", "fetched": true, "quoteId": "q", "quote": tc.quote}}}, true
				}
				return nil, false
			}
			r := h.run("swap", "prepare", "--chain", "42161", "--from", input, "--to", output, "--amount", "10", "--slippage-bps", "50", "--json")
			if tc.ok {
				if r.code != 0 || r.data()["state"] != "prepared" || r.data()["min_out"] != "995000" {
					t.Fatalf("expected prepare success with min_out 995000: %s %s", r.stdout, r.stderr)
				}
			} else {
				if r.errCode() != "REJECTED" || !strings.Contains(r.stdout, "min_out_invalid") {
					t.Fatalf("expected REJECTED with min_out_invalid: %s", r.stdout)
				}
			}
		})
	}
}

func TestQuoteSpenderAndConsistentSwapApprovalsZeroReset(t *testing.T) {
	zeroAp := makeApprovalPayloadV2(t, arbitrumUSDC, okuRouter, "0")
	exactAp := makeApprovalPayloadV2(t, arbitrumUSDC, okuRouter, "1000000")
	otherSpenderAp := makeApprovalPayloadV2(t, arbitrumUSDC, "0x1111111111111111111111111111111111111111", "0")

	if got := quoteSpender([]*v2.ApprovalPayloadV2{zeroAp, exactAp}, arbitrumUSDC, "1000000"); !strings.EqualFold(got, okuRouter) {
		t.Fatalf("quoteSpender rejected zero-reset sequence: %q", got)
	}
	for _, bad := range [][]*v2.ApprovalPayloadV2{
		{zeroAp},
		{exactAp, zeroAp},
		{zeroAp, zeroAp, exactAp},
		{otherSpenderAp, exactAp},
	} {
		if got := quoteSpender(bad, arbitrumUSDC, "1000000"); got != "" {
			t.Fatalf("quoteSpender accepted invalid approval sequence: %q", got)
		}
	}

	legacySingle := []*v2.ApprovalPayload{{ChainId: 42161, Address: arbitrumUSDC, Approvee: okuRouter, Amount: "1000000"}}
	legacyReset := []*v2.ApprovalPayload{
		{ChainId: 42161, Address: arbitrumUSDC, Approvee: okuRouter, Amount: "0"},
		{ChainId: 42161, Address: arbitrumUSDC, Approvee: okuRouter, Amount: "1000000"},
	}
	if !consistentSwapApprovals(legacySingle, []*v2.ApprovalPayloadV2{zeroAp, exactAp}, 42161, arbitrumUSDC, "1000000") {
		t.Fatal("single legacy approval with zero-reset v2 approval rejected")
	}
	if !consistentSwapApprovals(legacyReset, []*v2.ApprovalPayloadV2{zeroAp, exactAp}, 42161, arbitrumUSDC, "1000000") {
		t.Fatal("zero-reset legacy and v2 approvals rejected")
	}
	if consistentSwapApprovals([]*v2.ApprovalPayload{{ChainId: 42161, Address: arbitrumUSDC, Approvee: okuRouter, Amount: "0"}}, []*v2.ApprovalPayloadV2{zeroAp, exactAp}, 42161, arbitrumUSDC, "1000000") {
		t.Fatal("zero-only legacy approval accepted")
	}
	if consistentSwapApprovals([]*v2.ApprovalPayload{legacyReset[1], legacyReset[0]}, []*v2.ApprovalPayloadV2{zeroAp, exactAp}, 42161, arbitrumUSDC, "1000000") {
		t.Fatal("reversed legacy approval accepted")
	}
}

func TestSwapSubmitPrependsZeroResetOnNonzeroAllowanceInBatch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		amount    int64
		allowance string // hex
	}{
		{"partial_allowance", 1_000_000, "0x64"}, // 100 < 1,000,000
		{"covered_allowance", 100, "0xc8"},       // 200 >= 100 (USDT reverts approve(100) without reset)
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.enroll()
			agent := h.fake.agentAddress
			input := common.HexToAddress("0x3333333333333333333333333333333333333333")
			output := common.HexToAddress("0x2222222222222222222222222222222222222222")
			target := common.HexToAddress("0x5555555555555555555555555555555555555555")
			amount := big.NewInt(tc.amount)
			swapData := mustPackRouter(t, "fillQuoteTokenToToken", input, output, target, target, []byte{1}, amount, big.NewInt(0), common.HexToAddress(agent), testWarrant{big.NewInt(0), big.NewInt(0), big.NewInt(0), common.Address{}, []byte{}})
			zeroApproveData := "0x095ea7b3" + strings.Repeat("0", 24) + strings.ToLower(okuRouter[2:]) + strings.Repeat("0", 64)
			approveData := "0x095ea7b3" + strings.Repeat("0", 24) + strings.ToLower(okuRouter[2:]) + fmt.Sprintf("%064x", amount)

			h.fake.routeReply = func(method string, _ map[string]any) (any, bool) {
				switch method {
				case "UpdateQuoteSelect":
					return map[string]any{"router": "route", "quoteId": "quote"}, true
				case "ConfirmQuoteSelect", "Finish":
					return map[string]any{}, true
				case "GetQuotes":
					return map[string]any{"quotes": map[string]any{"route": map[string]any{"router": "route", "quoteId": "quote", "quote": map[string]any{
						"minAmountOutRaw": "100", "simulation": map[string]any{"amountOutRaw": "100"},
						"approvalsV2": []any{map[string]any{"to": input.Hex(), "functionName": "approve", "values": map[string]any{"spender": okuRouter, "amount": amount.String()}}},
					}}}}, true
				case "GetExecutionInfo":
					return map[string]any{"info": map[string]any{"trade": map[string]any{"chainId": "42161", "to": okuRouter, "value": "0", "data": swapData}}}, true
				}
				return nil, false
			}
			batchHash := "0x" + strings.Repeat("cc", 32)
			sent := func() bool { return len(h.privy.batches) > 0 }
			rpc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string `json:"method"`
					Params []any  `json:"params"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				switch req.Method {
				case "eth_chainId":
					fmt.Fprint(w, `{"result":"0xa4b1"}`)
				case "eth_getCode":
					fmt.Fprint(w, `{"result":"0x6080"}`)
				case "eth_getBalance":
					fmt.Fprint(w, `{"result":"0xde0b6b3a7640000"}`)
				case "eth_gasPrice", "eth_maxPriorityFeePerGas":
					fmt.Fprint(w, `{"result":"0x1"}`)
				case "eth_feeHistory":
					fmt.Fprint(w, `{"result":{"baseFeePerGas":["0x1","0x1"]}}`)
				case "eth_estimateGas":
					fmt.Fprint(w, `{"result":"0x5208"}`)
				case "eth_call":
					callObj, _ := req.Params[0].(map[string]any)
					callData, _ := callObj["data"].(string)
					if strings.HasPrefix(callData, "0xdd62ed3e") {
						fmt.Fprintf(w, `{"result":%q}`, tc.allowance)
						return
					}
					fmt.Fprint(w, `{"result":"0xffffffffffffffff"}`)
				case "eth_blockNumber":
					if sent() {
						fmt.Fprint(w, `{"result":"0x60"}`)
						return
					}
					fmt.Fprint(w, `{"result":"0x40"}`)
				case "eth_getTransactionCount":
					n := "0x5"
					tag, _ := req.Params[1].(string)
					block, ok := new(big.Int).SetString(strings.TrimPrefix(tag, "0x"), 16)
					if sent() && (tag == "latest" || tag == "pending" || ok && block.Int64() >= 0x45) {
						n = "0x6"
					}
					fmt.Fprintf(w, `{"result":%q}`, n)
				case "eth_getBlockByNumber":
					if full, _ := req.Params[1].(bool); full {
						batchInput := onchaintest.KernelBatch([]onchaintest.Call{
							{To: input.Hex(), Data: zeroApproveData},
							{To: input.Hex(), Data: approveData},
							{To: okuRouter, Data: swapData},
						})
						fmt.Fprintf(w, `{"result":{"transactions":[{"hash":%q,"from":%q,"to":%q,"input":%q,"nonce":"0x5"}]}}`, batchHash, agent, agent, batchInput)
						return
					}
					fmt.Fprintf(w, `{"result":{"hash":%q}}`, batchHash)
				case "eth_getTransactionReceipt":
					fmt.Fprintf(w, `{"result":{"status":"0x1","transactionHash":%q,"blockHash":%q,"blockNumber":"0x45"}}`, batchHash, batchHash)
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
			rec, err := j.CreateOnchain(journal.OnchainIntent{
				ID:        "swap-usdt-reset-" + tc.name,
				Kind:      "swap",
				ChainID:   42161,
				OutChain:  42161,
				Sender:    agent,
				Recipient: agent,
				Token:     input.Hex(),
				OutToken:  output.Hex(),
				Amount:    amount.String(),
				OrderID:   "order",
				QuoteID:   "quote",
				Route:     "route",
				Target:    okuRouter,
				Spender:   okuRouter,
				MinOut:    "100",
				CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
				ExpiresAt: time.Now().Add(3 * time.Minute).UTC().Format(time.RFC3339Nano),
				Templates: []journal.OnchainTemplate{{ChainID: 42161, To: okuRouter, Value: "0x0"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			j.Close()
			r := h.run("swap", "submit", "--intent", rec.ID, "--digest", rec.Digest, "--json")
			if r.code != 0 || r.data()["state"] != "confirmed" {
				t.Fatalf("swap submit with %s: %s %s", tc.name, r.stdout, r.stderr)
			}
			if len(h.privy.batches) != 1 || len(h.privy.batches[0]) != 3 {
				t.Fatalf("expected 3-call batch [approve(0), approve(amount), swap], got %+v", h.privy.batches)
			}
			calls := h.privy.batches[0]
			if !strings.EqualFold(calls[0]["to"], input.Hex()) || calls[0]["data"] != zeroApproveData ||
				!strings.EqualFold(calls[1]["to"], input.Hex()) || calls[1]["data"] != approveData ||
				!strings.EqualFold(calls[2]["to"], okuRouter) || calls[2]["data"] != swapData {
				t.Fatalf("unexpected 3-call batch: %+v", calls)
			}
		})
	}
}

func TestPrependZeroResetApprovalCases(t *testing.T) {
	token := "0x3333333333333333333333333333333333333333"
	owner := "0x4444444444444444444444444444444444444444"
	amount := big.NewInt(1_000_000)
	approveData := "0x095ea7b3" + strings.Repeat("0", 24) + strings.ToLower(okuRouter[2:]) + fmt.Sprintf("%064x", amount)
	two := []journal.OnchainTemplate{
		{ChainID: 42161, To: token, Value: "0x0", Data: approveData, Token: token, Amount: onchain.Hex(amount)},
		{ChainID: 42161, To: okuRouter, Value: "0x0", Data: "0xdeadbeef", Token: token, Amount: onchain.Hex(amount), Spender: okuRouter},
	}
	for _, tc := range []struct {
		name      string
		allowance string
		batchMode bool
		wantLen   int
	}{
		{"seq_zero_allowance", "0x0", false, 2},
		{"seq_partial_allowance", "0x64", false, 3},
		{"seq_exact_allowance", onchain.Hex(amount), false, 2},
		{"seq_higher_allowance", "0xffffffff", false, 2},
		{"batch_zero_allowance", "0x0", true, 2},
		{"batch_partial_allowance", "0x64", true, 3},
		{"batch_exact_allowance", onchain.Hex(amount), true, 3},
		{"batch_higher_allowance", "0xffffffff", true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string `json:"method"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				switch req.Method {
				case "eth_chainId":
					fmt.Fprint(w, `{"result":"0xa4b1"}`)
				case "eth_call":
					fmt.Fprintf(w, `{"result":%q}`, tc.allowance)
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
			got, err := prependZeroResetApproval(context.Background(), rpc, 42161, owner, two, tc.batchMode)
			if err != nil {
				t.Fatalf("prependZeroResetApproval: %v", err)
			}
			if len(got) != tc.wantLen {
				t.Fatalf("len = %d, want %d", len(got), tc.wantLen)
			}
			if len(got) == 3 {
				wantZeroData := "0x095ea7b3" + strings.Repeat("0", 24) + strings.ToLower(okuRouter[2:]) + strings.Repeat("0", 64)
				if !strings.EqualFold(got[0].To, token) || got[0].Data != wantZeroData || !strings.EqualFold(got[0].Token, token) || got[0].Amount != "0x0" {
					t.Fatalf("unexpected zero-reset template: %+v", got[0])
				}
			}
		})
	}
}
