package cli

import (
	"bytes"
	"fmt"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/graph"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/render"
	"github.com/zulandar/pebble/internal/store"
)

func newReadyCmd(app *App) *cobra.Command {
	var (
		limit     int
		issueType string
		label     string
		parent    string
		fields    string
		full      bool
		maxTokens int
	)

	cmd := &cobra.Command{
		Use:   "ready",
		Short: "List transitively ready issues sorted by priority and impact",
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

			g := graph.Build(issues)
			ranked := g.ReadyIssues(app.now(), graph.ReadyFilter{
				Type:   issueType,
				Label:  label,
				Parent: parent,
			})
			if limit > 0 && len(ranked) > limit {
				ranked = ranked[:limit]
			}

			var fieldList []string
			if strings.TrimSpace(fields) != "" {
				fieldList = splitCommaFlags([]string{fields})
			}

			if app.JSON {
				if len(fieldList) > 0 {
					return render.WriteJSON(app.Out, render.SelectIssueFields(ranked, fieldList))
				}
				if full {
					type fullItem struct {
						*model.Issue
						UnblocksCount int `json:"unblocks_count"`
					}
					out := make([]fullItem, 0, len(ranked))
					for _, r := range ranked {
						out = append(out, fullItem{Issue: r.Issue, UnblocksCount: r.UnblocksCount})
					}
					return render.WriteJSON(app.Out, out)
				}
				out := make([]render.CompactIssue, 0, len(ranked))
				for _, r := range ranked {
					out = append(out, render.ToCompactIssue(r.Issue, r.UnblocksCount))
				}
				return render.WriteJSON(app.Out, out)
			}

			fmt.Fprint(app.Out, render.RenderReadyList(ranked, full, fieldList, maxTokens))
			return nil
		},
	}

	cmd.Flags().IntVar(&limit, "limit", 10, "Maximum number of ready issues to display")
	cmd.Flags().StringVar(&issueType, "type", "", "Filter by issue type")
	cmd.Flags().StringVar(&label, "label", "", "Filter by label")
	cmd.Flags().StringVar(&parent, "parent", "", "Filter by parent issue ID")
	cmd.Flags().StringVar(&fields, "fields", "", "Comma-separated list of fields to include")
	cmd.Flags().BoolVar(&full, "full", false, "Include full issue details")
	cmd.Flags().IntVar(&maxTokens, "max-tokens", 0, "Optional maximum token budget")
	return cmd
}

func newListCmd(app *App) *cobra.Command {
	var (
		status    string
		issueType string
		label     string
		parent    string
		query     string
		limit     int
		full      bool
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List or search issues using full-text search",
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

			var ftsScores map[string]float64
			if strings.TrimSpace(query) != "" {
				ftsScores, err = st.SearchIssues(ctx, query)
				if err != nil {
					return err
				}
			}

			g := graph.Build(issues)
			var filtered []*model.Issue
			for _, iss := range issues {
				if status != "" && !strings.EqualFold(iss.Status, status) {
					continue
				}
				if issueType != "" && !strings.EqualFold(iss.Type, issueType) {
					continue
				}
				if parent != "" && iss.Parent != parent {
					continue
				}
				if label != "" && !containsFold(iss.Labels, label) {
					continue
				}
				if ftsScores != nil {
					if _, ok := ftsScores[iss.ID]; !ok {
						continue
					}
				}
				filtered = append(filtered, iss)
			}

			sort.Slice(filtered, func(i, j int) bool {
				if ftsScores != nil {
					si, sj := ftsScores[filtered[i].ID], ftsScores[filtered[j].ID]
					if si != sj {
						return si > sj
					}
				}
				if filtered[i].Priority != filtered[j].Priority {
					return filtered[i].Priority < filtered[j].Priority
				}
				if filtered[i].CreatedAt != filtered[j].CreatedAt {
					return filtered[i].CreatedAt < filtered[j].CreatedAt
				}
				return filtered[i].ID < filtered[j].ID
			})

			if limit > 0 && len(filtered) > limit {
				filtered = filtered[:limit]
			}

			unblocks := make(map[string]int, len(filtered))
			for _, iss := range filtered {
				unblocks[iss.ID] = g.UnblocksCount(iss.ID)
			}

			if app.JSON {
				if full {
					return render.WriteJSON(app.Out, filtered)
				}
				out := make([]render.CompactIssue, 0, len(filtered))
				for _, iss := range filtered {
					out = append(out, render.ToCompactIssue(iss, unblocks[iss.ID]))
				}
				return render.WriteJSON(app.Out, out)
			}

			fmt.Fprint(app.Out, render.RenderIssueList(filtered, unblocks, full))
			return nil
		},
	}

	cmd.Flags().StringVar(&status, "status", "", "Filter by status")
	cmd.Flags().StringVar(&issueType, "type", "", "Filter by type")
	cmd.Flags().StringVar(&label, "label", "", "Filter by label")
	cmd.Flags().StringVar(&parent, "parent", "", "Filter by parent issue ID")
	cmd.Flags().StringVar(&query, "query", "", "Full-text search query (SQLite FTS5 or Postgres tsvector)")
	cmd.Flags().IntVar(&limit, "limit", 25, "Maximum number of issues to return")
	cmd.Flags().BoolVar(&full, "full", false, "Include full issue details")
	return cmd
}

