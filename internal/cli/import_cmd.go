package cli

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/zulandar/pebble/internal/importer"
	"github.com/zulandar/pebble/internal/index"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/render"
)

func newImportCmd(app *App) *cobra.Command {
	importCmd := &cobra.Command{
		Use:   "import",
		Short: "Import issues, rules, and ADRs from external formats or Markdown repositories",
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

	var (
		projectSlug       string
		srcDir            string
		repoURL           string
		defaultBranch     string
		requiredReviewers []string
	)
	markdownCmd := &cobra.Command{
		Use:   "markdown",
		Short: "Import existing .pebble/issues/, .pebble/rules/, and docs/adr/ Markdown files into PostgreSQL idempotently",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := strings.TrimSpace(srcDir)
			if dir == "" || dir == "." {
				if app.WorkDir != "" {
					dir = app.WorkDir
				} else {
					dir = "."
				}
			} else if !filepath.IsAbs(dir) && app.WorkDir != "" {
				dir = filepath.Join(app.WorkDir, dir)
			}

			// Temporarily apply explicit --project flag override when opening target backend.
			origProject := app.Project
			if strings.TrimSpace(projectSlug) != "" {
				app.Project = strings.TrimSpace(projectSlug)
			}
			defer func() { app.Project = origProject }()

			// Default target backend to postgres if user didn't explicitly force markdown.
			origBackend := app.Backend
			if app.Backend == "" && app.getenv("PEBBLE_BACKEND") == "" && app.getenv("PEBBLE_DATABASE_URL") != "" {
				app.Backend = model.BackendPostgres
			}
			defer func() { app.Backend = origBackend }()

			ctx := cmd.Context()
			dst, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer dst.Close()

			res, err := importer.ImportMarkdownToStore(ctx, dir, dst, importer.MarkdownImportOptions{
				ProjectSlug:       dst.ProjectSlug(),
				RepoURL:           strings.TrimSpace(repoURL),
				DefaultBranch:     strings.TrimSpace(defaultBranch),
				RequiredReviewers: splitCommaFlags(requiredReviewers),
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, res)
			}
			fmt.Fprintf(app.Out, "Imported Markdown repo into project %q: %d issues created, %d updated, %d ADRs, %d rules\n",
				res.Project, res.IssuesCreated, res.IssuesUpdated, res.ADRsImported, res.RulesImported)
			for _, w := range res.Warnings {
				fmt.Fprintf(app.Err, "warning: %s\n", w)
			}
			return nil
		},
	}

	markdownCmd.Flags().StringVar(&projectSlug, "project", "", "Target project slug (defaults to PEBBLE_PROJECT or config prefix)")
	markdownCmd.Flags().StringVar(&srcDir, "dir", ".", "Source repository directory containing .pebble/")
	markdownCmd.Flags().StringVar(&repoURL, "repo-url", "", "Optional Git repository URL to record on the project")
	markdownCmd.Flags().StringVar(&defaultBranch, "default-branch", "main", "Default Git branch for the project")
	markdownCmd.Flags().StringSliceVar(&requiredReviewers, "required-reviewers", nil, "Required reviewer roles (default svc-security,svc-qa)")

	importCmd.AddCommand(beadsCmd, markdownCmd)
	return importCmd
}
