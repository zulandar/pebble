package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"github.com/zulandar/pebble/internal/index"
	"github.com/zulandar/pebble/internal/knowledge"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/render"
	"github.com/zulandar/pebble/internal/store"
)

func newADRCmd(app *App) *cobra.Command {
	adrCmd := &cobra.Command{
		Use:   "adr",
		Short: "Manage Architecture Decision Records (ADRs)",
	}

	adrCmd.AddCommand(
		newADRNewCmd(app),
		newADRListCmd(app),
		newADRShowCmd(app),
		newADRAcceptCmd(app),
		newADRRejectCmd(app),
		newADRSupersedeCmd(app),
	)
	return adrCmd
}

func newADRNewCmd(app *App) *cobra.Command {
	var (
		summary      string
		contextText  string
		decision     string
		alternatives string
		consequences string
		tags         []string
		globs        []string
		sourceIssue  string
		accept       bool
	)

	cmd := &cobra.Command{
		Use:   "new <title>",
		Short: "Draft a new ADR (status=proposed unless --accept is set)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			title := strings.TrimSpace(args[0])
			if title == "" {
				return model.ErrValidation("ADR title cannot be empty")
			}

			s, err := app.openStore()
			if err != nil {
				return err
			}

			var created *model.ADR
			err = s.WithWriteLock(func() error {
				idx, err := index.OpenAndSync(s)
				if err != nil {
					return err
				}
				defer idx.Close()

				if sourceIssue != "" {
					if _, err := findIssueOrSuggest(idx, sourceIssue); err != nil {
						return err
					}
				}

				nextNum, err := s.NextADRNumber()
				if err != nil {
					return err
				}
				id := fmt.Sprintf("ADR-%04d", nextNum)
				nowStr := model.FormatTimeUTC(app.now())
				status := model.ADRProposed
				decidedAt := ""
				if accept {
					status = model.ADRAccepted
					decidedAt = nowStr
				}

				created = &model.ADR{
					ID:          id,
					Title:       title,
					Status:      status,
					Tags:        model.DedupeStrings(splitCommaFlags(tags)),
					Globs:       model.NormalizePaths(splitCommaFlags(globs)),
					SourceIssue: strings.TrimSpace(sourceIssue),
					Summary:     strings.TrimSpace(summary),
					CreatedAt:   nowStr,
					UpdatedAt:   nowStr,
					DecidedAt:   decidedAt,
					Body:        store.BuildADRBody(contextText, decision, alternatives, consequences),
				}
				if err := s.WriteADR(created); err != nil {
					return err
				}
				return idx.Sync()
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, created)
			}
			fmt.Fprintf(app.Out, "Created %s [%s]: %s (%s)\n", created.ID, created.Status, created.Title, created.Path)
			return nil
		},
	}

	cmd.Flags().StringVar(&summary, "summary", "", "Concise 1-2 sentence Decision summary for context injection")
	cmd.Flags().StringVar(&contextText, "context", "", "## Context section")
	cmd.Flags().StringVar(&decision, "decision", "", "## Decision section")
	cmd.Flags().StringVar(&alternatives, "alternatives", "", "## Alternatives Considered section")
	cmd.Flags().StringVar(&consequences, "consequences", "", "## Consequences section")
	cmd.Flags().StringSliceVar(&tags, "tags", nil, "Tags (comma-separated or repeatable)")
	cmd.Flags().StringSliceVar(&globs, "globs", nil, "File glob patterns (comma-separated or repeatable)")
	cmd.Flags().StringVar(&sourceIssue, "source-issue", "", "Originating issue ID")
	cmd.Flags().BoolVar(&accept, "accept", false, "Immediately ratify with status=accepted")
	return cmd
}