func newShowCmd(app *App) *cobra.Command {
	var (
		noContext   bool
		fullContext bool
		maxTokens   int
	)

	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show full issue details with scoped ADR & rule context",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			iss, err := findIssueOrSuggest(ctx, st, args[0])
			if err != nil {
				return err
			}
			allIssues, err := st.AllIssues(ctx)
			if err != nil {
				return err
			}
			g := graph.Build(allIssues)

			explicitMax := 0
			if cmd.Flags().Changed("max-tokens") && maxTokens > 0 {
				explicitMax = maxTokens
			}
			knowledgeBudget := resolveShowKnowledgeBudget(st.Config(), explicitMax, fullContext)

			payload, err := buildShowPayload(ctx, st, g, iss, !noContext, fullContext, knowledgeBudget)
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, payload)
			}

			fmt.Fprint(app.Out, render.RenderShow(payload, !noContext, fullContext, explicitMax))
			return nil
		},
	}

	cmd.Flags().BoolVar(&noContext, "no-context", false, "Omit parent, dependency, and knowledge context")
	cmd.Flags().BoolVar(&fullContext, "full-context", false, "Include full ADR rationale and all matched knowledge without token capping")
	cmd.Flags().IntVar(&maxTokens, "max-tokens", 0, "Override token budget (defaults to config token_budget for knowledge section)")
	return cmd
}

func newNextCmd(app *App) *cobra.Command {
	var (
		claim       bool
		owner       string
		ttlStr      string
		label       string
		issueType   string
		fullContext bool
		maxTokens   int
	)

	cmd := &cobra.Command{
		Use:   "next",
		Short: "Select (and optionally atomically claim) the #1 ready issue with scoped context",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			var ttl time.Duration
			if ttlStr != "" {
				ttl, err = time.ParseDuration(ttlStr)
				if err != nil || ttl <= 0 {
					return model.ErrValidation("invalid --ttl %q (expected Go duration like 2h or 30m)", ttlStr)
				}
			} else {
				ttl = st.Config().LeaseTTL()
			}

			explicitMax := 0
			if cmd.Flags().Changed("max-tokens") && maxTokens > 0 {
				explicitMax = maxTokens
			}
			knowledgeBudget := resolveShowKnowledgeBudget(st.Config(), explicitMax, fullContext)

			var selected *model.Issue
			if claim {
				selected, err = st.ClaimNextIssue(ctx, backend.ClaimOptions{
					Owner: defaultOwner(owner),
					Type:  issueType,
					Label: label,
					TTL:   ttl,
					Now:   app.now(),
				})
				if err != nil {
					return err
				}
			} else {
				issues, err := st.AllIssues(ctx)
				if err != nil {
					return err
				}
				g := graph.Build(issues)
				candidates := g.ClaimableIssues(app.now(), graph.ReadyFilter{
					Type:  issueType,
					Label: label,
				})
				if len(candidates) == 0 {
					return model.ErrNotFound("no ready issues found matching filters. Run 'pb list' to inspect all issues.")
				}
				selected = candidates[0].Issue
			}

			allIssues, err := st.AllIssues(ctx)
			if err != nil {
				return err
			}
			g := graph.Build(allIssues)
			if refreshed := g.Issues[selected.ID]; refreshed != nil {
				selected = refreshed
			}

			payload, err := buildShowPayload(ctx, st, g, selected, true, fullContext, knowledgeBudget)
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, payload)
			}
			fmt.Fprint(app.Out, render.RenderShow(payload, true, fullContext, explicitMax))
			return nil
		},
	}

	cmd.Flags().BoolVar(&claim, "claim", false, "Atomically claim the selected issue")
	cmd.Flags().StringVar(&owner, "owner", "", "Owner name when claiming")
	cmd.Flags().StringVar(&ttlStr, "ttl", "", "Lease duration (default from config.yaml, e.g. 2h)")
	cmd.Flags().StringVar(&label, "label", "", "Filter by label")
	cmd.Flags().StringVar(&issueType, "type", "", "Filter by type")
	cmd.Flags().BoolVar(&fullContext, "full-context", false, "Include full ADR rationale and all matched knowledge without token capping")
	cmd.Flags().IntVar(&maxTokens, "max-tokens", 0, "Override token budget (defaults to config token_budget for knowledge section)")
	return cmd
}

