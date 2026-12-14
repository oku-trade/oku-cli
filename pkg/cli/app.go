// Package cli implements the oku command tree.
package cli

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/cli/browser"
	"github.com/oku-trade/oku-cli/pkg/api"
	"github.com/oku-trade/oku-cli/pkg/mcp"
	"github.com/oku-trade/oku-cli/pkg/onchain"
	"github.com/oku-trade/oku-cli/pkg/output"
	urfave "github.com/urfave/cli/v3"
)

const (
	defaultTimeout = 15 * time.Second
	maxTimeout     = 2 * time.Minute
)

//go:embed bash_completion.sh
var bashCompletion string

// App holds process I/O so commands are testable end to end.
type App struct {
	Stdout io.Writer
	Stderr io.Writer
	Stdin  io.Reader
	// StdinIsTTY enables interactive masked prompts. When false, commands
	// never prompt; they fail with a structured error instead.
	StdinIsTTY  bool
	StderrIsTTY bool
	// ReadSecret reads a line from the terminal without echo. It is used only
	// to convert legacy passphrase-protected credentials.
	ReadSecret func(prompt string) ([]byte, error)
	Getenv     func(string) string
	Now        func() time.Time
	// Sleep waits between enrollment polls; overridable in tests.
	Sleep   func(ctx context.Context, d time.Duration) error
	OpenURL func(string) error
	Version string

	// wrapHandlers, when set by tests, may replace handlers after the
	// command table is built (flags are preserved by the caller).
	wrapHandlers func(map[string]*handler)

	// tel collects opt-in telemetry facts for the current Run (never sent
	// unless the user enabled telemetry).
	tel *telemetryRun

	// rpc resolves chain RPC URLs from Getenv and the config file. Built
	// lazily and reset at the start of each Run or Service call.
	rpc *onchain.RPCResolver
}

// NewApp returns an App wired to the real process.
func NewApp(version string) *App {
	return &App{
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
		Stdin:       os.Stdin,
		StdinIsTTY:  isTerminal(os.Stdin),
		StderrIsTTY: isTerminal(os.Stderr),
		ReadSecret:  readSecretTTY,
		Getenv:      os.Getenv,
		Now:         time.Now,
		Sleep:       sleepCtx,
		OpenURL:     openBrowser,
		Version:     version,
	}
}

