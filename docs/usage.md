# Usage

## Agent wallet funds

The agent wallet has its own balances and native gas. Each chain uses the public default RPC from the chain-config package unless you run `oku rpc set CHAIN_ID URL` (or set `OKU_RPC_URL_<CHAINID>`, which overrides it) to point at an RPC you trust. See "Chain RPC" below. Review each prepared digest before submitting:

```sh
oku wallet balances --chain 42161
oku wallet fund --chain 42161 --token native --amount 0.01 # payment link, no signing
oku swap quote --chain 42161 --from USDC --to WETH --amount 1
oku swap prepare --chain 42161 --from USDC --to WETH --amount 1
oku swap submit --intent ID --digest SHA
oku swap status --intent ID
oku swap orders create --chain 42161 --token TOKEN --all --stop-loss-pct 20
oku swap orders watch # exits only fire while the watcher runs
oku swap pnl
```

Swap and bridge routes may use a transaction or a solver intent. `submitted` is not a fill. Check `swap status` or `bridge status` for execution, expiry or refund. Transaction swap approvals may use an atomic batch on supported chains or sequential transactions elsewhere. An approval can confirm without the trade on a sequential chain. `send` moves agent funds to the master by default. `deposit prepare` moves Arbitrum USDC to the master, which then deposits to Hyperliquid itself. Never send agent USDC directly to the Hyperliquid bridge. For `OUTCOME_UNKNOWN`, use `status` or `reconcile`, never resubmit. See [security](security.md).

### Multi-step source execution

Approve plus trade uses an atomic EIP-7702 `wallet_sendCalls` batch only when the chain supports 7702 and Privy's Kernel delegate has code on that chain. Otherwise it uses ordinary sequential transactions: exact-amount approve, wait for confirmations, recheck allowance, then trade. **An approve can confirm without the trade** on a sequential chain. Submit JSON reports `execution_mode: batch|sequential`. `swap status --intent ID` or `bridge status --intent ID` reports `next_step` when the approve is confirmed but the trade was not sent. Submit the sealed execution digest again to resume only the trade; never retry an ambiguous broadcast. The Privy Kernel implementation address used for authorization is `0xd6CEDDe84be40893d153Be9d467CD6aD37875b28`.

## Agent EVM transfers and master deposits

`oku wallet balances --chains 42161,8453 --tokens-file sweep.csv` reads a CSV manifest with `chain_id,token_address,amount` (optional header). Without `--chain`, `--chains` or `--all-chains`, it reads every chain listed in the CSV. Native rows use the zero address (or `0xEeee...EeE`) and are reported on the chain's native balance row, with `csv_amount` and `mismatch`. It validates and deduplicates token addresses, and reports live on-chain ERC-20 balances beside informational `csv_amount` with `mismatch` when they differ. The CSV amount is never used for spending. Without `--tokens-file`, only native balances are shown with a hint. Native balances use `eth_getBalance`; token balance, symbol and decimals are read in one Multicall3 `aggregate3` per selected chain. The manifest is the source of truth for candidate token addresses; no indexed holdings backend or log discovery is used. Use `--chains 42161,8453`, or `--all-chains` for every active Oku chain. Each chain is read independently: a chain that fails or has no RPC endpoint is listed under `errors` (`chain`, `code` of `NO_RPC` or `UPSTREAM_ERROR`, `message`) and left out of `chains` and `native`, while the other chains are still returned. The command fails only when no chain can be read. `send prepare`, `swap quote`/`prepare`, and `bridge quote`/`prepare` accept `--amount max` or `--amount all`, resolving from the latest onchain balance. Everywhere a token is accepted (`--from`, `--to`, `--token`, CSV rows), `native`, the zero address and the EIP-7528 `0xEeeeeEeeeEeEeeEeEeEeeEEEeeeeEeeeeeeeEEeE` all mean the native asset, and native is sent to the backend as the zero address. Native inputs reserve gas using RPC gas-price and gas-limit estimates (floored at an 800k-gas route budget for swap and bridge) with a 1.5x buffer and L2 margin; `--gas-reserve` overrides that estimate. For swap and bridge, executable calldata is unavailable before the quote, so this preliminary estimate models a zero-value transfer and cannot guarantee route execution fees; use a larger explicit reserve for complex routes. Full-balance transfers can leave dust or fail for fee-on-transfer or rebasing tokens. Quotes may change before preparation or execution; route slippage remains capped at 300 bps. Swap quotes report `loss_bps` (priced market loss excluding the Oku fee), `high_impact` and `no_simulation`. `swap prepare` refuses when `loss_bps` exceeds `--max-loss-bps` (default 500), unless you pass `--allow-high-impact` after reviewing the quote. Small chains with thin pools or stale oracles often trip this. Only losses count: a quote priced above its input never trips it. Routes whose market returns no simulation are accepted: min-out is derived from the quoted output and slippage and is enforced by the swap calldata, with the OkuRouter target and calldata checks unchanged. `wallet balances --stables` adds each chain's configured stablecoins from chain-config.

