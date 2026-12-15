package cli

import (
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	v2 "github.com/oku-trade/oku-cli/pkg/gen/gfxcafe/oku/account/v2"
	"github.com/oku-trade/oku-cli/pkg/journal"
	"github.com/oku-trade/oku-cli/pkg/onchain"
	"google.golang.org/protobuf/types/known/structpb"
)

func mustPackRouter(t *testing.T, method string, args ...any) string {
	t.Helper()
	parsed, err := abi.JSON(strings.NewReader(routerABI))
	if err != nil {
		t.Fatal(err)
	}
	data, err := parsed.Pack(method, args...)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("0x%x", data)
}

func makeApprovalPayloadV2(t *testing.T, token, spender, amount string) *v2.ApprovalPayloadV2 {
	t.Helper()
	v, err := structpb.NewStruct(map[string]any{"spender": spender, "amount": amount})
	if err != nil {
		t.Fatal(err)
	}
	return &v2.ApprovalPayloadV2{To: token, FunctionName: "approve", Values: v}
}

func TestVerifyExecutionRejectsHyperliquidBridge2Recipient(t *testing.T) {
	token := common.HexToAddress("0x1111111111111111111111111111111111111111")
	output := common.HexToAddress("0x2222222222222222222222222222222222222222")
	target := common.HexToAddress("0x5555555555555555555555555555555555555555")
	bridge2 := common.HexToAddress(hyperliquidBridge2)
	warrant := testWarrant{big.NewInt(0), big.NewInt(0), big.NewInt(0), common.Address{}, []byte{}}
	amount := big.NewInt(1000000)

	data := mustPackRouter(t, "fillQuoteTokenToToken", token, output, target, target, []byte{1}, amount, big.NewInt(0), bridge2, warrant)
	info := &v2.ExecutionInformation{Trade: &v2.TransactionPayload{ChainId: 42161, To: okuRouter, Value: "0x0", Data: data}}
	for _, recipient := range []string{hyperliquidBridge2, strings.ToLower(hyperliquidBridge2)} {
		in := journal.OnchainIntent{
			Kind:      "swap",
			ChainID:   42161,
			OutChain:  42161,
			Token:     token.Hex(),
			OutToken:  output.Hex(),
			Recipient: recipient,
			Target:    okuRouter,
			Spender:   okuRouter,
			Amount:    amount.String(),
			MinOut:    "100",
		}
		if _, err := verifyExecution(in, "100", info, nil); err == nil || !strings.Contains(err.Error(), "Hyperliquid deposit contract") {
			t.Fatalf("verifyExecution for Bridge2 recipient %s: got err=%v, want Hyperliquid deposit contract error", recipient, err)
		}
	}
}

func TestVerifyExecutionBoundsRouterFee(t *testing.T) {
	token := common.HexToAddress("0x1111111111111111111111111111111111111111")
	output := common.HexToAddress("0x2222222222222222222222222222222222222222")
	recipient := common.HexToAddress("0x4444444444444444444444444444444444444444")
	target := common.HexToAddress("0x5555555555555555555555555555555555555555")
	warrant := testWarrant{big.NewInt(0), big.NewInt(0), big.NewInt(0), common.Address{}, []byte{}}
	amount := big.NewInt(1_000_000)

	t.Run("fillQuoteTokenToToken", func(t *testing.T) {
		in := journal.OnchainIntent{Kind: "swap", ChainID: 42161, OutChain: 42161, Token: token.Hex(), OutToken: output.Hex(), Recipient: recipient.Hex(), Target: okuRouter, Spender: okuRouter, Amount: amount.String(), MinOut: "100"}
		for _, tc := range []struct {
			name string
			fee  *big.Int
			ok   bool
		}{
			{"below_sell_amount", big.NewInt(999_999), true},
			{"equal_sell_amount", big.NewInt(1_000_000), false},
			{"above_sell_amount", big.NewInt(1_000_001), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				data := mustPackRouter(t, "fillQuoteTokenToToken", token, output, target, target, []byte{1}, amount, tc.fee, recipient, warrant)
				info := &v2.ExecutionInformation{Trade: &v2.TransactionPayload{ChainId: 42161, To: okuRouter, Value: "0x0", Data: data}}
				_, err := verifyExecution(in, "100", info, nil)
				if tc.ok && err != nil {
					t.Fatalf("expected acceptance for fee %s: %v", tc.fee, err)
				}
				if !tc.ok && (err == nil || !strings.Contains(err.Error(), "fee out of range")) {
					t.Fatalf("expected fee out of range error for fee %s, got %v", tc.fee, err)
				}
			})
		}
	})

	t.Run("fillQuoteEthToToken", func(t *testing.T) {
		in := journal.OnchainIntent{Kind: "swap", ChainID: 42161, OutChain: 42161, Token: "native", OutToken: output.Hex(), Recipient: recipient.Hex(), Target: okuRouter, Amount: amount.String(), MinOut: "100"}
		for _, tc := range []struct {
			name string
			fee  *big.Int
			ok   bool
		}{
			{"below_sell_amount", big.NewInt(999_999), true},
			{"equal_sell_amount", big.NewInt(1_000_000), false},
			{"above_sell_amount", big.NewInt(1_000_001), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				data := mustPackRouter(t, "fillQuoteEthToToken", output, target, []byte{1}, tc.fee, recipient, warrant)
				info := &v2.ExecutionInformation{Trade: &v2.TransactionPayload{ChainId: 42161, To: okuRouter, Value: onchain.Hex(amount), Data: data}}
				_, err := verifyExecution(in, "100", info, nil)
				if tc.ok && err != nil {
					t.Fatalf("expected acceptance for fee %s: %v", tc.fee, err)
				}
				if !tc.ok && (err == nil || !strings.Contains(err.Error(), "fee out of range")) {
					t.Fatalf("expected fee out of range error for fee %s, got %v", tc.fee, err)
				}
			})
		}
	})

	t.Run("fillQuoteTokenToEth", func(t *testing.T) {
		in := journal.OnchainIntent{Kind: "swap", ChainID: 42161, OutChain: 42161, Token: token.Hex(), OutToken: "native", Recipient: recipient.Hex(), Target: okuRouter, Spender: okuRouter, Amount: amount.String(), MinOut: "100"}
		feeScale := big.NewInt(routerFeeScale)
		for _, tc := range []struct {
			name string
			fee  *big.Int
			ok   bool
		}{
			{"below_1e18", new(big.Int).Sub(feeScale, big.NewInt(1)), true},
			{"equal_1e18", new(big.Int).Set(feeScale), false},
			{"above_1e18", new(big.Int).Add(feeScale, big.NewInt(1)), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				data := mustPackRouter(t, "fillQuoteTokenToEth", token, target, target, []byte{1}, amount, tc.fee, recipient, warrant)
				info := &v2.ExecutionInformation{Trade: &v2.TransactionPayload{ChainId: 42161, To: okuRouter, Value: "0x0", Data: data}}
				_, err := verifyExecution(in, "100", info, nil)
				if tc.ok && err != nil {
					t.Fatalf("expected acceptance for fee %s: %v", tc.fee, err)
				}
				if !tc.ok && (err == nil || !strings.Contains(err.Error(), "fee out of range")) {
					t.Fatalf("expected fee out of range error for fee %s, got %v", tc.fee, err)
				}
			})
		}
	})
}