func newNewCmd(app *App) *cobra.Command {
	var (
		issueType      string
		priority       int
		status         string
		assignedRole   string
		parent         string
		blockedBy      []string
		discoveredFrom string
		adrs           []string
		labels         []string
		files          []string
		verifyCmds     []string
		desc           string
		acceptance     string
		forgejoIssue   int
	)

	cmd := &cobra.Command{
		Use:   "new <title>",
		Short: "Create a new issue",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			title := strings.TrimSpace(args[0])
			if title == "" {
				return model.ErrValidation("issue title cannot be empty")
			}

			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			var created *model.Issue
			err = st.WithTx(ctx, func(tx backend.Store) error {
				allIssues, err := tx.AllIssues(ctx)
				if err != nil {
					return err
				}
				existing := make(map[string]struct{}, len(allIssues))
				for _, x := range allIssues {
					existing[x.ID] = struct{}{}
				}

				if parent != "" {
					if _, err := findIssueOrSuggest(ctx, tx, parent); err != nil {
						return err
					}
				}

				blockers := model.DedupeStrings(splitCommaFlags(blockedBy))
				for _, b := range blockers {
					if _, err := findIssueOrSuggest(ctx, tx, b); err != nil {
						return err
					}
				}

				if discoveredFrom != "" {
					if _, err := findIssueOrSuggest(ctx, tx, discoveredFrom); err != nil {
						return err
					}
				}

				rawADRs := splitCommaFlags(adrs)
				normADRs := make([]string, 0, len(rawADRs))
				for _, a := range rawADRs {
					adr, err := findADROrSuggest(ctx, tx, a)
					if err != nil {
						return err
					}
					normADRs = append(normADRs, adr.ID)
				}

				id, err := tx.GenerateIssueID(ctx, existing, title, parent)
				if err != nil {
					return err
				}

				issStatus := model.StatusOpen
				if strings.TrimSpace(status) != "" {
					issStatus = strings.TrimSpace(status)
				}
				if forgejoIssue < 0 {
					return model.ErrValidation("invalid --forgejo-issue %d (must be >= 0)", forgejoIssue)
				}

				nowStr := model.FormatTimeUTC(app.now())
				created = &model.Issue{
					ID:                 id,
					Title:              title,
					Status:             issStatus,
					Type:               issueType,
					Priority:           priority,
					Parent:             parent,
					BlockedBy:          blockers,
					DiscoveredFrom:     discoveredFrom,
					ADRs:               model.DedupeStrings(normADRs),
					Labels:             model.DedupeStrings(splitCommaFlags(labels)),
					Files:              model.NormalizePaths(splitCommaFlags(files)),
					Verify:             verifyCmds,
					AssignedRole:       strings.TrimSpace(assignedRole),
					ForgejoIssueNumber: forgejoIssue,
					CreatedAt:          nowStr,
					UpdatedAt:          nowStr,
					Body:               store.BuildIssueBody(desc, acceptance),
				}
				if err := created.Validate(); err != nil {
					return err
				}

				// Verify no cycle introduced by the new issue's edges.
				tentative := append(allIssues, created)
				if cycle := graph.Build(tentative).DetectCycleFrom(created.ID); cycle != nil {
					return model.ErrValidation("cycle detected: %s", graph.FormatCycle(cycle))
				}

				saved, err := tx.CreateIssue(ctx, created)
				if err != nil {
					return err
				}
				created = saved
				return nil
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, created)
			}
			fmt.Fprintf(app.Out, "Created %s: %s\n", created.ID, created.Title)
			return nil
		},
	}

	cmd.Flags().StringVar(&issueType, "type", model.TypeTask, "Issue type (task|bug|feature|epic|chore)")
	cmd.Flags().IntVar(&priority, "priority", 2, "Priority (0=critical .. 4=backlog)")
	cmd.Flags().StringVar(&status, "status", "", "Initial status (draft|open|triaged; default open)")
	cmd.Flags().StringVar(&assignedRole, "role", "", "Assigned orchestration role (e.g. svc-builder)")
	cmd.Flags().StringVar(&parent, "parent", "", "Parent issue/epic ID")
	cmd.Flags().StringSliceVar(&blockedBy, "blocked-by", nil, "Blocker issue IDs (comma-separated or repeatable)")
	cmd.Flags().StringVar(&discoveredFrom, "discovered-from", "", "Source issue ID where this work was discovered")
	cmd.Flags().StringSliceVar(&adrs, "adr", nil, "Explicit governing ADR IDs (repeatable)")
	cmd.Flags().StringSliceVar(&labels, "label", nil, "Labels (repeatable)")
	cmd.Flags().StringSliceVar(&files, "file", nil, "Relevant file paths (repeatable)")
	cmd.Flags().StringArrayVar(&verifyCmds, "verify", nil, "Verification shell command (repeatable)")
	cmd.Flags().StringVar(&desc, "desc", "", "Issue description")
	cmd.Flags().StringVar(&acceptance, "acceptance", "", "Acceptance criteria")
	cmd.Flags().IntVar(&forgejoIssue, "forgejo-issue", 0, "Linked Forgejo issue number")
	return cmd
}