`oku send prepare --chain 42161 --token native --amount 0.01` prepares an agent-wallet transfer to the enrolled master by default. For ERC-20 use `--token TOKEN_ADDRESS`; specify `--to RECIPIENT_ADDRESS` explicitly to send elsewhere. Review the returned recipient, amount, chain, calldata and digest, then run `oku send submit --intent ID --digest SHA`. Use `oku send status --intent ID` to check a receipt. Chains fall back to the chain-config default RPC; override it with `oku rpc set` or `OKU_RPC_URL_<CHAINID>`. Keep native gas (e.g. ETH on Arbitrum) in the agent wallet for sends and swaps.

`oku deposit prepare --amount 10` prepares **only** an Arbitrum native-USDC transfer from the agent to the profile master EOA. After reviewing it, run `oku deposit submit --intent ID --digest SHA` and `oku deposit status --intent ID`. This does **not** deposit into Hyperliquid. The master must deposit from its own wallet on the Oku web deposit page (`https://oku.trade/perps`). For a master-bound HyperUnit address use `oku deposit address --asset ASSET --source-chain CHAIN` and fund that address externally. Never transfer USDC from the agent to the Hyperliquid bridge: that credits the agent, not the master.

A timeout or ambiguous Privy broadcast becomes `OUTCOME_UNKNOWN`. Never repeat `submit` or prepare a replacement. Inspect `status` and the source-chain explorer. For an approval+swap batch, `oku swap status --intent ID` can locate a transaction by its recorded agent nonce even if Privy returned no onchain hash, then confirm its receipt. Alternatively, `oku swap reconcile --intent ID --tx-hash TX_HASH` verifies an independently recovered hash against the journal. An unresolved intent blocks new onchain intents for the same agent on the same chain until resolved. Different chains may proceed concurrently, and a confirmed bridge source does not block its source chain while destination delivery remains pending. The Privy OAuth `eth_sendTransaction` request uses top-level `caip2` (such as `eip155:42161`) and `params.transaction` with `chain_id`; approval+swap uses `wallet_sendCalls`.

`INSUFFICIENT_GAS`, `INSUFFICIENT_BALANCE`, or `REJECTED` with “nothing broadcast” means the preflight intent is closed. Correct the cause, then prepare a fresh intent. A post-broadcast receipt lookup error requires `status`, never resubmission.

> `oku --help`, `oku docs commands` and the [generated command reference](commands.md) describe the urfave/cli v3 command tree of the binary you run. `make docs-check` detects drift between the committed reference and the tree.

## Chain RPC

The CLI has no default RPC. Save one per chain once, or use the environment:

```sh
oku rpc set 42161 https://YOUR-RPC-HOST/PATH
oku rpc list --json
oku rpc unset 42161
```

`OKU_RPC_URL_<CHAINID>` wins over the config file, which wins over the chain-config package's default public RPC for that chain. Only a chain with none of these fails with a configuration error. `oku rpc list` and `oku doctor` show each configured chain with its source (`env` or `config`) and redact the URL to scheme and host, because RPC URLs often embed API keys. `config.json` is written with mode 0600. You can also edit it by hand. `rpc_urls` is global (not per profile), keyed by decimal chain ID, and accepts http or https URLs:

```json
{ "version": 1, "rpc_urls": { "42161": "https://YOUR-RPC-HOST/PATH" } }
```

An invalid entry makes every command fail with a config error naming the key. `OKU_RPC_CONFIRMATIONS_<CHAINID>` stays environment-only.

## Output contract

- `--json` writes exactly one JSON document to **stdout**. Diagnostics go to **stderr**.
- Envelope fields: `schema_version` (`oku.cli/v1`), `request_id`, `command`, `ok`, `data`, and `error` (`code`, `message`, `retryable`, optional `details`) or `null`.
- Quantities and prices are decimal strings.
- Perps trading supports Hyperliquid **mainnet** only; swaps, bridges and sends use `--chain`. Trading requires a profile with an account. In automation, always pass `--profile` explicitly.

### Exit codes

| Code | Meaning |
|---|---|
| 0 | ok |
| 1 | internal error |
| 2 | usage error |
| 3 | auth (missing/locked/revoked credentials, or missing scope) |
| 4 | not found |
| 5 | upstream (Oku/exchange) error |
| 6 | `OUTCOME_UNKNOWN`: reconcile, do not resubmit |
| 7 | conflict / rejected |

## Credentials

- **Linux (default):** a plain JSON file at `~/.config/oku/credentials/privy/<profile>.json`, mode 0600, readable only by your user. There is no passphrase, so agents, MCP and scripts can use it as soon as you log in. Like an SSH key without a passphrase, anyone who can read the file can act as your agent until you revoke it.
- **Linux, opt-in desktop keyring:** `oku auth login --credential-store keyring` (or `OKU_CREDENTIAL_STORE=keyring`) stores the credential in the freedesktop Secret Service (GNOME Keyring, KWallet, KeePassXC) instead, encrypted at rest with your login password. The choice is saved per profile. Move an existing profile with `oku auth migrate --to keyring` or back with `--to file`. If the keyring is unavailable the command fails; it never falls back to the file.
- **macOS:** the native Keychain. Official macOS builds need CGO and are built natively.

  If the login Keychain is locked, an interactive command can invoke `security unlock-keychain` to ask for the password in the user's own terminal, then retry once. After a binary update, macOS may ask whether the new binary can use the credential. Choose **Always Allow** to trust that binary. For headless, `--json`, MCP and Service calls there is no prompt: `KEYCHAIN_LOCKED`, `KEYCHAIN_ACCESS_DENIED` and `KEYCHAIN_CANCELED` are distinct JSON errors (exit 3). Run `oku auth status --verify` in a graphical terminal to approve an updated binary, or unlock in the user's terminal with `security unlock-keychain ~/Library/Keychains/login.keychain-db`. `oku doctor` diagnoses access without prompting. In SSH without a GUI, approve the new binary in a local graphical session first. macOS cannot migrate credentials to the Linux file store.
