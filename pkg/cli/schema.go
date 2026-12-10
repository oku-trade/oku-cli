package cli

import (
	"fmt"
	"strings"

	urfave "github.com/urfave/cli/v3"
)

var flagEnums = map[string]map[string][]string{
	"orders prepare":     {"side": {"buy", "sell"}, "type": {"limit", "market", "stop_market", "stop_limit", "take_market", "take_limit", "twap", "scale", "trailing_stop"}, "tif": {"gtc", "ioc", "alo"}},
	"orders modify":      {"side": {"buy", "sell"}, "tpsl": {"tp", "sl"}, "tif": {"gtc", "ioc", "alo"}},
	"positions leverage": {"mode": {"cross", "isolated"}},
	"auth login":         {"credential-store": {"file", "keyring"}},
	"auth migrate":       {"to": {"file", "keyring"}},
	"swap orders list":   {"state": {"active", "triggered", "executing", "filled", "failed", "cancelled"}},
	"pnl":                {"range": {"1d", "7d", "30d", "all"}},
}

var requiredFlags = map[string][]string{
	"send prepare":       {"chain", "token", "amount"},
	"send submit":        {"intent", "digest"},
	"send status":        {"intent"},
	"send reconcile":     {"intent", "tx-hash"},
	"swap reconcile":     {"intent", "tx-hash"},
	"deposit prepare":    {"amount"},
	"deposit submit":     {"intent", "digest"},
	"deposit status":     {"intent"},
	"orders prepare":     {"market", "side", "type"},
	"orders submit":      {"intent", "digest"},
	"orders cancel":      {"market"},
	"orders modify":      {"market", "order-id", "side", "size"},
	"orders cancel-twap": {"market", "twap-id"},
	"orders status":      {"intent"},
	"orders abandon":     {"intent"},
	"positions leverage": {"market", "leverage", "mode"},
	"positions margin":   {"market", "amount"},
	"drafts repair":      {"stdin"},
	"swap orders create": {"chain", "token"},
	"swap orders cancel": {"order"},
}

type inputField struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required,omitempty"`
	Default  any    `json:"default"`
	Usage    string `json:"usage"`
}

func fields(h *handler) []inputField {
	var out []inputField
	if h.flags == nil {
		return out
	}
	for _, f := range h.flags() {
		x := inputField{Name: f.Names()[0]}
		switch t := f.(type) {
		case *urfave.StringFlag:
			x.Type, x.Default, x.Usage = "string", t.Value, t.Usage
		case *urfave.BoolFlag:
			x.Type, x.Default, x.Usage = "boolean", t.Value, t.Usage
		case *urfave.IntFlag:
			x.Type, x.Default, x.Usage = "integer", t.Value, t.Usage
		case *urfave.Int64Flag:
			x.Type, x.Default, x.Usage = "integer", t.Value, t.Usage
		case *urfave.DurationFlag:
			x.Type, x.Default, x.Usage = "duration", t.Value.String(), t.Usage
		default:
			continue
		}
		x.Required = h.required[x.Name]
		out = append(out, x)
	}
	return out
}

