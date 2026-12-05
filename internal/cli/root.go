package cli

import (
	"context"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/backend/markdown"
	"github.com/zulandar/pebble/internal/graph"
	"github.com/zulandar/pebble/internal/knowledge"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/render"
	"github.com/zulandar/pebble/internal/store"
)

// App holds runtime I/O and configuration for CLI execution (easily injectable in tests).
type App struct {
	WorkDir     string
	HomeDir     string
	Backend     string
	DatabaseURL string
	Project     string
	In          io.Reader
	Out         io.Writer
	Err         io.Writer
	JSON        bool
	Now         func() time.Time
	Getenv      func(string) string

	// PostgresOpener can be injected (and is wired in backend_postgres.go once Wave 2 lands).
	PostgresOpener func(ctx context.Context, rc *backend.ResolvedConfig) (backend.Store, error)
}

// defaultPostgresOpener is registered by the PostgreSQL backend wiring when available.
var defaultPostgresOpener func(ctx context.Context, rc *backend.ResolvedConfig) (backend.Store, error)

func DefaultApp() *App {
	cwd, _ := os.Getwd()
	return &App{
		WorkDir: cwd,
		In:      os.Stdin,
		Out:     os.Stdout,
		Err:     os.Stderr,
		Now:     time.Now,
		Getenv:  os.Getenv,
	}
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

func (a *App) getenv(key string) string {
	if a.Getenv != nil {
		return a.Getenv(key)
	}
	return os.Getenv(key)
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
	root.PersistentFlags().StringVar(&app.Backend, "backend", app.Backend, "Storage backend override (markdown|postgres; env PEBBLE_BACKEND)")
	root.PersistentFlags().StringVar(&app.Project, "project", app.Project, "Project slug override for postgres backend (env PEBBLE_PROJECT)")

	root.AddCommand(
		newInitCmd(app),
		newPrimeCmd(app),
		newReadyCmd(app),
		newListCmd(app),
		newShowCmd(app),
		newNextCmd(app),
		newNewCmd(app),
		newPublishCmd(app),
		newUpdateCmd(app),
		newCloseCmd(app),
		newBatchCmd(app),
		newADRCmd(app),
		newRuleCmd(app),
		newContextCmd(app),
		newIssueCmd(app),
		newTurnCmd(app),
		newReviewCmd(app),
		newDBCmd(app),
		newImportCmd(app),
		newSkillCmd(app),
		newVersionCmd(app),
	)

	return root
}

// Execute runs the CLI command tree with args and formats any error according to the
// frozen subprocess contract: when `--json` is enabled, stdout emits a single JSON
// error object `{"error": "...", "code": "..."}` and nothing else; otherwise errors go to stderr.
func Execute(app *App, args []string) error {
	root := NewRootCmd(app)
	if args != nil {
		root.SetArgs(args)
	}
	err := root.Execute()
	if err != nil {
		wantJSON := app.JSON || hasJSONFlag(args)
		if wantJSON {
			_ = render.WriteJSON(app.Out, model.JSONErrorEnvelope{
				Error: err.Error(),
				Code:  model.ErrorCode(err),
			})
		} else {
			_, _ = io.WriteString(app.Err, "error: "+err.Error()+"\n")
		}
	}
	return err
}

func hasJSONFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--json" || a == "--json=true" {
			return true
		}
	}
	return false
}

func (a *App) resolveConfig() (*backend.ResolvedConfig, error) {
	return backend.ResolveConfig(backend.ResolveOptions{
		WorkDir:             a.WorkDir,
		BackendOverride:     a.Backend,
		DatabaseURLOverride: a.DatabaseURL,
		ProjectOverride:     a.Project,
		Getenv:              a.getenv,
	})
}

func (a *App) openBackend(ctx context.Context) (backend.Store, error) {
	rc, err := a.resolveConfig()
	if err != nil {
		return nil, err
	}
	switch rc.Backend {
	case model.BackendMarkdown:
		return markdown.Open(rc.RepoRoot)
	case model.BackendPostgres:
		opener := a.PostgresOpener
		if opener == nil {
			opener = defaultPostgresOpener
		}
		if opener == nil {
			return nil, model.ErrValidation("postgres backend driver is not configured")
		}
		return opener(ctx, rc)
	default:
		return nil, model.ErrValidation("unsupported backend %q", rc.Backend)
	}
}

// openMarkdownStore opens the local filesystem Markdown store directly (used by init & beads import).
func (a *App) openMarkdownStore() (*store.Store, error) {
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

func findIssueOrSuggest(ctx context.Context, st backend.Store, id string) (*model.Issue, error) {
	iss, err := st.GetIssue(ctx, id)
	if err != nil {
		return nil, err
	}
	if iss != nil {
		return iss, nil
	}
	all, err := st.AllIssues(ctx)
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

func findADROrSuggest(ctx context.Context, st backend.Store, rawID string) (*model.ADR, error) {
	normID, err := model.NormalizeADRID(rawID)
	if err != nil {
		return nil, err
	}
	adr, err := st.GetADR(ctx, normID)
	if err != nil {
		return nil, err
	}
	if adr != nil {
		return adr, nil
	}
	all, err := st.AllADRs(ctx, backend.ADRListOptions{IncludeInactive: true, IncludeGlobal: true})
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

func findRuleOrSuggest(ctx context.Context, st backend.Store, key string) (*model.Rule, error) {
	r, err := st.GetRule(ctx, key)
	if err != nil {
		return nil, err
	}
	if r != nil {
		return r, nil
	}
	all, err := st.AllRules(ctx, backend.RuleListOptions{IncludeInactive: true, IncludeGlobal: true})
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

func buildShowPayload(ctx context.Context, st backend.Store, g *graph.Graph, iss *model.Issue, includeContext, fullContext bool, knowledgeMaxTokens int) (render.ShowPayload, error) {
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
		adrs, err := st.AllADRs(ctx, backend.ADRListOptions{IncludeGlobal: true})
		if err != nil {
			return payload, err
		}
		rules, err := st.AllRules(ctx, backend.RuleListOptions{IncludeGlobal: true})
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