- **Upgrading from a passphrase-protected credential:** older releases encrypted the Linux file with a passphrase. Commands now refuse that file with `AUTH_REQUIRED` and ask you to run `oku auth unlock` once in your own terminal. It asks for the old passphrase (or reads `OKU_PASSPHRASE_FILE`), converts the file in place and never asks again. Afterwards you can delete the passphrase file. `oku auth logout` also works on an unconverted file but cannot revoke its session or grant.
- See [security](security.md#credential-storage).

## Global flags

- `--profile NAME`: defaults to `$OKU_PROFILE` or the config default.
- `--network NAME`: only `mainnet` is supported, and it is checked against the profile.
- `--account 0x..`: for read commands.
- `--json`.
- `--timeout DUR`: default 15s, max 2m.
- `--input FILE`: one JSON object of command-specific long options, or `-` for stdin.

## JSON input

Discover the exact keys and JSON types with `oku docs commands --json`. Read the draft 2020-12 schema with `oku docs schema --command 'orders prepare'`; `oku docs schema --all --json` returns every command schema. These schemas are generated from the same flag declarations used by the CLI, and MCP serves them as `oku://schemas/<command-path-dashed>` resources.

```sh
cat > order.json <<'JSON'
{"market":"BTC","side":"buy","type":"limit","size":"0.0002","price":"60000","tif":"gtc"}
JSON
oku orders prepare --input order.json --json
oku orders prepare --input - --json <<'JSON'
{"market":"BTC","side":"buy","type":"limit","size":"0.0002","price":"60000"}
JSON
```

Only command-specific options belong in the object, without `--`. Keep `--profile`, `--json`, and other globals as flags. Positional arguments such as `COIN` stay on the command line (`oku markets funding BTC --input -`); command flags may not accompany `--input`. Unknown keys, wrong types, trailing values, and inputs over 1 MiB fail with USAGE. Commands without flags and interactive login/logout do not accept it. `drafts repair --stdin` cannot share stdin with `--input -`.

Global flags work before or after a command. Use `--` to end flag parsing.

## Built-in documentation (offline)

These documents are embedded in the binary. Commands and docs need no network access, credentials or config:

```sh
oku docs list                       # names include agents, architecture, commands, install, security, telemetry, usage
oku docs show security
oku docs search leverage [--limit N]  # default 50, 0 = unlimited
oku docs commands                   # one line per command of this binary
oku docs commands --markdown        # full reference; identical to docs/commands.md
```

## Shell completion

Completion scripts are available without credentials or network access. Generate one with `oku completion bash`, `oku completion zsh`, or `oku completion fish`.

- Zsh and fish scripts use urfave/cli generation.
- Bash uses a safe array-based wrapper around urfave/cli's candidate protocol, because the stock bash template evaluates user input.
- The scripts call `oku --generate-shell-completion` when completing. This only lists command names and flags, and never runs auth, order or read handlers.
- Nothing edits your shell startup files automatically.

For the current shell session (with `oku` on `$PATH`), enable zsh's `compinit` first:

```sh
# bash
source <(oku completion bash)
# zsh
autoload -Uz compinit && compinit
source <(oku completion zsh)
# fish
oku completion fish | source
```

To make completion persistent, save the output and source it from a shell startup file yourself.

## Commands

See [the generated reference](commands.md) for every command and flag. Common examples:

```sh
oku version
oku doctor
oku config path | config show          # no secrets printed

oku auth login                          # production API by default; sign at the authorize page Privy returns
                                        # with no profiles, creates and selects profile "default"
oku auth status [--verify]
oku auth logout                         # best-effort session/grant revoke, deletes local credential

oku profiles add NAME --account 0x.. [--api-url URL] [--default]
oku profiles list | use NAME | remove NAME

oku markets list
oku markets quote COIN
oku markets funding COIN [--since 24h]
oku account summary
oku positions list
oku orders list
oku fills list

oku orders prepare --market BTC --side buy|sell --type limit|market --size <dec> \
  [--price <dec>] [--tif gtc|ioc|alo] [--slippage-bps N] [--reduce-only] \
  [--expires 5m] [--intent-id ID]
#   no exchange submission; may read current market data. Returns intent_id and digest.
#   --price for limit orders. Market orders default to --slippage-bps 50 (0.5%).
#   A market order is sent as an IOC limit at exactly the previewed worst price, so price
#   moves between prepare and submit cannot make it fail; it fills at the best available
#   price up to that bound. Bare symbols such as RKLB resolve to HIP-3 markets (xyz:RKLB).
oku orders submit --intent ID --digest SHA
oku orders status --intent ID
oku orders intents [--unresolved] [--state S] [--limit N]   # local journal only
oku orders reconcile
oku orders cancel --market COIN --order-id OID [--intent-id ID]
oku orders abandon --intent ID          # only for never-signed intents

oku skills list
oku skills install   --target jcode|claude|codex | --dir PATH [--force]
oku skills uninstall --target jcode|claude|codex | --dir PATH [--force]
```

Example error with no profile configured: `orders prepare` prints `{"ok":false,"error":{"code":"PROFILE_NOT_FOUND",...}}` and exits 2.

`--digest` binds submission to the exact prepared intent. If anything changes, prepare again. There is no per-order web approval. This is **trusted-host delegated mode** (see `security.md`).

## Leverage and isolated margin

```sh
oku positions leverage --market BTC --leverage N --mode cross|isolated [--intent-id ID] [--expires 5m]
oku positions margin   --market BTC --amount <USDC, +add / -remove, ≤6 decimals> [--intent-id ID] [--expires 5m]
oku orders submit --intent ID --digest SHA
```

Both commands only **prepare** an intent. Submission goes through `orders submit` like any other intent.

- Submission needs an active Oku session and the approved embedded Hyperliquid agent; risk changes can affect real funds.
- Leverage must be an integer from 1 to the market maximum. Isolated-only markets refuse cross mode.
- A leverage change and an order are two separate exchange actions, not one atomic trade. Only a server `completed` state counts as success.

## Draft repair (local only)

```sh
oku drafts repair --stdin < draft.json
```

This turns malformed order-draft JSON (code fences, single quotes, unquoted keys) into a strictly validated candidate. The output includes `repaired`, `candidate` and `prepare_args`.

- It does no networking, signing or journal writes, and it never prepares or submits.
- Limits: 16 KiB input, nesting depth 4, one flat object.
- It rejects duplicate keys, unknown fields, invalid decimals and missing required financial fields. It never fills in missing market, side, size, price or leverage.
- Review the candidate, then run `orders prepare` yourself. The resulting digest is what gets approved.

## Agent EVM swaps and bridges

After `oku bridge status --intent ID`, if `claim_required` is true, run `oku bridge claim --intent ID --json`. Use `oku bridge status --all --json` (or omit `--intent`) to list unsettled bridge intents, including destination status and claim intent IDs. Bridges that were only prepared, never submitted, and whose quote expired moved no funds, so they are hidden. Add `--include-expired` to show them, labeled `expired`. `claim --ready` and the per-chain gate ignore them. Use `oku bridge claim --ready --json` to process claimable bridges sequentially across destination chains; it continues after per-intent failures and never resends a recorded claim. Some Circle routes require a destination-chain claim. The CLI reads the agent wallet's bridge order history, sends the backend-provided `claimTo` and `claimCalldata` as one transaction on the destination chain, waits for confirmation, then reports the transaction to the backend. Claim calldata is trusted exactly as in the Oku web app, not independently verified. The agent must hold native gas and have an RPC configured on the destination chain (`oku rpc set` or `OKU_RPC_URL_<CHAINID>`). Claims are separately journaled and never resent: rerunning `bridge claim` after an unconfirmed claim checks its recorded transaction, confirms it and reports it to Oku.

The embedded Privy wallet is an EVM wallet, **not** the Hyperliquid master account. Use `wallet address` to confirm both addresses. `wallet balances` reads native gas and recommended token balances on the selected EVM chain. To fund the agent from an external wallet, run `oku wallet fund --chain 42161 --token native --amount 0.01` or `oku wallet fund --token usdc --no-open`. It prints an EIP-681 payment URI, terminal QR code and Oku funding page link; `--json` returns `agent`, `chain`, `token`, `amount`, `payment_uri`, and `web_url`. Omit `--amount` for an unspecified amount. The browser opens only in an interactive terminal unless `--no-open` is set; `OKU_WEB_URL` overrides the web origin. The command never signs or sends funds. On insufficient gas or token balance, ask the user to fund the agent, then prepare a fresh intent. `--chain` accepts any supported EVM chain ID (default 42161). Swaps work on any chain where Oku's swap markets are active; `swap quote` reports `REJECTED` for a chain without active markets. CoW Swap may be unavailable below about $25 notional when a flat fee applies; `--route cowswap` surfaces the backend rejection reason. When no route is eligible, `REJECTED` lists a short reason per route (for example `amount_mismatch: got X want Y`, `simulation_failed: ...`, `not_answered`) in the message and in `error.details.routes`. If the backend answered but every route was filtered, the CLI re-quotes once (`error.details.attempts`) and marks the error `retryable: true`; wait 30-60s and retry once more. Missing markets or bridges for the chain stay `retryable: false`.

```sh
oku swap quote --chain 42161 --from USDC --to WETH --amount 10 --slippage-bps 50
oku swap prepare --chain 42161 --from USDC --to WETH --amount 10
oku swap submit --intent ID --digest SHA
oku swap status --intent ID
oku swap reconcile --intent ID --tx-hash TX_HASH # only for unknown outcome with an independently recovered hash

oku bridge quote --chain 42161 --destination-chain 8453 --from USDC --to USDC --amount 10
```

Amounts are exact input decimals. The slippage default is 50 bps, maximum 300 bps. Token symbols resolve through TokenService; when ambiguous, specify an address. Swap quote and prepare default to the enrolled agent address using credential metadata without unlocking. Without enrolled credentials, a quote requires explicit `--recipient`. Quotes use the backend `GetFlowstreamQuotes` long-poll, as the web app does, and can take up to about 8 seconds to collect routes. Prepare journals a digest binding chain, OkuRouter, recipient, exact input and minimum output; the intent expires about 3 minutes after prepare, so review and submit promptly. Intent-based CoW-like swaps and Aori-like bridges are also available. Use `--route NAME` on quote or prepare to select a specific router/bridge, or `--no-intent` to exclude typed-data routes. The JSON quote and prepared journal record include `intent_based`. Intent submission signs the backend's first EIP-712 typed-data request with Privy, sends only necessary backend-provided approvals as ordinary transactions (never `wallet_sendCalls`), then relays the signed request via `GetExecutionInfo`. No onchain swap or bridge transaction is sent by the agent. The order ID in `backend_order_id` is the solver's intent ID; `submitted` means relayed, **not filled**. `swap status` and `bridge status` read Oku order history and show pending, filled, failed, expired, or refunded, including fill hashes and an explorer URL when available. A timeout during relay leaves `unknown`: never retry submit; use status to find the order. Solvers may not fill, and an order can expire or refund. Intent signing and approval calls trust the backend exactly as the web app does; unlike transaction swap routes, the CLI does not independently verify EIP-712 economic fields or route calldata. Approval spenders may be a Permit2 contract or a vault relayer. Review the route before submission.

Transaction-based swap submission still verifies the non-permit OkuRouter selector and decoded arguments, and exact-amount router approval. When approval is needed, execution is atomic only when EIP-7702 and the Privy Kernel implementation are available. Otherwise approval and trade execute sequentially, with the partial-approval risk described above. A single-step route (such as native ETH input) sends one normal transaction. Submit waits for the chain's confirmation depth (under a minute on fast L2s, several minutes on Ethereum, Polygon or BNB Chain). Routes go only to that chain's OkuRouter as listed in the shared chain-config networks package, and submit checks it has contract code. Quoted output and simulation are checked; the minimum in aggregator calldata is backend-built and not independently decoded. See security.md. Transaction-based Oku bridges support `bridge quote`, `bridge prepare --chain SOURCE --destination-chain DEST --from TOKEN --to TOKEN --amount AMOUNT`, `bridge submit --intent ID --digest SHA`, `bridge status --intent ID`, and `bridge reconcile --intent ID --tx-hash HASH`. Only source-chain RPC is required. The backend builds bridge approvals and transaction calldata; unlike transaction swaps, the CLI does not independently verify bridge economic effects, recipient, target contract or approval limit. Multiple calls use atomic `wallet_sendCalls` where available, otherwise sequential `eth_sendTransaction`; one call uses `eth_sendTransaction`. `bridge status` reports destination delivery for every bridge from Oku's order history (`filled` with the destination transaction, `awaiting_claim`, `refunded`, `failed`, `expired` or `pending`).

Unknown broadcasts must never be resubmitted. Start with `swap status --intent ID`: for an approval batch it searches by nonce and confirms by receipt even if no hash was returned. If a hash is recovered independently, use `swap reconcile --intent ID --tx-hash TX_HASH` (or `send reconcile` for a send) to match the exact journaled call(s) and wait for confirmations. Batch lookup needs historical account state and full block transactions from the user-configured RPC provider. Gas reserves include estimated gas plus 30% at the fee cap, but L2 data fees and Privy fee choices remain uncertain.

## Swap exit orders (take-profit, stop-loss, trailing stop)

`oku swap orders` adds **client-side** exits for an EVM token position held by the agent wallet. When one fires, the CLI sells the token for the chain's native asset. **Exits only fire while `oku swap orders watch` is running.** Nothing is placed with Oku, a DEX or a solver, so if the watcher is stopped, asleep, offline or out of gas, no exit happens.

```sh
oku swap orders create --chain 42161 --token 0x912CE59144191C1204E64559FE8253a0e49E6548 --all \
  --take-profit-pct 50 --stop-loss-pct 20 --trailing-stop-pct 10 [--slippage-bps 50] [--basis NATIVE]
oku swap orders list [--state active|triggered|executing|filled|failed|cancelled]
oku swap orders cancel --order ID
oku swap orders watch [--interval 15s] [--once] [--dry-run]
```

- **Order setup.** `create` needs `--amount X` or `--all` and at least one of `--take-profit-pct`, `--stop-loss-pct` or `--trailing-stop-pct`. `--all` records the current token balance as the position size. Triggers are always valued on that recorded size, but at trigger time `--all` sells the full balance then held, with the normal gas reserve and max/all handling. If the balance changed after creation, the amount sold differs from the amount valued.
- **Cost basis.** Take-profit and stop-loss are measured against the native cost of the position:
  - By default the cost comes from the same average-cost book as `oku swap pnl` (below): the agent's own journaled swaps of the token, net of tracked sells, labeled `basis_source: journal`. Swaps confirmed by this version record the amount actually received; older swaps without a recorded fill use their minimum output, which can overstate the entry price.
  - `--basis NATIVE` sets it explicitly (`basis_source: override`). It is required when the journal has no confirmed buy.
  - A trailing stop alone needs no basis. It measures from the highest value seen since the order was created (`peak_value`), which only moves up.
- **Pricing.** Each check reads oracle prices with `TokenService/GetTokenPrice`, which creates no backend state, and values the position in native as token USD price divided by native USD price. This is an oracle valuation, not an executable quote. The sell is prepared only after an exit fires.
- **Selling.** The sell goes through exactly the same path as `swap prepare` and `swap submit`: OkuRouter calldata verification, the `--max-loss-bps` high-impact refusal (default 500 bps), the 0-300 bps slippage cap, quote expiry and the per-chain lock. Intent-based routes are excluded.
- **Fast drops.** A stop is checked only once per `--interval`, against an oracle price, and the sell is a market swap. On a fast drop the price can fall well past the stop before the next check, and the sell then fills at the price available, not at the stop level. A crash that also makes the quote exceed `--max-loss-bps` is refused like any manual swap: the order stays `active` and retries every check (these refusals do not count as attempts), so it sells only once liquidity recovers or the order is cancelled. A stop-loss is not a guaranteed exit price.
- **One sell at a time.** At most one sell is in flight per check, and one watcher runs per profile. A second `watch` is refused.
- **States.** An order moves `active` -> `triggered` -> `executing` -> `filled` or `failed` (or back to `active` when nothing was signed), and records `trigger`, `last_price`, `last_value`, `peak_value` and `sell_intent_id`. `cancel` works only on `active` orders and is refused once an order has triggered.
- **Failed sells.**
  - If the sell cannot be prepared (no route, balance), or was prepared but never broadcast (for example a submit refused for gas), nothing was signed. The order returns to `active`, retries with a new sell intent ID (`ORDER-sell-N`), and fails after 3 attempts. A high-impact refusal returns the order to `active` without using an attempt.
  - A submit with an unknown outcome moves the order to `failed` with `needs_reconcile: true` and is **never retried**. Run `oku swap status --intent SELL_INTENT_ID`.
- **Watch options.**
  - `--once` runs one check and exits.
  - `--dry-run` reports prices and `would_trigger` without preparing, signing or changing the journal.
  - Without `--once`, watch logs each check to stderr and exits on Ctrl-C or when no active orders remain.
  - `--timeout` applies to each request, not the whole loop.
  - Over MCP, `swap_orders_watch` requires `once: true`. Create, cancel and watch are mutation tools; list is a read.

## Swap PnL

```sh
oku swap pnl [--chain 42161] [--token TOKEN_ADDRESS] [--json]
```

`swap pnl` reports realized and unrealized profit and loss per token for swaps **the agent made**, computed from the local journal. It never signs or writes on chain. It reads token decimals and balances over RPC and prices through `TokenService/GetTokenPrice`. Tokens moved by swaps or transfers outside the agent are ignored. Without `--chain`, it reports every chain that has agent swaps in the journal.

- **Which swaps count.** Confirmed transaction swaps whose sender and recipient are the agent. Intent swaps are not counted: a submitted intent can still expire, refund or stay pending at the backend, and its fill is not journaled. Prepared, in-flight, unknown, failed and abandoned swaps are skipped. Swaps to another recipient are counted under `skipped.other_recipient`.
- **Actual fill.** When a swap confirms (on `swap submit`, `swap status` or `swap reconcile`), the CLI reads its receipts and records the amount the agent received: ERC-20 `Transfer` logs into the agent, or OkuRouter's swap event for native output. It also records the gas paid, including any L1 data fee the receipt reports. Swaps journaled before this have no receipt fill and use the quoted minimum output. Their rows are marked `approximate` (`~` in the table).
- **Average cost.** A buy (native -> token) adds quantity and cost. A sell (token -> native) removes quantity at the current average cost: realized += proceeds - average cost x quantity. A token -> token swap is a sell of the input and a buy of the output at the input's oracle native value, recorded when the fill is recorded. Without that price, the input's cost basis carries over to the output and nothing is realized (approximate). Quantities sold beyond what the agent's swaps bought are reported as `untracked_sold` and do not realize.
- **Gas.** `fees_native` is the swap gas attributed to the token: the bought token of a native -> token swap, the sold token of a token -> native swap, and the output token of a token -> token swap. **Realized PnL is net of that gas** (`realized_includes_gas: true`). `fees_unknown_swaps` counts swaps whose gas was not recorded.
- **Unrealized.** Held x oracle price - remaining cost basis. With no price, `unrealized_native`, `value_native` and the matching total fields are omitted (`?` in the table), never 0. A token fully sold has value and unrealized 0.
- **Exact math.** Amounts are big rationals until output. Native values print with up to 18 decimals and USD with 2, rounded half away from zero.

JSON `data` fields:

| Field | Meaning |
| --- | --- |
| `profile`, `agent` | active profile and its agent wallet |
| `method` | text summary of the calculation |
| `realized_includes_gas` | always `true`: realized PnL is net of swap gas |
| `chains[].chain_id`, `native_symbol`, `native_price_usd` | chain and its native oracle USD price (omitted without a price) |
| `chains[].tokens[]` | one row per token held or traded: `token`, `symbol`, `decimals` (null when unknown), `held`, `wallet_balance`, `avg_cost_native` (per whole token, omitted when nothing is held), `cost_basis_native`, `price_native`, `value_native`, `value_usd`, `unrealized_native`, `unrealized_usd`, `realized_native`, `realized_usd`, `fees_native`, `fees_usd`, `fees_unknown_swaps`, `untracked_sold`, `untracked_bought`, `swaps`, `approximate`, `price_known` |
| `chains[].total` | `cost_basis_native`, `value_native`, `value_usd`, `unrealized_native`, `unrealized_usd`, `realized_native`, `realized_usd`, `fees_native`, `fees_usd`, `approximate`. Value and unrealized are omitted when any row's is unknown |
| `chains[].skipped` | `other_recipient` and `invalid` journal swaps left out |
| `chains[].warnings` | RPC or price failures that left fields unknown |

Amounts are decimal strings in token units (`held`) or native units (`*_native`). Over MCP, `swap_pnl` is a read tool.

## Combined PnL

```sh
oku pnl [--range 1d|7d|30d|all] [--chain 42161] [--json]
```

`pnl` puts every PnL source in one report. It is read-only: it never signs, and it uses no session or device token. The only credential lookup is reading the agent wallet address from the enrolled profile. Each source has its own status, so one failing source never fails the command. A failed source prints `unavailable: <reason>` (JSON: `status: "unavailable"` and `error`), is left out of the total and is listed under `total.omitted`.

| Source | Data | Range | In total |
| --- | --- | --- | --- |
| `perps` | `PerpsService/GetPerpsPnlSummary` for the profile account: `day_pnl`, `week_pnl`, `month_pnl` or `all_time_pnl` (Hyperliquid perps, realized + unrealized), with `as_of_ms` | `--range` | yes |
| `launchpad` | no wallet-level launchpad PnL endpoint exists in the account API yet, so it always reports `unavailable: backend endpoint not available yet` | lifetime | yes, once available |
| `agent_swaps` | realized + unrealized USD from the same average-cost book as `oku swap pnl`, summed over chains | lifetime | yes |
| `net_worth` | `PortfolioService/GetNetWorthChart` for the agent wallet: last point `value_usd` minus first, plus the current `value_usd` | `--range` | **no** |

- **Range.** `--range` (default `all`) maps to: `1d` = `NET_WORTH_CHART_PERIOD_DAY` / `day_pnl`, `7d` = `WEEK` / `week_pnl`, `30d` = `MONTH` / `month_pnl`, `all` = `MAX` / `all_time_pnl`. Launchpad and agent swaps have no time window. With any range other than `all` they are labeled `(all-time)`, and their JSON `range` is `all`.
- **Total.** `total.pnl_usd` = perps + launchpad + agent swaps over the sources that are available (`total.included`). When none is available the total is `unavailable` with no number, never 0.
- **Net worth change** is labeled `net worth change (includes deposits/withdrawals)`. Deposits, withdrawals and transfers move it, so it is not performance, and it is never added to the total.
- **Net worth wallet.** Net worth is charted for the agent wallet, printed on the line as `[wallet 0x...]` (JSON `address`). Perps is read for the profile (master) account. When the two differ, net worth carries the warning `charted for agent wallet ... only; perps of master account ... are excluded`. When the perps account is unknown it warns that master-account perps may be excluded.
- **Partial net worth.** When `GetNetWorthChart` sets `excludes_defi`, `excludes_evm` or `excludes_perps`, the chart covers only part of the wallet. The net worth line then reads `PARTIAL, excludes <parts>` with one `warning: partial: ...` line per missing part, and JSON lists them in `excludes` (`defi`, `evm`, `perps`) and `warnings`. A partial number is never shown silently.
- **`--chain`** filters agent swaps (and launchpad once it exists) only. Net worth and perps are not filtered by chain.
- **Agent swaps and RPC.** Swap valuation uses the same journal and onchain reads as `oku swap pnl`. Each chain uses the chain-config default RPC unless overridden with `oku rpc set` or `OKU_RPC_URL_<CHAINID>`. If a chain's swaps cannot be fully valued in USD (no oracle price), the whole source is unavailable rather than a partial sum. Run `oku swap pnl` for per-token detail.
- **Exact math.** USD amounts are exact decimal strings. Perps strings are parsed exactly. Net worth doubles are converted once to their shortest exact decimal. Sums use big rationals with no float rounding. The table rounds to cents for display only.

JSON `data` fields: `range`, `agent`, `chain` (when set), `chain_scope`, `read_only`, `fetched_at`, `sources[]` (`source`, `label`, `status`, `error`, `range`, `in_total`, `address`, `pnl_usd`, and per source: `change_usd`, `start_value_usd`, `end_value_usd`, `value_usd`, `points`, `excludes`, `warnings` for net worth, `as_of_ms` for perps, `realized_usd`, `unrealized_usd`, `chains[]` for agent swaps) and `total` (`status`, `pnl_usd`, `included`, `omitted[]` with `source` and `reason`, `note`). Over MCP, `pnl` is a read tool.

## Trading competition

The Oku trading competition is scored by Voltrade and served by the account `CompetitionService`. Info, leaderboard and status with `--wallet` are public. Commands that use the agent wallet require an enrolled profile.

- `oku competition info`: phase, start and end, next daily reset, prize pool, participants, total volume, rules (pot minimum, daily cap, raffle), eligible stocks on Base and each raffle day with its winners.
- `oku competition leaderboard [--page N] [--page-size N]`: one ranked page (max 100 rows). `--all` pages through the leaderboard and `--search TEXT` filters those rows by display name or short wallet. Neither can be combined with `--page` or `--page-size`.
- `oku competition status [--wallet 0x..]`: registration, rank, counted volume, pot minimum, projected reward, raffle wins, today's counted volume against the daily cap and raffle eligibility, rewards and the Merkl claim distributor. The default is the enrolled agent wallet. A negative registration result may be cached and is not proof an attempt failed. JSON and MCP include this caveat in `registrationNote` when `registered` is `false`.
- `oku competition register`: without `--accept`, checks registration without using cached status. It returns `alreadyRegistered: true` for an existing registration. Otherwise, it previews the consent message and its SHA-256 hex `digest` without signing and saves the challenge locally for the selected profile and **agent wallet**. After reviewing the message, use the printed `--accept --digest SHA` command. The CLI signs only that exact, unexpired challenge through Privy with EIP-191 `personal_sign`. A mismatched digest is refused without signing. If the preview expired or was used, run `competition register` without `--accept` and review the new message. Successful registration echoes the signed `digest`. Definite refusals map to `REJECTED` or `RATE_LIMITED` with `details.failure`. If a definite refusal allows another attempt, wait if rate limited, then request and approve a fresh preview. Over MCP, both forms of `competition register` require `--allow-mutations` on the server.

If registration returns `OUTCOME_UNKNOWN`, do not resubmit or rely on a negative `competition status` result. Run `oku competition register` without `--accept` on the same profile to check for `alreadyRegistered` without signing. If you get a new consent preview and another attempt is appropriate, approve the fresh preview before submitting.

When Voltrade reports a claimable Base USDC award with the expected Merkl distributor, `status` explains how to claim (`claimNote` in JSON and MCP). It prints a [Merkl claim command](#merkl-usdc-claims) (`next`) only if the reported wallet is the selected profile's enrolled agent, and includes `--profile` in that command. With `--wallet`, the lookup never prompts for credentials: it only checks enrollment after finding a qualifying award and leaves out `next` if enrollment can't be verified without prompting. This includes profiles using the Linux desktop keyring. To get the hint for your enrolled agent wallet, select its profile and omit `--wallet`. For a wallet registered on the competition website, claim there. The CLI claim settles the wallet's whole unclaimed Merkl USDC balance, not a verified payout for the reported award.

## Merkl USDC claims

An `oku merkl claim` settles the enrolled agent wallet's **whole unclaimed Merkl USDC balance on Base across every campaign**. You cannot claim just one campaign. The claim needs a Base RPC (`oku rpc set 8453 URL`) and ETH on Base for gas.

- `oku merkl claim prepare` fetches fresh proofs, builds one `Distributor.claimWithRecipient` call, simulates it when supported, and journals the intent without signing. `NOT_FOUND` means no unclaimed Merkl USDC on Base. If proofs are not yet published, try again later. A mismatched distributor, recipient or chain is refused with `PAYLOAD_MISMATCH`.
- `oku merkl claim submit --intent ID --digest SHA` requires approval of that exact whole-balance preview. Under the chain lock it checks the digest and verifies the sealed calldata for the canonical distributor (`0x3Ef3D8bA38EBe18DB133cEc108f4D14CE00Dd9Ae`), with the agent as both owner and explicit payout recipient, no value and no callback. The intent expires after 10 minutes because Merkl roots rotate. If it expires, prepare and approve a fresh preview.
- `oku merkl claim status --intent ID` checks the intent and its receipt. Never resubmit an `unknown` claim. Use `oku merkl claim reconcile --intent ID --tx-hash 0x..` if you recover the matching transaction hash.

Every result shows `claim_scope`, `merkl_unclaimed_usdc` (the cumulative entitlement minus the amount already claimed at prepare, not a receipt-confirmed transfer amount), and `cumulative_merkl_usdc` (the entitlement used in calldata). MCP exposes prepare and status by default. Submit and reconcile require `--allow-mutations`.

## Agent-to-master deposits

`oku deposit prepare --amount N` prepares an Arbitrum USDC transfer **from agent to master EOA**, not a deposit to Hyperliquid. The master then deposits from its own wallet. `oku deposit address --asset ... --source-chain ...` reads a HyperUnit address explicitly bound to the master for external funding. Never send agent-held USDC directly to the HL bridge.

## Agent skills and MCP server

See [agent setup](agents.md) for the 12 skills, installation, MCP client configuration and authorization rules.

## Local journal

Every intent's state is kept in `journal.sqlite` under the state directory (`oku config path`). Unknown outcomes survive restarts and block new exposure for the same account across all profiles and API origins until reconciled.

## Order states

HTTP success is not a fill. On a timeout or connection loss after submit, the CLI exits 6 with `OUTCOME_UNKNOWN`. Use `oku orders status --intent ID` or `oku orders reconcile`. **Never place a replacement until the original is resolved.**