// openBrowser opens url with the platform handler (ShellExecute on Windows,
// open on macOS, xdg-open and fallbacks including wslview on Linux). The
// opener's output goes to stderr so it never corrupts --json stdout.
func openBrowser(url string) error {
	browser.Stdout = os.Stderr
	browser.Stderr = os.Stderr
	return browser.OpenURL(url)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// globals are accepted by every command.
type globals struct {
	profile string
	network string
	account string
	json    bool
	timeout time.Duration
	// inProcess is set for Service (MCP) calls, which must not block forever.
	inProcess bool
}

// env is passed to each command handler.
type env struct {
	app  *App
	g    globals
	cmd  flagSource
	args []string // positional arguments after the command path
	ctx  context.Context
	// stream is set for --json on a streaming handler: output is newline-delimited event envelopes.
	stream bool
	reqID  string
	name   string
}

// emit writes one progress event line. No-op unless e.stream is set.
func (e *env) emit(event string, data any) {
	if e.stream {
		_ = output.WriteLine(e.app.Stdout, output.Envelope{RequestID: e.reqID, Command: e.name, Event: event, OK: true, Data: data})
	}
}

// flagSource is the flag view handlers read. *urfave.Command satisfies it
// for the executable; Service supplies a typed map for in-process callers
// such as the MCP server so both share one implementation.
type flagSource interface {
	IsSet(name string) bool
	String(name string) string
	Bool(name string) bool
	Int(name string) int
	Int64(name string) int64
	Duration(name string) time.Duration
}

// result is what a command returns on success.
type result struct {
	data  any
	human func(w io.Writer)
}

type handler struct {
	summary  string
	flags    func() []urfave.Flag
	run      func(e *env) (*result, error)
	required map[string]bool
	enums    map[string][]string
	access   mcp.Access
	// stream marks a command whose --json output is newline-delimited events,
	// ending in doneEvent on success or an "error"/"expired" event on failure.
	stream    bool
	doneEvent string
	// args is the accepted positional-argument count. The zero value accepts none.
	args argSpec
}

func (a *App) commands() map[string]*handler {
	m := a.commandTable()
	if a.wrapHandlers != nil {
		a.wrapHandlers(m)
	}
	return m
}

func (a *App) commandTable() map[string]*handler {
	m := map[string]*handler{
		"wallet address":     {summary: "Show the enrolled agent wallet and master EOA", run: a.cmdWalletAddress},
		"wallet balances":    {summary: "Read the agent's EVM native balance", flags: walletBalancesFlags, run: a.cmdWalletBalances},
		"wallet fund":        {summary: "Show a payment QR and web link to fund the agent wallet (read-only)", flags: walletFundFlags, run: a.cmdWalletFund},
		"deposit address":    {summary: "Read a master-bound HyperUnit deposit address", flags: depositAddressFlags, run: a.cmdDepositAddress},
		"send prepare":       {summary: "Prepare an agent EVM transfer", flags: sendPrepareFlags, run: a.cmdSendPrepare},
		"send submit":        {summary: "Broadcast an approved EVM transfer", flags: func() []urfave.Flag { return submitFlagsFor("send") }, run: a.cmdSendSubmit},
		"send status":        {summary: "Reconcile a transfer receipt", flags: statusFlags, run: a.cmdSendStatus},
		"send reconcile":     {summary: "Attach and verify a recovered transfer hash", flags: reconcileFlags, run: a.cmdSendReconcile},
		"send abandon":       {summary: "Close an unresolved transfer the chain proves was never broadcast", flags: abandonFlags, run: a.cmdSendAbandon},
		"deposit prepare":    {summary: "Prepare Arbitrum USDC transfer from agent to master", flags: depositPrepareFlags, run: a.cmdDepositPrepare},
		"deposit submit":     {summary: "Transfer agent USDC to master EOA", flags: func() []urfave.Flag { return submitFlagsFor("deposit") }, run: a.cmdDepositSubmit},
		"deposit status":     {summary: "Reconcile agent-to-master USDC transfer", flags: statusFlags, run: a.cmdDepositStatus},
		"swap quote":         {summary: "Quote exact-in EVM swap routes", flags: func() []urfave.Flag { return routeFlags(false) }, run: a.cmdSwapQuote},
		"swap prepare":       {summary: "Prepare an agent EVM swap", flags: func() []urfave.Flag { return routePrepareFlags(false) }, run: a.cmdSwapPrepare},
		"swap submit":        {summary: "Submit a verified EVM swap", flags: func() []urfave.Flag { return submitFlagsFor("swap") }, run: a.cmdSwapSubmit},
		"swap status":        {summary: "Reconcile an EVM swap", flags: statusFlags, run: a.cmdSwapStatus},
		"swap reconcile":     {summary: "Attach and verify a recovered swap transaction hash", flags: reconcileFlags, run: a.cmdSwapReconcile},
		"swap abandon":       {summary: "Close an unresolved swap whose remaining step the chain proves was never broadcast", flags: abandonFlags, run: a.cmdSwapAbandon},
		"swap orders create": {summary: "Create a client-side take-profit/stop-loss/trailing-stop exit (token -> native); fires only while 'swap orders watch' runs", flags: swapOrdersCreateFlags, run: a.cmdSwapOrdersCreate},
		"swap orders list":   {summary: "List client-side swap exit orders from the local journal", flags: swapOrdersListFlags, run: a.cmdSwapOrdersList},
		"swap orders cancel": {summary: "Cancel an active swap exit order (refused once triggered)", flags: swapOrdersCancelFlags, run: a.cmdSwapOrdersCancel},
		"swap orders watch":  {summary: "Price active swap exit orders and sell when one fires (--once, --dry-run)", flags: swapOrdersWatchFlags, run: a.cmdSwapOrdersWatch},
		"swap pnl":           {summary: "Realized and unrealized PnL per token from the agent's journaled swaps (average cost, net of swap gas; read-only)", flags: swapPnLFlags, run: a.cmdSwapPnL},
		"pnl":                {summary: "Combined PnL: perps, launchpad and agent swaps, plus net worth change; each source reports its own status (read-only)", flags: pnlFlags, run: a.cmdPnL},
		"bridge quote":       {summary: "Quote EVM-to-EVM bridge routes", flags: func() []urfave.Flag { return routeFlags(true) }, run: a.cmdBridgeQuote},
		"bridge prepare":     {summary: "Prepare a backend-built transaction bridge", flags: func() []urfave.Flag { return routePrepareFlags(true) }, run: a.cmdBridgePrepare},
		"bridge submit":      {summary: "Submit a backend-built EVM bridge", flags: func() []urfave.Flag { return submitFlagsFor("bridge") }, run: a.cmdBridgeSubmit},
		"bridge status":      {summary: "Reconcile a bridge or list unsettled bridges with --all", flags: bridgeStatusFlags, run: a.cmdBridgeStatus},
		"bridge claim":       {summary: "Claim a bridge transfer or all ready transfers with --ready", flags: bridgeClaimFlags, run: a.cmdBridgeClaim},
		"bridge reconcile":   {summary: "Attach and verify a recovered bridge transaction hash", flags: reconcileFlags, run: a.cmdBridgeReconcile},
		"bridge abandon":     {summary: "Close an unresolved bridge whose source step the chain proves was never broadcast", flags: abandonFlags, run: a.cmdBridgeAbandon},
		"version":            {summary: "Print version information", run: a.cmdVersion},
		"self-update":        {summary: "Upgrade this binary from the latest GitHub release (--check to only compare; for npm installs, reports the npm latest)", flags: selfUpdateFlags, run: a.cmdSelfUpdate},
		"autoupdate enable":  {summary: "Opt in to background self-update (and skill refresh) at most once per interval (default 24h)", flags: autoUpdateEnableFlags, run: a.cmdAutoUpdateEnable},
		"autoupdate disable": {summary: "Turn off background self-update", run: a.cmdAutoUpdateDisable},
		"autoupdate status":  {summary: "Show the auto-update setting, last check and last result", run: a.cmdAutoUpdateStatus},
		"autoupdate run":     {summary: "Run one auto-update now: self-update, then refresh unmodified installed skills", run: a.cmdAutoUpdateRun},
		"doctor":             {summary: "Check configuration, connectivity and credentials", run: a.cmdDoctor},
		"config path":        {summary: "Print config, credential and state paths", run: a.cmdConfigPath},
		"config show":        {summary: "Show configuration (no secrets)", run: a.cmdConfigShow},
		"profiles list":      {summary: "List profiles", run: a.cmdProfilesList},
		"profiles add":       {summary: "Add a profile: profiles add NAME --account 0x.. [--api-url URL] [--default]", flags: profilesAddFlags, args: exactArgs(1), run: a.cmdProfilesAdd},
		"profiles use":       {summary: "Set the default profile: profiles use NAME", args: exactArgs(1), run: a.cmdProfilesUse},
		"profiles remove":    {summary: "Remove a profile without credentials: profiles remove NAME", args: exactArgs(1), run: a.cmdProfilesRemove},
		"auth login":         {summary: "Authorize a Privy embedded-wallet agent on the Oku website", flags: authLoginFlags, run: a.cmdAuthLogin, stream: true, doneEvent: "authenticated"},
		"auth status":        {summary: "Show Privy agent credential (--verify checks approval)", flags: authStatusFlags, run: a.cmdAuthStatus},
		"auth unlock":        {summary: "Convert a passphrase-protected credential from an older release to the current format (one time, Linux)", run: a.cmdAuthUnlock},
		"auth migrate":       {summary: "Move the credential between the file and desktop keyring stores (Linux): auth migrate --to file|keyring", flags: authMigrateFlags, run: a.cmdAuthMigrate},
		"drafts repair":      {summary: "Repair malformed order-draft JSON from --stdin into a reviewable candidate (local only; never prepares or submits)", flags: draftFlags, run: a.cmdDraftsRepair},
		"mcp serve":          {summary: "Run the MCP server on stdio (reads only unless --allow-mutations)", flags: mcpFlags, run: a.cmdMCPServe},
		"auth logout":        {summary: "Log out and delete the local Privy agent credential", run: a.cmdAuthLogout},
		"markets list":       {summary: "List perp markets", flags: marketFilterFlags, run: a.cmdMarketsList},
		"markets quote":      {summary: "Mark, mid and oracle price: markets quote COIN", args: exactArgs(1), run: a.cmdMarketsQuote},
		"markets funding":    {summary: "Funding rate history: markets funding COIN [--since 24h]", flags: fundingFlags, args: exactArgs(1), run: a.cmdMarketsFunding},
		"account summary":    {summary: "Balances, margin and builder-fee status", run: a.cmdAccountSummary},
		"positions leverage": {summary: "Prepare a leverage/margin-mode change (no submission): --market COIN --leverage N --mode cross|isolated", flags: leverageFlags, run: a.cmdPositionsLeverage},
		"positions margin":   {summary: "Prepare an isolated margin add/remove (no submission): --market COIN --amount USDC", flags: marginFlags, run: a.cmdPositionsMargin},
		"positions list":     {summary: "Open positions", run: a.cmdPositionsList},
		"orders list":        {summary: "Open orders", flags: fresh, run: a.cmdOrdersList},
		"orders prepare":     {summary: "Prepare a local order intent (no exchange submission; may read market data)", flags: prepareFlags, run: a.cmdOrdersPrepare},
		"orders submit":      {summary: "Sign and submit a prepared intent: orders submit --intent ID --digest SHA", flags: submitFlags, run: a.cmdOrdersSubmit},
		"orders modify":      {summary: "Prepare an atomic resting limit or fixed-size TP/SL replacement, whole-position TP/SL is refused", flags: modifyOrderFlags, run: a.cmdOrdersModify},
		"orders cancel-twap": {summary: "Prepare cancellation of an active TWAP", flags: cancelTWAPFlags, run: a.cmdOrdersCancelTWAP},
		"orders cancel":      {summary: "Cancel an open order: orders cancel --market COIN --order-id OID", flags: cancelFlags, run: a.cmdOrdersCancel},
		"orders status":      {summary: "Status of an intent: orders status --intent ID", flags: statusFlags, run: a.cmdOrdersStatus},
		"orders reconcile":   {summary: "Resolve unknown or in-flight intents with Oku", run: a.cmdOrdersReconcile},
		"orders intents":     {summary: "List intents in the local journal (--unresolved for what doctor counts); never contacts Oku", flags: ordersIntentsFlags, run: a.cmdOrdersIntents},
		"orders abandon":     {summary: "Cancel an unsigned server action so it can never execute", flags: statusFlags, run: a.cmdOrdersAbandon},
		"fills list":         {summary: "Recent fills", flags: marketFilterFlags, run: a.cmdFillsList},
		"docs list":          {summary: "List documentation bundled in this binary (offline)", run: a.cmdDocsList},
		"docs show":          {summary: "Print a bundled document: docs show NAME", args: exactArgs(1), run: a.cmdDocsShow},
		"docs search":        {summary: "Search bundled documentation: docs search TERMS... [--limit N]", flags: docsSearchFlags, args: argSpec{min: 1, max: unlimitedArgs}, run: a.cmdDocsSearch},
		"docs commands":      {summary: "List commands of this binary; --markdown prints the full reference", flags: docsCommandsFlags, run: a.cmdDocsCommands},
		"docs schema":        {summary: "Print JSON input schema: docs schema --command 'orders prepare' or --all", flags: docsSchemaFlags, args: argSpec{max: unlimitedArgs}, run: a.cmdDocsSchema},
		"skills list":        {summary: "List bundled agent skills", run: a.cmdSkillsList},
		"skills install":     {summary: "Install skills: --target jcode|claude|codex or --dir PATH [--force]", flags: skillFlags, run: a.cmdSkillsInstall},
		"rpc set":            {summary: "Save a chain RPC URL in the config file: rpc set CHAIN_ID URL (OKU_RPC_URL_<CHAINID> still overrides)", args: exactArgs(2), run: a.cmdRPCSet},
		"rpc unset":          {summary: "Remove a saved chain RPC URL: rpc unset CHAIN_ID", args: exactArgs(1), run: a.cmdRPCUnset},
		"rpc list":           {summary: "List configured chain RPCs and their source (env or config), URLs redacted", run: a.cmdRPCList},
		"telemetry enable":   {summary: "Opt in to anonymous usage telemetry (off by default; DO_NOT_TRACK=1 always wins)", run: a.cmdTelemetryEnable},
		"telemetry disable":  {summary: "Opt out of usage telemetry and delete the install ID", run: a.cmdTelemetryDisable},
		"telemetry status":   {summary: "Show whether telemetry is on, why, the install ID and exactly which fields are sent", run: a.cmdTelemetryStatus},
		"skills uninstall":   {summary: "Remove installed skills that match the bundled version", flags: skillFlags, run: a.cmdSkillsUninstall},
	}
	for path, h := range m {
		h.enums = flagEnums[path]
		h.required = map[string]bool{}
		for _, name := range requiredFlags[path] {
			h.required[name] = true
		}
	}
	for path, h := range a.lendingCommands() {
		m[path] = h
	}
	for path, h := range a.lpCommands() {
		m[path] = h
	}
	for path, h := range a.competitionCommands() {
		m[path] = h
	}
	for path, h := range a.merklClaimCommands() {
		m[path] = h
	}
	return m
}

// Run executes the CLI and returns the process exit code.
func (a *App) Run(args []string) int {
	a.tel = &telemetryRun{start: time.Now(), props: map[string]any{}, json: hasJSONFlag(args)}
	code := a.run(args)
	a.maybeTelemetryHint(a.tel, code)
	a.finishTelemetry(a.tel, code)
	a.maybeAutoUpdate(a.tel.command)
	return code
}

func (a *App) run(args []string) int {
	a.rpc = nil
	reqID := output.NewRequestID()
	jsonOut := hasJSONFlag(args)
	root := a.commandTree(reqID, jsonOut)
	var unknown string
	unknownCommand := func(_ context.Context, cmd *urfave.Command, name string) {
		unknown = strings.TrimPrefix(cmd.FullName()+" "+name, "oku ")
	}
	root.CommandNotFound = unknownCommand
	eachGroup(root, func(group *urfave.Command) { group.CommandNotFound = unknownCommand })
	err := root.Run(context.Background(), append([]string{"oku"}, args...))
	if unknown != "" {
		return a.fail(jsonOut, reqID, strings.ReplaceAll(unknown, " ", "."), output.Errorf(output.CodeUsage, "unknown command %q; run 'oku help'", unknown), false)
	}
	if err == nil {
		return 0
	}
	var failure *commandFailure
	if errors.As(err, &failure) {
		if failure.name == "oku" {
			failure.name = a.commandName(args)
		}
		return a.fail(failure.json, reqID, failure.name, failure.err, failure.stream)
	}
	return a.fail(jsonOut, reqID, a.commandName(args), output.Errorf(output.CodeUsage, "%v", err), false)
}

type commandFailure struct {
	name   string
	json   bool
	err    error
	stream bool
}

func (f *commandFailure) Error() string { return f.err.Error() }

func (a *App) commandTree(reqID string, jsonOut bool) *urfave.Command {
	cmds := a.commands()
	root := &urfave.Command{
		Name: "oku", Usage: "Oku Agent: swap and bridge across 30+ chains and trade perps on Oku from the command line",
		Writer: a.Stdout, ErrWriter: io.Discard, HideVersion: true,
		OnUsageError: func(_ context.Context, cmd *urfave.Command, err error, _ bool) error {
			return &commandFailure{name: strings.ReplaceAll(strings.TrimPrefix(cmd.FullName(), "oku "), " ", "."), json: jsonOut, err: output.Errorf(output.CodeUsage, "%v", err)}
		},
		EnableShellCompletion: true,
		ConfigureShellCompletionCommand: func(c *urfave.Command) {
			c.Hidden = false
			c.Usage = "Print a shell completion script (bash, zsh or fish)"
			c.Description = "Print a shell completion script. Source it in bash or zsh; fish can pipe it to source. Completion never contacts Oku or unlocks credentials."
			for _, child := range c.Commands {
				if child.Name == "bash" {
					child.Action = func(_ context.Context, cmd *urfave.Command) error {
						_, err := io.WriteString(cmd.Root().Writer, bashCompletion)
						return err
					}
				}
				if child.Name == "pwsh" {
					child.Hidden = true
				}
			}
		},
		Flags: []urfave.Flag{
			&urfave.StringFlag{Name: "profile", Usage: "profile name (default: $OKU_PROFILE or config default)"},
			&urfave.StringFlag{Name: "network", Usage: "network (only mainnet is supported)"},
			&urfave.StringFlag{Name: "account", Usage: "account address for read commands"},
			&urfave.BoolFlag{Name: "json", Usage: "write a JSON envelope to stdout"},
			&urfave.DurationFlag{Name: "timeout", Value: defaultTimeout, Usage: "per-request timeout (max 2m)"},
			&urfave.StringFlag{Name: "input", Usage: "read command options from one JSON object in FILE (or - for stdin); max 1 MiB"},
		},
	}
	names := sortedCommandNames(cmds)
	groups := map[string]*urfave.Command{}
	for _, path := range names {
		h := cmds[path]
		parts := strings.Split(path, " ")
		leaf := &urfave.Command{Name: parts[len(parts)-1], Usage: h.summary, HideHelpCommand: true, OnUsageError: root.OnUsageError}
		if h.flags != nil {
			leaf.Flags = h.flags()
		}
		leaf.Action = func(ctx context.Context, cmd *urfave.Command) error {
			name := strings.ReplaceAll(path, " ", ".")
			if a.tel != nil {
				a.tel.command = path
			}
			e := &env{app: a, cmd: newCheckedFlags(cmd, leaf.Flags), args: cmd.Args().Slice(), ctx: ctx, reqID: reqID, name: name}
			e.g = globals{profile: cmd.String("profile"), network: cmd.String("network"), account: cmd.String("account"), json: cmd.Bool("json") || jsonOut, timeout: cmd.Duration("timeout")}
			e.stream = h.stream && e.g.json
			if err := h.args.check(h, len(e.args)); err != nil {
				return &commandFailure{name, e.g.json, err, e.stream}
			}
			if cmd.IsSet("input") {
				fail := func(err error) error { return &commandFailure{name, e.g.json, err, e.stream} }
				if h.flags == nil || path == "auth login" || path == "auth logout" || path == "auth migrate" {
					return fail(output.Errorf(output.CodeUsage, "--input is not available for %s", path))
				}
				// Positional arguments (e.g. COIN in markets funding) have no
				// option key, so they stay on the command line next to --input.
				for _, f := range leaf.Flags {
					if cmd.IsSet(f.Names()[0]) {
						return fail(output.Errorf(output.CodeUsage, "--input cannot be combined with --%s", f.Names()[0]))
					}
				}
				if cmd.String("input") == "-" && path == "drafts repair" {
					return fail(output.Errorf(output.CodeUsage, "--input - conflicts with drafts repair --stdin"))
				}
				var r io.Reader
				if cmd.String("input") == "-" {
					r = a.Stdin
					a.StdinIsTTY = false
				} else {
					file, err := os.Open(cmd.String("input"))
					if err != nil {
						return fail(output.Errorf(output.CodeUsage, "--input: %v", err))
					}
					defer file.Close()
					r = file
				}
				body, readErr := io.ReadAll(io.LimitReader(r, (1<<20)+1))
				if readErr != nil {
					return fail(output.Errorf(output.CodeUsage, "--input: %v", readErr))
				}
				if len(body) > 1<<20 {
					return fail(output.Errorf(output.CodeUsage, "--input exceeds 1 MiB"))
				}
				dec := json.NewDecoder(strings.NewReader(string(body)))
				dec.UseNumber()
				var values map[string]any
				if err := dec.Decode(&values); err != nil || values == nil {
					return fail(output.Errorf(output.CodeUsage, "--input must contain one JSON object: %v", err))
				}
				var trailing any
				if err := dec.Decode(&trailing); err != io.EOF {
					return fail(output.Errorf(output.CodeUsage, "--input has trailing data or exceeds 1 MiB"))
				}
				src, err := newMapFlags(h, values)
				if err != nil {
					return fail(err)
				}
				e.cmd = newCheckedFlags(src, leaf.Flags)
			}
			for _, f := range leaf.Flags {
				if cmd.IsSet(f.Names()[0]) && !cmd.IsSet("input") {
					if vals := h.enums[f.Names()[0]]; len(vals) > 0 {
						valid := false
						value := cmd.String(f.Names()[0])
						if path == "orders prepare" && f.Names()[0] == "tif" {
							value = strings.ToLower(value)
						}
						for _, v := range vals {
							if value == v {
								valid = true
							}
						}
						if !valid {
							return &commandFailure{name, e.g.json, output.Errorf(output.CodeInvalidArgument, "--%s must be one of %s", f.Names()[0], strings.Join(vals, ", ")), e.stream}
						}
					}
				}
			}
			limit := maxTimeout
			if name == "auth.login" {
				limit = 15 * time.Minute
			}
			if name == "self-update" || name == "autoupdate.run" {
				limit = selfUpdateMaxTimeout
				if !cmd.IsSet("timeout") {
					e.g.timeout = selfUpdateTimeout
				}
			}
			if e.g.timeout <= 0 || e.g.timeout > limit {
				return &commandFailure{name, e.g.json, output.Errorf(output.CodeUsage, "--timeout must be between 1ns and %s", limit), e.stream}
			}
			if e.g.network != "" && e.g.network != "mainnet" {
				return &commandFailure{name, e.g.json, output.Errorf(output.CodeNetworkUnsupported, "network %q is not supported: the Oku API currently serves Hyperliquid mainnet only", e.g.network), e.stream}
			}
			res, err := runChecked(h, e)
			if a.tel != nil {
				declared := map[string]bool{}
				for _, f := range leaf.Flags {
					declared[f.Names()[0]] = true
				}
				a.tel.collectCommand(path, e, declared)
			}
			if err != nil {
				return &commandFailure{name, e.g.json, err, e.stream}
			}
			if e.stream {
				return output.WriteLine(a.Stdout, output.Envelope{RequestID: reqID, Command: name, Event: h.doneEvent, OK: true, Data: res.data})
			}
			if e.g.json {
				return output.Write(a.Stdout, output.Envelope{RequestID: reqID, Command: name, OK: true, Data: res.data})
			}
			if res.human != nil {
				res.human(a.Stdout)
			}
			return nil
		}
		parent := root
		for depth := 1; depth < len(parts); depth++ {
			prefix := strings.Join(parts[:depth], " ")
			group := groups[prefix]
			if group == nil {
				group = &urfave.Command{Name: parts[depth-1], Usage: prefix + " commands", OnUsageError: root.OnUsageError}
				group.Action = func(_ context.Context, cmd *urfave.Command) error {
					name := strings.TrimPrefix(cmd.FullName(), "oku ")
					if cmd.Args().Len() > 0 {
						unknown := name + " " + cmd.Args().First()
						return &commandFailure{name: strings.ReplaceAll(unknown, " ", "."), json: jsonOut, err: output.Errorf(output.CodeUsage, "unknown command %q; run 'oku help'", unknown)}
					}
					return &commandFailure{name: strings.ReplaceAll(name, " ", "."), json: jsonOut, err: output.Errorf(output.CodeUsage, "missing subcommand for %s", cmd.FullName())}
				}
				groups[prefix] = group
				parent.Commands = append(parent.Commands, group)
			}
			parent = group
		}
		parent.Commands = append(parent.Commands, leaf)
	}
	return root
}

// eachGroup calls fn for every command that has subcommands, depth first.
func eachGroup(cmd *urfave.Command, fn func(*urfave.Command)) {
	for _, child := range cmd.Commands {
		if len(child.Commands) > 0 {
			fn(child)
			eachGroup(child, fn)
		}
	}
}

func sortedCommandNames(cmds map[string]*handler) []string {
	names := make([]string, 0, len(cmds))
	for name := range cmds {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (a *App) commandName(args []string) string {
	commands := a.commands()
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--profile" || arg == "--network" || arg == "--account" || arg == "--timeout" {
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		for n := 3; n >= 1; n-- {
			if i+n > len(args) {
				continue
			}
			path := strings.Join(args[i:i+n], " ")
			if _, ok := commands[path]; ok {
				return strings.ReplaceAll(path, " ", ".")
			}
		}
	}
	return "oku"
}

func (a *App) fail(jsonOut bool, reqID, name string, err error, stream bool) int {
	oe := output.As(err)
	if a.tel != nil {
		a.tel.errCode, a.tel.retry, a.tel.details = oe.Code, oe.Retryable, oe.Details
	}
	if jsonOut && stream {
		event := "error"
		if oe.Details["expired"] == true {
			event = "expired"
		}
		_ = output.WriteLine(a.Stdout, output.Envelope{RequestID: reqID, Command: name, Event: event, OK: false, Error: oe})
	} else if jsonOut {
		_ = output.Write(a.Stdout, output.Envelope{RequestID: reqID, Command: name, OK: false, Error: oe})
	} else {
		fmt.Fprintf(a.Stderr, "error: %s: %s\n", oe.Code, oe.Message)
		if hint, ok := oe.Details["hint"].(string); ok {
			fmt.Fprintf(a.Stderr, "hint: %s\n", hint)
		}
	}
	return oe.Code.ExitCode()
}

func hasJSONFlag(args []string) bool {
	for _, a := range args {
		if a == "--json" || a == "-json" || a == "--json=true" {
			return true
		}
	}
	return false
}

func (e *env) requestCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(e.ctx, e.g.timeout)
}

func (e *env) diag(format string, a ...any) {
	fmt.Fprintf(e.app.Stderr, format+"\n", a...)
}

// apiError maps transport/Connect errors to CLI errors for read calls.
func apiError(err error, what string) error {
	ae, ok := api.AsError(err)
	if !ok {
		return output.Wrap(output.CodeInternal, err, what)
	}
	e := &output.Error{Message: what + ": " + ae.Error()}
	switch ae.Code {
	case "not_found":
		e.Code = output.CodeNotFound
	case "invalid_argument", "failed_precondition", "out_of_range":
		e.Code = output.CodeInvalidArgument
	case "unauthenticated":
		e.Code = output.CodeAuthRequired
	case "permission_denied":
		e.Code = output.CodeAuthRequired
		e.Message += " (the Oku session lacks permission for this operation)"
	case "resource_exhausted":
		e.Code, e.Retryable = output.CodeRateLimited, true
	case "deadline_exceeded":
		e.Code, e.Retryable = output.CodeUpstreamTimeout, true
	case "unimplemented":
		e.Code = output.CodeAuthUnavailable
		e.Message += " (endpoint not available on this Oku API deployment)"
	case "redirect_refused":
		e.Code = output.CodeUpstream
	default:
		e.Code, e.Retryable = output.CodeUpstream, ae.Ambiguous
	}
	return e
}

var errNoTTY = errors.New("no interactive terminal")
