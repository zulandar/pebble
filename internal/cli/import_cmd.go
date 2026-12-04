package cli

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/zulandar/pebble/internal/importer"
	"github.com/zulandar/pebble/internal/index"
	"github.com/zulandar/pebble/internal/render"
)

func newImportCmd(app *App) *cobra.Command {
	importCmd := &cobra.Command{
		Use:   "import",
		Short: "Import issues from external formats",
	}

	beadsCmd := &cobra.Command{
		Use:   "beads <issues.jsonl>",
		Short: "Import a Beads (`bd export`) JSONL file into .pebble/issues/*.md",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := app.openMarkdownStore()
			if err != nil {
				return err
			}

			var res *importer.ImportResult
			err = s.WithWriteLock(func() error {
				res, err = importer.ImportBeadsJSONL(s, args[0])
				if err != nil {
					return err
				}
				idx, err := index.OpenAndSync(s)
				if err != nil {
					return err
				}
				return idx.Close()
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, res)
			}
			fmt.Fprintf(app.Out, "Imported %d issues from %s (%d skipped)\n", res.Imported, args[0], res.Skipped)
			for _, w := range res.Warnings {
				fmt.Fprintf(app.Err, "warning: %s\n", w)
			}
			return nil
		},
	}

	importCmd.AddCommand(beadsCmd)
	return importCmd
}
