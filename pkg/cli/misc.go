package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	urfave "github.com/urfave/cli/v3"

	"github.com/oku-trade/oku-cli/pkg/api"
	"github.com/oku-trade/oku-cli/pkg/auth"
	"github.com/oku-trade/oku-cli/pkg/config"
	"github.com/oku-trade/oku-cli/pkg/journal"
	"github.com/oku-trade/oku-cli/pkg/output"
	"github.com/oku-trade/oku-cli/pkg/skills"
)

func skillFlags() []urfave.Flag {
	return []urfave.Flag{
		&urfave.StringFlag{Name: "target", Usage: "agent: jcode, claude or codex"},
		&urfave.StringFlag{Name: "dir", Usage: "explicit skills directory (overrides --target)"},
		&urfave.BoolFlag{Name: "force", Usage: "overwrite or remove files that differ from the bundled version"},
	}
}

func (a *App) cmdSkillsList(e *env) (*result, error) {
	list, err := skills.List()
	if err != nil {
		return nil, output.Wrap(output.CodeInternal, err, "listing skills")
	}
	targets := map[string]string{}
	for t := range skills.Targets {
		targets[t], _ = skills.ResolveDir(t, "")
	}
	return &result{data: map[string]any{"skills": list, "targets": targets}, human: func(w io.Writer) {
		if len(list) == 0 {
			fmt.Fprintln(w, "no skills bundled in this build")
			return
		}
		tw := newTable(w)
		fmt.Fprintln(tw, "SKILL\tFILES")
		for _, s := range list {
			fmt.Fprintf(tw, "%s\t%d\n", s.Name, len(s.Files))
		}
		tw.Flush()
	}}, nil
}

func (e *env) skillRoot() (string, error) {
	t, d := str(e, "target"), str(e, "dir")
	if t == "" && d == "" {
		return "", output.Errorf(output.CodeUsage, "pass --target jcode|claude|codex or --dir PATH")
	}
	root, err := skills.ResolveDir(t, d)
	if err != nil {
		return "", output.Wrap(output.CodeInvalidArgument, err, "skills target")
	}
	return root, nil
}

func skillsResult(root string, res []skills.FileResult, err error, verb string) (*result, error) {
	if errors.Is(err, skills.ErrExists) {
		return nil, output.Errorf(output.CodeConflict, "files under %s differ from the bundled skill; nothing was %s. Re-run with --force to replace them", root, verb).
			WithDetail("files", res)
	}
	if err != nil {
		return nil, output.Wrap(output.CodeInternal, err, "skills")
	}
	return &result{data: map[string]any{"root": root, "files": res}, human: func(w io.Writer) {
		tw := newTable(w)
		for _, r := range res {
			fmt.Fprintf(tw, "%s\t%s\n", r.Action, r.Path)
		}
		tw.Flush()
	}}, nil
}

func (a *App) cmdSkillsInstall(e *env) (*result, error) {
	root, err := e.skillRoot()
	if err != nil {
		return nil, err
	}
	res, err := skills.Install(root, e.cmd.Bool("force"))
	return skillsResult(root, res, err, "written")
}

func (a *App) cmdSkillsUninstall(e *env) (*result, error) {
	root, err := e.skillRoot()
	if err != nil {
		return nil, err
	}
	res, err := skills.Uninstall(root, e.cmd.Bool("force"))
	return skillsResult(root, res, err, "removed")
}

func (a *App) cmdDoctor(e *env) (*result, error) {
	type check struct {
		Name   string `json:"name"`
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	}
	checks := []check{}
	add := func(name string, ok bool, detail string) { checks = append(checks, check{name, ok, detail}) }
	p, err := e.profile()
	if err != nil {
		add("profile", false, output.As(err).Message)
	} else {
		if p.Name == "" {
			add("profile", false, fmt.Sprintf("no profile enrolled (%s, %s); run oku auth login", p.Network, p.APIURL))
		} else {
			add("profile", true, fmt.Sprintf("%s (%s, %s)", p.Name, p.Network, p.APIURL))
		}
		var mk api.GetMarketsResponse
		if err := e.perpsRead(p, "GetMarkets", map[string]string{"coin": "BTC"}, &mk); err != nil {
			add("oku_api", false, output.As(err).Message)
		} else {
			add("oku_api", len(mk.Markets) > 0, "PerpsService reachable")
		}
		if p.Name != "" {
			// Doctor probes without prompting, even in an interactive terminal.
			md, err := auth.LoadPrivyMetadata(p.Name)
			switch {
			case errors.Is(err, auth.ErrNoCredentials) && storeLabel(p.Name) == string(auth.StoreKeyring):
				add("credentials", false, "store keyring, but the credential item is missing; run oku auth login")
			case errors.Is(err, auth.ErrNoCredentials):
				add("credentials", true, "not logged in (public reads only)")
			case err != nil:
				add("credentials", false, credentialLoadError(err).Error())
			default:
				berr := e.checkBinding(md, p)
				add("credentials", berr == nil && md.Status == "active", fmt.Sprintf("%s, agent %s, store %s", md.Status, md.AgentAddress, storeLabel(p.Name)))
			}
			if j, err := journal.Open(p.Name); err == nil {
				un, err := j.Unresolved()
				onchainUn, oerr := j.UnresolvedOnchain()
				j.Close()
				switch {
				case err != nil:
					add("journal", false, err.Error())
				default:
					add("journal", len(un) == 0, fmt.Sprintf("%d unresolved intent(s)", len(un)))
				}
				switch {
				case oerr != nil:
					add("onchain_journal", false, oerr.Error())
				case len(onchainUn) == 0:
					add("onchain_journal", true, "0 unresolved onchain intent(s)")
				default:
					parts := make([]string, 0, len(onchainUn))
					for _, b := range onchainUn {
						parts = append(parts, fmt.Sprintf("chain %d blocked by %s intent %s (%s): run 'oku %s status --intent %s --profile %s'", b.Chain, b.Kind, b.ID, b.State, onchainCommand(b.Kind), b.ID, b.Profile))
					}
					add("onchain_journal", false, fmt.Sprintf("%d unresolved onchain intent(s), local journal gate, not the backend; %s", len(onchainUn), strings.Join(parts, "; ")))
				}
			}
		}
	}
	cfg, _ := config.Path()
	add("config", true, cfg)
	if f, err := config.Load(); err != nil {
		add("rpc", false, output.As(err).Message)
	} else if rows, err := a.rpcEntries(f); err != nil {
		add("rpc", false, err.Error())
	} else {
		parts := make([]string, 0, len(rows))
		for _, r := range rows {
			parts = append(parts, fmt.Sprintf("%d %s (%s)", r.Chain, r.URL, r.Source))
		}
		detail := "none configured; run oku rpc set CHAIN_ID URL or set OKU_RPC_URL_<CHAINID>"
		if len(parts) > 0 {
			detail = strings.Join(parts, ", ")
		}
		add("rpc", true, detail)
	}
	ok := true
	for _, c := range checks {
		ok = ok && c.OK
	}
	return &result{data: map[string]any{"ok": ok, "checks": checks}, human: func(w io.Writer) {
		tw := newTable(w)
		for _, c := range checks {
			mark := "ok"
			if !c.OK {
				mark = "FAIL"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", mark, c.Name, c.Detail)
		}
		tw.Flush()
	}}, nil
}
