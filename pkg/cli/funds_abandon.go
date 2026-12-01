package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/oku-trade/oku-cli/pkg/output"
	urfave "github.com/urfave/cli/v3"
)

// abandonGrace is how long an unresolved intent must sit untouched, and past
// its quote expiry, before it can be closed as never broadcast.
const abandonGrace = 15 * time.Minute

func abandonFlags() []urfave.Flag {
	return []urfave.Flag{&urfave.StringFlag{Name: "intent", Usage: "unresolved intent ID whose remaining step was never broadcast"}}
}

// cmdFundsAbandon closes an unresolved intent of kind as failed when the
// chain proves its remaining step was never broadcast: every recorded hash has
// a final receipt, the agent has no pending transaction, and the quote expired
// more than abandonGrace ago. It replaces hand-editing the journal, and it
// refuses whenever a transaction could still land.
func (a *App) cmdFundsAbandon(e *env, kind string) (*result, error) {
	w, err := agentWalletMetadata(e)
	if err != nil {
		return nil, err
	}
	j, err := openJournal(w.profile)
	if err != nil {
		return nil, err
	}
	defer j.Close()
	r, err := j.GetOnchain(str(e, "intent"))
	if err != nil {
		return nil, output.Wrap(output.CodeNotFound, err, "intent")
	}
	unlock, err := j.LockChain(w.agent, r.ChainID)
	if err != nil {
		return nil, err
	}
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	if r, err = j.GetOnchain(str(e, "intent")); err != nil {
		return nil, output.Wrap(output.CodeNotFound, err, "intent")
	}
	if r.Kind != kind || !strings.EqualFold(r.Sender, w.agent) || (r.State != "sending" && r.State != "unknown") {
		return nil, output.Errorf(output.CodeIntentState, "only unresolved sending or unknown %s intents of this agent can be abandoned", kind)
	}
	if r.Intent {
		return nil, output.Errorf(output.CodeIntentState, "solver intents settle off the agent's nonce; use '%s status'", onchainCommand(kind))
	}
	now := a.Now()
	if !idleSince(r.UpdatedAt, now) || r.ExpiresAt != "" && !idleSince(r.ExpiresAt, now) {
		return nil, output.Errorf(output.CodeIntentState, "intent touched or quote valid within the last %s; wait, then run '%s status --intent %s' first", abandonGrace, onchainCommand(kind), r.ID).WithExec(output.ExecNone)
	}
	rpc := a.httpRPC()
	ctx, cancel := e.requestCtx()
	defer cancel()
	for _, h := range r.Hashes {
		ok, err := rpc.Receipt(ctx, r.ChainID, h)
		if err != nil {
			return nil, output.Wrap(output.CodeUpstream, err, "read recorded transaction receipt")
		}
		if ok == nil {
			return nil, output.Errorf(output.CodeIntentState, "recorded transaction %s has no final receipt yet; run '%s status'", h, onchainCommand(kind))
		}
	}
	latest, pending, err := rpc.Nonces(ctx, r.ChainID, w.agent)
	if err != nil {
		return nil, output.Wrap(output.CodeUpstream, err, "read agent nonce")
	}
	if pending != latest {
		return nil, output.Errorf(output.CodeIntentState, "agent has a pending transaction on chain %d (nonce %d < pending %d); it may belong to this intent", r.ChainID, latest, pending)
	}
	if r.Batch != nil && latest > r.Batch.Nonce {
		return nil, output.Errorf(output.CodeIntentState, "a transaction at the batch nonce %d was mined; run '%s status --intent %s' to resolve it from that transaction", r.Batch.Nonce, onchainCommand(kind), r.ID)
	}
	if err = j.AdvanceOnchain(r.ID, r.State, "failed", ""); err != nil {
		return nil, output.Wrap(output.CodeIntentState, err, "close abandoned intent")
	}
	data := map[string]any{"intent_id": r.ID, "kind": kind, "chain_id": r.ChainID, "previous_state": r.State, "state": "failed", "tx_hashes": r.Hashes, "agent_nonce": latest}
	return &result{data: data, human: func(w io.Writer) {
		fmt.Fprintf(w, "%s intent %s on chain %d closed as failed (was %s); no transaction pending at nonce %d. The chain is unblocked; re-read balances before preparing again.\n", kind, r.ID, r.ChainID, r.State, latest)
	}}, nil
}

func idleSince(ts string, now time.Time) bool {
	t, err := time.Parse(time.RFC3339Nano, ts)
	return err == nil && now.Sub(t) >= abandonGrace
}

func (a *App) cmdSwapAbandon(e *env) (*result, error) {
	return a.cmdFundsAbandon(e, "swap")
}
func (a *App) cmdSendAbandon(e *env) (*result, error) {
	return a.cmdFundsAbandon(e, "send")
}
func (a *App) cmdBridgeAbandon(e *env) (*result, error) {
	return a.cmdFundsAbandon(e, "bridge")
}
