package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/oku-trade/oku-cli/pkg/auth"
	"github.com/oku-trade/oku-cli/pkg/config"
	"github.com/oku-trade/oku-cli/pkg/output"
)

func saveProfiles(t *testing.T, apiURL, def string, names ...string) {
	t.Helper()
	f := &config.File{Version: 1, DefaultProfile: def, Profiles: map[string]*config.Profile{}}
	for _, n := range names {
		f.Profiles[n] = &config.Profile{Network: config.NetworkMainnet, APIURL: apiURL, Account: acct}
	}
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
}

func runJSON(t *testing.T, args ...string) output.Envelope {
	t.Helper()
	a, out, _ := telApp(t, nil, false)
	code := a.Run(append(args, "--json"))
	var env output.Envelope
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	want := 0
	if env.Error != nil {
		want = env.Error.Code.ExitCode()
	}
	if code != want {
		t.Fatalf("exit code %d, want %d: %s", code, want, out.String())
	}
	return env
}

func doctorProfileCheck(t *testing.T) (ok bool, detail string) {
	t.Helper()
	env := runJSON(t, "doctor")
	data, _ := env.Data.(map[string]any)
	if data["ok"] == nil {
		t.Fatalf("doctor data lacks ok: %v", env.Data)
	}
	for _, c := range data["checks"].([]any) {
		m := c.(map[string]any)
		if m["name"] == "profile" {
			if m["ok"] == false && data["ok"] != false {
				t.Fatalf("failed profile check must fail doctor: %v", data)
			}
			return m["ok"].(bool), m["detail"].(string)
		}
	}
	t.Fatal("no profile check")
	return
}

func TestDoctorProfileCheck(t *testing.T) {
	_, srv := newFake(t)

	telDirs(t)
	if ok, d := doctorProfileCheck(t); ok || !strings.Contains(d, "oku auth login") {
		t.Fatalf("no profile: ok=%v %q", ok, d)
	}
	saveProfiles(t, srv.URL, "", "a")
	if ok, d := doctorProfileCheck(t); ok || !strings.Contains(d, "no default profile") || strings.Contains(d, "oku auth login") {
		t.Fatalf("no default: ok=%v %q", ok, d)
	}
	saveProfiles(t, srv.URL, "a", "a")
	if ok, d := doctorProfileCheck(t); !ok || !strings.HasPrefix(d, "a ") {
		t.Fatalf("configured: ok=%v %q", ok, d)
	}
}

func TestAgentWalletMetadataForProfileStates(t *testing.T) {
	load := func(string) (*auth.Metadata, error) { t.Fatal("must not load credentials"); return nil, nil }
	for _, tc := range []struct {
		name string
		p    *resolved
		acct string
		code output.Code
		msg  string
	}{
		{"no profile", &resolved{}, "", output.CodeProfileNotFound, "oku auth login"},
		{"no default", &resolved{MissingDefault: true}, "", output.CodeProfileNotFound, "oku profiles use"},
		{"account mismatch", &resolved{Name: "a", Account: acct}, "0x2222222222222222222222222222222222222222", output.CodeAccountRequired, "--account"},
	} {
		_, err := agentWalletMetadataFor(tc.p, tc.acct, load)
		if err == nil {
			t.Errorf("%s: want error", tc.name)
			continue
		}
		oe := output.As(err)
		if oe.Code != tc.code || !strings.Contains(oe.Message, tc.msg) {
			t.Errorf("%s: %s %q", tc.name, oe.Code, oe.Message)
		}
	}
}

func TestNoProfileMutationAndRecipientQuote(t *testing.T) {
	telDirs(t)
	for _, args := range [][]string{
		{"swap", "quote", "--recipient", acct},
		{"bridge", "quote", "--recipient", acct},
	} {
		env := runJSON(t, args...)
		if env.Error == nil || env.Error.Code != output.CodeProfileNotFound {
			t.Errorf("%v: %+v", args, env.Error)
		}
	}
	e := &env{}
	_, err := e.tradeAccount(&resolved{})
	if err == nil {
		t.Fatal("tradeAccount: want error")
	}
	if oe := output.As(err); oe.Code != output.CodeProfileNotFound || !strings.Contains(oe.Message, "oku auth login") {
		t.Fatalf("tradeAccount: %v", oe)
	}
}
