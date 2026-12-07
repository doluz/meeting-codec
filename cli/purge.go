package cli

import (
	"bufio"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/doluz/meeting-codec/store"
)

func purgeCmd(g *globals) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "purge",
		Short: "Delete the whole memory folder",
		Long: `Delete the memory folder: every meeting, the archive, the index and the log.
Your sources (MeetStream, Fireflies and the others) keep their copies. This
cannot be undone. It refuses a folder that is not a Meeting Codec memory.`,
		Example: `  mcodec purge
  mcodec purge --yes --home /tmp/test-memory`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !store.Exists(g.home) {
				return exitWith(ExitNotFound, fmt.Errorf("no memory at %s", g.home))
			}
			if !yes {
				if g.noInput {
					return exitWith(ExitUsage, fmt.Errorf("purge needs --yes with --no-input"))
				}
				fmt.Fprintf(g.stderr, "Delete %s and every meeting in it? This cannot be undone. Type 'purge' to confirm: ", g.home)
				line, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				if strings.TrimSpace(line) != "purge" {
					return exitWith(ExitUsage, fmt.Errorf("not confirmed; nothing deleted"))
				}
			}
			if err := store.Purge(g.home); err != nil {
				return err
			}
			g.say("deleted %s", g.home)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return cmd
}
