package cli

import (
	"fmt"
	"sort"

	"github.com/spf13/cobra"
	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/graph"
	"github.com/zulandar/pebble/internal/index"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/render"
	"github.com/zulandar/pebble/internal/store"
)

func newInitCmd(app *App) *cobra.Command {
	var prefix string
	var adrDir string

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a Pebble repository in the current directory",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := store.Init(app.WorkDir, prefix, adrDir)
			if err != nil {
				return err
			}
			// Warm initial empty index.
			idx, err := index.OpenAndSync(s)
			if err == nil {
				_ = idx.Close()
			}
			if app.JSON {
				return render.WriteJSON(app.Out, map[string]any{
					"root":       s.Root,
					"pebble_dir": s.PebbleDir,
					"adr_dir":    s.ADRDir(),
					"config":     s.Config,
				})
			}
			fmt.Fprintf(app.Out, "Initialized Pebble in %s (prefix=%s, adr_dir=%s)\n", s.Root, s.Config.Prefix, s.Config.ADRDir)
			return nil
		},
	}

	cmd.Flags().StringVar(&prefix, "prefix", "", "Issue ID prefix (auto-derived 3-letter prefix if omitted)")
	cmd.Flags().StringVar(&adrDir, "adr-dir", "docs/adr", "Directory for Architecture Decision Records")
	return cmd
}

func newPrimeCmd(app *App) *cobra.Command {
	var maxTokens int

	cmd := &cobra.Command{
		Use:   "prime",
		Short: "Ultra-compact session bootstrap & compaction recovery summary",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			issues, err := st.AllIssues(ctx)
			if err != nil {
				return err
			}
			adrs, err := st.AllADRs(ctx, backend.ADRListOptions{IncludeInactive: true, IncludeGlobal: true})
			if err != nil {
				return err
			}
			rules, err := st.AllRules(ctx, backend.RuleListOptions{IncludeGlobal: true})
			if err != nil {
				return err
			}

			now := app.now()
			g := graph.Build(issues)
			ready := g.ReadyIssues(now, graph.ReadyFilter{})

			var counts render.PrimeCounts
			var inProg []render.PrimeInProgressIssue
			for _, iss := range issues {
				switch iss.Status {
				case model.StatusOpen, model.StatusTriaged, model.StatusChangesRequested:
					counts.Open++
					if g.IsBlocked(iss.ID) {
						counts.Blocked++
					}
				case model.StatusBlocked:
					counts.Open++
					counts.Blocked++
				case model.StatusInProgress, model.StatusInReview, model.StatusApproved:
					counts.InProgress++
					inProg = append(inProg, render.PrimeInProgressIssue{
						ID:           iss.ID,
						Priority:     iss.Priority,
						Title:        iss.Title,
						Owner:        iss.Owner,
						LeaseUntil:   iss.LeaseUntil,
						LeaseExpired: iss.IsLeaseExpired(now),
					})
				case model.StatusClosed, model.StatusSignedOff:
					counts.Closed++
				case model.StatusDeferred:
					counts.Deferred++
				}
			}
			counts.Ready = len(ready)

			sort.Slice(inProg, func(i, j int) bool {
				if inProg[i].Priority != inProg[j].Priority {
					return inProg[i].Priority < inProg[j].Priority
				}
				return inProg[i].ID < inProg[j].ID
			})

			var proposed []render.PrimeProposedADR
			for _, a := range adrs {
				switch {
				case model.IsActiveADRStatus(a.Status):
					counts.ADRsAccepted++
				case a.Status == model.ADRProposed:
					counts.ADRsProposed++
					proposed = append(proposed, render.PrimeProposedADR{
						ID:    a.ID,
						Title: a.Title,
					})
				}
			}

			for _, r := range rules {
				if r.Status == model.RuleActive {
					counts.RulesActive++
				}
			}

			topN := len(ready)
			if topN > 5 {
				topN = 5
			}
			readyCompact := make([]render.CompactIssue, 0, topN)
			for i := 0; i < topN; i++ {
				readyCompact = append(readyCompact, render.ToCompactIssue(ready[i].Issue, ready[i].UnblocksCount))
			}

			payload := render.PrimePayload{
				Counts:       counts,
				ProposedADRs: proposed,
				InProgress:   inProg,
				Ready:        readyCompact,
				CheatSheet:   render.DefaultCheatSheet,
			}

			if app.JSON {
				return render.WriteJSON(app.Out, payload)
			}

			fmt.Fprint(app.Out, render.RenderPrime(payload, maxTokens))
			return nil
		},
	}

	cmd.Flags().IntVar(&maxTokens, "max-tokens", 600, "Maximum token budget (estimated as bytes/4)")
	return cmd
}
