package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oku-trade/oku-cli/pkg/mcp"
	"github.com/oku-trade/oku-cli/pkg/output"
	urfave "github.com/urfave/cli/v3"
)

// Service exposes the command handlers in-process so other front ends (the
// MCP server) share the exact validation, authentication, signing and journal
// code paths of the executable instead of shelling out to it. A Service never
// prompts: it has no terminal, so login, logout and legacy credential
// conversion fail with a structured error.
type Service struct {
	// mu serializes calls: handlers share one App and a journal per call,
	// and financial commands must not interleave within a server.
	mu  sync.Mutex
	app *App
	// allowMutations enables ServiceMutations paths. Off by default.
	allowMutations bool
}

// ServiceReads are commands a Service runs by default. Prepare commands may
// create backend orders and journal records, but never sign or broadcast.
// They do not submit onchain transactions or change user configuration.
// Commands with explicit access metadata, such as Merkl claims, use that
// classification for both in-process dispatch and MCP instead of these maps.
var ServiceReads = map[string]bool{
	"wallet address": true, "wallet balances": true, "wallet fund": true, "deposit address": true,
	"send prepare": true, "send status": true, "deposit prepare": true, "deposit status": true,
	"swap quote": true, "swap prepare": true, "swap status": true,
	"bridge quote": true, "bridge prepare": true, "bridge status": true,
	"version": true, "doctor": true, "auth status": true, "profiles list": true,
	"markets list": true, "markets quote": true, "markets funding": true,
	"account summary": true, "positions list": true, "orders list": true,
	"orders status": true, "orders intents": true, "fills list": true,
	"docs list": true, "docs show": true, "docs search": true, "docs commands": true,
	"swap orders list": true, "pnl": true,
	"earn vaults": true, "earn positions": true, "earn prepare": true, "earn status": true,
	"borrow markets": true, "borrow positions": true, "borrow prepare": true, "borrow status": true,
	"loop open": true, "loop adjust": true, "loop unwind": true, "loop status": true,
	"lp pool": true, "lp position": true, "lp list": true, "lp status": true,
	"lp open prepare": true, "lp increase prepare": true, "lp decrease prepare": true, "lp collect prepare": true, "lp close prepare": true,
}

// ServiceMutations are journal/exchange mutations a Service runs only when
// constructed with AllowMutations. Login, logout, profile, skills and server commands are
// never reachable through a Service.
var ServiceMutations = map[string]bool{
	"orders prepare": true, "orders modify": true, "orders cancel-twap": true, "positions leverage": true, "positions margin": true,
	"orders submit": true, "orders cancel": true, "orders reconcile": true, "orders abandon": true,
	"send submit": true, "deposit submit": true, "swap submit": true, "send reconcile": true, "swap reconcile": true,
	"bridge submit": true, "bridge reconcile": true, "bridge claim": true, "deposit reconcile": true,
	"swap orders create": true, "swap orders cancel": true, "swap orders watch": true,
	"earn submit": true, "earn reconcile": true, "borrow submit": true, "borrow reconcile": true, "loop submit": true, "loop reconcile": true,
	"lp submit": true, "lp reconcile": true,
}

// AllowMutations enables the ServiceMutations commands.
func (s *Service) AllowMutations(on bool) { s.allowMutations = on }

// Globals mirrors the executable's global options.
type Globals struct {
	Profile string
	Network string
	Account string
	Timeout time.Duration
}

// NewService returns a non-interactive service. Diagnostics go to stderr;
// nothing is ever written to stdout.
func NewService(version string, stderr io.Writer, getenv func(string) string) *Service {
	a := NewApp(version)
	a.Stdout = io.Discard
	a.Stderr = stderr
	a.Stdin = strings.NewReader("")
	a.StdinIsTTY = false
	a.ReadSecret = func(string) ([]byte, error) { return nil, errNoTTY }
	if getenv != nil {
		a.Getenv = getenv
	}
	return &Service{app: a}
}

// Commands returns the supported command paths and their summaries.
func (s *Service) Commands() map[string]string {
	out := map[string]string{}
	for k, h := range s.app.commands() {
		if !s.allowed(k, h) {
			continue
		}
		out[k] = h.summary
	}
	return out
}