func newPublishCmd(app *App) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "publish <key> [<key>...]",
		Short: "Atomically publish one or more draft issues to triaged (assigned_role=svc-builder)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			var published []*model.Issue
			err = st.WithTx(ctx, func(tx backend.Store) error {
				allIssues, err := tx.AllIssues(ctx)
				if err != nil {
					return err
				}
				byID := make(map[string]*model.Issue, len(allIssues))
				for _, x := range allIssues {
					byID[x.ID] = x
				}

				targetIDs := model.DedupeStrings(args)
				targets := make([]*model.Issue, 0, len(targetIDs))
				for _, id := range targetIDs {
					iss, ok := byID[id]
					if !ok || iss == nil {
						_, err := findIssueOrSuggest(ctx, tx, id)
						return err
					}
					if iss.Status != model.StatusDraft {
						return model.ErrValidation("cannot publish %s: status is %q (only draft issues can be published)", iss.ID, iss.Status)
					}
					targets = append(targets, iss)
				}

				// Validate no missing/self dependencies on any issue being published.
				for _, iss := range targets {
					if iss.Parent != "" {
						if iss.Parent == iss.ID {
							return model.ErrValidation("cannot publish %s: issue cannot be its own parent", iss.ID)
						}
						if _, ok := byID[iss.Parent]; !ok {
							return model.ErrValidation("cannot publish %s: missing parent dependency %q", iss.ID, iss.Parent)
						}
					}
					for _, b := range iss.BlockedBy {
						if b == iss.ID {
							return model.ErrValidation("cannot publish %s: self-dependency detected", iss.ID)
						}
						if _, ok := byID[b]; !ok {
							return model.ErrValidation("cannot publish %s: missing blocker dependency %q", iss.ID, b)
						}
					}
				}

				// Validate no cyclic dependencies reachable from any published issue.
				g := graph.Build(allIssues)
				if cycle := g.DetectCycleFrom(targetIDs...); cycle != nil {
					return model.ErrValidation("cannot publish: cycle detected: %s", graph.FormatCycle(cycle))
				}

				nowStr := model.FormatTimeUTC(app.now())
				for _, iss := range targets {
					iss.Status = model.StatusTriaged
					iss.AssignedRole = "svc-builder"
					iss.UpdatedAt = nowStr
					saved, err := tx.UpdateIssue(ctx, iss)
					if err != nil {
						return err
					}
					published = append(published, saved)
				}
				return nil
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, map[string]any{
					"published": published,
				})
			}
			for _, iss := range published {
				fmt.Fprintf(app.Out, "Published %s [%s] (role=%s): %s\n", iss.ID, iss.Status, iss.AssignedRole, iss.Title)
			}
			return nil
		},
	}
	return cmd
}

