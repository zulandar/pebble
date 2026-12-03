package cli

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/zulandar/pebble/internal/render"
	"github.com/zulandar/pebble/internal/skill"
	"github.com/zulandar/pebble/internal/version"
)

func newVersionCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print pb version, commit, build date, and platform",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			info := version.Current()
			if app.JSON {
				return render.WriteJSON(app.Out, info)
			}
			fmt.Fprintln(app.Out, info.String())
			return nil
		},
	}
}

func newSkillCmd(app *App) *cobra.Command {
	skillCmd := &cobra.Command{
		Use:   "skill",
		Short: "Install, print, or inspect the embedded Pebble agent SKILL.md",
	}

	skillCmd.AddCommand(
		newSkillInstallCmd(app),
		newSkillPrintCmd(app),
		newSkillStatusCmd(app),
	)
	return skillCmd
}

func newSkillInstallCmd(app *App) *cobra.Command {
	var (
		target   string
		dir      string
		global   bool
		agentsMD bool
		force    bool
		dryRun   bool
	)

	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install the embedded Pebble SKILL.md into the repository or user skill directory",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := skill.Install(skill.InstallOptions{
				WorkDir:  app.WorkDir,
				HomeDir:  app.HomeDir,
				Target:   target,
				Dir:      dir,
				Global:   global,
				AgentsMD: agentsMD,
				Force:    force,
				DryRun:   dryRun,
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, res)
			}

			prefix := ""
			if dryRun {
				prefix = "[dry-run] "
			}

			for _, p := range res.Installed {
				if dryRun {
					fmt.Fprintf(app.Out, "%swould install %s\n", prefix, p)
				} else {
					fmt.Fprintf(app.Out, "Installed %s\n", p)
				}
			}
			for _, p := range res.Unchanged {
				fmt.Fprintf(app.Out, "%s%s: already up to date\n", prefix, p)
			}
			if res.AgentsMD != nil {
				switch res.AgentsMD.Action {
				case "created":
					if dryRun {
						fmt.Fprintf(app.Out, "%swould create %s with Pebble pointer block\n", prefix, res.AgentsMD.Path)
					} else {
						fmt.Fprintf(app.Out, "Created %s with Pebble pointer block\n", res.AgentsMD.Path)
					}
				case "updated":
					if dryRun {
						fmt.Fprintf(app.Out, "%swould update Pebble pointer block in %s\n", prefix, res.AgentsMD.Path)
					} else {
						fmt.Fprintf(app.Out, "Updated Pebble pointer block in %s\n", res.AgentsMD.Path)
					}
				case "unchanged":
					fmt.Fprintf(app.Out, "%s%s: already up to date\n", prefix, res.AgentsMD.Path)
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&target, "target", skill.TargetAgents, "Target skill location (agents|claude|all)")
	cmd.Flags().StringVar(&dir, "dir", "", "Install <dir>/SKILL.md directly (overrides --target)")
	cmd.Flags().BoolVar(&global, "global", false, "Install to user-level skill directory (~/.agents or ~/.claude)")
	cmd.Flags().BoolVar(&agentsMD, "agents-md", false, "Insert/update fenced Pebble pointer block in <repo-root>/AGENTS.md")
	cmd.Flags().BoolVar(&force, "force", false, "Overwrite an existing modified SKILL.md")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview planned paths and actions without writing")
	return cmd
}

func newSkillPrintCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "print",
		Short: "Write the embedded SKILL.md template directly to stdout",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			tpl := skill.TemplateBytes()
			if app.JSON {
				return render.WriteJSON(app.Out, map[string]any{
					"version": version.Version,
					"sha256":  skill.TemplateSHA256(),
					"content": string(tpl),
				})
			}
			_, err := app.Out.Write(tpl)
			return err
		},
	}
}

func newSkillStatusCmd(app *App) *cobra.Command {
	var (
		target string
		dir    string
		global bool
	)

	cmd := &cobra.Command{
		Use:   "status",
		Short: "Check whether installed SKILL.md file(s) are missing, up_to_date, or outdated_or_modified",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			targets, _, err := skill.ResolveTargets(app.WorkDir, app.HomeDir, target, dir, global)
			if err != nil {
				return err
			}
			report, err := skill.CheckStatus(targets)
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, report)
			}

			for _, entry := range report.Targets {
				fmt.Fprintf(app.Out, "%-20s %s\n", entry.Status, entry.Path)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&target, "target", skill.TargetAgents, "Target skill location (agents|claude|all)")
	cmd.Flags().StringVar(&dir, "dir", "", "Check <dir>/SKILL.md directly (overrides --target)")
	cmd.Flags().BoolVar(&global, "global", false, "Check user-level skill directory (~/.agents or ~/.claude)")
	return cmd
}