func newADRListCmd(app *App) *cobra.Command {
	var (
		status string
		tag    string
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List ADRs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, idx, err := app.openStoreAndIndex()
			if err != nil {
				return err
			}
			defer idx.Close()

			adrs, err := idx.AllADRs()
			if err != nil {
				return err
			}

			var filtered []*model.ADR
			for _, a := range adrs {
				if status != "" && !strings.EqualFold(status, "all") && !strings.EqualFold(a.Status, status) {
					continue
				}
				if tag != "" && !containsFold(a.Tags, tag) {
					continue
				}
				filtered = append(filtered, a)
			}

			if app.JSON {
				type compactADR struct {
					ID     string   `json:"id"`
					Status string   `json:"status"`
					Title  string   `json:"title"`
					Tags   []string `json:"tags,omitempty"`
					Globs  []string `json:"globs,omitempty"`
				}
				out := make([]compactADR, 0, len(filtered))
				for _, a := range filtered {
					out = append(out, compactADR{
						ID:     a.ID,
						Status: a.Status,
						Title:  a.Title,
						Tags:   a.Tags,
						Globs:  a.Globs,
					})
				}
				return render.WriteJSON(app.Out, out)
			}

			fmt.Fprint(app.Out, render.RenderADRList(filtered))
			return nil
		},
	}

	cmd.Flags().StringVar(&status, "status", "all", "Filter by status (accepted|proposed|superseded|deprecated|rejected|all)")
	cmd.Flags().StringVar(&tag, "tag", "", "Filter by tag")
	return cmd
}

func newADRShowCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Show the full ADR including Context, Decision, Alternatives & Consequences",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, idx, err := app.openStoreAndIndex()
			if err != nil {
				return err
			}
			defer idx.Close()

			adr, err := findADROrSuggest(idx, args[0])
			if err != nil {
				return err
			}
			if app.JSON {
				return render.WriteJSON(app.Out, adr)
			}
			fmt.Fprint(app.Out, render.RenderADRShow(adr))
			return nil
		},
	}
}

func newADRAcceptCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "accept <id>",
		Short: "Ratify an ADR (sets status=accepted and decided_at)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := app.openStore()
			if err != nil {
				return err
			}

			var updated *model.ADR
			err = s.WithWriteLock(func() error {
				idx, err := index.OpenAndSync(s)
				if err != nil {
					return err
				}
				defer idx.Close()

				adr, err := findADROrSuggest(idx, args[0])
				if err != nil {
					return err
				}
				nowStr := model.FormatTimeUTC(app.now())
				adr.Status = model.ADRAccepted
				adr.DecidedAt = nowStr
				adr.UpdatedAt = nowStr
				if err := s.WriteADR(adr); err != nil {
					return err
				}
				updated = adr
				return idx.Sync()
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, updated)
			}
			fmt.Fprintf(app.Out, "Accepted %s: %s\n", updated.ID, updated.Title)
			return nil
		},
	}
}

func newADRRejectCmd(app *App) *cobra.Command {
	var reason string

	cmd := &cobra.Command{
		Use:   "reject <id>",
		Short: "Reject a proposed ADR",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := app.openStore()
			if err != nil {
				return err
			}

			var updated *model.ADR
			err = s.WithWriteLock(func() error {
				idx, err := index.OpenAndSync(s)
				if err != nil {
					return err
				}
				defer idx.Close()

				adr, err := findADROrSuggest(idx, args[0])
				if err != nil {
					return err
				}
				adr.Status = model.ADRRejected
				adr.RejectReason = strings.TrimSpace(reason)
				adr.UpdatedAt = model.FormatTimeUTC(app.now())
				if err := s.WriteADR(adr); err != nil {
					return err
				}
				updated = adr
				return idx.Sync()
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, updated)
			}
			fmt.Fprintf(app.Out, "Rejected %s: %s\n", updated.ID, updated.Title)
			return nil
		},
	}

	cmd.Flags().StringVar(&reason, "reason", "", "Reason for rejection")
	return cmd
}

