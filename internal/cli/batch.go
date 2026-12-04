package cli

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/graph"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/render"
	"github.com/zulandar/pebble/internal/store"
	"gopkg.in/yaml.v3"
)

func newBatchCmd(app *App) *cobra.Command {
	var (
		filePath string
		dryRun   bool
	)

	cmd := &cobra.Command{
		Use:   "batch",
		Short: "Atomically create/update issues and edges from YAML or JSON with $ref placeholders",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var raw []byte
			var err error
			if filePath == "" || filePath == "-" {
				raw, err = io.ReadAll(app.In)
			} else {
				raw, err = os.ReadFile(filePath)
			}
			if err != nil {
				return model.ErrValidation("failed to read batch input: %v", err)
			}
			if len(strings.TrimSpace(string(raw))) == 0 {
				return model.ErrValidation("batch input is empty. Provide YAML or JSON via stdin or --file.")
			}

			var spec model.BatchSpec
			if err := yaml.Unmarshal(raw, &spec); err != nil {
				return model.ErrValidation("invalid batch YAML/JSON: %v", err)
			}
			if len(spec.Create) == 0 && len(spec.Update) == 0 {
				return model.ErrValidation("batch spec must contain at least one 'create' or 'update' entry")
			}

			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			var refMap map[string]string
			var createdIDs []string
			var updatedIDs []string

			execBatch := func(tx backend.Store) error {
				allExisting, err := tx.AllIssues(ctx)
				if err != nil {
					return err
				}
				allADRs, err := tx.AllADRs(ctx, backend.ADRListOptions{IncludeInactive: true, IncludeGlobal: true})
				if err != nil {
					return err
				}

				existingIssues := make(map[string]*model.Issue, len(allExisting))
				existingIDs := make(map[string]struct{}, len(allExisting))
				for _, x := range allExisting {
					cp := *x
					cp.BlockedBy = append([]string(nil), x.BlockedBy...)
					cp.Labels = append([]string(nil), x.Labels...)
					cp.Files = append([]string(nil), x.Files...)
					cp.ADRs = append([]string(nil), x.ADRs...)
					cp.Verify = append([]string(nil), x.Verify...)
					existingIssues[x.ID] = &cp
					existingIDs[x.ID] = struct{}{}
				}

				validADRs := make(map[string]struct{}, len(allADRs))
				for _, a := range allADRs {
					validADRs[a.ID] = struct{}{}
				}

				// Validate $ref uniqueness and build ref index.
				refToCreateIdx := make(map[string]int)
				for i, item := range spec.Create {
					if item.Ref != "" {
						if !strings.HasPrefix(item.Ref, "$") {
							return model.ErrValidation("create[%d]: ref %q must start with '$'", i, item.Ref)
						}
						if _, dup := refToCreateIdx[item.Ref]; dup {
							return model.ErrValidation("duplicate $ref %q in batch create list", item.Ref)
						}
						refToCreateIdx[item.Ref] = i
					}
				}

				// Resolve parent hierarchy in topological order so child IDs get <parentID>.<N>.
				refMap = make(map[string]string)
				assignedIDs := make([]string, len(spec.Create))
				state := make([]int, len(spec.Create)) // 0=unvisited, 1=visiting, 2=done

				var assignID func(i int) error
				assignID = func(i int) error {
					if state[i] == 2 {
						return nil
					}
					if state[i] == 1 {
						return model.ErrValidation("cycle detected in batch parent references involving %q", spec.Create[i].Ref)
					}
					state[i] = 1

					item := spec.Create[i]
					resolvedParent := strings.TrimSpace(item.Parent)
					if strings.HasPrefix(resolvedParent, "$") {
						pIdx, ok := refToCreateIdx[resolvedParent]
						if !ok {
							return model.ErrValidation("create[%d]: unknown parent $ref %q", i, resolvedParent)
						}
						if err := assignID(pIdx); err != nil {
							return err
						}
						resolvedParent = assignedIDs[pIdx]
					} else if resolvedParent != "" {
						if _, ok := existingIDs[resolvedParent]; !ok {
							return model.ErrNotFound("create[%d]: parent issue %q not found", i, resolvedParent)
						}
					}

					id, err := tx.GenerateIssueID(ctx, existingIDs, item.Title, resolvedParent)
					if err != nil {
						return err
					}
					assignedIDs[i] = id
					existingIDs[id] = struct{}{}
					if item.Ref != "" {
						refMap[item.Ref] = id
					}
					state[i] = 2
					return nil
				}

				for i := range spec.Create {
					if err := assignID(i); err != nil {
						return err
					}
				}

				resolveRef := func(val, fieldCtx string) (string, error) {
					v := strings.TrimSpace(val)
					if v == "" {
						return "", nil
					}
					if strings.HasPrefix(v, "$") {
						id, ok := refMap[v]
						if !ok {
							return "", model.ErrValidation("%s: unknown $ref %q", fieldCtx, v)
						}
						return id, nil
					}
					return v, nil
				}

				now := app.now()
				nowStr := model.FormatTimeUTC(now)
				createdSet := make(map[string]bool)
				toWrite := make(map[string]*model.Issue)

				// Build all created issues in memory first.
				for i, item := range spec.Create {
					id := assignedIDs[i]
					parentID, err := resolveRef(item.Parent, fmt.Sprintf("create[%d].parent", i))
					if err != nil {
						return err
					}
					discID, err := resolveRef(item.DiscoveredFrom, fmt.Sprintf("create[%d].discovered_from", i))
					if err != nil {
						return err
					}
					if discID != "" {
						if _, ok := existingIDs[discID]; !ok {
							return model.ErrNotFound("create[%d]: discovered_from issue %q not found", i, discID)
						}
					}

					var blockers []string
					for _, rawB := range item.BlockedBy {
						bID, err := resolveRef(rawB, fmt.Sprintf("create[%d].blocked_by", i))
						if err != nil {
							return err
						}
						if bID == "" {
							continue
						}
						if _, ok := existingIDs[bID]; !ok {
							return model.ErrNotFound("create[%d]: blocker issue %q not found", i, bID)
						}
						blockers = append(blockers, bID)
					}

					var normADRs []string
					for _, rawA := range item.ADRs {
						nID, err := model.NormalizeADRID(rawA)
						if err != nil {
							return model.ErrValidation("create[%d]: %v", i, err)
						}
						if _, ok := validADRs[nID]; !ok {
							return model.ErrNotFound("create[%d]: ADR %q not found. Run 'pb adr list' to see existing ADRs.", i, nID)
						}
						normADRs = append(normADRs, nID)
					}

					issType := strings.TrimSpace(item.Type)
					if issType == "" {
						issType = model.TypeTask
					}
					issStatus := strings.TrimSpace(item.Status)
					if issStatus == "" {
						issStatus = model.StatusOpen
					}
					prio := 2
					if item.Priority != nil {
						prio = *item.Priority
					}
					if item.DeferUntil != "" {
						if _, err := model.ParseTimeFlexible(item.DeferUntil); err != nil {
							return model.ErrValidation("create[%d]: %v", i, err)
						}
					}

					body := strings.TrimSpace(item.Body)
					if body == "" {
						body = store.BuildIssueBody(item.Description, item.Acceptance)
					}

					iss := &model.Issue{
						ID:             id,
						Title:          strings.TrimSpace(item.Title),
						Status:         issStatus,
						Type:           issType,
						Priority:       prio,
						Parent:         parentID,
						BlockedBy:      model.DedupeStrings(blockers),
						DiscoveredFrom: discID,
						ADRs:           model.DedupeStrings(normADRs),
						Labels:         model.DedupeStrings(item.Labels),
						Files:          model.NormalizePaths(item.Files),
						Verify:         item.Verify,
						DeferUntil:     strings.TrimSpace(item.DeferUntil),
						CreatedAt:      nowStr,
						UpdatedAt:      nowStr,
						Body:           body,
					}
					if err := iss.Validate(); err != nil {
						return model.ErrValidation("create[%d] (%s): %v", i, id, err)
					}
					existingIssues[id] = iss
					toWrite[id] = iss
					createdSet[id] = true
					createdIDs = append(createdIDs, id)
				}

				// Apply all updates in memory.
				for i, upd := range spec.Update {
					targetID, err := resolveRef(upd.ID, fmt.Sprintf("update[%d].id", i))
					if err != nil {
						return err
					}
					iss, ok := existingIssues[targetID]
					if !ok {
						return model.ErrNotFound("update[%d]: issue %q not found", i, targetID)
					}
					if upd.Title != "" {
						iss.Title = strings.TrimSpace(upd.Title)
					}
					if upd.Status != "" {
						iss.Status = strings.TrimSpace(upd.Status)
					}
					if upd.Priority != nil {
						iss.Priority = *upd.Priority
					}
					if upd.DeferUntil != nil {
						du := strings.TrimSpace(*upd.DeferUntil)
						if du != "" {
							if _, err := model.ParseTimeFlexible(du); err != nil {
								return model.ErrValidation("update[%d]: %v", i, err)
							}
						}
						iss.DeferUntil = du
					}
					if len(upd.AddLabels) > 0 {
						iss.Labels = model.DedupeStrings(append(iss.Labels, upd.AddLabels...))
					}
					if len(upd.RmLabels) > 0 {
						iss.Labels = removeStrings(iss.Labels, upd.RmLabels)
					}
					if len(upd.AddFiles) > 0 {
						iss.Files = model.NormalizePaths(append(iss.Files, upd.AddFiles...))
					}
					if len(upd.AddVerify) > 0 {
						iss.Verify = append(iss.Verify, upd.AddVerify...)
					}
					for _, rawB := range upd.AddBlockers {
						bID, err := resolveRef(rawB, fmt.Sprintf("update[%d].add_blockers", i))
						if err != nil {
							return err
						}
						if _, ok := existingIDs[bID]; !ok {
							return model.ErrNotFound("update[%d]: blocker issue %q not found", i, bID)
						}
						iss.BlockedBy = model.DedupeStrings(append(iss.BlockedBy, bID))
					}
					if len(upd.RmBlockers) > 0 {
						var resolvedRm []string
						for _, rawB := range upd.RmBlockers {
							bID, err := resolveRef(rawB, fmt.Sprintf("update[%d].rm_blockers", i))
							if err != nil {
								return err
							}
							resolvedRm = append(resolvedRm, bID)
						}
						iss.BlockedBy = removeStrings(iss.BlockedBy, resolvedRm)
					}
					for _, rawA := range upd.AddADRs {
						nID, err := model.NormalizeADRID(rawA)
						if err != nil {
							return model.ErrValidation("update[%d]: %v", i, err)
						}
						if _, ok := validADRs[nID]; !ok {
							return model.ErrNotFound("update[%d]: ADR %q not found", i, nID)
						}
						iss.ADRs = model.DedupeStrings(append(iss.ADRs, nID))
					}
					if len(upd.RmADRs) > 0 {
						var normRm []string
						for _, rawA := range upd.RmADRs {
							if nID, err := model.NormalizeADRID(rawA); err == nil {
								normRm = append(normRm, nID)
							} else {
								normRm = append(normRm, rawA)
							}
						}
						iss.ADRs = removeStrings(iss.ADRs, normRm)
					}
					if upd.Note != "" {
						iss.Body = store.UpdateIssueBody(iss.Body, "", "", upd.Note, now)
					}
					iss.UpdatedAt = nowStr
					if err := iss.Validate(); err != nil {
						return model.ErrValidation("update[%d] (%s): %v", i, targetID, err)
					}
					toWrite[targetID] = iss
					updatedIDs = append(updatedIDs, targetID)
				}

				// Cycle detection for all issues created or adding blockers in this batch BEFORE writing.
				edgeCheckIDs := make([]string, 0, len(createdIDs)+len(spec.Update))
				edgeCheckIDs = append(edgeCheckIDs, createdIDs...)
				for i, upd := range spec.Update {
					if len(upd.AddBlockers) > 0 {
						if targetID, err := resolveRef(upd.ID, fmt.Sprintf("update[%d].id", i)); err == nil && targetID != "" {
							edgeCheckIDs = append(edgeCheckIDs, targetID)
						}
					}
				}
				if len(edgeCheckIDs) > 0 {
					allSlice := make([]*model.Issue, 0, len(existingIssues))
					for _, x := range existingIssues {
						allSlice = append(allSlice, x)
					}
					if cycle := graph.Build(allSlice).DetectCycleFrom(edgeCheckIDs...); cycle != nil {
						return model.ErrValidation("cycle detected: %s", graph.FormatCycle(cycle))
					}
				}

				if dryRun {
					return nil
				}

				// Deterministic write order: create all new issues first (so FK blocker edges can be wired), then update.
				writeIDs := make([]string, 0, len(toWrite))
				for id := range toWrite {
					writeIDs = append(writeIDs, id)
				}
				sort.Strings(writeIDs)
				for _, id := range writeIDs {
					if createdSet[id] {
						if _, err := tx.CreateIssue(ctx, toWrite[id]); err != nil {
							return err
						}
					}
				}
				for _, id := range writeIDs {
					if !createdSet[id] {
						if _, err := tx.UpdateIssue(ctx, toWrite[id]); err != nil {
							return err
						}
					}
				}
				return nil
			}

			if dryRun {
				if err := execBatch(st); err != nil {
					return err
				}
			} else {
				if err := st.WithTx(ctx, execBatch); err != nil {
					return err
				}
			}

			if app.JSON {
				return render.WriteJSON(app.Out, map[string]any{
					"dry_run": dryRun,
					"refs":    refMap,
					"created": createdIDs,
					"updated": updatedIDs,
				})
			}

			prefix := "Applied"
			if dryRun {
				prefix = "Dry-run validated"
			}
			fmt.Fprintf(app.Out, "%s batch: %d created, %d updated\n", prefix, len(createdIDs), len(updatedIDs))
			if len(refMap) > 0 {
				refs := make([]string, 0, len(refMap))
				for k := range refMap {
					refs = append(refs, k)
				}
				sort.Strings(refs)
				for _, r := range refs {
					fmt.Fprintf(app.Out, "  %s -> %s\n", r, refMap[r])
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVarP(&filePath, "file", "f", "-", "Path to YAML/JSON batch file ('-' for stdin)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Validate and resolve $refs without writing files")
	return cmd
}
