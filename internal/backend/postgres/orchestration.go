package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/model"
)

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
	var createdAt, updatedAt time.Time
	err := s.exec.QueryRow(ctx, `
		INSERT INTO projects (slug, repo_url, default_branch, required_reviewers)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (slug) DO UPDATE SET
			repo_url = CASE WHEN EXCLUDED.repo_url <> '' THEN EXCLUDED.repo_url ELSE projects.repo_url END,
			default_branch = CASE WHEN EXCLUDED.default_branch <> '' THEN EXCLUDED.default_branch ELSE projects.default_branch END,
			required_reviewers = CASE WHEN cardinality(EXCLUDED.required_reviewers) > 0 THEN EXCLUDED.required_reviewers ELSE projects.required_reviewers END,
			updated_at = NOW()
		RETURNING id, slug, repo_url, default_branch, required_reviewers, created_at, updated_at
	`, slug, repoURL, defaultBranch, requiredReviewers).Scan(
		&p.ID, &p.Slug, &p.RepoURL, &p.DefaultBranch, &p.RequiredReviewers, &createdAt, &updatedAt,
	)
	if err != nil {
		return nil, mapPGError("ensure project", err)
	}
	p.CreatedAt = model.FormatTimeUTC(createdAt)
	p.UpdatedAt = model.FormatTimeUTC(updatedAt)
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
	var createdAt, updatedAt time.Time
	err := s.exec.QueryRow(ctx, `
		SELECT id, slug, repo_url, default_branch, required_reviewers, created_at, updated_at
		FROM projects WHERE slug = $1
	`, slug).Scan(&p.ID, &p.Slug, &p.RepoURL, &p.DefaultBranch, &p.RequiredReviewers, &createdAt, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, model.ErrNotFound("project %q not found", slug)
	}
	if err != nil {
		return nil, mapPGError("get project", err)
	}
	p.CreatedAt = model.FormatTimeUTC(createdAt)
	p.UpdatedAt = model.FormatTimeUTC(updatedAt)
	return &p, nil
}