// InputSchema returns the draft 2020-12 schema generated from live command flags.
func InputSchema(path string) (map[string]any, error) {
	const mainnetWETH = "0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2"
	h, ok := (&App{}).commandTable()[path]
	if !ok || h.flags == nil {
		return nil, fmt.Errorf("no input schema for %q", path)
	}
	props := map[string]any{}
	required := []string{}
	example := map[string]any{}
	for _, f := range fields(h) {
		t := f.Type
		p := map[string]any{"description": f.Usage, "default": f.Default}
		if t == "duration" {
			t = "string"
			p["pattern"] = `^-?(?:[0-9]+(?:\.[0-9]+)?(?:ns|us|µs|ms|s|m|h))+$`
		}
		p["type"] = t
		if e := h.enums[f.Name]; len(e) > 0 {
			p["enum"] = e
		}
		props[f.Name] = p
		if f.Required {
			required = append(required, f.Name)
		}
		if f.Required {
			switch f.Type {
			case "integer":
				example[f.Name] = 1
			case "boolean":
				example[f.Name] = true
			default:
				example[f.Name] = "BTC"
			}
			if e := h.enums[f.Name]; len(e) > 0 {
				example[f.Name] = e[0]
			}
			switch f.Name {
			case "size", "amount":
				example[f.Name] = "0.0002"
			case "digest":
				example[f.Name] = strings.Repeat("0", 64)
			case "mode":
				example[f.Name] = "cross"
			case "market":
				example[f.Name] = "BTC"
			case "intent":
				example[f.Name] = "example-intent"
			case "account":
				example[f.Name] = "0x000000000000000000000000000000000000dEaD"
			case "chain":
				// Ethereum mainnet: Morpho Bundler3, Euler and Uniswap
				// liquidity are all deployed there.
				example[f.Name] = "1"
			case "token", "amount-token":
				example[f.Name] = "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48" // USDC
			case "token0":
				example[f.Name] = mainnetWETH
			case "token1":
				example[f.Name] = "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48" // USDC
			case "fee":
				example[f.Name] = 500
			case "vault":
				example[f.Name] = "0xBEEF01735c132Ada46AA9aA4c54623cAA92A64CB" // Steakhouse USDC
			case "deposit":
				example[f.Name] = "100"
			case "target-leverage":
				example[f.Name] = "2"
			case "percent":
				example[f.Name] = "50"
			case "token-id":
				example[f.Name] = "1"
			case "tx-hash":
				example[f.Name] = "0x" + strings.Repeat("0", 64)
			case "order":
				example[f.Name] = "so-example"
			}
		}
	}
	if path == "orders prepare" {
		example["price"] = "60000"
		example["size"] = "0.0002"
	}
	if path == "orders cancel" {
		example["order-id"] = 1
	}
	if path == "orders modify" {
		example["price"] = "60000"
	}

	switch path {
	case "earn prepare":
		example["deposit"] = "100"
	case "borrow prepare", "loop open", "loop adjust", "loop unwind":
		example["market"] = "0x64d65c9a2d91c36d56fbc42d69e979335320169b3df63bf92789e2c8883fcc64"
		if path == "borrow prepare" {
			example["supply-collateral"] = "0.01"
		}
		if path == "loop adjust" {
			example["target-leverage"] = "2"
		}
	case "lp open prepare":
		example["range-percent"] = "5"
	case "swap orders create":
		example["token"] = mainnetWETH
		example["all"] = true
		example["stop-loss-pct"] = "10"
	}
	s := map[string]any{"$schema": "https://json-schema.org/draft/2020-12/schema", "$id": "https://oku.trade/schemas/oku.cli/v1/" + strings.ReplaceAll(path, " ", "-") + ".input.json", "title": "oku " + path + " input", "type": "object", "additionalProperties": false, "properties": props, "examples": []any{example}}
	if len(required) > 0 {
		s["required"] = required
	}
	if path == "orders prepare" {
		s["allOf"] = []any{map[string]any{
			"if":   map[string]any{"properties": map[string]any{"close-position": map[string]any{"const": true}}, "required": []string{"close-position"}},
			"then": map[string]any{"properties": map[string]any{"type": map[string]any{"enum": []string{"stop_market", "stop_limit", "take_market", "take_limit"}}}},
			"else": map[string]any{"required": []string{"size"}},
		}}
	}
	if path == "orders cancel" {
		s["oneOf"] = []any{
			map[string]any{"required": []string{"order-id"}, "not": map[string]any{"required": []string{"order-ids"}}},
			map[string]any{"required": []string{"order-ids"}, "not": map[string]any{"required": []string{"order-id"}}},
		}
	}
	return s, nil
}