func newADRSupersedeCmd(app *App) *cobra.Command {
	var byID string

	cmd := &cobra.Command{
		Use:   "supersede <old-id>",
		Short: "Atomically supersede an old ADR with a new ADR",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(byID) == "" {
				return model.ErrValidation("--by <new-id> is required. Example: pb adr supersede %s --by ADR-0002", args[0])
			}

			s, err := app.openStore()
			if err != nil {
				return err
			}

			var oldADR, newADR *model.ADR
			err = s.WithWriteLock(func() error {
				idx, err := index.OpenAndSync(s)
				if err != nil {
					return err
				}
				defer idx.Close()

				oldADR, err = findADROrSuggest(idx, args[0])
				if err != nil {
					return err
				}
				newADR, err = findADROrSuggest(idx, byID)
				if err != nil {
					return err
				}
				if oldADR.ID == newADR.ID {
					return model.ErrValidation("cannot supersede %s by itself", oldADR.ID)
				}

				nowStr := model.FormatTimeUTC(app.now())
				oldADR.Status = model.ADRSuperseded
				oldADR.SupersededBy = newADR.ID
				oldADR.UpdatedAt = nowStr

				newADR.Supersedes = oldADR.ID
				newADR.Status = model.ADRAccepted
				if newADR.DecidedAt == "" {
					newADR.DecidedAt = nowStr
				}
				newADR.UpdatedAt = nowStr

				if err := s.WriteADR(oldADR); err != nil {
					return err
				}
				if err := s.WriteADR(newADR); err != nil {
					return err
				}
				return idx.Sync()
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, map[string]any{
					"superseded": oldADR,
					"by":         newADR,
				})
			}
			fmt.Fprintf(app.Out, "Superseded %s by %s (now accepted)\n", oldADR.ID, newADR.ID)
			return nil
		},
	}

	cmd.Flags().StringVar(&byID, "by", "", "Replacement ADR ID")
	return cmd
}

func newRuleCmd(app *App) *cobra.Command {
	ruleCmd := &cobra.Command{
		Use:   "rule",
		Short: "Manage lightweight scoped rules & empirical invariants",
	}

	ruleCmd.AddCommand(
		newRuleSetCmd(app),
		newRuleGetCmd(app),
		newRuleListCmd(app),
		newRuleSupersedeCmd(app),
		newRuleRmCmd(app),
	)
	return ruleCmd
}

func newRuleSetCmd(app *App) *cobra.Command {
	var (
		title       string
		tags        []string
		globs       []string
		body        string
		useStdin    bool
		sourceIssue string
	)

	cmd := &cobra.Command{
		Use:   "set <key>",
		Short: "Create or update a scoped rule",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key := strings.TrimSpace(args[0])
			if err := model.ValidateRuleKey(key); err != nil {
				return err
			}

			if useStdin {
				raw, err := io.ReadAll(app.In)
				if err != nil {
					return err
				}
				body = strings.TrimSpace(string(raw))
			}

			s, err := app.openStore()
			if err != nil {
				return err
			}

			var saved *model.Rule
			err = s.WithWriteLock(func() error {
				idx, err := index.OpenAndSync(s)
				if err != nil {
					return err
				}
				defer idx.Close()

				if sourceIssue != "" {
					if _, err := findIssueOrSuggest(idx, sourceIssue); err != nil {
						return err
					}
				}

				existing, err := idx.GetRule(key)
				if err != nil {
					return err
				}

				rule := &model.Rule{
					Key:    key,
					Status: model.RuleActive,
				}
				if existing != nil {
					*rule = *existing
					rule.Status = model.RuleActive
				}

				if cmd.Flags().Changed("title") {
					rule.Title = strings.TrimSpace(title)
				} else if rule.Title == "" {
					rule.Title = key
				}
				if cmd.Flags().Changed("tags") {
					rule.Tags = model.DedupeStrings(splitCommaFlags(tags))
				}
				if cmd.Flags().Changed("globs") {
					rule.Globs = model.NormalizePaths(splitCommaFlags(globs))
				}
				if cmd.Flags().Changed("source-issue") {
					rule.SourceIssue = strings.TrimSpace(sourceIssue)
				}
				if cmd.Flags().Changed("body") || useStdin {
					rule.Body = strings.TrimSpace(body)
				}
				rule.UpdatedAt = model.FormatTimeUTC(app.now())

				if err := s.WriteRule(rule); err != nil {
					return err
				}
				saved = rule
				return idx.Sync()
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, saved)
			}
			fmt.Fprintf(app.Out, "Saved rule %s (%dB)\n", saved.Key, saved.ByteSize)
			return nil
		},
	}

	cmd.Flags().StringVar(&title, "title", "", "Rule title")
	cmd.Flags().StringSliceVar(&tags, "tags", nil, "Tags (comma-separated or repeatable)")
	cmd.Flags().StringSliceVar(&globs, "globs", nil, "File glob patterns (comma-separated or repeatable)")
	cmd.Flags().StringVar(&body, "body", "", "Rule content")
	cmd.Flags().BoolVar(&useStdin, "stdin", false, "Read rule body from stdin")
	cmd.Flags().StringVar(&sourceIssue, "source-issue", "", "Originating issue ID")
	return cmd
}