// ClaimNextIssue atomically claims the highest-priority eligible unblocked issue using
// PostgreSQL `SELECT ... FOR UPDATE SKIP LOCKED`, respecting dependencies, turn_count < max_turns,
// and role eligibility.
func (s *Store) ClaimNextIssue(ctx context.Context, opts backend.ClaimOptions) (*model.Issue, error) {
	var claimed *model.Issue
	err := s.WithTx(ctx, func(tx backend.Store) error {
		pgTx := tx.(*Store)
		projID, err := pgTx.resolveProjectID(ctx)
		if err != nil {
			return err
		}

		role := strings.TrimSpace(opts.Role)
		statuses := opts.AllowedStatuses
		if len(statuses) == 0 {
			if role == "svc-builder" {
				statuses = []string{model.StatusTriaged, model.StatusChangesRequested}
			} else {
				statuses = []string{model.StatusTriaged, model.StatusChangesRequested, model.StatusOpen}
			}
		}

		// Serialize concurrent claims within the same project so two simultaneous
		// builders cannot both claim issues with overlapping frontmatter.files.
		if _, err := pgTx.exec.Exec(ctx, `SELECT pg_advisory_xact_lock($1::bigint)`, int64(706562000000)+projID); err != nil {
			return mapPGError("claim next issue project lock", err)
		}

		// Collect declared file scopes from currently active unmerged issues in this project.
		var activeFiles []string
		activeRows, err := pgTx.exec.Query(ctx, `
			SELECT frontmatter->'files'
			FROM issues
			WHERE project_id = $1
			  AND status IN ('in_progress', 'in_review', 'approved')
			  AND jsonb_typeof(frontmatter->'files') = 'array'
			  AND jsonb_array_length(frontmatter->'files') > 0
		`, projID)
		if err != nil {
			return mapPGError("claim next issue active files", err)
		}
		for activeRows.Next() {
			var rawFiles []byte
			if scanErr := activeRows.Scan(&rawFiles); scanErr != nil {
				activeRows.Close()
				return mapPGError("scan active issue files", scanErr)
			}
			var files []string
			if len(rawFiles) > 0 && json.Unmarshal(rawFiles, &files) == nil {
				activeFiles = append(activeFiles, files...)
			}
		}
		if err := activeRows.Err(); err != nil {
			activeRows.Close()
			return mapPGError("iterate active issue files", err)
		}
		activeRows.Close()

		rows, err := pgTx.exec.Query(ctx, `
			SELECT i.id, i.frontmatter
			FROM issues i
			WHERE i.project_id = $1
			  AND i.status = ANY($2::text[])
			  AND i.turn_count < i.max_turns
			  AND ($3 = '' OR i.assigned_role = '' OR i.assigned_role = $3)
			  AND ($4 = '' OR lower(i.issue_type) = lower($4))
			  AND ($5 = '' OR $5 = ANY(i.labels))
			  AND NOT EXISTS (
			      SELECT 1
			      FROM issue_dependencies d
			      JOIN issues b ON b.id = d.blocker_issue_id
			      WHERE d.issue_id = i.id
			        AND b.status NOT IN ('closed', 'signed_off')
			  )
			ORDER BY i.priority ASC, i.created_at ASC, i.id ASC
			FOR UPDATE OF i SKIP LOCKED
		`, projID, statuses, role, strings.TrimSpace(opts.Type), strings.TrimSpace(opts.Label))
		if err != nil {
			return mapPGError("claim next issue", err)
		}

		var (
			candDBID          int64
			fmRaw             []byte
			found             bool
			skippedForOverlap bool
		)
		for rows.Next() {
			var id int64
			var raw []byte
			if scanErr := rows.Scan(&id, &raw); scanErr != nil {
				rows.Close()
				return mapPGError("scan claimable issue", scanErr)
			}
			if len(activeFiles) > 0 && len(raw) > 0 {
				var candFM issueFrontmatter
				if json.Unmarshal(raw, &candFM) == nil && model.FilesOverlap(candFM.Files, activeFiles) {
					skippedForOverlap = true
					continue
				}
			}
			candDBID = id
			fmRaw = raw
			found = true
			break
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return mapPGError("iterate claimable issues", err)
		}
		rows.Close()
		if !found {
			if skippedForOverlap {
				return model.ErrNotFound("no claimable ready issues found for project %q (ready issues overlap files with active issues)", pgTx.projectSlug)
			}
			return model.ErrNotFound("no claimable ready issues found for project %q", pgTx.projectSlug)
		}

		var fm issueFrontmatter
		if len(fmRaw) > 0 {
			_ = json.Unmarshal(fmRaw, &fm)
		}
		now := opts.Now
		if now.IsZero() {
			now = time.Now().UTC()
		}
		owner := strings.TrimSpace(opts.Owner)
		if owner == "" {
			owner = role
		}
		if owner != "" {
			fm.Owner = owner
		}
		if opts.TTL > 0 {
			fm.LeaseUntil = model.FormatTimeUTC(now.Add(opts.TTL))
		}
		updatedFM, err := json.Marshal(fm)
		if err != nil {
			return err
		}

		iss, _, err := scanIssueRow(pgTx.exec.QueryRow(ctx, `
			UPDATE issues
			SET status = 'in_progress',
			    assigned_role = CASE WHEN $2 <> '' THEN $2 ELSE assigned_role END,
			    frontmatter = $3,
			    updated_at = NOW()
			WHERE id = $1
			RETURNING `+selectIssueCols,
			candDBID, role, updatedFM,
		))
		if err != nil {
			return mapPGError("claim issue update", err)
		}

		_ = pgTx.notifyEvent(ctx, model.Event{
			Type:     "issue.claimed",
			Project:  pgTx.projectSlug,
			IssueKey: iss.ID,
			Status:   iss.Status,
			Actor:    owner,
		})
		claimed = iss
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// StartTurn validates and increments the issue's turn_count (enforcing the 5-turn hard ceiling)
// and inserts a new row into issue_turns inside a single transaction.
func (s *Store) StartTurn(ctx context.Context, req model.StartTurnRequest) (*model.IssueTurn, *model.Issue, error) {
	if strings.TrimSpace(req.IssueKey) == "" {
		return nil, nil, model.ErrValidation("issue key is required")
	}
	runner := strings.TrimSpace(req.CLIRunner)
	if !model.ValidCLIRunner(runner) {
		return nil, nil, model.ErrValidation("invalid --runner %q (must be claude, codex, or gemini)", runner)
	}
	effort := strings.TrimSpace(req.EffortLevel)
	if effort == "" {
		effort = model.EffortMedium
	}
	if !model.ValidEffortLevel(effort) {
		return nil, nil, model.ErrValidation("invalid --effort %q (must be low, medium, high, or max)", effort)
	}
	decisionJSON := req.DecisionPayload
	if len(decisionJSON) == 0 {
		decisionJSON = json.RawMessage(`{}`)
	} else if !json.Valid(decisionJSON) {
		return nil, nil, model.ErrValidation("invalid decision_payload JSON")
	}

	var (
		turnOut  *model.IssueTurn
		issueOut *model.Issue
	)
	err := s.WithTx(ctx, func(tx backend.Store) error {
		pgTx := tx.(*Store)
		projID, err := pgTx.resolveProjectID(ctx)
		if err != nil {
			return err
		}

		iss, dbID, err := scanIssueRow(pgTx.exec.QueryRow(ctx,
			`SELECT `+selectIssueCols+` FROM issues WHERE project_id = $1 AND issue_key = $2 FOR UPDATE`,
			projID, req.IssueKey,
		))
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("issue %q not found", req.IssueKey)
		}
		if err != nil {
			return mapPGError("lock issue for turn start", err)
		}

		if iss.TurnCount >= iss.MaxTurns {
			return model.ErrConflict("issue %s has reached max_turns (%d/%d); cannot start another turn (escalate to needs_human)", iss.ID, iss.TurnCount, iss.MaxTurns)
		}

		nextTurn := iss.TurnCount + 1
		var prNum *int
		if req.PRNumber > 0 {
			n := req.PRNumber
			prNum = &n
		}

		updatedIss, _, err := scanIssueRow(pgTx.exec.QueryRow(ctx, `
			UPDATE issues
			SET turn_count = $2,
			    status = 'in_progress',
			    forgejo_pr_number = COALESCE($3, forgejo_pr_number),
			    pr_branch = CASE WHEN $4 <> '' THEN $4 ELSE pr_branch END,
			    base_branch = CASE WHEN $5 <> '' THEN $5 ELSE base_branch END,
			    updated_at = NOW()
			WHERE id = $1
			RETURNING `+selectIssueCols,
			dbID, nextTurn, prNum, strings.TrimSpace(req.PRBranch), strings.TrimSpace(req.BaseBranch),
		))
		if err != nil {
			return mapPGError("increment issue turn_count", err)
		}

		agentRole := strings.TrimSpace(req.AgentRole)
		if agentRole == "" {
			agentRole = updatedIss.AssignedRole
		}
		if agentRole == "" {
			agentRole = "svc-builder"
		}

		turn, err := scanTurnRow(pgTx.exec.QueryRow(ctx, `
			INSERT INTO issue_turns (
				issue_id, turn_number, agent_role, linux_user, cli_runner,
				model_id, effort_level, decision_payload, session_id, log_path, base_sha
			) VALUES (
				$1, $2, $3, COALESCE(NULLIF($4, ''), current_user), $5,
				$6, $7, $8, $9, $10, $11
			)
			RETURNING id, issue_id, $12::text, turn_number, agent_role, linux_user, cli_runner,
			          model_id, effort_level, decision_payload, session_id, log_path,
			          cost_usd::double precision, base_sha, head_sha, outcome, started_at, completed_at
		`,
			dbID, nextTurn, agentRole, strings.TrimSpace(req.LinuxUser), runner,
			strings.TrimSpace(req.ModelID), effort, []byte(decisionJSON),
			strings.TrimSpace(req.SessionID), strings.TrimSpace(req.LogPath), strings.TrimSpace(req.BaseSHA),
			updatedIss.ID,
		))
		if err != nil {
			return mapPGError("insert issue_turn", err)
		}

		_ = pgTx.notifyEvent(ctx, model.Event{
			Type:       "turn.started",
			Project:    pgTx.projectSlug,
			IssueKey:   updatedIss.ID,
			Status:     updatedIss.Status,
			TurnNumber: turn.TurnNumber,
			Actor:      turn.LinuxUser,
		})

		turnOut = turn
		issueOut = updatedIss
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return turnOut, issueOut, nil
}

// CompleteTurn records completion metadata on an issue turn and transitions the issue to
// `in_review` (or escalates to `needs_human` if the 5-turn ceiling is exhausted on failure).
func (s *Store) CompleteTurn(ctx context.Context, req model.CompleteTurnRequest) (*model.IssueTurn, *model.Issue, error) {
	if strings.TrimSpace(req.IssueKey) == "" {
		return nil, nil, model.ErrValidation("issue key is required")
	}
	if len(req.DecisionPayload) > 0 && !json.Valid(req.DecisionPayload) {
		return nil, nil, model.ErrValidation("invalid decision_payload JSON")
	}

	var (
		turnOut  *model.IssueTurn
		issueOut *model.Issue
	)
	err := s.WithTx(ctx, func(tx backend.Store) error {
		pgTx := tx.(*Store)
		projID, err := pgTx.resolveProjectID(ctx)
		if err != nil {
			return err
		}

		iss, dbID, err := scanIssueRow(pgTx.exec.QueryRow(ctx,
			`SELECT `+selectIssueCols+` FROM issues WHERE project_id = $1 AND issue_key = $2 FOR UPDATE`,
			projID, req.IssueKey,
		))
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("issue %q not found", req.IssueKey)
		}
		if err != nil {
			return mapPGError("lock issue for turn complete", err)
		}

		turnNum := req.TurnNumber
		if turnNum <= 0 {
			turnNum = iss.TurnCount
		}
		if turnNum <= 0 {
			return model.ErrValidation("issue %s has no active turn to complete", iss.ID)
		}

		headSHA := strings.TrimSpace(req.HeadSHA)
		outcome := strings.TrimSpace(req.Outcome)
		if outcome == "" {
			outcome = model.OutcomeInReview
		}

		var (
			targetStatus      string
			requireHeadSHA    bool
			updateActiveSHA   bool
			clearLeaseOnIssue bool
		)
		switch strings.ToLower(outcome) {
		case model.OutcomeInReview, model.OutcomeCompleted, "success", "succeeded":
			targetStatus = model.StatusInReview
			requireHeadSHA = true
			updateActiveSHA = true
		case model.OutcomeNeedsHuman:
			targetStatus = model.StatusNeedsHuman
			clearLeaseOnIssue = true
		case model.OutcomeBlocked:
			targetStatus = model.StatusBlocked
			clearLeaseOnIssue = true
		case model.OutcomeFailed, model.OutcomeAborted, model.OutcomeTimedOut, "error", "exhausted", "changes_requested":
			clearLeaseOnIssue = true
			if iss.TurnCount >= iss.MaxTurns || turnNum >= iss.MaxTurns {
				targetStatus = model.StatusNeedsHuman
			} else {
				hasPriorFeedback, err := pgTx.hasPriorReviewFeedback(ctx, dbID, iss)
				if err != nil {
					return err
				}
				if hasPriorFeedback {
					targetStatus = model.StatusChangesRequested
				} else {
					targetStatus = model.StatusTriaged
				}
			}
		default:
			return model.ErrValidation("invalid turn outcome %q (expected in_review, completed, failed, aborted, timed_out, blocked, or needs_human)", outcome)
		}

		if requireHeadSHA && headSHA == "" {
			return model.ErrValidation("--head-sha is required for reviewable/completed turn outcome %q", outcome)
		}

		var decisionBytes []byte
		if len(req.DecisionPayload) > 0 {
			decisionBytes = []byte(req.DecisionPayload)
		}

		// Store NULL for head_sha when omitted on failed/aborted/timed_out turns.
		turn, err := scanTurnRow(pgTx.exec.QueryRow(ctx, `
			UPDATE issue_turns
			SET head_sha = NULLIF($3, ''),
			    outcome = $4,
			    cost_usd = CASE WHEN $5 > 0 THEN $5 ELSE cost_usd END,
			    session_id = CASE WHEN $6 <> '' THEN $6 ELSE session_id END,
			    log_path = CASE WHEN $7 <> '' THEN $7 ELSE log_path END,
			    decision_payload = COALESCE($8::jsonb, decision_payload),
			    completed_at = NOW()
			WHERE issue_id = $1 AND turn_number = $2
			RETURNING id, issue_id, $9::text, turn_number, agent_role, linux_user, cli_runner,
			          model_id, effort_level, decision_payload, session_id, log_path,
			          cost_usd::double precision, base_sha, head_sha, outcome, started_at, completed_at
		`,
			dbID, turnNum, headSHA, outcome, req.CostUSD,
			strings.TrimSpace(req.SessionID), strings.TrimSpace(req.LogPath), decisionBytes,
			iss.ID,
		))
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("turn %d for issue %s not found or update denied by RLS", turnNum, iss.ID)
		}
		if err != nil {
			return mapPGError("complete issue_turn", err)
		}

		var prNum *int
		if req.PRNumber > 0 {
			n := req.PRNumber
			prNum = &n
		}

		activeSHAArg := ""
		if updateActiveSHA {
			activeSHAArg = headSHA
		}

		if clearLeaseOnIssue {
			iss.Owner = ""
			iss.LeaseUntil = ""
		}
		fmBytes, err := marshalIssueFrontmatter(iss)
		if err != nil {
			return err
		}

		updatedIss, _, err := scanIssueRow(pgTx.exec.QueryRow(ctx, `
			UPDATE issues
			SET status = $2,
			    active_head_sha = CASE WHEN $3 <> '' THEN $3 ELSE active_head_sha END,
			    forgejo_pr_number = COALESCE($4, forgejo_pr_number),
			    pr_branch = CASE WHEN $5 <> '' THEN $5 ELSE pr_branch END,
			    frontmatter = $6,
			    updated_at = NOW()
			WHERE id = $1
			RETURNING `+selectIssueCols,
			dbID, targetStatus, activeSHAArg, prNum, strings.TrimSpace(req.PRBranch), fmBytes,
		))
		if err != nil {
			return mapPGError("update issue after turn complete", err)
		}

		_ = pgTx.notifyEvent(ctx, model.Event{
			Type:       "turn.completed",
			Project:    pgTx.projectSlug,
			IssueKey:   updatedIss.ID,
			Status:     updatedIss.Status,
			TurnNumber: turn.TurnNumber,
			HeadSHA:    updatedIss.ActiveHeadSHA,
			Actor:      turn.LinuxUser,
		})

		turnOut = turn
		issueOut = updatedIss
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return turnOut, issueOut, nil
}

func (s *Store) ListTurns(ctx context.Context, issueKey string) ([]*model.IssueTurn, error) {
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.exec.Query(ctx, `
		SELECT t.id, t.issue_id, i.issue_key, t.turn_number, t.agent_role, t.linux_user, t.cli_runner,
		       t.model_id, t.effort_level, t.decision_payload, t.session_id, t.log_path,
		       t.cost_usd::double precision, t.base_sha, t.head_sha, t.outcome, t.started_at, t.completed_at
		FROM issue_turns t
		JOIN issues i ON i.id = t.issue_id
		WHERE i.project_id = $1 AND i.issue_key = $2
		ORDER BY t.turn_number ASC
	`, projID, issueKey)
	if err != nil {
		return nil, mapPGError("list turns", err)
	}
	defer rows.Close()

	var out []*model.IssueTurn
	for rows.Next() {
		t, err := scanTurnRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SubmitReview records a reviewer verdict for (issue_id, turn_number, head_sha, reviewer_role).
// The unique constraint enforces one verdict per reviewer per commit SHA; the database trigger
// atomically evaluates the parallel fan-in barrier.
func (s *Store) SubmitReview(ctx context.Context, req model.SubmitReviewRequest) (*model.IssueReview, error) {
	if strings.TrimSpace(req.IssueKey) == "" {
		return nil, model.ErrValidation("issue key is required")
	}
	headSHA := strings.TrimSpace(req.HeadSHA)
	if headSHA == "" {
		return nil, model.ErrValidation("--sha <head-sha> is required")
	}
	verdict := strings.TrimSpace(req.Verdict)
	if !model.ValidReviewVerdict(verdict) {
		return nil, model.ErrValidation("invalid --verdict %q (must be approved, changes_requested, or comment)", verdict)
	}
	findingsJSON := req.Findings
	if len(findingsJSON) == 0 {
		findingsJSON = json.RawMessage(`[]`)
	} else if !json.Valid(findingsJSON) {
		return nil, model.ErrValidation("invalid findings JSON")
	}

	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	iss, dbID, err := s.getIssueWithDBID(ctx, projID, req.IssueKey)
	if err != nil {
		return nil, err
	}
	if iss == nil {
		return nil, model.ErrNotFound("issue %q not found", req.IssueKey)
	}

	turnNum := req.TurnNumber
	if turnNum <= 0 {
		turnNum = iss.TurnCount
		if turnNum <= 0 {
			turnNum = 1
		}
	}

	var prNum *int
	if req.PRNumber > 0 {
		n := req.PRNumber
		prNum = &n
	} else if iss.ForgejoPRNumber > 0 {
		n := iss.ForgejoPRNumber
		prNum = &n
	}

	rev, err := scanReviewRow(s.exec.QueryRow(ctx, `
		INSERT INTO issue_reviews (
			issue_id, turn_number, pr_number, head_sha, reviewer_role, linux_user,
			verdict, summary, findings, session_id, log_path, cost_usd
		) VALUES (
			$1, $2, $3, $4,
			COALESCE(NULLIF($5, ''), current_user),
			COALESCE(NULLIF($6, ''), current_user),
			$7, $8, $9, $10, $11, $12
		)
		RETURNING id, issue_id, $13::text, turn_number, pr_number, head_sha, reviewer_role, linux_user,
		          verdict, summary, findings, session_id, log_path, cost_usd::double precision, created_at
	`,
		dbID, turnNum, prNum, headSHA,
		strings.TrimSpace(req.ReviewerRole), strings.TrimSpace(req.LinuxUser),
		verdict, strings.TrimSpace(req.Summary), []byte(findingsJSON),
		strings.TrimSpace(req.SessionID), strings.TrimSpace(req.LogPath), req.CostUSD,
		iss.ID,
	))
	if err != nil {
		return nil, mapPGError("submit review", err)
	}

	_ = s.notifyEvent(ctx, model.Event{
		Type:       "review.submitted",
		Project:    s.projectSlug,
		IssueKey:   iss.ID,
		TurnNumber: rev.TurnNumber,
		HeadSHA:    rev.HeadSHA,
		Actor:      rev.ReviewerRole,
		Verdict:    rev.Verdict,
	})
	return rev, nil
}

func (s *Store) ListReviews(ctx context.Context, issueKey string, turnNumber int, headSHA string) ([]*model.IssueReview, error) {
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.exec.Query(ctx, `
		SELECT r.id, r.issue_id, i.issue_key, r.turn_number, r.pr_number, r.head_sha, r.reviewer_role, r.linux_user,
		       r.verdict, r.summary, r.findings, r.session_id, r.log_path, r.cost_usd::double precision, r.created_at
		FROM issue_reviews r
		JOIN issues i ON i.id = r.issue_id
		WHERE i.project_id = $1
		  AND i.issue_key = $2
		  AND ($3 <= 0 OR r.turn_number = $3)
		  AND ($4 = '' OR r.head_sha = $4)
		ORDER BY r.turn_number ASC, r.created_at ASC, r.id ASC
	`, projID, issueKey, turnNumber, strings.TrimSpace(headSHA))
	if err != nil {
		return nil, mapPGError("list reviews", err)
	}
	defer rows.Close()

	var out []*model.IssueReview
	for rows.Next() {
		r, err := scanReviewRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CheckReviewBarrier checks whether all project required_reviewers have submitted verdicts
// for (issueKey, turnNumber, headSHA) and returns the aggregated outcome and deduplicated findings.
func (s *Store) CheckReviewBarrier(ctx context.Context, issueKey, headSHA string, turnNumber int) (*model.ReviewBarrierResult, error) {
	proj, err := s.GetProject(ctx, s.projectSlug)
	if err != nil {
		return nil, err
	}
	iss, err := s.GetIssue(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	if iss == nil {
		return nil, model.ErrNotFound("issue %q not found", issueKey)
	}

	sha := strings.TrimSpace(headSHA)
	if sha == "" {
		sha = iss.ActiveHeadSHA
	}
	if sha == "" {
		return nil, model.ErrValidation("--sha <head-sha> is required (issue %s has no active_head_sha)", iss.ID)
	}

	turnNum := turnNumber
	if turnNum <= 0 {
		turnNum = iss.TurnCount
		if turnNum <= 0 {
			turnNum = 1
		}
	}

	reviews, err := s.ListReviews(ctx, iss.ID, turnNum, sha)
	if err != nil {
		return nil, err
	}

	verdictByRole := make(map[string]string, len(reviews))
	for _, r := range reviews {
		if r.Verdict == model.VerdictApproved || r.Verdict == model.VerdictChangesRequested {
			verdictByRole[r.ReviewerRole] = r.Verdict
		}
	}

	required := proj.RequiredReviewers
	if len(required) == 0 {
		required = append([]string(nil), model.DefaultRequiredReviewers...)
	}

	var submitted, missing []string
	anyRejected := false
	for _, reqRole := range required {
		v, ok := verdictByRole[reqRole]
		if !ok {
			missing = append(missing, reqRole)
			continue
		}
		submitted = append(submitted, reqRole)
		if v == model.VerdictChangesRequested {
			anyRejected = true
		}
	}

	complete := len(missing) == 0
	outcome := "pending"
	if complete {
		if anyRejected {
			outcome = model.VerdictChangesRequested
		} else {
			outcome = model.VerdictApproved
		}
	}

	return &model.ReviewBarrierResult{
		IssueKey:           iss.ID,
		TurnNumber:         turnNum,
		HeadSHA:            sha,
		ActiveHeadSHA:      iss.ActiveHeadSHA,
		IsActiveSHA:        iss.ActiveHeadSHA != "" && sha == iss.ActiveHeadSHA,
		RequiredReviewers:  required,
		SubmittedReviewers: submitted,
		MissingReviewers:   missing,
		Complete:           complete,
		Outcome:            outcome,
		Reviews:            reviews,
		Findings:           model.ConsolidateFindings(reviews),
	}, nil
}

// SignoffIssue transitions an `approved` issue to `signed_off` and atomically promotes all
// linked `proposed` rules and ADRs (`source_issue_id = issue.id`) to `active` in the same DB transaction.
func (s *Store) SignoffIssue(ctx context.Context, req model.SignoffRequest) (*model.SignoffResult, error) {
	if strings.TrimSpace(req.IssueKey) == "" {
		return nil, model.ErrValidation("issue key is required")
	}

	var result *model.SignoffResult
	err := s.WithTx(ctx, func(tx backend.Store) error {
		pgTx := tx.(*Store)
		projID, err := pgTx.resolveProjectID(ctx)
		if err != nil {
			return err
		}

		iss, dbID, err := scanIssueRow(pgTx.exec.QueryRow(ctx,
			`SELECT `+selectIssueCols+` FROM issues WHERE project_id = $1 AND issue_key = $2 FOR UPDATE`,
			projID, req.IssueKey,
		))
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("issue %q not found", req.IssueKey)
		}
		if err != nil {
			return mapPGError("lock issue for signoff", err)
		}

		if iss.Status != model.StatusApproved {
			return model.ErrConflict("cannot sign off %s: status is %q (must be 'approved')", iss.ID, iss.Status)
		}

		if req.MergeSHA != "" {
			iss.VerifiedCommit = strings.TrimSpace(req.MergeSHA)
		}
		if req.Reason != "" {
			iss.CloseReason = strings.TrimSpace(req.Reason)
		}
		fmBytes, err := marshalIssueFrontmatter(iss)
		if err != nil {
			return err
		}

		signedIss, _, err := scanIssueRow(pgTx.exec.QueryRow(ctx, `
			UPDATE issues
			SET status = 'signed_off',
			    frontmatter = $2,
			    closed_at = NOW(),
			    updated_at = NOW()
			WHERE id = $1
			RETURNING `+selectIssueCols,
			dbID, fmBytes,
		))
		if err != nil {
			return mapPGError("signoff issue "+iss.ID, err)
		}

		// Atomically promote all PR-staged proposed rules linked to this issue.
		rRows, err := pgTx.exec.Query(ctx, `
			UPDATE rules
			SET status = 'active', updated_at = NOW()
			WHERE source_issue_id = $1 AND status = 'proposed'
			RETURNING slug
		`, dbID)
		if err != nil {
			return mapPGError("promote proposed rules", err)
		}
		var promotedRules []string
		for rRows.Next() {
			var slug string
			if err := rRows.Scan(&slug); err != nil {
				rRows.Close()
				return err
			}
			promotedRules = append(promotedRules, slug)
		}
		rRows.Close()
		if err := rRows.Err(); err != nil {
			return err
		}

		// Atomically promote all PR-staged proposed ADRs linked to this issue.
		aRows, err := pgTx.exec.Query(ctx, `
			UPDATE adrs
			SET status = 'active', updated_at = NOW()
			WHERE source_issue_id = $1 AND status = 'proposed'
			RETURNING slug
		`, dbID)
		if err != nil {
			return mapPGError("promote proposed adrs", err)
		}
		var promotedADRs []string
		for aRows.Next() {
			var slug string
			if err := aRows.Scan(&slug); err != nil {
				aRows.Close()
				return err
			}
			promotedADRs = append(promotedADRs, slug)
		}
		aRows.Close()
		if err := aRows.Err(); err != nil {
			return err
		}

		_ = pgTx.notifyEvent(ctx, model.Event{
			Type:     "issue.signed_off",
			Project:  pgTx.projectSlug,
			IssueKey: signedIss.ID,
			Status:   signedIss.Status,
			HeadSHA:  signedIss.VerifiedCommit,
		})

		result = &model.SignoffResult{
			Issue:         signedIss,
			PromotedRules: promotedRules,
			PromotedADRs:  promotedADRs,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) hasPriorReviewFeedback(ctx context.Context, issueDBID int64, iss *model.Issue) (bool, error) {
	if iss.ForgejoPRNumber > 0 {
		return true, nil
	}
	var exists bool
	if err := s.exec.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM issue_reviews WHERE issue_id = $1)`, issueDBID).Scan(&exists); err != nil {
		return false, mapPGError("check prior review feedback", err)
	}
	return exists, nil
}

// RecoverIssue atomically recovers an orphaned pre-turn claim or a mid-turn crashed/OOM'd issue
// that is stuck in `in_progress`. Designed to be invoked by `svc-scrum` reconcilers.
func (s *Store) RecoverIssue(ctx context.Context, req model.RecoverIssueRequest) (*model.RecoverIssueResult, error) {
	if strings.TrimSpace(req.IssueKey) == "" {
		return nil, model.ErrValidation("issue key is required")
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		return nil, model.ErrValidation("--reason is required when recovering an issue")
	}
	outcome := strings.TrimSpace(req.Outcome)
	if outcome == "" {
		outcome = model.OutcomeAborted
	}
	switch strings.ToLower(outcome) {
	case model.OutcomeAborted, model.OutcomeTimedOut, model.OutcomeFailed:
		outcome = strings.ToLower(outcome)
	default:
		return nil, model.ErrValidation("invalid --outcome %q (must be aborted, timed_out, or failed)", outcome)
	}

	var result *model.RecoverIssueResult
	err := s.WithTx(ctx, func(tx backend.Store) error {
		pgTx := tx.(*Store)
		projID, err := pgTx.resolveProjectID(ctx)
		if err != nil {
			return err
		}

		iss, dbID, err := scanIssueRow(pgTx.exec.QueryRow(ctx,
			`SELECT `+selectIssueCols+` FROM issues WHERE project_id = $1 AND issue_key = $2 FOR UPDATE`,
			projID, req.IssueKey,
		))
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("issue %q not found", req.IssueKey)
		}
		if err != nil {
			return mapPGError("lock issue for recover", err)
		}

		if iss.Status != model.StatusInProgress {
			return model.ErrConflict("cannot recover %s: status is %q (must be 'in_progress')", iss.ID, iss.Status)
		}

		hasFeedback, err := pgTx.hasPriorReviewFeedback(ctx, dbID, iss)
		if err != nil {
			return err
		}

		// Inspect whether an unfinished turn (completed_at IS NULL) exists.
		var openTurnID int64
		var openTurnNum int
		err = pgTx.exec.QueryRow(ctx, `
			SELECT id, turn_number
			FROM issue_turns
			WHERE issue_id = $1 AND completed_at IS NULL
			ORDER BY turn_number DESC
			LIMIT 1
			FOR UPDATE
		`, dbID).Scan(&openTurnID, &openTurnNum)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return mapPGError("inspect open turn for recover", err)
		}

		var (
			recoveredTurn *model.IssueTurn
			mode          string
			targetStatus  string
		)

		if openTurnID > 0 {
			// Mid-turn crash/SIGKILL: close the open turn (head_sha remains NULL) and keep turn_count.
			mode = "mid_turn"
			closedTurn, err := scanTurnRow(pgTx.exec.QueryRow(ctx, `
				UPDATE issue_turns
				SET completed_at = NOW(),
				    outcome = $2,
				    log_path = CASE WHEN $3 <> '' THEN $3 ELSE log_path END
				WHERE id = $1
				RETURNING id, issue_id, $4::text, turn_number, agent_role, linux_user, cli_runner,
				          model_id, effort_level, decision_payload, session_id, log_path,
				          cost_usd::double precision, base_sha, head_sha, outcome, started_at, completed_at
			`, openTurnID, outcome, strings.TrimSpace(req.LogPath), iss.ID))
			if err != nil {
				return mapPGError("close crashed turn during recover", err)
			}
			recoveredTurn = closedTurn

			if iss.TurnCount >= iss.MaxTurns {
				targetStatus = model.StatusNeedsHuman
			} else if hasFeedback {
				targetStatus = model.StatusChangesRequested
			} else {
				targetStatus = model.StatusTriaged
			}
		} else {
			// Pre-turn orphaned claim (died between `pb issue claim` and `pb turn start`):
			// reset back to claimable state without burning a turn!
			mode = "pre_turn"
			if iss.TurnCount > 0 || hasFeedback {
				targetStatus = model.StatusChangesRequested
			} else {
				targetStatus = model.StatusTriaged
			}
		}

		// Clear stale claim lease metadata so the next worker can pick it up cleanly.
		iss.Owner = ""
		iss.LeaseUntil = ""
		fmBytes, err := marshalIssueFrontmatter(iss)
		if err != nil {
			return err
		}

		updatedIss, _, err := scanIssueRow(pgTx.exec.QueryRow(ctx, `
			UPDATE issues
			SET status = $2,
			    frontmatter = $3,
			    updated_at = NOW()
			WHERE id = $1
			RETURNING `+selectIssueCols,
			dbID, targetStatus, fmBytes,
		))
		if err != nil {
			return mapPGError("update issue during recover", err)
		}

		evTurn := openTurnNum
		_ = pgTx.notifyEvent(ctx, model.Event{
			Type:       "issue.recovered",
			Project:    pgTx.projectSlug,
			IssueKey:   updatedIss.ID,
			Status:     updatedIss.Status,
			TurnNumber: evTurn,
			Actor:      "reconciler",
		})

		result = &model.RecoverIssueResult{
			Issue:          updatedIss,
			RecoveredTurn:  recoveredTurn,
			Mode:           mode,
			PreviousStatus: model.StatusInProgress,
			NewStatus:      updatedIss.Status,
			Reason:         reason,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// GetIssueContext builds a single-call context bundle containing:
// - the issue spec
// - active global + project rules
// - active global + project ADRs
// - any `proposed` rules and ADRs staged on this issue (PR-staged visibility)
// - the latest turn and consolidated/deduplicated review findings from that turn.
func (s *Store) GetIssueContext(ctx context.Context, issueKey string, _ backend.ContextBundleOptions) (*model.IssueContextBundle, error) {
	iss, err := s.GetIssue(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	if iss == nil {
		return nil, model.ErrNotFound("issue %q not found", issueKey)
	}

	rules, err := s.AllRules(ctx, backend.RuleListOptions{
		IncludeProposedForKey: iss.ID,
		IncludeGlobal:         true,
	})
	if err != nil {
		return nil, err
	}
	var activeRules, proposedRules []*model.Rule
	for _, r := range rules {
		if r.Status == model.RuleProposed && r.SourceIssue == iss.ID {
			proposedRules = append(proposedRules, r)
		} else if r.Status == model.RuleActive {
			activeRules = append(activeRules, r)
		}
	}

	adrs, err := s.AllADRs(ctx, backend.ADRListOptions{
		IncludeProposedForKey: iss.ID,
		IncludeGlobal:         true,
	})
	if err != nil {
		return nil, err
	}
	var activeADRs, proposedADRs []*model.ADR
	for _, a := range adrs {
		if a.Status == model.ADRProposed && a.SourceIssue == iss.ID {
			proposedADRs = append(proposedADRs, a)
		} else if model.IsActiveADRStatus(a.Status) {
			activeADRs = append(activeADRs, a)
		}
	}

	turns, err := s.ListTurns(ctx, iss.ID)
	if err != nil {
		return nil, err
	}
	var latestTurn *model.IssueTurn
	var latestReviews []*model.IssueReview
	var findings []model.ReviewFinding
	if len(turns) > 0 {
		latestTurn = turns[len(turns)-1]
		latestReviews, err = s.ListReviews(ctx, iss.ID, latestTurn.TurnNumber, "")
		if err != nil {
			return nil, err
		}
		findings = model.ConsolidateFindings(latestReviews)
	}

	return &model.IssueContextBundle{
		Issue:          iss,
		Rules:          activeRules,
		ADRs:           activeADRs,
		ProposedRules:  proposedRules,
		ProposedADRs:   proposedADRs,
		LatestTurn:     latestTurn,
		LatestReviews:  latestReviews,
		ReviewFindings: findings,
	}, nil
}

func scanTurnRow(scanner interface{ Scan(dest ...any) error }) (*model.IssueTurn, error) {
	var (
		t           model.IssueTurn
		decRaw      []byte
		headSHA     *string
		startedAt   time.Time
		completedAt *time.Time
	)
	err := scanner.Scan(
		&t.ID, &t.IssueID, &t.IssueKey, &t.TurnNumber, &t.AgentRole, &t.LinuxUser,
		&t.CLIRunner, &t.ModelID, &t.EffortLevel, &decRaw, &t.SessionID, &t.LogPath,
		&t.CostUSD, &t.BaseSHA, &headSHA, &t.Outcome, &startedAt, &completedAt,
	)
	if err != nil {
		return nil, err
	}
	if len(decRaw) > 0 {
		t.DecisionPayload = json.RawMessage(decRaw)
	}
	if headSHA != nil && *headSHA != "" {
		s := *headSHA
		t.HeadSHA = &s
	}
	t.StartedAt = model.FormatTimeUTC(startedAt)
	if completedAt != nil {
		s := model.FormatTimeUTC(*completedAt)
		t.CompletedAt = &s
	}
	return &t, nil
}

func scanReviewRow(scanner interface{ Scan(dest ...any) error }) (*model.IssueReview, error) {
	var (
		r         model.IssueReview
		prNum     *int
		findRaw   []byte
		createdAt time.Time
	)
	err := scanner.Scan(
		&r.ID, &r.IssueID, &r.IssueKey, &r.TurnNumber, &prNum, &r.HeadSHA,
		&r.ReviewerRole, &r.LinuxUser, &r.Verdict, &r.Summary, &findRaw,
		&r.SessionID, &r.LogPath, &r.CostUSD, &createdAt,
	)
	if err != nil {
		return nil, err
	}
	if prNum != nil {
		r.PRNumber = *prNum
	}
	if len(findRaw) > 0 {
		r.Findings = json.RawMessage(findRaw)
	}
	r.CreatedAt = model.FormatTimeUTC(createdAt)
	return &r, nil
}

var _ backend.Store = (*Store)(nil)
