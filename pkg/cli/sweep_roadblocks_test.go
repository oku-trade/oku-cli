package cli

import (
	"errors"
	"testing"
	"time"

	"github.com/oku-trade/oku-cli/pkg/onchain"
	"github.com/oku-trade/oku-cli/pkg/output"
)

// The submit context must outlast every step's receipt wait, or a slow chain
// turns a confirmed transaction into OUTCOME_UNKNOWN.
func TestExecBudgetCoversReceiptWaits(t *testing.T) {
	a := &App{Getenv: func(string) string { return "" }}
	if got := a.execBudget(42161, 1); got != onchainExecBudget {
		t.Fatalf("fast chain budget = %v, want floor %v", got, onchainExecBudget)
	}
	for _, steps := range []int{1, 2, 3} {
		wait := onchain.ReceiptWait(30, a.Getenv)
		need := wait * time.Duration(steps)
		if got := a.execBudget(30, steps); got < need {
			t.Fatalf("rootstock %d steps: budget %v below receipt waits %v", steps, got, need)
		}
	}
}

func TestRouteExecutionErrorHintsNextRouteOnlyWhenFinal(t *testing.T) {
	reverted := output.As(routeExecutionError(onchain.ErrReverted, "swap", 1, "0xabc", "kyberswap"))
	if reverted.Details["route"] != "kyberswap" || reverted.Details["try_next_route"] != true {
		t.Fatalf("revert lacks route hint: %+v", reverted.Details)
	}
	preflight := output.As(routeExecutionError(errors.Join(onchain.ErrNotBroadcast, errors.New("execution reverted")), "swap", 1, "0xabc", "odos"))
	if preflight.Details["try_next_route"] != true {
		t.Fatalf("preflight rejection lacks hint: %+v", preflight.Details)
	}
	gas := output.As(routeExecutionError(errors.Join(onchain.ErrNotBroadcast, onchain.ErrGas), "swap", 1, "0xabc", "odos"))
	if gas.Code != output.CodeInsufficientGas || gas.Details["try_next_route"] != nil {
		t.Fatalf("gas shortage must not suggest another route: %+v", gas)
	}
	unknown := output.As(routeExecutionError(onchain.ErrUnknown, "swap", 1, "0xabc", "odos"))
	if unknown.Code != output.CodeOutcomeUnknown || unknown.Details["try_next_route"] != nil {
		t.Fatalf("unknown outcome must never suggest another route: %+v", unknown)
	}
}

func TestProtocolNativeFloorMonad(t *testing.T) {
	if protocolNativeFloor(143).String() != "10000000000000000000" || protocolNativeFloor(1).Sign() != 0 {
		t.Fatal("unexpected native floors")
	}
}

// nativeRPC reports 1 native unit and gas price 1 wei, so a 1-token sweep
// needs far less than the balance; --keep 0.5 leaves 0.5 minus gas spendable.
func TestSendMaxNativeHonorsKeep(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	h.rpcURL = nativeRPC(t, "0xa4b1")
	r := h.run("send", "prepare", "--chain", "42161", "--token", "native", "--amount", "max", "--gas-reserve", "0", "--keep", "0.25", "--json")
	if r.code != 0 || r.data()["amount"] != "0.75" {
		t.Fatalf("max with --keep: %s %s", r.stdout, r.stderr)
	}
	r = h.run("send", "prepare", "--chain", "42161", "--token", "native", "--amount", "max", "--gas-reserve", "0", "--keep", "2", "--json")
	if r.code == 0 {
		t.Fatalf("--keep above balance should refuse: %s", r.stdout)
	}
}

func TestWalletBalancesGasCheck(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	h.rpcURL = nativeRPC(t, "0xa4b1")
	r := h.run("wallet", "balances", "--chain", "42161", "--gas-check", "--json")
	if r.code != 0 {
		t.Fatalf("gas-check: %s %s", r.stdout, r.stderr)
	}
	gas, _ := r.data()["gas"].([]any)
	short, ok := r.data()["gas_short"].([]any)
	if len(gas) != 1 || !ok || len(short) != 0 {
		t.Fatalf("1 ETH at 1 wei gas is not short: %s", r.stdout)
	}
	row, _ := gas[0].(map[string]any)
	if row["needed"] == "" || row["txs"] != float64(1) {
		t.Fatalf("gas row: %v", row)
	}
}