func newUpdateCmd(app *App) *cobra.Command {
	var (
		title            string
		issueType        string
		status           string
		priority         int
		assignedRole string
		claim        bool
		unclaim      bool
		owner        string
		ttlStr       string
		force        bool
		deferUntil   string
		addLabels    []string
		rmLabels     []string
		addBlockers  []string
		rmBlockers   []string
		addADRs      []string
		rmADRs       []string
		addFiles         []string
		verifyCmds       []string
		addVerify        []string
		desc             string
		acceptance       string
		note             string
		maxTurns         int
		addTurns         int
		forgejoIssue     int
		commentWatermark int64
	)

	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update an issue's fields, blockers, lease claim, or notes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if claim && unclaim {
				return model.ErrValidation("cannot specify both --claim and --unclaim")
			}
			if cmd.Flags().Changed("max-turns") && cmd.Flags().Changed("add-turns") {
				return model.ErrValidation("cannot specify both --max-turns and --add-turns")
			}

			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			var ttl time.Duration
			if ttlStr != "" {
				ttl, err = time.ParseDuration(ttlStr)
				if err != nil || ttl <= 0 {
					return model.ErrValidation("invalid --ttl %q (expected Go duration like 2h or 30m)", ttlStr)
				}
			} else {
				ttl = st.Config().LeaseTTL()
			}

			var updated *model.Issue
			err = st.WithTx(ctx, func(tx backend.Store) error {
				iss, err := findIssueOrSuggest(ctx, tx, args[0])
				if err != nil {
					return err
				}
				allIssues, err := tx.AllIssues(ctx)
				if err != nil {
					return err
				}
				now := app.now()

				if cmd.Flags().Changed("title") {
					iss.Title = strings.TrimSpace(title)
				}
				if cmd.Flags().Changed("type") {
					if !model.ValidIssueType(issueType) {
						return model.ErrValidation("invalid issue type %q (must be task, bug, feature, epic, or chore)", issueType)
					}
					iss.Type = issueType
				}
				if cmd.Flags().Changed("priority") {
					iss.Priority = priority
				}
				if cmd.Flags().Changed("role") {
					iss.AssignedRole = strings.TrimSpace(assignedRole)
				}
				if cmd.Flags().Changed("status") {
					if !model.ValidIssueStatus(status) {
						return model.ErrValidation("invalid status %q", status)
					}
					iss.Status = status
				}
				if cmd.Flags().Changed("owner") && !claim {
					iss.Owner = strings.TrimSpace(owner)
				}
				if cmd.Flags().Changed("defer-until") {
					du := strings.TrimSpace(deferUntil)
					if du != "" {
						if _, err := model.ParseTimeFlexible(du); err != nil {
							return err
						}
						iss.DeferUntil = du
						if !cmd.Flags().Changed("status") && iss.Status == model.StatusOpen {
							iss.Status = model.StatusDeferred
						}
					} else {
						iss.DeferUntil = ""
					}
				}

				if len(addLabels) > 0 {
					iss.Labels = model.DedupeStrings(append(iss.Labels, splitCommaFlags(addLabels)...))
				}
				if len(rmLabels) > 0 {
					iss.Labels = removeStrings(iss.Labels, splitCommaFlags(rmLabels))
				}

				if len(addFiles) > 0 {
					iss.Files = model.NormalizePaths(append(iss.Files, splitCommaFlags(addFiles)...))
				}
				if cmd.Flags().Changed("verify") {
					iss.Verify = append([]string(nil), verifyCmds...)
				}
				if len(addVerify) > 0 {
					iss.Verify = append(iss.Verify, addVerify...)
				}
				if cmd.Flags().Changed("max-turns") {
					if maxTurns < 1 {
						return model.ErrValidation("invalid --max-turns %d (must be >= 1)", maxTurns)
					}
					if maxTurns < iss.TurnCount {
						return model.ErrValidation("invalid --max-turns %d (cannot be less than current turn_count %d)", maxTurns, iss.TurnCount)
					}
					iss.MaxTurns = maxTurns
				}
				if cmd.Flags().Changed("add-turns") {
					if addTurns <= 0 {
						return model.ErrValidation("invalid --add-turns %d (must be > 0)", addTurns)
					}
					baseMax := iss.MaxTurns
					if baseMax <= 0 {
						baseMax = model.DefaultMaxTurns
					}
					if baseMax < iss.TurnCount {
						baseMax = iss.TurnCount
					}
					iss.MaxTurns = baseMax + addTurns
				}
				if cmd.Flags().Changed("forgejo-issue") {
					if forgejoIssue < 0 {
						return model.ErrValidation("invalid --forgejo-issue %d (must be >= 0)", forgejoIssue)
					}
					iss.ForgejoIssueNumber = forgejoIssue
				}
				if cmd.Flags().Changed("comment-watermark") {
					if commentWatermark < 0 {
						return model.ErrValidation("invalid --comment-watermark %d (must be >= 0)", commentWatermark)
					}
					iss.ForgejoCommentWatermark = commentWatermark
				}

				if len(addADRs) > 0 {
					for _, rawA := range splitCommaFlags(addADRs) {
						adr, err := findADROrSuggest(ctx, tx, rawA)
						if err != nil {
							return err
						}
						iss.ADRs = model.DedupeStrings(append(iss.ADRs, adr.ID))
					}
				}
				if len(rmADRs) > 0 {
					var normRm []string
					for _, rawA := range splitCommaFlags(rmADRs) {
						if norm, err := model.NormalizeADRID(rawA); err == nil {
							normRm = append(normRm, norm)
						} else {
							normRm = append(normRm, rawA)
						}
					}
					iss.ADRs = removeStrings(iss.ADRs, normRm)
				}

				if len(addBlockers) > 0 {
					for _, b := range splitCommaFlags(addBlockers) {
						if _, err := findIssueOrSuggest(ctx, tx, b); err != nil {
							return err
						}
						iss.BlockedBy = model.DedupeStrings(append(iss.BlockedBy, b))
					}
				}
				if len(rmBlockers) > 0 {
					iss.BlockedBy = removeStrings(iss.BlockedBy, splitCommaFlags(rmBlockers))
				}

				// Rebuild tentative graph with updated issue to verify blocker status
				// and (only when adding blockers) cycle-freedom reachable from iss.ID.
				tentative := make([]*model.Issue, 0, len(allIssues))
				for _, x := range allIssues {
					if x.ID == iss.ID {
						tentative = append(tentative, iss)
					} else {
						tentative = append(tentative, x)
					}
				}
				tg := graph.Build(tentative)
				if len(addBlockers) > 0 {
					if cycle := tg.DetectCycleFrom(iss.ID); cycle != nil {
						return model.ErrValidation("cycle detected: %s", graph.FormatCycle(cycle))
					}
				}

				if claim {
					claimOwner := defaultOwner(owner)
					openBlockers := tg.OpenTransitiveBlockers(iss.ID)
					if len(openBlockers) > 0 && !force {
						b := openBlockers[0]
						return model.ErrConflict("cannot claim %s: blocked by %s %s (%s). Run 'pb show %s'.", iss.ID, b.Status, b.ID, b.Title, b.ID)
					}
					if iss.Status == model.StatusInProgress && !iss.IsLeaseExpired(now) && iss.Owner != "" && iss.Owner != claimOwner && !force {
						return model.ErrConflict("cannot claim %s: already claimed by %s until %s. Use --force to override or 'pb next --claim' for another issue.", iss.ID, iss.Owner, iss.LeaseUntil)
					}
					if model.IsTerminalIssueStatus(iss.Status) && !force {
						return model.ErrConflict("cannot claim %s: issue is already %s. Use --force to reopen and claim.", iss.ID, iss.Status)
					}
					iss.Status = model.StatusInProgress
					iss.Owner = claimOwner
					iss.LeaseUntil = model.FormatTimeUTC(now.Add(ttl))
				}

				if unclaim {
					iss.Status = model.StatusOpen
					iss.Owner = ""
					iss.LeaseUntil = ""
				}

				if cmd.Flags().Changed("desc") || cmd.Flags().Changed("acceptance") || cmd.Flags().Changed("note") {
					iss.Body = store.UpdateIssueBody(iss.Body, desc, acceptance, note, now)
				}

				iss.UpdatedAt = model.FormatTimeUTC(now)
				if err := iss.Validate(); err != nil {
					return err
				}
				saved, err := tx.UpdateIssue(ctx, iss)
				if err != nil {
					return err
				}
				updated = saved
				return nil
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, updated)
			}
			fmt.Fprintf(app.Out, "Updated %s [%s]\n", updated.ID, updated.Status)
			return nil
		},
	}

	cmd.Flags().StringVar(&title, "title", "", "Update issue title")
	cmd.Flags().StringVar(&issueType, "type", "", "Update issue type (task|bug|feature|epic|chore)")
	cmd.Flags().StringVar(&status, "status", "", "Update issue status")
	cmd.Flags().IntVar(&priority, "priority", -1, "Update priority (0..4)")
	cmd.Flags().StringVar(&assignedRole, "role", "", "Update assigned orchestration role")
	cmd.Flags().BoolVar(&claim, "claim", false, "Atomically claim the issue")
	cmd.Flags().BoolVar(&unclaim, "unclaim", false, "Release claim and return to open")
	cmd.Flags().StringVar(&owner, "owner", "", "Owner name")
	cmd.Flags().StringVar(&ttlStr, "ttl", "", "Lease TTL when claiming")
	cmd.Flags().BoolVar(&force, "force", false, "Force claim even if blocked or leased")
	cmd.Flags().StringVar(&deferUntil, "defer-until", "", "Defer until RFC3339 timestamp or YYYY-MM-DD")
	cmd.Flags().StringSliceVar(&addLabels, "add-label", nil, "Add label(s)")
	cmd.Flags().StringSliceVar(&rmLabels, "rm-label", nil, "Remove label(s)")
	cmd.Flags().StringSliceVar(&addBlockers, "add-blocker", nil, "Add blocker issue ID(s)")
	cmd.Flags().StringSliceVar(&rmBlockers, "rm-blocker", nil, "Remove blocker issue ID(s)")
	cmd.Flags().StringSliceVar(&addADRs, "add-adr", nil, "Add governing ADR ID(s)")
	cmd.Flags().StringSliceVar(&rmADRs, "rm-adr", nil, "Remove governing ADR ID(s)")
	cmd.Flags().StringSliceVar(&addFiles, "add-file", nil, "Add relevant file path(s)")
	cmd.Flags().StringArrayVar(&verifyCmds, "verify", nil, "Set/replace verification shell command(s) (repeatable)")
	cmd.Flags().StringArrayVar(&addVerify, "add-verify", nil, "Add verification command")
	cmd.Flags().StringVar(&desc, "desc", "", "Set/replace ## Description section")
	cmd.Flags().StringVar(&acceptance, "acceptance", "", "Set/replace ## Acceptance Criteria section")
	cmd.Flags().StringVar(&note, "note", "", "Append timestamped note to ## Notes")
	cmd.Flags().IntVar(&maxTurns, "max-turns", 0, "Set issue max_turns ceiling (>= 1 and >= turn_count)")
	cmd.Flags().IntVar(&addTurns, "add-turns", 0, "Increment issue max_turns by N turns")
	cmd.Flags().IntVar(&forgejoIssue, "forgejo-issue", 0, "Set linked Forgejo issue number (0 clears)")
	cmd.Flags().Int64Var(&commentWatermark, "comment-watermark", 0, "Set Forgejo comment watermark ID")
	return cmd
}

