package backend

import (
	"context"
	"time"

	"github.com/zulandar/pebble/internal/model"
)

// ClaimOptions controls atomic issue claiming across backends.
type ClaimOptions struct {
	Role            string
	Owner           string
	Type            string
	Label           string
	TTL             time.Duration
	Now             time.Time
	AllowedStatuses []string
}

// RuleListOptions controls rule retrieval and PR-staged visibility.
type RuleListOptions struct {
	IncludeInactive       bool
	IncludeProposedForKey string // Include proposed rules linked to this source issue key
	IncludeGlobal         bool   // Defaults to true in Postgres queries when zero-value via DefaultRuleListOptions
}

// ADRListOptions controls ADR retrieval and PR-staged visibility.
type ADRListOptions struct {
	IncludeInactive       bool
	IncludeProposedForKey string // Include proposed ADRs linked to this source issue key
	IncludeGlobal         bool
}

// ContextBundleOptions controls single-call issue context hydration.
type ContextBundleOptions struct {
	Full bool
}

// IssueStore defines issue persistence, search, and atomic claiming operations.
type IssueStore interface {
	AllIssues(ctx context.Context) ([]*model.Issue, error)
	GetIssue(ctx context.Context, id string) (*model.Issue, error)
	CreateIssue(ctx context.Context, issue *model.Issue) (*model.Issue, error)
	UpdateIssue(ctx context.Context, issue *model.Issue) (*model.Issue, error)
	SearchIssues(ctx context.Context, query string) (map[string]float64, error)
	GenerateIssueID(ctx context.Context, existing map[string]struct{}, title, parent string) (string, error)
	ClaimNextIssue(ctx context.Context, opts ClaimOptions) (*model.Issue, error)
}

// RuleStore defines scoped rule persistence and search operations.
type RuleStore interface {
	AllRules(ctx context.Context, opts RuleListOptions) ([]*model.Rule, error)
	GetRule(ctx context.Context, key string) (*model.Rule, error)
	SaveRule(ctx context.Context, rule *model.Rule) (*model.Rule, error)
	DeleteRule(ctx context.Context, key string) error
	SearchRules(ctx context.Context, query string) (map[string]float64, error)
}

// ADRStore defines Architecture Decision Record persistence and search operations.
type ADRStore interface {
	AllADRs(ctx context.Context, opts ADRListOptions) ([]*model.ADR, error)
	GetADR(ctx context.Context, id string) (*model.ADR, error)
	NextADRNumber(ctx context.Context) (int, error)
	SaveADR(ctx context.Context, adr *model.ADR) (*model.ADR, error)
	SearchADRs(ctx context.Context, query string) (map[string]float64, error)
}

// OrchestrationStore defines multi-project agent orchestration operations
// (projects, turns, parallel review fan-in barriers, transactional sign-off, and context bundles).
type OrchestrationStore interface {
	EnsureProject(ctx context.Context, slug, repoURL, defaultBranch string, requiredReviewers []string) (*model.Project, error)
	GetProject(ctx context.Context, slug string) (*model.Project, error)
	StartTurn(ctx context.Context, req model.StartTurnRequest) (*model.IssueTurn, *model.Issue, error)
	CompleteTurn(ctx context.Context, req model.CompleteTurnRequest) (*model.IssueTurn, *model.Issue, error)
	ListTurns(ctx context.Context, issueKey string) ([]*model.IssueTurn, error)
	SubmitReview(ctx context.Context, req model.SubmitReviewRequest) (*model.IssueReview, error)
	ListReviews(ctx context.Context, issueKey string, turnNumber int, headSHA string) ([]*model.IssueReview, error)
	CheckReviewBarrier(ctx context.Context, issueKey, headSHA string, turnNumber int) (*model.ReviewBarrierResult, error)
	SignoffIssue(ctx context.Context, req model.SignoffRequest) (*model.SignoffResult, error)
	RecoverIssue(ctx context.Context, req model.RecoverIssueRequest) (*model.RecoverIssueResult, error)
	GetIssueContext(ctx context.Context, issueKey string, opts ContextBundleOptions) (*model.IssueContextBundle, error)
}

// Store is the unified pluggable storage contract implemented by both the
// standalone Markdown+SQLite backend and the multi-project PostgreSQL backend.
type Store interface {
	IssueStore
	RuleStore
	ADRStore
	OrchestrationStore

	BackendName() string
	Config() model.Config
	WorkRoot() string
	ProjectSlug() string
	WithTx(ctx context.Context, fn func(tx Store) error) error
	Close() error
}

// ErrUnsupportedOperation returns a deterministic validation error when a
// Postgres-only orchestration command is invoked on the standalone Markdown backend.
func ErrUnsupportedOperation(op, backendName string) error {
	return model.ErrValidation("%s is not supported by the %q backend (configure PEBBLE_BACKEND=postgres and PEBBLE_DATABASE_URL)", op, backendName)
}
