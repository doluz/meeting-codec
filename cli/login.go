package cli

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	mcpsrc "github.com/doluz/meeting-codec/connectors/mcp"
)

func loginCmd(g *globals) *cobra.Command {
	var label, scope, clientID, clientSecretEnv string
	var port int
	var noBrowser bool
	cmd := &cobra.Command{
		Use:   "login <mcp-url>",
		Short: "sign in to a meeting tool's MCP server (OAuth in your browser)",
		Long: `Sign in to an MCP server that requires it. Your browser opens the vendor's
own sign-in page; Meeting Codec never sees your password. The tokens are
saved in a file only you can read, outside the memory folder, and are
refreshed automatically. Only read scopes are requested.

  mcodec login https://mcp.example.com/mcp --label notes
  mcodec encode --from mcp --opt label=notes --opt url=https://mcp.example.com/mcp ...

Use the same --label here and in --opt label=, so each server keeps its own
sign-in. Without dynamic client registration at the vendor, register a client
there with redirect http://127.0.0.1:<port>/callback and pass --client-id
and --port.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opt := mcpsrc.LoginOptions{
				URL: args[0], Label: label, Scope: scope, ClientID: clientID, RedirectPort: port,
				Out: g.stderr,
			}
			if clientSecretEnv != "" {
				opt.ClientSecret = strings.TrimSpace(os.Getenv(clientSecretEnv))
			}
			if !noBrowser && !g.noInput {
				opt.Open = openBrowser
			}
			path, err := mcpsrc.Login(cmd.Context(), opt)
			if err != nil {
				return err
			}
			if g.json {
				return g.printJSON(map[string]string{"url": args[0], "label": label, "token_file": path})
			}
			g.say("Signed in. Saved to %s", path)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&label, "label", "", "the label you use with --opt label= for this server")
	f.StringVar(&scope, "scope", "", "scopes to request (default: the server's read scopes)")
	f.StringVar(&clientID, "client-id", "", "a client registered by hand with the vendor (skips dynamic registration)")
	f.StringVar(&clientSecretEnv, "client-secret-env", "", "environment variable holding that client's secret, if it has one")
	f.IntVar(&port, "port", 0, "fixed callback port on 127.0.0.1 (for a hand-registered client)")
	f.BoolVar(&noBrowser, "no-browser", false, "print the sign-in link instead of opening the browser")
	return cmd
}

func logoutCmd(g *globals) *cobra.Command {
	var label string
	cmd := &cobra.Command{
		Use:   "logout <mcp-url>",
		Short: "delete the saved sign-in for an MCP server",
		Long: `Delete the tokens that login saved. To also end the session at the vendor,
remove Meeting Codec from the connected apps in the vendor's settings.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ok, err := mcpsrc.Logout("", label, args[0])
			if err != nil {
				return err
			}
			if g.json {
				return g.printJSON(map[string]bool{"deleted": ok})
			}
			if ok {
				g.say("Signed out.")
			} else {
				g.say("No saved sign-in for %s (label %s).", args[0], strconv.Quote(label))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&label, "label", "", "the label used at login")
	return cmd
}

// openBrowser opens u in the default browser. The URL is passed as one
// argument, never through a shell.
func openBrowser(u string) error {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", u)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		c = exec.Command("xdg-open", u)
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("open browser: %w", err)
	}
	go c.Wait() //nolint:errcheck // reap the opener
	return nil
}
