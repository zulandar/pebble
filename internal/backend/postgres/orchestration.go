package postgres

import (
	"context"

	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/model"
)

// Stubs for Wave 3 orchestration methods so Wave 2 compiles cleanly against backend.Store.
// These will be fully implemented in Wave 3 (orchestration.go).

func (s *Store) EnsureProject(ctx context.Context, slug, repoURL, defaultBranch string, requiredReviewers []string) (*model.Project, error) {
	if slug == "" {
		slug = s.projectSlug
	}
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	if len(requiredReviewers) == 0 {
		requiredReviewers = append([]string(nil), model.DefaultRequiredReviewers...)
	}
	var p model.Project
	var createdAt, updatedAt any
	err := s.exec.QueryRow(ctx, `
		INSERT INTO projects (slug, repo_url, default_branch, required_reviewers)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (slug) DO UPDATE SET
			repo_url = CASE WHEN EXCLUDED.repo_url <> '' THEN EXCLUDED.repo_url ELSE projects.repo_url END,
			default_branch = CASE WHEN EXCLUDED.default_branch <> '' THEN EXCLUDED.default_branch ELSE projects.default_branch END,
			required_reviewers = CASE WHEN cardinality(EXCLUDED.required_reviewers) > 0 THEN EXCLUDED.required_reviewers ELSE projects.required_reviewers END,
			updated_at = NOW()
		RETURNING id, slug, repo_url, default_branch, required_reviewers,
		          to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
		          to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
	`, slug, repoURL, defaultBranch, requiredReviewers).Scan(
		&p.ID, &p.Slug, &p.RepoURL, &p.DefaultBranch, &p.RequiredReviewers, &createdAt, &updatedAt,
	)
	if err != nil {
		return nil, mapPGError("ensure project", err)
	}
	if str, ok := createdAt.(string); ok {
		p.CreatedAt = str
	}
	if str, ok := updatedAt.(string); ok {
		p.UpdatedAt = str
	}
	if p.Slug == s.projectSlug {
		s.projectID = p.ID
	}
	return &p, nil
}

func (s *Store) GetProject(ctx context.Context, slug string) (*model.Project, error) {
	if slug == "" {
		slug = s.projectSlug
	}
	var p model.Project
	err := s.exec.QueryRow(ctx, `
		SELECT id, slug, repo_url, default_branch, required_reviewers,
		       to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
		       to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
		FROM projects WHERE slug = $1
	`, slug).Scan(&p.ID, &p.Slug, &p.RepoURL, &p.DefaultBranch, &p.RequiredReviewers, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, mapPGError("get project", err)
	}
	return &p, nil
}

func (s *Store) ClaimNextIssue(_ context.Context, _ backend.ClaimOptions) (*model.Issue, error) {
	return nil, model.ErrValidation("ClaimNextIssue pending Wave 3")
}

func (s *Store) StartTurn(_ context.Context, _ model.StartTurnRequest) (*model.IssueTurn, *model.Issue, error) {
	return nil, nil, model.ErrValidation("StartTurn pending Wave 3")
}

func (s *Store) CompleteTurn(_ context.Context, _ model.CompleteTurnRequest) (*model.IssueTurn, *model.Issue, error) {
	return nil, nil, model.ErrValidation("CompleteTurn pending Wave 3")
}

func (s *Store) ListTurns(_ context.Context, _ string) ([]*model.IssueTurn, error) {
	return nil, nil
}

func (s *Store) SubmitReview(_ context.Context, _ model.SubmitReviewRequest) (*model.IssueReview, error) {
	return nil, model.ErrValidation("SubmitReview pending Wave 3")
}

func (s *Store) ListReviews(_ context.Context, _ string, _ int, _ string) ([]*model.IssueReview, error) {
	return nil, nil
}

func (s *Store) CheckReviewBarrier(_ context.Context, _, _ string, _ int) (*model.ReviewBarrierResult, error) {
	return nil, model.ErrValidation("CheckReviewBarrier pending Wave 3")
}

func (s *Store) SignoffIssue(_ context.Context, _ model.SignoffRequest) (*model.SignoffResult, error) {
	return nil, model.ErrValidation("SignoffIssue pending Wave 3")
}

func (s *Store) GetIssueContext(_ context.Context, _ string, _ backend.ContextBundleOptions) (*model.IssueContextBundle, error) {
	return nil, model.ErrValidation("GetIssueContext pending Wave 3")
}

var _ backend.Store = (*Store)(nil)
