package cmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/kubernetix-ai/kx/internal/config"
	"github.com/kubernetix-ai/kx/internal/mcp"
	"github.com/kubernetix-ai/kx/internal/ui"
	"github.com/kubernetix-ai/kx/internal/version"
)

func init() { register(newMCPCmd) }

func newMCPCmd(a *App) *cobra.Command {
	return &cobra.Command{
		Use:     "mcp",
		Short:   "Let an AI agent manage your apps (an MCP server)",
		GroupID: groupMore,
		Long: `Run an MCP (Model Context Protocol) server on standard input and output, so an AI agent
(Claude Code, Cursor, VS Code, Claude Desktop) can manage your apps with your kx login. Add it
to the agent rather than running it yourself: the command is kx, the argument mcp.

Its tools: list_apps, get_app, app_status, get_logs and usage only read; deploy, rollback and
set_env change an app, and agents ask you before using them. None deletes anything.

kx mcp uses the login for --org, KX_ORG, the folder's .kx.json or your last login, or KX_TOKEN.
Tools name the app by its id every time: KX_APP and .kx.json never choose one.`,
		Example: `  claude mcp add kubernetix -- kx mcp                   add kx to Claude Code
  claude mcp add kubernetix -- kx mcp --org acme-corp   for one organization`,
		Args: usageArgs(0, 0, ""),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runMCP(cmd.Context(), a, cmd)
		},
	}
}

func runMCP(ctx context.Context, a *App, cmd *cobra.Command) error {
	// Standard input and output carry the protocol, so kx mcp never logs in
	// by itself (that would prompt on them).
	a.autoLoggedIn = true
	if a.printer().InTTY {
		_, _ = fmt.Fprintln(a.Stderr, "kx mcp is an MCP server: it reads JSON-RPC on standard input. Add it to your AI agent instead,\nfor example: claude mcp add kubernetix -- kx mcp (Ctrl-D stops this one).")
	}
	srv := mcp.NewServer(mcp.Options{
		Version: version.Get().Version,
		NewSession: func() (mcp.Session, string, error) {
			s, err := a.mcpSession(cmd)
			if err != nil {
				return nil, "", err
			}
			return s, s.Cfg.Token, nil
		},
		Now: a.Now,
	})
	return srv.Serve(ctx, a.Stdin, a.Stdout)
}

// mcpSession resolves the login for one tool call, the way every command
// does, except that no app is chosen (tools pass app_id) and nothing can
// prompt or write to standard output.
func (a *App) mcpSession(cmd *cobra.Command) (*Session, error) {
	flags := config.Flags{Org: a.orgFlag, APIURL: a.apiURL, Dir: a.Dir}
	cfg, err := config.Resolve(flags, a.Getenv)
	if err != nil {
		return nil, err
	}
	cfg.App, cfg.AppID, cfg.AppSource = "", "", config.SourceUnset
	if err := refuseNameValueNames(cmd, cfg); err != nil {
		return nil, err
	}
	p := ui.New(strings.NewReader(""), a.Stderr, a.Stderr, a.Getenv, false)
	return &Session{App: a, P: p, Cfg: cfg, CI: cfg.CI, flags: flags, command: topCommand(cmd), path: cmd.CommandPath()}, nil
}