func newRuleListCmd(app *App) *cobra.Command {
	var (
		status string
		tag    string
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List scoped rules",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, idx, err := app.openStoreAndIndex()
			if err != nil {
				return err
			}
			defer idx.Close()

			rules, err := idx.AllRules()
			if err != nil {
				return err
			}

			var filtered []*model.Rule
			for _, r := range rules {
				if status != "" && !strings.EqualFold(status, "all") && !strings.EqualFold(r.Status, status) {
					continue
				}
				if tag != "" && !containsFold(r.Tags, tag) {
					continue
				}
				filtered = append(filtered, r)
			}

			if app.JSON {
				type compactRule struct {
					Key      string   `json:"key"`
					Status   string   `json:"status"`
					Title    string   `json:"title"`
					Tags     []string `json:"tags,omitempty"`
					Globs    []string `json:"globs,omitempty"`
					ByteSize int      `json:"byte_size"`
				}
				out := make([]compactRule, 0, len(filtered))
				for _, r := range filtered {
					out = append(out, compactRule{
						Key:      r.Key,
						Status:   r.Status,
						Title:    r.Title,
						Tags:     r.Tags,
						Globs:    r.Globs,
						ByteSize: r.ByteSize,
					})
				}
				return render.WriteJSON(app.Out, out)
			}

			fmt.Fprint(app.Out, render.RenderRuleList(filtered))
			return nil
		},
	}

	cmd.Flags().StringVar(&status, "status", model.RuleActive, "Filter by status (active|superseded|deprecated|all)")
	cmd.Flags().StringVar(&tag, "tag", "", "Filter by tag")
	return cmd
}

func newRuleGetCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "get <key>",
		Short: "Show a rule by key",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, idx, err := app.openStoreAndIndex()
			if err != nil {
				return err
			}
			defer idx.Close()

			r, err := findRuleOrSuggest(idx, args[0])
			if err != nil {
				return err
			}
			if app.JSON {
				return render.WriteJSON(app.Out, r)
			}
			fmt.Fprint(app.Out, render.RenderRuleGet(r))
			return nil
		},
	}
}

func newRuleSupersedeCmd(app *App) *cobra.Command {
	var byTarget string

	cmd := &cobra.Command{
		Use:   "supersede <old-key>",
		Short: "Supersede a rule with another rule or graduate it to an ADR",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(byTarget) == "" {
				return model.ErrValidation("--by <new-key-or-adr-id> is required")
			}

			s, err := app.openStore()
			if err != nil {
				return err
			}

			var updated *model.Rule
			var resolvedBy string
			err = s.WithWriteLock(func() error {
				idx, err := index.OpenAndSync(s)
				if err != nil {
					return err
				}
				defer idx.Close()

				oldRule, err := findRuleOrSuggest(idx, args[0])
				if err != nil {
					return err
				}

				target := strings.TrimSpace(byTarget)
				if model.IsADRID(target) {
					adr, err := findADROrSuggest(idx, target)
					if err != nil {
						return err
					}
					resolvedBy = adr.ID
				} else {
					if target == oldRule.Key {
						return model.ErrValidation("cannot supersede rule %q by itself", oldRule.Key)
					}
					newRule, err := findRuleOrSuggest(idx, target)
					if err != nil {
						return err
					}
					resolvedBy = newRule.Key
				}

				oldRule.Status = model.RuleSuperseded
				oldRule.SupersededBy = resolvedBy
				oldRule.UpdatedAt = model.FormatTimeUTC(app.now())
				if err := s.WriteRule(oldRule); err != nil {
					return err
				}
				updated = oldRule
				return idx.Sync()
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, updated)
			}
			fmt.Fprintf(app.Out, "Superseded rule %s by %s\n", updated.Key, resolvedBy)
			return nil
		},
	}

	cmd.Flags().StringVar(&byTarget, "by", "", "Replacement rule key or ADR ID (e.g. ADR-0001)")
	return cmd
}

func newRuleRmCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "rm <key>",
		Short: "Delete a rule",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := app.openStore()
			if err != nil {
				return err
			}

			key := strings.TrimSpace(args[0])
			err = s.WithWriteLock(func() error {
				idx, err := index.OpenAndSync(s)
				if err != nil {
					return err
				}
				defer idx.Close()

				if _, err := findRuleOrSuggest(idx, key); err != nil {
					return err
				}
				if err := s.DeleteRule(key); err != nil {
					return err
				}
				return idx.Sync()
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, map[string]any{"deleted": key})
			}
			fmt.Fprintf(app.Out, "Deleted rule %s\n", key)
			return nil
		},
	}
}

func newContextCmd(app *App) *cobra.Command {
	var (
		issueID         string
		files           []string
		tags            []string
		query           string
		includeInactive bool
		full            bool
		maxTokens       int
	)

	cmd := &cobra.Command{
		Use:   "context",
		Short: "Retrieve scoped active ADRs (Decision-only) and Rules",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, idx, err := app.openStoreAndIndex()
			if err != nil {
				return err
			}
			defer idx.Close()

			var explicitADRs []string
			allFiles := splitCommaFlags(files)
			allTags := splitCommaFlags(tags)

			if issueID != "" {
				iss, err := findIssueOrSuggest(idx, issueID)
				if err != nil {
					return err
				}
				explicitADRs = append(explicitADRs, iss.ADRs...)
				allFiles = append(allFiles, iss.Files...)
				allTags = append(allTags, iss.Labels...)
			}

			adrs, err := idx.AllADRs()
			if err != nil {
				return err
			}
			rules, err := idx.AllRules()
			if err != nil {
				return err
			}

			var ftsADRs, ftsRules map[string]float64
			if strings.TrimSpace(query) != "" {
				ftsADRs, err = idx.SearchADRsFTS(query)
				if err != nil {
					return err
				}
				ftsRules, err = idx.SearchRulesFTS(query)
				if err != nil {
					return err
				}
			}

			items := knowledge.Retrieve(adrs, rules, ftsADRs, ftsRules, knowledge.QueryOptions{
				ExplicitADRs:    explicitADRs,
				Files:           allFiles,
				Tags:            allTags,
				Query:           query,
				IncludeInactive: includeInactive,
				Full:            full,
				RequireMatch:    false,
			})

			if app.JSON {
				return render.WriteJSON(app.Out, items)
			}

			fmt.Fprint(app.Out, render.RenderContext(items, full, maxTokens))
			return nil
		},
	}

	cmd.Flags().StringVar(&issueID, "issue", "", "Hydrate context for an issue's ADRs, files, and labels")
	cmd.Flags().StringSliceVar(&files, "file", nil, "Match against file path(s) (repeatable)")
	cmd.Flags().StringSliceVar(&tags, "tag", nil, "Match against tag(s) (repeatable)")
	cmd.Flags().StringVar(&query, "query", "", "FTS5 search query across ADRs and rules")
	cmd.Flags().BoolVar(&includeInactive, "include-inactive", false, "Include proposed, deprecated, rejected, and superseded items")
	cmd.Flags().BoolVar(&full, "full", false, "Emit full ADR rationale instead of Decision-only summaries")
	cmd.Flags().IntVar(&maxTokens, "max-tokens", 1200, "Maximum token budget")
	return cmd
}
