package cli

import (
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/zulandar/pebble/internal/graph"
	"github.com/zulandar/pebble/internal/index"
	"github.com/zulandar/pebble/internal/knowledge"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/render"
	"github.com/zulandar/pebble/internal/store"
)

// App holds runtime I/O and configuration for CLI execution (easily injectable in tests).
type App struct {
	WorkDir string
	HomeDir string
	In      io.Reader
	Out     io.Writer
	Err     io.Writer
	JSON    bool
	Now     func() time.Time
}

func DefaultApp() *App {
	cwd, _ := os.Getwd()
	return &App{
		WorkDir: cwd,
		In:      os.Stdin,
		Out:     os.Stdout,
		Err:     os.Stderr,
		Now:     time.Now,
	}
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

// NewRootCmd constructs the complete `pb` Cobra command tree.
func NewRootCmd(app *App) *cobra.Command {
	root := &cobra.Command{
		Use:           "pb",
		Short:         "Pebble: lean, Git-native issue, ADR & scoped-rule tracker",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.SetIn(app.In)
	root.SetOut(app.Out)
	root.SetErr(app.Err)

	root.PersistentFlags().BoolVar(&app.JSON, "json", false, "Emit strict JSON output to stdout")
	root.PersistentFlags().StringVarP(&app.WorkDir, "cwd", "C", app.WorkDir, "Working directory / repository path")

	root.AddCommand(
		newInitCmd(app),
		newPrimeCmd(app),
		newReadyCmd(app),
		newListCmd(app),
		newShowCmd(app),
		newNextCmd(app),
		newNewCmd(app),
		newUpdateCmd(app),
		newCloseCmd(app),
		newBatchCmd(app),
		newADRCmd(app),
		newRuleCmd(app),
		newContextCmd(app),
		newImportCmd(app),
		newSkillCmd(app),
		newVersionCmd(app),
	)

	return root
}

func (a *App) openStore() (*store.Store, error) {
	dir := a.WorkDir
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	return store.Open(dir)
}

func (a *App) openStoreAndIndex() (*store.Store, *index.Index, error) {
	s, err := a.openStore()
	if err != nil {
		return nil, nil, err
	}
	idx, err := index.OpenAndSync(s)
	if err != nil {
		return nil, nil, err
	}
	return s, idx, nil
}

func findIssueOrSuggest(idx *index.Index, id string) (*model.Issue, error) {
	iss, err := idx.GetIssue(id)
	if err != nil {
		return nil, err
	}
	if iss != nil {
		return iss, nil
	}
	all, err := idx.AllIssues()
	if err != nil {
		return nil, model.ErrNotFound("issue %q not found. Run 'pb list' to see all issues.", id)
	}
	ids := make([]string, 0, len(all))
	for _, x := range all {
		ids = append(ids, x.ID)
	}
	if closest := model.ClosestMatch(id, ids, 2); closest != "" {
		return nil, model.ErrNotFound("issue %q not found. Did you mean %q? Run 'pb list' to see all issues.", id, closest)
	}
	return nil, model.ErrNotFound("issue %q not found. Run 'pb list' to see all issues.", id)
}

func findADROrSuggest(idx *index.Index, rawID string) (*model.ADR, error) {
	normID, err := model.NormalizeADRID(rawID)
	if err != nil {
		return nil, err
	}
	adr, err := idx.GetADR(normID)
	if err != nil {
		return nil, err
	}
	if adr != nil {
		return adr, nil
	}
	all, err := idx.AllADRs()
	if err != nil {
		return nil, model.ErrNotFound("ADR %q not found. Run 'pb adr list' to see existing ADRs.", normID)
	}
	ids := make([]string, 0, len(all))
	for _, x := range all {
		ids = append(ids, x.ID)
	}
	if closest := model.ClosestMatch(normID, ids, 2); closest != "" {
		return nil, model.ErrNotFound("ADR %q not found. Did you mean %q? Run 'pb adr list' to see existing ADRs.", normID, closest)
	}
	return nil, model.ErrNotFound("ADR %q not found. Run 'pb adr list' to see existing ADRs.", normID)
}

func findRuleOrSuggest(idx *index.Index, key string) (*model.Rule, error) {
	r, err := idx.GetRule(key)
	if err != nil {
		return nil, err
	}
	if r != nil {
		return r, nil
	}
	all, err := idx.AllRules()
	if err != nil {
		return nil, model.ErrNotFound("rule %q not found. Run 'pb rule list' to see existing rules.", key)
	}
	keys := make([]string, 0, len(all))
	for _, x := range all {
		keys = append(keys, x.Key)
	}
	if closest := model.ClosestMatch(key, keys, 2); closest != "" {
		return nil, model.ErrNotFound("rule %q not found. Did you mean %q? Run 'pb rule list' to see existing rules.", key, closest)
	}
	return nil, model.ErrNotFound("rule %q not found. Run 'pb rule list' to see existing rules.", key)
}

func resolveShowKnowledgeBudget(cfg model.Config, explicitMaxTokens int, fullContext bool) int {
	if fullContext {
		return 0
	}
	if explicitMaxTokens > 0 {
		return explicitMaxTokens
	}
	if cfg.TokenBudget > 0 {
		return cfg.TokenBudget
	}
	return model.DefaultShowContextTokens
}

func buildShowPayload(idx *index.Index, g *graph.Graph, iss *model.Issue, includeContext, fullContext bool, knowledgeMaxTokens int) (render.ShowPayload, error) {
	payload := render.ShowPayload{
		Issue: iss,
	}
	if !includeContext {
		return payload, nil
	}

	if iss.Parent != "" {
		if p := g.Issues[iss.Parent]; p != nil {
			payload.Parent = &render.IssueLinkSummary{
				ID:     p.ID,
				Status: p.Status,
				Title:  p.Title,
			}
		}
	}

	for _, b := range g.DirectBlockers(iss.ID) {
		payload.BlockedBy = append(payload.BlockedBy, render.IssueLinkSummary{
			ID:     b.ID,
			Status: b.Status,
			Title:  b.Title,
		})
	}
	for _, dep := range g.DirectBlocks(iss.ID) {
		payload.Blocks = append(payload.Blocks, render.IssueLinkSummary{
			ID:     dep.ID,
			Status: dep.Status,
			Title:  dep.Title,
		})
	}

	if len(iss.ADRs) > 0 || len(iss.Files) > 0 || len(iss.Labels) > 0 {
		adrs, err := idx.AllADRs()
		if err != nil {
			return payload, err
		}
		rules, err := idx.AllRules()
		if err != nil {
			return payload, err
		}
		matched := knowledge.Retrieve(adrs, rules, nil, nil, knowledge.QueryOptions{
			ExplicitADRs: iss.ADRs,
			Files:        iss.Files,
			Tags:         iss.Labels,
			Full:         fullContext,
			RequireMatch: true,
		})
		if !fullContext && knowledgeMaxTokens > 0 {
			kept, omitted := render.CapKnowledgeItems(matched, iss.ID, fullContext, knowledgeMaxTokens)
			payload.Knowledge = kept
			payload.KnowledgeOmitted = omitted
		} else {
			payload.Knowledge = matched
		}
	}

	return payload, nil
}

func defaultOwner(flagOwner string) string {
	if s := strings.TrimSpace(flagOwner); s != "" {
		return s
	}
	if u := strings.TrimSpace(os.Getenv("USER")); u != "" {
		return u
	}
	if u := strings.TrimSpace(os.Getenv("USERNAME")); u != "" {
		return u
	}
	return "agent"
}

func splitCommaFlags(vals []string) []string {
	var out []string
	for _, v := range vals {
		for _, part := range strings.Split(v, ",") {
			p := strings.TrimSpace(part)
			if p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}
