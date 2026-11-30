package cli

import (
	"strings"
	"testing"

	"github.com/oku-trade/oku-cli/pkg/journal"
	"github.com/oku-trade/oku-cli/pkg/output"
)

func TestOnchainBlockedNamesLocalGateAndNextCommand(t *testing.T) {
	err := onchainBlocked(&journal.OnchainBlockedError{Profile: "default", ID: "oku-abc", Kind: "swap", State: "sending", Chain: 30})
	if err.Code != output.CodeOutcomeUnknown || err.ExecutionState != output.ExecNone {
		t.Fatalf("code/exec = %s/%s", err.Code, err.ExecutionState)
	}
	want := "oku swap status --intent oku-abc --profile default"
	if err.Details["next_command"] != want || !strings.Contains(err.Message, want) {
		t.Fatalf("next command missing: %+v", err)
	}
	for _, s := range []string{"chain 30", "not the Oku backend", "orders reconcile"} {
		if !strings.Contains(err.Message, s) {
			t.Fatalf("message lacks %q: %s", s, err.Message)
		}
	}
	if h, _ := err.Details["hint"].(string); !strings.Contains(h, "oku swap reconcile --intent oku-abc") {
		t.Fatalf("hint = %q", h)
	}
}

func TestOnchainCommandGroups(t *testing.T) {
	for kind, want := range map[string]string{"swap": "swap", "send": "send", "deposit": "deposit", "bridge": "bridge", "claim": "bridge", merklClaimKind: "merkl claim", "lp": "lp", "loop": "loop"} {
		if got := onchainCommand(kind); got != want {
			t.Errorf("%s: %s, want %s", kind, got, want)
		}
	}
}
