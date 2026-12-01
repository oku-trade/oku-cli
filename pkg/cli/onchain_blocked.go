package cli

import (
	"errors"
	"fmt"

	"github.com/oku-trade/oku-cli/pkg/journal"
	"github.com/oku-trade/oku-cli/pkg/output"
)

// onchainCommand names the kind's command group, e.g. "swap" or "merkl claim".
func onchainCommand(kind string) string {
	switch kind {
	case merklClaimKind:
		return "merkl claim"
	case "claim":
		return "bridge"
	case "":
		return "swap"
	}
	return kind
}

// onchainBlocked converts the local journal's agent-and-chain gate into an
// actionable error. The gate is the local journal on this machine, not the
// Oku backend, and Hyperliquid 'orders reconcile/abandon' never touch it.
func onchainBlocked(err error) *output.Error {
	var b *journal.OnchainBlockedError
	if !errors.As(err, &b) {
		return output.Wrap(output.CodeOutcomeUnknown, err, "reconcile the blocking onchain intent")
	}
	group := onchainCommand(b.Kind)
	cmd := fmt.Sprintf("oku %s status --intent %s", group, b.ID)
	if b.Profile != "" {
		cmd += " --profile " + b.Profile
	}
	msg := fmt.Sprintf("chain %d is blocked by unresolved local %s intent %s (state %s); run '%s' to resolve it from its receipt. "+
		"This gate is in this machine's oku journal, not the Oku backend; 'orders reconcile' and 'orders abandon' cover only Hyperliquid and cannot clear it",
		b.Chain, b.Kind, b.ID, b.State, cmd)
	hint := fmt.Sprintf("Run '%s'. If it stays unresolved, find the intent's transaction on a block explorer and run 'oku %s reconcile --intent %s --tx-hash 0x...'. If the chain shows the remaining step was never broadcast (no pending agent transaction), run 'oku %s abandon --intent %s'; never edit the journal by hand. Never prepare a replacement until it resolves. Other chains are unaffected.",
		cmd, group, b.ID, group, b.ID)
	return output.Errorf(output.CodeOutcomeUnknown, "%s", msg).
		WithExec(output.ExecNone).
		WithDetail("blocking_intent", b.ID).
		WithDetail("blocking_kind", b.Kind).
		WithDetail("blocking_state", b.State).
		WithDetail("blocking_profile", b.Profile).
		WithDetail("chain_id", b.Chain).
		WithDetail("next_command", cmd).
		WithDetail("hint", hint)
}