// Call runs the command at path (e.g. "orders prepare") with typed flag
// values and positional args. It returns the same data the --json envelope
// carries, or an *output.Error.
func (s *Service) Call(ctx context.Context, path string, g Globals, flags map[string]any, args []string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.app.rpc = nil
	h, ok := s.app.commands()[path]
	if ok && !s.allowed(path, h) {
		if h.access == mcp.AccessMutation || h.access == mcp.AccessUnspecified && ServiceMutations[path] {
			return nil, output.Errorf(output.CodeUsage, "%q is a mutation and this server was not started with mutations enabled", path)
		}
		return nil, output.Errorf(output.CodeUsage, "%q is not available in-process; run it interactively with Oku Agent", path)
	}
	if !ok {
		return nil, output.Errorf(output.CodeUsage, "unknown command %q", path)
	}
	src, err := newMapFlags(h, flags)
	if err != nil {
		return nil, err
	}
	if g.Timeout == 0 {
		g.Timeout = defaultTimeout
	}
	if g.Timeout < 0 || g.Timeout > maxTimeout {
		return nil, output.Errorf(output.CodeUsage, "timeout must be between 1ns and %s", maxTimeout)
	}
	if g.Network != "" && g.Network != "mainnet" {
		return nil, output.Errorf(output.CodeNetworkUnsupported, "network %q is not supported: the Oku API currently serves Hyperliquid mainnet only", g.Network)
	}
	if args == nil {
		args = []string{}
	}
	var declared []urfave.Flag
	if h.flags != nil {
		declared = h.flags()
	}
	e := &env{app: s.app, cmd: newCheckedFlags(src, declared), args: args, ctx: ctx,
		g: globals{profile: g.Profile, network: g.Network, account: g.Account, json: true, timeout: g.Timeout, inProcess: true}}
	if err := h.args.check(h, len(e.args)); err != nil {
		return nil, output.As(err)
	}
	res, err := runChecked(h, e)
	if err != nil {
		return nil, output.As(err)
	}
	return res.data, nil
}

func (s *Service) allowed(path string, h *handler) bool {
	switch h.access {
	case mcp.AccessRead:
		return true
	case mcp.AccessMutation:
		return s.allowMutations
	case mcp.AccessUnspecified:
		return ServiceReads[path] || (s.allowMutations && ServiceMutations[path])
	default:
		return false
	}
}

// mapFlags implements flagSource from values already validated against the
// declared flag types. Accessors never coerce: Call rejects wrong types.
type mapFlags struct {
	values map[string]any
	given  map[string]any
}

// newMapFlags checks every given value against its declared flag type.
// Strings must be string; booleans bool; integers an exact int, int64 or
// json.Number integer (no floats, no silent truncation, int range checked);
// durations a time.Duration or a Go duration string.
func newMapFlags(h *handler, given map[string]any) (mapFlags, error) {
	m := map[string]any{}
	declared := map[string]urfave.Flag{}
	if h.flags != nil {
		for _, f := range h.flags() {
			name := f.Names()[0]
			declared[name] = f
			switch t := f.(type) {
			case *urfave.StringFlag:
				m[name] = t.Value
			case *urfave.BoolFlag:
				m[name] = t.Value
			case *urfave.IntFlag:
				m[name] = int64(t.Value)
			case *urfave.Int64Flag:
				m[name] = t.Value
			case *urfave.DurationFlag:
				m[name] = t.Value
			}
		}
	}
	for k, v := range given {
		f, ok := declared[k]
		if !ok {
			return mapFlags{}, output.Errorf(output.CodeUsage, "unknown option %q", k)
		}
		cv, err := checkType(f, v)
		if err != nil {
			return mapFlags{}, output.Errorf(output.CodeUsage, "option %q: %v", k, err)
		}
		if allowed := h.enums[k]; len(allowed) > 0 {
			valid := false
			for _, choice := range allowed {
				if cv == choice {
					valid = true
				}
			}
			if !valid {
				return mapFlags{}, output.Errorf(output.CodeUsage, "option %q must be one of %s", k, strings.Join(allowed, ", "))
			}
		}
		m[k] = cv
	}
	return mapFlags{values: m, given: given}, nil
}

func checkType(f urfave.Flag, v any) (any, error) {
	switch f.(type) {
	case *urfave.StringFlag:
		if s, ok := v.(string); ok {
			return s, nil
		}
		return nil, fmt.Errorf("must be a string")
	case *urfave.BoolFlag:
		if b, ok := v.(bool); ok {
			return b, nil
		}
		return nil, fmt.Errorf("must be a boolean")
	case *urfave.IntFlag, *urfave.Int64Flag:
		var n int64
		switch x := v.(type) {
		case int:
			n = int64(x)
		case int64:
			n = x
		case json.Number:
			i, err := strconv.ParseInt(string(x), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("must be an integer")
			}
			n = i
		default:
			return nil, fmt.Errorf("must be an integer")
		}
		if _, isInt := f.(*urfave.IntFlag); isInt && (n > math.MaxInt32 || n < math.MinInt32) {
			return nil, fmt.Errorf("out of range")
		}
		return n, nil
	case *urfave.DurationFlag:
		switch x := v.(type) {
		case time.Duration:
			return x, nil
		case string:
			d, err := time.ParseDuration(x)
			if err != nil {
				return nil, fmt.Errorf("must be a duration like 5m")
			}
			return d, nil
		}
		return nil, fmt.Errorf("must be a duration string")
	}
	return nil, fmt.Errorf("unsupported option type")
}

func (m mapFlags) String(n string) string {
	switch v := m.values[n].(type) {
	case string:
		return v
	}
	return ""
}

func (m mapFlags) IsSet(n string) bool { _, ok := m.given[n]; return ok }
func (m mapFlags) Bool(n string) bool  { b, _ := m.values[n].(bool); return b }
func (m mapFlags) Int(n string) int    { i, _ := m.values[n].(int64); return int(i) }
func (m mapFlags) Int64(n string) int64 {
	i, _ := m.values[n].(int64)
	return i
}
func (m mapFlags) Duration(n string) time.Duration { d, _ := m.values[n].(time.Duration); return d }