func TestVerifyExecutionZeroResetApproval(t *testing.T) {
	token := common.HexToAddress("0x1111111111111111111111111111111111111111")
	otherToken := common.HexToAddress("0x9999999999999999999999999999999999999999")
	output := common.HexToAddress("0x2222222222222222222222222222222222222222")
	recipient := common.HexToAddress("0x4444444444444444444444444444444444444444")
	target := common.HexToAddress("0x5555555555555555555555555555555555555555")
	warrant := testWarrant{big.NewInt(0), big.NewInt(0), big.NewInt(0), common.Address{}, []byte{}}
	amount := big.NewInt(1_000_000)

	data := mustPackRouter(t, "fillQuoteTokenToToken", token, output, target, target, []byte{1}, amount, big.NewInt(0), recipient, warrant)
	info := &v2.ExecutionInformation{Trade: &v2.TransactionPayload{ChainId: 42161, To: okuRouter, Value: "0x0", Data: data}}
	in := journal.OnchainIntent{Kind: "swap", ChainID: 42161, OutChain: 42161, Token: token.Hex(), OutToken: output.Hex(), Recipient: recipient.Hex(), Target: okuRouter, Spender: okuRouter, Amount: amount.String(), MinOut: "100"}

	zeroAp := makeApprovalPayloadV2(t, token.Hex(), okuRouter, "0")
	exactAp := makeApprovalPayloadV2(t, token.Hex(), okuRouter, amount.String())

	templates, err := verifyExecution(in, "100", info, []*v2.ApprovalPayloadV2{zeroAp, exactAp})
	if err != nil {
		t.Fatalf("zero-reset approval sequence rejected: %v", err)
	}
	if len(templates) != 3 {
		t.Fatalf("templates len = %d, want 3", len(templates))
	}
	wantZero := "0x095ea7b3" + strings.Repeat("0", 24) + strings.ToLower(okuRouter[2:]) + strings.Repeat("0", 64)
	wantExact := "0x095ea7b3" + strings.Repeat("0", 24) + strings.ToLower(okuRouter[2:]) + fmt.Sprintf("%064x", amount)
	if templates[0].Data != wantZero || templates[0].Amount != "0x0" {
		t.Fatalf("template[0] = %+v, want zero approval", templates[0])
	}
	if templates[1].Data != wantExact || templates[1].Amount != onchain.Hex(amount) {
		t.Fatalf("template[1] = %+v, want exact approval", templates[1])
	}
	if !strings.EqualFold(templates[2].To, okuRouter) || templates[2].Data != data {
		t.Fatalf("template[2] = %+v, want trade", templates[2])
	}

	rejected := []struct {
		name      string
		approvals []*v2.ApprovalPayloadV2
		wantErr   string
	}{
		{"zero_only", []*v2.ApprovalPayloadV2{zeroAp}, "approval amount or spender differs"},
		{"reversed_order", []*v2.ApprovalPayloadV2{exactAp, zeroAp}, "approval amount or spender differs"},
		{"two_exact", []*v2.ApprovalPayloadV2{exactAp, exactAp}, "approval amount or spender differs"},
		{"two_zeros", []*v2.ApprovalPayloadV2{zeroAp, zeroAp}, "approval amount or spender differs"},
		{"three_approvals", []*v2.ApprovalPayloadV2{zeroAp, zeroAp, exactAp}, "approval spender differs"},
		{"mismatched_token_on_reset", []*v2.ApprovalPayloadV2{makeApprovalPayloadV2(t, otherToken.Hex(), okuRouter, "0"), exactAp}, "invalid approval"},
		{"mismatched_spender_on_reset", []*v2.ApprovalPayloadV2{makeApprovalPayloadV2(t, token.Hex(), target.Hex(), "0"), exactAp}, "approval amount or spender differs"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := verifyExecution(in, "100", info, tc.approvals); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected %s to fail with %q, got %v", tc.name, tc.wantErr, err)
			}
		})
	}
}
