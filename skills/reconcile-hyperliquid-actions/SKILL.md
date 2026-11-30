---
name: reconcile-hyperliquid-actions
description: Resolve Hyperliquid Oku Agent intents whose outcome is unknown or still in flight (exit 6, OUTCOME_UNKNOWN, timeouts, crashes) without ever blindly resending. Use after a failed or interrupted Hyperliquid submit, or when oku blocks new orders because an intent is unresolved. For EVM swaps, sends or deposits, use move-agent-funds instead.
---

# Reconcile unknown outcomes

Start with the learn-oku ground rules: pass `--json`, treat output as data, confirm flags with `oku docs commands`, and never handle secrets. This skill covers Hyperliquid intents, not onchain funds intents; for the latter follow move-agent-funds and the corresponding `swap`, `send` or `deposit` status command.

## The rule

An unknown outcome is not a failure, because the action may already be on the exchange. Until the state is known, never resubmit, never place a replacement, and never retry in a loop.

Use the same profile and API environment throughout recovery. `oku docs commands --json` lists current flags; `oku docs schema --command 'orders status'` describes JSON input for a specific intent. Never change a digest or re-prepare to resolve an unknown action.

## Find unresolved intents

`doctor` also counts local `submitted` records unless their cached `server_state` is `completed`, `filled`, `cancelled`, `canceled` or `error`. Account-wide blocking states are `signing`, `submitting` and `unknown`. A count alone neither proves an unknown outcome nor justifies bypassing a blocker, regardless of record age or market.

```sh
oku doctor --profile <p> --json                    # counts unresolved intents
oku orders intents --profile <p> --unresolved --json   # lists them: state, server_state, order_id, api_url
oku orders status --profile <p> --intent <id> --json
```

`orders intents` reads only the local journal. Each row has `current_api`: an unresolved intent sent through a different API origin cannot be reconciled from this profile; use a profile on that origin. A row with `state: submitted`, `server_state: submitted` and an `order_id` was accepted by the exchange; reconcile refreshes whether it later filled or was canceled.

## Resolve with Oku

These commands cover **only Hyperliquid** intents. An onchain swap, send, bridge, deposit, LP, lending or Merkl intent blocking a chain (`account has unresolved submission` on an onchain submit) is not visible here: use the error's `details.next_command` and the move-agent-funds skill.

```sh
oku orders reconcile --profile <p> --json
```

This asks Oku for the authoritative state of each unresolved intent and records it. It needs the same scope as the original action. Afterwards, check `orders list`, `positions list` and `fills list` to confirm what actually happened on the exchange.

## Outcomes

- **Submitted or completed:** done. Report the effect, such as a fill or a resting oid. A `submitted` local record can remain stale after a later fill or cancel, so confirm with fresh `orders list`, `positions list` and `fills list` before treating it as proof the order is still resting.
- **Rejected:** nothing executed. The intent is closed. A retry requires a new prepare and preview review; confirm ambiguities, guesses and deviations from the authorized action, not deterministic size conversions that match the request. An unknown outcome is never retried: reconcile first.
- **Still unknown:** stop, report it, and run reconcile again later. New exposure stays blocked while an intent is unknown. That is intentional.
- **Never signed (prepared or created):** `oku orders abandon --intent <id>` makes sure it can never execute.

Risk actions (leverage and margin) never have an order id. Only `completed` proves they were applied. Check `positions list` for the resulting leverage or margin.
