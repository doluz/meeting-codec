package cli

import (
	"github.com/spf13/cobra"

	"github.com/doluz/meeting-codec/codec"
	"github.com/doluz/meeting-codec/mcp"
)

func serveCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "MCP server over stdio (seek, state, show, pending, apply_digest)",
		Long: `Serve the memory to any MCP client over stdio. It reads JSON-RPC from stdin
and writes replies to stdout; it opens no port. Register it once:

  claude mcp add --scope user meeting-codec -- mcodec serve
  codex mcp add meeting-codec -- mcodec serve`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := codec.Open(g.home)
			if err != nil {
				return err
			}
			s := &mcp.Server{C: c, Version: codec.Version}
			return s.Serve(cmd.Context(), cmd.InOrStdin(), g.stdout)
		},
	}
}