func newCloseCmd(app *App) *cobra.Command {
	var (
		reason      string
		commit      string
		runVerify   bool
		suggestNext bool
	)

	cmd := &cobra.Command{
		Use:   "close <id...>",
		Short: "Close one or more issues atomically with optional verification",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			var closedIssues []*model.Issue
			var newlyUnblocked []graph.RankedIssue

			err = st.WithTx(ctx, func(tx backend.Store) error {
				allBefore, err := tx.AllIssues(ctx)
				if err != nil {
					return err
				}
				now := app.now()
				gBefore := graph.Build(allBefore)
				readyBefore := make(map[string]bool)
				for _, r := range gBefore.ReadyIssues(now, graph.ReadyFilter{}) {
					readyBefore[r.Issue.ID] = true
				}

				targetIDs := model.DedupeStrings(args)
				targets := make([]*model.Issue, 0, len(targetIDs))
				for _, id := range targetIDs {
					iss, err := findIssueOrSuggest(ctx, tx, id)
					if err != nil {
						return err
					}
					targets = append(targets, iss)
				}

				// Run all verify commands BEFORE closing any issue.
				if runVerify {
					for _, iss := range targets {
						for _, vcmd := range iss.Verify {
							if err := runShellCommand(tx.WorkRoot(), vcmd); err != nil {
								return model.ErrVerify("verification failed for %s (%q): %v", iss.ID, vcmd, err)
							}
						}
					}
				}

				resolvedCommit := strings.TrimSpace(commit)
				if strings.EqualFold(resolvedCommit, "auto") {
					sha, err := gitShortHead(tx.WorkRoot())
					if err != nil {
						return model.ErrValidation("failed to resolve --commit auto via git: %v", err)
					}
					resolvedCommit = sha
				}

				nowStr := model.FormatTimeUTC(now)
				for _, iss := range targets {
					iss.Status = model.StatusClosed
					iss.LeaseUntil = ""
					iss.ClosedAt = nowStr
					iss.UpdatedAt = nowStr
					if reason != "" {
						iss.CloseReason = reason
					}
					if resolvedCommit != "" {
						iss.VerifiedCommit = resolvedCommit
					}
					saved, err := tx.UpdateIssue(ctx, iss)
					if err != nil {
						return err
					}
					closedIssues = append(closedIssues, saved)
				}

				if suggestNext {
					allAfter, err := tx.AllIssues(ctx)
					if err != nil {
						return err
					}
					gAfter := graph.Build(allAfter)
					for _, r := range gAfter.ReadyIssues(now, graph.ReadyFilter{}) {
						if !readyBefore[r.Issue.ID] {
							newlyUnblocked = append(newlyUnblocked, r)
						}
					}
				}
				return nil
			})
			if err != nil {
				return err
			}

			if app.JSON {
				res := map[string]any{
					"closed": closedIssues,
				}
				if suggestNext {
					unb := make([]render.CompactIssue, 0, len(newlyUnblocked))
					for _, r := range newlyUnblocked {
						unb = append(unb, render.ToCompactIssue(r.Issue, r.UnblocksCount))
					}
					res["newly_unblocked"] = unb
				}
				return render.WriteJSON(app.Out, res)
			}

			for _, iss := range closedIssues {
				fmt.Fprintf(app.Out, "Closed %s: %s\n", iss.ID, iss.Title)
			}
			if suggestNext {
				if len(newlyUnblocked) > 0 {
					fmt.Fprintln(app.Out, "\nNewly unblocked:")
					fmt.Fprint(app.Out, render.RenderReadyList(newlyUnblocked, false, nil, 0))
				} else {
					fmt.Fprintln(app.Out, "\nNo newly unblocked issues.")
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&reason, "reason", "", "Close reason")
	cmd.Flags().StringVar(&commit, "commit", "", "Verified commit SHA or 'auto' for git HEAD")
	cmd.Flags().BoolVar(&runVerify, "run-verify", false, "Run all verify commands before closing")
	cmd.Flags().BoolVar(&suggestNext, "suggest-next", false, "Display newly unblocked ready issues")
	return cmd
}

func runShellCommand(dir, command string) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("pwsh", "-NoProfile", "-Command", command)
	} else {
		cmd = exec.Command("sh", "-c", command)
	}
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(out.String())
		if msg != "" {
			return fmt.Errorf("%v: %s", err, msg)
		}
		return err
	}
	return nil
}

func gitShortHead(dir string) (string, error) {
	cmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func containsFold(slice []string, target string) bool {
	for _, s := range slice {
		if strings.EqualFold(s, target) {
			return true
		}
	}
	return false
}

func removeStrings(slice, toRemove []string) []string {
	rm := make(map[string]struct{}, len(toRemove))
	for _, r := range toRemove {
		rm[strings.TrimSpace(r)] = struct{}{}
	}
	var out []string
	for _, s := range slice {
		if _, drop := rm[s]; !drop {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
