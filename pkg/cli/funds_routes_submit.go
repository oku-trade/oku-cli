package cli

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"
	"time"

	v1 "github.com/oku-trade/oku-cli/pkg/gen/gfxcafe/oku/account/v1"
	v2 "github.com/oku-trade/oku-cli/pkg/gen/gfxcafe/oku/account/v2"
	"github.com/oku-trade/oku-cli/pkg/journal"
	"github.com/oku-trade/oku-cli/pkg/onchain"
	"github.com/oku-trade/oku-cli/pkg/output"
)

func (a *App) cmdRouteSubmit(e *env, kind string) (*result, error) {
	if str(e, "intent") == "" || str(e, "digest") == "" {
		return nil, output.Errorf(output.CodeUsage, "--intent and --digest required")
	}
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
	e.setTelemetryRoute(r.Route)
	if r.Kind != kind || !strings.EqualFold(r.Sender, w.agent) || r.Digest != str(e, "digest") || r.State != "prepared" && !(r.State == "sending" && r.ExecutionMode == "sequential" && r.StepIndex > 0 && !r.StepInFlight) {
		return nil, output.Errorf(output.CodeIntentState, "intent, agent, digest or prepared state mismatch; never retry an unresolved submission")
	}
	if isHyperliquidBridge2(r.Recipient) {
		return nil, output.Errorf(output.CodePayloadMismatch, "recipient cannot be the Hyperliquid deposit contract")
	}
	expires, err := time.Parse(time.RFC3339Nano, r.ExpiresAt)
	if r.State == "prepared" && (err != nil || !a.Now().Before(expires)) {
		return nil, output.Errorf(output.CodeIntentState, "quote expired; prepare a new intent")
	}
	unlock, err := j.LockChain(w.agent, r.ChainID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	r, err = j.GetOnchain(r.ID)
	if err != nil {
		return nil, err
	}
	if r.Kind != kind || !strings.EqualFold(r.Sender, w.agent) || r.Digest != str(e, "digest") || r.State != "prepared" && !(r.State == "sending" && r.ExecutionMode == "sequential" && r.StepIndex > 0 && !r.StepInFlight) {
		return nil, output.Errorf(output.CodeIntentState, "intent changed while waiting for chain lock")
	}
	if r.State == "sending" {
		return a.resumeRouteSequential(e, w, j, r)
	}
	s, err := e.unlock(w.profile, "")
	if err != nil {
		return nil, err
	}
	c := e.client(w.profile)
	s.apply(c)
	ctx, cancel := e.requestCtx()
	defer cancel()
	var info v2.GetExecutionInfoResponse
	var approvals []*v2.ApprovalPayloadV2
	var signing *v2.SigningRequest
	var min string
	if kind == "swap" {
		var selected v2.SwapUpdateQuoteSelectResponse
		if err = c.Swap(ctx, "UpdateQuoteSelect", &v2.SwapUpdateQuoteSelectRequest{OrderId: r.OrderID, Router: r.Route, QuoteId: r.QuoteID}, &selected, true); err != nil {
			return nil, apiError(err, "UpdateQuoteSelect")
		}
		if selected.QuoteId != r.QuoteID || selected.Router != r.Route {
			return nil, output.Errorf(output.CodePayloadMismatch, "selected swap quote changed")
		}
		var confirmed v2.SwapConfirmQuoteSelectResponse
		if err = c.Swap(ctx, "ConfirmQuoteSelect", &v2.SwapConfirmQuoteSelectRequest{OrderId: r.OrderID, Router: r.Route, QuoteId: r.QuoteID}, &confirmed, true); err != nil {
			return nil, apiError(err, "ConfirmQuoteSelect")
		}
		// Re-read the selected quote through GetQuotes. The backend's single-router
		// GetQuote decodes the Temporal query result into the wrong type and 500s.
		var fetched v2.SwapGetQuotesResponse
		if err = c.Swap(ctx, "GetQuotes", &v2.SwapGetQuotesRequest{OrderId: r.OrderID}, &fetched, true); err != nil {
			return nil, apiError(err, "GetQuotes")
		}
		var quote *v2.SimpleSwapQuote
		for _, entry := range fetched.Quotes {
			if entry != nil && entry.QuoteId == r.QuoteID && entry.Router == r.Route {
				quote = entry.Quote
			}
		}
		if quote == nil || quote.IntentBased != r.Intent || !r.Intent && (quote.Simulation != nil && quote.Simulation.Error != "" || len(quote.SigningRequest.GetTypedData()) > 0) {
			return nil, output.Errorf(output.CodePayloadMismatch, "unsupported changed quote")
		}
		if r.Intent {
			if quote.ChainId != int32(r.ChainID) || !quote.IsExactIn || quote.InAmountRaw != r.Amount || quote.MinAmountOutRaw != r.MinOut || quote.InToken == nil || quote.OutToken == nil || !strings.EqualFold(quote.InToken.Address, r.Token) || !strings.EqualFold(quote.OutToken.Address, r.OutToken) {
				return nil, output.Errorf(output.CodePayloadMismatch, "selected intent economics changed")
			}
			signing = quote.SigningRequest
		} else if quote.Simulation != nil {
			if _, e := positiveRaw(quote.Simulation.AmountOutRaw); e != nil {
				return nil, output.Errorf(output.CodePayloadMismatch, "swap quote simulation has no successful output")
			}
		}
		min = quote.MinAmountOutRaw
		if !r.Intent && min == "" {
			derived, e := swapMinOut(quote, 30_000)
			if e != nil {
				return nil, output.Wrap(output.CodePayloadMismatch, e, "swap quote minimum output")
			}
			min = derived.String()
		}
		approvals = quote.ApprovalsV2
		if !r.Intent {
			err = c.Swap(ctx, "GetExecutionInfo", &v2.GetExecutionInfoRequest{OrderId: r.OrderID, QuoteId: r.QuoteID, Request: &v2.ExecutionRequest{SigningRequest: quote.SigningRequest}}, &info, true)
		}
	} else {
		var selected v2.BridgeUpdateQuoteSelectResponse
		if err = c.Bridge(ctx, "UpdateQuoteSelect", &v2.BridgeUpdateQuoteSelectRequest{OrderId: r.OrderID, Bridge: r.Route, QuoteId: r.QuoteID}, &selected, true); err != nil {
			return nil, apiError(err, "UpdateQuoteSelect")
		}
		if selected.QuoteId != r.QuoteID || selected.Bridge != r.Route {
			return nil, output.Errorf(output.CodePayloadMismatch, "selected bridge quote changed")
		}
		var confirmed v2.BridgeConfirmQuoteSelectResponse
		if err = c.Bridge(ctx, "ConfirmQuoteSelect", &v2.BridgeConfirmQuoteSelectRequest{OrderId: r.OrderID, Bridge: r.Route, QuoteId: r.QuoteID}, &confirmed, true); err != nil {
			return nil, apiError(err, "ConfirmQuoteSelect")
		}
		var fetched v2.BridgeGetQuotesResponse
		if err = c.Bridge(ctx, "GetQuotes", &v2.BridgeGetQuotesRequest{OrderId: r.OrderID, Generation: r.Generation}, &fetched, true); err != nil {
			return nil, apiError(err, "GetQuotes")
		}
		var quote *v2.BridgeQuote
		for _, entry := range fetched.Quotes {
			if entry != nil && entry.QuoteId == r.QuoteID && entry.Bridge == r.Route {
				quote = entry.Quote
			}
		}
		if quote == nil || quote.IntentBased != r.Intent || !r.Intent && len(quote.SigningRequest.GetTypedData()) > 0 {
			return nil, output.Errorf(output.CodePayloadMismatch, "selected bridge quote is unavailable or requires typed-data signing")
		}
		approvals = quote.Approvals
		if r.Intent {
			if quote.InChainId != int32(r.ChainID) || quote.OutChainId != int32(r.OutChain) || quote.InToken == nil || quote.OutToken == nil || !bridgeTokenMatches(quote.InToken.Address, r.Token) || !bridgeTokenMatches(quote.OutToken.Address, r.OutToken) {
				return nil, output.Errorf(output.CodePayloadMismatch, "selected bridge intent changed")
			}
			signing = quote.SigningRequest
		} else {
			err = c.Bridge(ctx, "GetExecutionInfo", &v2.GetExecutionInfoRequest{OrderId: r.OrderID, QuoteId: r.QuoteID, Request: &v2.ExecutionRequest{}}, &info, true)
		}
	}
	if err != nil {
		return nil, apiError(err, "GetExecutionInfo")
	}
	var templates []journal.OnchainTemplate
	if r.Intent {
		templates, err = intentApprovals(ctx, a.httpRPC(), r.ChainID, w.agent, r.Token, approvals)
	} else if kind == "bridge" {
		if !bridgeInfo(info.Info) || !onchain.ValidAddress(routeTarget(info.Info)) {
			return nil, output.Errorf(output.CodePayloadMismatch, "refusing unverified bridge execution target or shape")
		}
		templates, err = backendBridgeExecution(r.ChainID, info.Info, approvals)
	} else {
		templates, err = verifyExecution(r.OnchainIntent, min, info.Info, approvals)
	}
	if err != nil {
		return nil, output.Wrap(output.CodePayloadMismatch, err, "refusing unverified execution")
	}
	if kind == "swap" && !r.Intent {
		// Swaps retain their independent deployed OkuRouter check.
		if hasCode, cerr := (a.httpRPC()).HasCode(ctx, r.ChainID, r.Target); cerr != nil {
			return nil, output.Wrap(output.CodeUpstream, cerr, "route target code check")
		} else if !hasCode {
			return nil, output.Errorf(output.CodePayloadMismatch, "no OkuRouter contract at %s on chain %d", r.Target, r.ChainID)
		}
	}
	rpc := a.httpRPC()
	batchAllowed := false
	if !r.Intent && len(templates) > 1 {
		batchAllowed, err = onchain.BatchAllowed(ctx, rpc, r.ChainID, w.agent)
		if err != nil {
			return nil, output.Wrap(output.CodeUpstream, err, "execution capability check")
		}
		templates, err = prependZeroResetApproval(ctx, rpc, r.ChainID, w.agent, templates, batchAllowed)
		if err != nil {
			return nil, output.Wrap(output.CodeUpstream, err, "allowance check")
		}
	}
	pc, err := e.privyClient(w.profile)
	if err != nil {
		return nil, err
	}
	_, sec, err := e.loadCredential(w.profile.Name)
	if err != nil {
		return nil, err
	}
	ps, err := pc.Authenticate(ctx, sec.AccessToken)
	if err != nil {
		return nil, output.Wrap(output.CodeAuthRequired, err, "Privy authentication")
	}
	bound := false
	for _, wallet := range ps.Wallets() {
		if wallet.ID == s.md.PrivyWalletID && strings.EqualFold(wallet.Address, w.agent) && wallet.ChainType == "ethereum" {
			bound = true
		}
	}
	if !bound {
		return nil, output.Errorf(output.CodeSignerUnavailable, "authenticated Privy wallet differs from agent")
	}
	if r.Intent {
		return a.submitSignedIntent(e, kind, r, j, c, ps, s.md.PrivyWalletID, signing, templates)
	}
	preparedDigest := r.Digest
	finalDigest, err := j.BindOnchainExecution(r.ID, r.Digest, templates)
	if err != nil {
		return nil, output.Wrap(output.CodeIntentState, err, "binding verified execution")
	}
	if err = j.BeginOnchain(r.ID, finalDigest, w.agent); err != nil {
		if errors.Is(err, journal.ErrUnresolved) {
			return nil, onchainBlocked(err)
		}
		return nil, output.Wrap(output.CodeIntentState, err, "starting onchain intent")
	}
	executing := r.OnchainIntent
	executing.Templates = templates
	// Broadcasting and confirming several transactions outlives the per-request
	// timeout; individual RPC and Privy calls keep their own HTTP timeouts.
	execCtx, execCancel := context.WithTimeout(e.ctx, a.execBudget(r.ChainID, len(templates)))
	defer execCancel()
	executor := onchain.Executor{Getenv: a.Getenv, RPC: rpc, Sender: ps, Journal: j, WalletID: s.md.PrivyWalletID}
	mode := "sequential"
	if len(executing.Templates) > 1 {
		if batchAllowed {
			mode = "batch"
		}
		if err = j.SetExecutionMode(r.ID, mode); err == nil {
			if batchAllowed {
				err = executor.ExecuteBatch(execCtx, executing, ps, rpc)
			} else {
				err = executor.ExecuteSequential(execCtx, executing, 0)
			}
		}
	} else {
		err = j.SetExecutionMode(r.ID, mode)
		if err != nil {
			return nil, executionError(err, kind, r.ChainID, r.Token)
		}
		err = executor.Execute(execCtx, executing)
	}
	if err != nil {
		return nil, routeExecutionError(err, kind, r.ChainID, r.Token, r.Route)
	}
	r, err = j.GetOnchain(r.ID)
	if err != nil {
		return nil, err
	}
	r = a.recordSwapFill(e, j, r)
	if len(r.Hashes) > 0 {
		req := &v2.FinishRequest{OrderId: r.OrderID, TxHash: r.Hashes[len(r.Hashes)-1]}
		var finished v2.FinishResponse
		if kind == "swap" {
			err = c.Swap(execCtx, "Finish", req, &finished, true)
		} else {
			err = c.Bridge(execCtx, "Finish", req, &finished, true)
		}
		_ = err // confirmed source hash is durable; status may reconcile backend separately.
	}
	return submittedRecord(r, preparedDigest), nil
}

// prependZeroResetApproval checks whether a single ERC-20 approval preceding a
// trade would overwrite a nonzero existing allowance. Tokens like Ethereum USDT
// revert approve(spender, amount) for ANY nonzero allowance unless it is first
// reset to zero. In batch mode, ExecuteBatch always executes the approval call,
// so any allowance > 0 (including allowance >= amount) gets a preceding
// approve(spender, 0). In sequential mode, ExecuteSequential skips covered
// approvals (allowance >= amount), so only partial allowances (0 < allowance <
// amount) need a preceding reset.
func prependZeroResetApproval(ctx context.Context, rpc onchain.HTTPRPC, chain uint64, owner string, templates []journal.OnchainTemplate, batchMode bool) ([]journal.OnchainTemplate, error) {
	if len(templates) != 2 {
		return templates, nil
	}
	ap := templates[0]
	if !onchain.ValidAddress(ap.To) || len(ap.Data) != 138 || !strings.HasPrefix(strings.ToLower(ap.Data), "0x095ea7b3") {
		return templates, nil
	}
	rawArgs, err := hex.DecodeString(ap.Data[10:])
	if err != nil || len(rawArgs) != 64 {
		return templates, nil
	}
	spender := "0x" + ap.Data[34:74]
	if !onchain.ValidAddress(spender) {
		return templates, nil
	}
	amount := new(big.Int).SetBytes(rawArgs[32:64])
	if amount.Sign() <= 0 {
		return templates, nil
	}
	allowanceData := "0xdd62ed3e" + strings.Repeat("0", 24) + strings.ToLower(owner[2:]) + strings.Repeat("0", 24) + strings.ToLower(spender[2:])
	allowance, err := rpc.Call(ctx, chain, ap.To, allowanceData)
	if err != nil {
		return nil, err
	}
	if allowance.Sign() <= 0 || (!batchMode && allowance.Cmp(amount) >= 0) {
		return templates, nil
	}
	resetData := "0x095ea7b3" + strings.Repeat("0", 24) + strings.ToLower(spender[2:]) + strings.Repeat("0", 64)
	reset := journal.OnchainTemplate{ChainID: chain, To: ap.To, Value: "0x0", Data: resetData}
	if ap.Token != "" {
		reset.Token = ap.Token
		reset.Amount = "0x0"
	}
	return append([]journal.OnchainTemplate{reset}, templates...), nil
}

// A confirmed first step is a durable resume boundary. Reuse the sealed
// calldata and digest, never fetch a new quote or repeat the approval.
func (a *App) resumeRouteSequential(e *env, w *resolvedWallet, j *journal.Journal, r *journal.OnchainRecord) (*result, error) {
	s, err := e.unlock(w.profile, "")
	if err != nil {
		return nil, err
	}
	pc, err := e.privyClient(w.profile)
	if err != nil {
		return nil, err
	}
	_, sec, err := e.loadCredential(w.profile.Name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(e.ctx, a.execBudget(r.ChainID, len(r.Templates)-r.StepIndex))
	defer cancel()
	ps, err := pc.Authenticate(ctx, sec.AccessToken)
	if err != nil {
		return nil, output.Wrap(output.CodeAuthRequired, err, "Privy authentication")
	}
	bound := false
	for _, wallet := range ps.Wallets() {
		if wallet.ID == s.md.PrivyWalletID && strings.EqualFold(wallet.Address, w.agent) && wallet.ChainType == "ethereum" {
			bound = true
		}
	}
	if !bound {
		return nil, output.Errorf(output.CodeSignerUnavailable, "authenticated Privy wallet differs from agent")
	}
	rpc := a.httpRPC()
	x := onchain.Executor{Getenv: a.Getenv, RPC: rpc, Sender: ps, Journal: j, WalletID: s.md.PrivyWalletID}
	if err := x.ExecuteSequential(ctx, r.OnchainIntent, r.StepIndex); err != nil {
		return nil, routeExecutionError(err, r.Kind, r.ChainID, r.Token, r.Route)
	}
	r, err = j.GetOnchain(r.ID)
	if err != nil {
		return nil, err
	}
	r = a.recordSwapFill(e, j, r)
	return submittedRecord(r, ""), nil
}

// submittedRecord reports both digests: the one the user approved at prepare
// and the execution digest after submit bound the verified calldata.
func submittedRecord(r *journal.OnchainRecord, preparedDigest string) *result {
	res := &result{human: func(w io.Writer) {
		fmt.Fprintf(w, "%s intent %s: %s on chain %d -> %s; minimum output %s\nApproved digest: %s\nExecution digest: %s (bound verified calldata)\nState: %s\n", r.Kind, r.ID, r.Amount, r.ChainID, r.Recipient, r.MinOut, preparedDigest, r.Digest, r.State)
	}}
	res.data = struct {
		*journal.OnchainRecord
		PreparedDigest  string `json:"prepared_digest"`
		ExecutionDigest string `json:"execution_digest"`
		DigestNote      string `json:"digest_note,omitempty"`
	}{r, preparedDigest, r.Digest, "submit binds the verified execution calldata into the intent, so execution_digest differs from the prepared digest you approved"}
	return res
}
func (a *App) cmdSwapSubmit(e *env) (*result, error)   { return a.cmdRouteSubmit(e, "swap") }
func (a *App) cmdBridgeSubmit(e *env) (*result, error) { return a.cmdRouteSubmit(e, "bridge") }
func (a *App) cmdRouteStatus(e *env, kind string) (*result, error) {
	if id := str(e, "intent"); id != "" {
		w, err := agentWalletMetadata(e)
		if err != nil {
			return nil, err
		}
		j, err := openJournal(w.profile)
		if err != nil {
			return nil, err
		}
		r, getErr := j.GetOnchain(id)
		defer j.Close()
		if getErr != nil {
			return nil, output.Wrap(output.CodeNotFound, getErr, "intent")
		}
		e.setTelemetryRoute(r.Route)
		if r.Intent {
			if r.Kind != kind || !strings.EqualFold(r.Sender, w.agent) {
				return nil, output.Errorf(output.CodeNotFound, "intent not found")
			}
			return a.intentRouteStatus(e, w, r)
		}
		if advanced, err := a.advanceRecordStep(e, j, r); err != nil {
			return nil, err
		} else if advanced != nil {
			if advanced = a.recordSwapFill(e, j, advanced); advanced.State == "sending" {
				return fundsResult(advanced), nil
			}
		}
	}
	status, err := a.cmdFundsStatus(e, kind)
	if err != nil {
		return nil, err
	}
	record, ok := status.data.(*journal.OnchainRecord)
	if !ok || record.OrderID == "" {
		return nil, output.Errorf(output.CodeIntentConflict, "missing backend order")
	}
	w, err := agentWalletMetadata(e)
	if err != nil {
		return nil, err
	}
	ctx, cancel := e.requestCtx()
	defer cancel()
	client := e.client(w.profile)
	var backend v2.PingResponse
	if kind == "swap" {
		err = client.Swap(ctx, "Ping", &v2.PingRequest{OrderId: record.OrderID}, &backend, false)
	} else {
		err = client.Bridge(ctx, "Ping", &v2.PingRequest{OrderId: record.OrderID}, &backend, false)
	}
	if err != nil {
		return nil, apiError(err, "order status")
	}
	if backend.OrderId != record.OrderID {
		return nil, output.Errorf(output.CodePayloadMismatch, "backend order ID differs")
	}
	if kind == "swap" {
		return &result{data: map[string]any{"source": record, "backend": &backend, "destination_settled": false, "settlement_note": "backend order status is informational; verify destination-chain receipt or balance independently"}, human: func(out io.Writer) {
			fmt.Fprintf(out, "%s source: %s; backend: %s (%s); order: %s\n", kind, record.State, backend.Status, backend.Stage, record.OrderID)
		}}, nil
	}
	// Destination delivery comes only from Oku's bridge order history, for
	// every bridge (the same source as the web app's bridge history).
	fill := destinationFill{Status: "unknown"}
	claimRequired := false
	var history v1.OrderHistoryResponse
	if session, unlockErr := e.unlock(w.profile, ""); unlockErr == nil {
		session.apply(client)
	}
	if client.History(ctx, &v1.OrderHistoryRequest{WalletAddr: w.agent, Types: []string{"bridge"}, MaxEntries: 1000}, &history) == nil {
		if trade := bridgeTrade(&history, record.OrderID); trade != nil {
			fill = historyFill(trade)
			claimRequired = trade.Status == v1.OrderStatus_ORDER_STATUS_AWAITING_CLAIM
		}
	}
	claimHint := ""
	if claimRequired {
		claimHint = "run oku bridge claim --intent " + record.ID
	}
	return &result{data: map[string]any{"source": record, "backend": &backend, "destination_fill": fill, "destination_settled": fill.Status == "filled", "settlement_note": "destination status comes from Oku order history; verify the destination receipt or balance for high-value transfers", "claim_required": claimRequired, "claim_hint": claimHint}, human: func(out io.Writer) {
		stage := ""
		if backend.Stage != "" {
			stage = " (" + backend.Stage + ")"
		}
		fmt.Fprintf(out, "%s source: %s; backend: %s%s; order: %s; destination: %s", kind, record.State, backend.Status, stage, record.OrderID, fill.Status)
		if fill.FillTx != "" {
			fmt.Fprintf(out, " %s", fill.FillTx)
		}
		fmt.Fprintln(out)
		if claimRequired {
			fmt.Fprintln(out, claimHint)
		}
	}}, nil
}

// historyFill maps an Oku bridge order history entry to destination status:
// filled (with the destination tx when known), awaiting_claim, refunded,
// failed, expired or pending.
func historyFill(trade *v1.OrderTrade) destinationFill {
	f := destinationFill{Status: "pending", FillTx: trade.DstTxHash}
	switch trade.Status {
	case v1.OrderStatus_ORDER_STATUS_COMPLETED, v1.OrderStatus_ORDER_STATUS_VERIFIED:
		f.Status = "filled"
	case v1.OrderStatus_ORDER_STATUS_AWAITING_CLAIM:
		f.Status = "awaiting_claim"
	case v1.OrderStatus_ORDER_STATUS_REFUNDED:
		f.Status = "refunded"
	case v1.OrderStatus_ORDER_STATUS_FAILED, v1.OrderStatus_ORDER_STATUS_ERRORED, v1.OrderStatus_ORDER_STATUS_CANCELED:
		f.Status = "failed"
	case v1.OrderStatus_ORDER_STATUS_EXPIRED:
		f.Status = "expired"
	}
	if f.Status == "pending" && trade.DstTxHash != "" {
		f.Status = "filled"
	}
	return f
}
func (a *App) cmdSwapStatus(e *env) (*result, error) { return a.cmdRouteStatus(e, "swap") }
func (a *App) cmdBridgeStatus(e *env) (*result, error) {
	if e.cmd.Bool("all") || str(e, "intent") == "" {
		return a.cmdBridgeStatusAll(e)
	}
	return a.cmdRouteStatus(e, "bridge")
}

type destinationFill struct {
	Status string `json:"status"`
	FillTx string `json:"fill_tx,omitempty"`
}
