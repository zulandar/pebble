package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/model"
)

// EventChannel is the PostgreSQL LISTEN/NOTIFY channel for state-change events.
const EventChannel = "pebble_events"

type queryExecutor interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Store implements backend.Store against a multi-project PostgreSQL database via pgxpool.
type Store struct {
	pool        *pgxpool.Pool
	exec        queryExecutor
	cfg         model.Config
	workRoot    string
	projectSlug string
	projectID   int64
	inTx        bool
	ownsPool    bool
}

// Open connects to PostgreSQL using ResolvedConfig (supporting Unix socket peer auth).
func Open(ctx context.Context, rc *backend.ResolvedConfig) (*Store, error) {
	if rc == nil {
		return nil, model.ErrValidation("resolved config is nil")
	}
	poolCfg, err := backend.ParsePGXPoolConfig(rc.DatabaseURL)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	s := NewFromPool(pool, rc.Config, rc.RepoRoot, rc.Project)
	s.ownsPool = true
	return s, nil
}

// NewFromPool constructs a PostgreSQL Store wrapping an existing *pgxpool.Pool.
func NewFromPool(pool *pgxpool.Pool, cfg model.Config, workRoot, projectSlug string) *Store {
	if projectSlug == "" {
		projectSlug = cfg.Project
	}
	if projectSlug == "" {
		projectSlug = cfg.Prefix
	}
	if projectSlug == "" {
		projectSlug = "default"
	}
	return &Store{
		pool:        pool,
		exec:        pool,
		cfg:         cfg,
		workRoot:    workRoot,
		projectSlug: projectSlug,
	}
}

// Pool exposes the underlying pgxpool.Pool for migrations, RBAC setup, and LISTEN helpers.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

func (s *Store) BackendName() string { return model.BackendPostgres }
func (s *Store) Config() model.Config { return s.cfg }
func (s *Store) WorkRoot() string    { return s.workRoot }
func (s *Store) ProjectSlug() string { return s.projectSlug }

func (s *Store) Close() error {
	if s.ownsPool && s.pool != nil {
		s.pool.Close()
		s.pool = nil
	}
	return nil
}

// WithTx runs fn inside a single PostgreSQL database transaction.
func (s *Store) WithTx(ctx context.Context, fn func(tx backend.Store) error) error {
	if s.inTx {
		return fn(s)
	}
	pgTx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin postgres tx: %w", err)
	}
	txStore := &Store{
		pool:        s.pool,
		exec:        pgTx,
		cfg:         s.cfg,
		workRoot:    s.workRoot,
		projectSlug: s.projectSlug,
		projectID:   s.projectID,
		inTx:        true,
		ownsPool:    false,
	}
	if err := fn(txStore); err != nil {
		_ = pgTx.Rollback(ctx)
		return err
	}
	if err := pgTx.Commit(ctx); err != nil {
		return fmt.Errorf("commit postgres tx: %w", err)
	}
	if txStore.projectID > 0 {
		s.projectID = txStore.projectID
	}
	return nil
}

// resolveProjectID looks up the project's numeric ID; if absent, attempts to auto-create it.
func (s *Store) resolveProjectID(ctx context.Context) (int64, error) {
	if s.projectID > 0 {
		return s.projectID, nil
	}
	var id int64
	err := s.exec.QueryRow(ctx, `SELECT id FROM projects WHERE slug = $1`, s.projectSlug).Scan(&id)
	if err == nil {
		s.projectID = id
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, mapPGError("lookup project", err)
	}
	// Auto-create project row when role has INSERT privileges (e.g., admin or svc-scrum).
	err = s.exec.QueryRow(ctx, `
		INSERT INTO projects (slug)
		VALUES ($1)
		ON CONFLICT (slug) DO UPDATE SET updated_at = projects.updated_at
		RETURNING id
	`, s.projectSlug).Scan(&id)
	if err != nil {
		return 0, mapPGError("ensure project "+s.projectSlug, err)
	}
	s.projectID = id
	return id, nil
}

// --- Frontmatter JSONB payloads ---

type issueFrontmatter struct {
	Parent         string   `json:"parent,omitempty"`
	BlockedBy      []string `json:"blocked_by,omitempty"`
	DiscoveredFrom string   `json:"discovered_from,omitempty"`
	ADRs           []string `json:"adrs,omitempty"`
	Files          []string `json:"files,omitempty"`
	Verify         []string `json:"verify,omitempty"`
	Owner          string   `json:"owner,omitempty"`
	LeaseUntil     string   `json:"lease_until,omitempty"`
	DeferUntil     string   `json:"defer_until,omitempty"`
	CloseReason    string   `json:"close_reason,omitempty"`
	VerifiedCommit string   `json:"verified_commit,omitempty"`
}

type ruleFrontmatter struct {
	Tags         []string `json:"tags,omitempty"`
	Globs        []string `json:"globs,omitempty"`
	SupersededBy string   `json:"superseded_by,omitempty"`
	SourceIssue  string   `json:"source_issue,omitempty"`
}

type adrFrontmatter struct {
	Tags         []string `json:"tags,omitempty"`
	Globs        []string `json:"globs,omitempty"`
	Supersedes   string   `json:"supersedes,omitempty"`
	SupersededBy string   `json:"superseded_by,omitempty"`
	SourceIssue  string   `json:"source_issue,omitempty"`
	Summary      string   `json:"summary,omitempty"`
	RejectReason string   `json:"reject_reason,omitempty"`
	DecidedAt    string   `json:"decided_at,omitempty"`
}

func marshalIssueFrontmatter(iss *model.Issue) ([]byte, error) {
	fm := issueFrontmatter{
		Parent:         iss.Parent,
		BlockedBy:      model.DedupeStrings(iss.BlockedBy),
		DiscoveredFrom: iss.DiscoveredFrom,
		ADRs:           model.DedupeStrings(iss.ADRs),
		Files:          model.NormalizePaths(iss.Files),
		Verify:         iss.Verify,
		Owner:          iss.Owner,
		LeaseUntil:     iss.LeaseUntil,
		DeferUntil:     iss.DeferUntil,
		CloseReason:    iss.CloseReason,
		VerifiedCommit: iss.VerifiedCommit,
	}
	return json.Marshal(fm)
}

func scanIssueRow(scanner interface{ Scan(dest ...any) error }) (*model.Issue, int64, error) {
	var (
		dbID          int64
		issueKey      string
		title         string
		body          string
		issueType     string
		priority      int
		labels        []string
		fmRaw         []byte
		status        string
		assignedRole  string
		turnCount     int
		maxTurns      int
		prNum         *int
		issueNum      *int
		commentWM     int64
		prBranch      string
		baseBranch    string
		activeHeadSHA *string
		createdAt     time.Time
		updatedAt     time.Time
		closedAt      *time.Time
	)
	err := scanner.Scan(
		&dbID, &issueKey, &title, &body, &issueType, &priority, &labels,
		&fmRaw, &status, &assignedRole, &turnCount, &maxTurns,
		&prNum, &issueNum, &commentWM, &prBranch, &baseBranch, &activeHeadSHA,
		&createdAt, &updatedAt, &closedAt,
	)
	if err != nil {
		return nil, 0, err
	}
	var fm issueFrontmatter
	if len(fmRaw) > 0 {
		_ = json.Unmarshal(fmRaw, &fm)
	}
	iss := &model.Issue{
		ID:             issueKey,
		Title:          title,
		Status:         status,
		Type:           issueType,
		Priority:       priority,
		Parent:         fm.Parent,
		BlockedBy:      fm.BlockedBy,
		DiscoveredFrom: fm.DiscoveredFrom,
		ADRs:           fm.ADRs,
		Labels:         labels,
		Files:          fm.Files,
		Verify:         fm.Verify,
		Owner:          fm.Owner,
		LeaseUntil:     fm.LeaseUntil,
		DeferUntil:     fm.DeferUntil,
		CreatedAt:      model.FormatTimeUTC(createdAt),
		UpdatedAt:      model.FormatTimeUTC(updatedAt),
		CloseReason:    fm.CloseReason,
		VerifiedCommit: fm.VerifiedCommit,
		AssignedRole:   assignedRole,
		TurnCount:      turnCount,
		MaxTurns:       maxTurns,
		PRBranch:       prBranch,
		BaseBranch:     baseBranch,
		Body:           body,
	}
	if activeHeadSHA != nil {
		iss.ActiveHeadSHA = *activeHeadSHA
	}
	if prNum != nil {
		iss.ForgejoPRNumber = *prNum
	}
	if issueNum != nil {
		iss.ForgejoIssueNumber = *issueNum
	}
	iss.ForgejoCommentWatermark = commentWM
	if closedAt != nil {
		iss.ClosedAt = model.FormatTimeUTC(*closedAt)
	}
	return iss, dbID, nil
}

const selectIssueCols = `
	id, issue_key, title, body, issue_type, priority, labels,
	frontmatter, status, assigned_role, turn_count, max_turns,
	forgejo_pr_number, forgejo_issue_number, forgejo_comment_watermark,
	pr_branch, base_branch, active_head_sha,
	created_at, updated_at, closed_at
`

// --- IssueStore ---

func (s *Store) AllIssues(ctx context.Context) ([]*model.Issue, error) {
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.exec.Query(ctx, `SELECT `+selectIssueCols+` FROM issues WHERE project_id = $1 ORDER BY issue_key ASC`, projID)
	if err != nil {
		return nil, mapPGError("list issues", err)
	}
	defer rows.Close()

	var out []*model.Issue
	for rows.Next() {
		iss, _, err := scanIssueRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, iss)
	}
	return out, rows.Err()
}

func (s *Store) GetIssue(ctx context.Context, id string) (*model.Issue, error) {
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	iss, _, err := scanIssueRow(s.exec.QueryRow(ctx,
		`SELECT `+selectIssueCols+` FROM issues WHERE project_id = $1 AND issue_key = $2`,
		projID, id,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapPGError("get issue", err)
	}
	return iss, nil
}

func (s *Store) getIssueWithDBID(ctx context.Context, projID int64, issueKey string) (*model.Issue, int64, error) {
	iss, dbID, err := scanIssueRow(s.exec.QueryRow(ctx,
		`SELECT `+selectIssueCols+` FROM issues WHERE project_id = $1 AND issue_key = $2`,
		projID, issueKey,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, mapPGError("get issue", err)
	}
	return iss, dbID, nil
}

func (s *Store) CreateIssue(ctx context.Context, issue *model.Issue) (*model.Issue, error) {
	if err := issue.Validate(); err != nil {
		return nil, err
	}
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	fmBytes, err := marshalIssueFrontmatter(issue)
	if err != nil {
		return nil, err
	}

	maxTurns := issue.MaxTurns
	if maxTurns <= 0 {
		maxTurns = model.DefaultMaxTurns
	}
	var prNum *int
	if issue.ForgejoPRNumber > 0 {
		n := issue.ForgejoPRNumber
		prNum = &n
	}
	var issueNum *int
	if issue.ForgejoIssueNumber > 0 {
		n := issue.ForgejoIssueNumber
		issueNum = &n
	}
	commentWM := issue.ForgejoCommentWatermark
	if commentWM < 0 {
		commentWM = 0
	}
	var closedAt *time.Time
	if issue.ClosedAt != "" {
		if t, err := model.ParseTimeFlexible(issue.ClosedAt); err == nil && !t.IsZero() {
			closedAt = &t
		}
	}
	labels := issue.Labels
	if labels == nil {
		labels = []string{}
	}

	saved, dbID, err := scanIssueRow(s.exec.QueryRow(ctx, `
		INSERT INTO issues (
			project_id, issue_key, title, body, issue_type, priority, labels,
			frontmatter, status, assigned_role, turn_count, max_turns,
			forgejo_pr_number, forgejo_issue_number, forgejo_comment_watermark,
			pr_branch, base_branch, active_head_sha, closed_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8, $9, $10, $11, $12,
			$13, $14, $15,
			$16, $17, NULLIF($18, ''), $19
		)
		RETURNING `+selectIssueCols,
		projID, issue.ID, issue.Title, issue.Body, issue.Type, issue.Priority, labels,
		fmBytes, issue.Status, issue.AssignedRole, issue.TurnCount, maxTurns,
		prNum, issueNum, commentWM,
		issue.PRBranch, issue.BaseBranch, issue.ActiveHeadSHA, closedAt,
	))
	if err != nil {
		return nil, mapPGError("create issue "+issue.ID, err)
	}

	if err := s.syncIssueDependencies(ctx, projID, dbID, issue.BlockedBy); err != nil {
		return nil, err
	}
	// Draft issues must not emit actionable pebble_events until explicitly published.
	if saved.Status != model.StatusDraft {
		_ = s.notifyEvent(ctx, model.Event{
			Type:     "issue.created",
			Project:  s.projectSlug,
			IssueKey: saved.ID,
			Status:   saved.Status,
		})
	}
	return saved, nil
}

func (s *Store) UpdateIssue(ctx context.Context, issue *model.Issue) (*model.Issue, error) {
	if err := issue.Validate(); err != nil {
		return nil, err
	}
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	fmBytes, err := marshalIssueFrontmatter(issue)
	if err != nil {
		return nil, err
	}

	maxTurns := issue.MaxTurns
	if maxTurns <= 0 {
		maxTurns = model.DefaultMaxTurns
	}
	var prNum *int
	if issue.ForgejoPRNumber > 0 {
		n := issue.ForgejoPRNumber
		prNum = &n
	}
	var issueNum *int
	if issue.ForgejoIssueNumber > 0 {
		n := issue.ForgejoIssueNumber
		issueNum = &n
	}
	commentWM := issue.ForgejoCommentWatermark
	if commentWM < 0 {
		commentWM = 0
	}
	var closedAt *time.Time
	if issue.ClosedAt != "" {
		if t, err := model.ParseTimeFlexible(issue.ClosedAt); err == nil && !t.IsZero() {
			closedAt = &t
		}
	}
	labels := issue.Labels
	if labels == nil {
		labels = []string{}
	}

	saved, dbID, err := scanIssueRow(s.exec.QueryRow(ctx, `
		UPDATE issues SET
			title = $3,
			body = $4,
			issue_type = $5,
			priority = $6,
			labels = $7,
			frontmatter = $8,
			status = $9,
			assigned_role = $10,
			turn_count = $11,
			max_turns = $12,
			forgejo_pr_number = $13,
			forgejo_issue_number = $14,
			forgejo_comment_watermark = $15,
			pr_branch = $16,
			base_branch = $17,
			active_head_sha = NULLIF($18, ''),
			closed_at = $19,
			updated_at = NOW()
		WHERE project_id = $1 AND issue_key = $2
		RETURNING `+selectIssueCols,
		projID, issue.ID, issue.Title, issue.Body, issue.Type, issue.Priority, labels,
		fmBytes, issue.Status, issue.AssignedRole, issue.TurnCount, maxTurns,
		prNum, issueNum, commentWM, issue.PRBranch, issue.BaseBranch, issue.ActiveHeadSHA, closedAt,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, model.ErrConflict("issue %q not found or update rejected by RLS policy", issue.ID)
	}
	if err != nil {
		return nil, mapPGError("update issue "+issue.ID, err)
	}

	if err := s.syncIssueDependencies(ctx, projID, dbID, issue.BlockedBy); err != nil {
		return nil, err
	}
	if saved.Status != model.StatusDraft {
		_ = s.notifyEvent(ctx, model.Event{
			Type:     "issue.updated",
			Project:  s.projectSlug,
			IssueKey: saved.ID,
			Status:   saved.Status,
		})
	}
	return saved, nil
}

func (s *Store) syncIssueDependencies(ctx context.Context, projID, issueDBID int64, blockerKeys []string) error {
	// Best-effort sync of relational dependency edges for SQL SKIP LOCKED queries.
	// If the caller role lacks DELETE/INSERT on issue_dependencies (e.g., svc-builder updating status),
	// skip silently when no dependency changes are needed.
	keys := model.DedupeStrings(blockerKeys)
	if len(keys) == 0 {
		_, err := s.exec.Exec(ctx, `DELETE FROM issue_dependencies WHERE issue_id = $1`, issueDBID)
		if err != nil && isPermissionDenied(err) {
			return nil
		}
		return mapPGError("clear issue dependencies", err)
	}
	if _, err := s.exec.Exec(ctx, `DELETE FROM issue_dependencies WHERE issue_id = $1`, issueDBID); err != nil {
		if isPermissionDenied(err) {
			return nil
		}
		return mapPGError("clear issue dependencies", err)
	}
	_, err := s.exec.Exec(ctx, `
		INSERT INTO issue_dependencies (issue_id, blocker_issue_id)
		SELECT $1, b.id
		FROM issues b
		WHERE b.project_id = $2 AND b.issue_key = ANY($3::text[]) AND b.id <> $1
		ON CONFLICT DO NOTHING
	`, issueDBID, projID, keys)
	if err != nil && isPermissionDenied(err) {
		return nil
	}
	return mapPGError("sync issue dependencies", err)
}

func (s *Store) SearchIssues(ctx context.Context, query string) (map[string]float64, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return map[string]float64{}, nil
	}
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.exec.Query(ctx, `
		SELECT issue_key, ts_rank_cd(search_tsv, websearch_to_tsquery('english', $2)) AS rank
		FROM issues
		WHERE project_id = $1
		  AND search_tsv @@ websearch_to_tsquery('english', $2)
		ORDER BY rank DESC, issue_key ASC
	`, projID, q)
	if err != nil {
		return nil, mapPGError("search issues", err)
	}
	defer rows.Close()

	scores := make(map[string]float64)
	for rows.Next() {
		var key string
		var score float64
		if err := rows.Scan(&key, &score); err != nil {
			return nil, err
		}
		if score <= 0 {
			score = 0.001
		}
		scores[key] = score
	}
	return scores, rows.Err()
}

func (s *Store) GenerateIssueID(_ context.Context, existing map[string]struct{}, _ string, parent string) (string, error) {
	return GenerateProjectIssueKey(s.projectSlug, s.cfg.Prefix, existing, parent), nil
}

// GenerateProjectIssueKey computes a deterministic human-readable key like PROJ-1 (or <parent>.<N>).
func GenerateProjectIssueKey(projectSlug, cfgPrefix string, existing map[string]struct{}, parent string) string {
	if parent != "" {
		for n := 1; ; n++ {
			cand := fmt.Sprintf("%s.%d", parent, n)
			if _, ok := existing[cand]; !ok {
				return cand
			}
		}
	}
	rawPrefix := cfgPrefix
	if rawPrefix == "" {
		rawPrefix = projectSlug
	}
	var clean []rune
	for _, r := range strings.ToUpper(rawPrefix) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			clean = append(clean, r)
		}
	}
	prefix := string(clean)
	if prefix == "" {
		prefix = "PROJ"
	}
	if len(prefix) > 8 {
		prefix = prefix[:8]
	}

	maxNum := 0
	dashPrefix := prefix + "-"
	for id := range existing {
		if strings.HasPrefix(strings.ToUpper(id), dashPrefix) {
			suffix := id[len(dashPrefix):]
			if dot := strings.IndexByte(suffix, '.'); dot >= 0 {
				suffix = suffix[:dot]
			}
			if n, err := strconv.Atoi(suffix); err == nil && n > maxNum {
				maxNum = n
			}
		}
	}
	for n := maxNum + 1; ; n++ {
		cand := fmt.Sprintf("%s-%d", prefix, n)
		if _, ok := existing[cand]; !ok {
			return cand
		}
	}
}

// --- RuleStore (PR-staged safety: active global + current project by default) ---

func scanRuleRow(scanner interface{ Scan(dest ...any) error }) (*model.Rule, error) {
	var (
		projectID *int64
		slug      string
		title     string
		body      string
		fmRaw     []byte
		status    string
		prNum     *int
		updatedAt time.Time
		srcKey    *string
	)
	err := scanner.Scan(&projectID, &slug, &title, &body, &fmRaw, &status, &prNum, &updatedAt, &srcKey)
	if err != nil {
		return nil, err
	}
	var fm ruleFrontmatter
	if len(fmRaw) > 0 {
		_ = json.Unmarshal(fmRaw, &fm)
	}
	sourceIssue := fm.SourceIssue
	if srcKey != nil && *srcKey != "" {
		sourceIssue = *srcKey
	}
	r := &model.Rule{
		Key:          slug,
		Title:        title,
		Status:       status,
		Tags:         fm.Tags,
		Globs:        fm.Globs,
		SupersededBy: fm.SupersededBy,
		SourceIssue:  sourceIssue,
		UpdatedAt:    model.FormatTimeUTC(updatedAt),
		Global:       projectID == nil,
		Body:         body,
		ByteSize:     len(body),
	}
	if prNum != nil {
		r.PRNumber = *prNum
	}
	return r, nil
}

func (s *Store) AllRules(ctx context.Context, opts backend.RuleListOptions) ([]*model.Rule, error) {
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}

	var rows pgx.Rows
	switch {
	case opts.IncludeInactive:
		rows, err = s.exec.Query(ctx, `
			SELECT r.project_id, r.slug, r.title, r.body, r.frontmatter, r.status, r.pr_number, r.updated_at, i.issue_key
			FROM rules r
			LEFT JOIN issues i ON i.id = r.source_issue_id
			WHERE (r.project_id IS NULL OR r.project_id = $1)
			ORDER BY r.slug ASC
		`, projID)
	case opts.IncludeProposedForKey != "":
		rows, err = s.exec.Query(ctx, `
			SELECT r.project_id, r.slug, r.title, r.body, r.frontmatter, r.status, r.pr_number, r.updated_at, i.issue_key
			FROM rules r
			LEFT JOIN issues i ON i.id = r.source_issue_id
			WHERE (r.project_id IS NULL OR r.project_id = $1)
			  AND (r.status = 'active' OR (r.status = 'proposed' AND i.issue_key = $2))
			ORDER BY r.slug ASC
		`, projID, opts.IncludeProposedForKey)
	default:
		// PR-staged safety: default queries return ONLY status='active' (global + current project).
		rows, err = s.exec.Query(ctx, `
			SELECT r.project_id, r.slug, r.title, r.body, r.frontmatter, r.status, r.pr_number, r.updated_at, i.issue_key
			FROM rules r
			LEFT JOIN issues i ON i.id = r.source_issue_id
			WHERE (r.project_id IS NULL OR r.project_id = $1)
			  AND r.status = 'active'
			ORDER BY r.slug ASC
		`, projID)
	}
	if err != nil {
		return nil, mapPGError("list rules", err)
	}
	defer rows.Close()

	var out []*model.Rule
	for rows.Next() {
		r, err := scanRuleRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetRule(ctx context.Context, key string) (*model.Rule, error) {
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	// Prefer project-scoped rule over global rule if both exist with same slug.
	r, err := scanRuleRow(s.exec.QueryRow(ctx, `
		SELECT r.project_id, r.slug, r.title, r.body, r.frontmatter, r.status, r.pr_number, r.updated_at, i.issue_key
		FROM rules r
		LEFT JOIN issues i ON i.id = r.source_issue_id
		WHERE (r.project_id = $1 OR r.project_id IS NULL) AND r.slug = $2
		ORDER BY (r.project_id IS NULL) ASC
		LIMIT 1
	`, projID, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapPGError("get rule", err)
	}
	return r, nil
}

func normalizePostgresRuleStatus(status string) string {
	switch status {
	case model.RuleProposed, model.RuleActive, model.RuleSuperseded, model.RuleRejected:
		return status
	case model.RuleDeprecated:
		return model.RuleSuperseded
	default:
		return model.RuleProposed
	}
}

func (s *Store) SaveRule(ctx context.Context, rule *model.Rule) (*model.Rule, error) {
	if err := rule.Validate(); err != nil {
		return nil, err
	}
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	var targetProjID *int64
	if !rule.Global {
		p := projID
		targetProjID = &p
	}

	var srcIssueID *int64
	if rule.SourceIssue != "" {
		_, dbID, err := s.getIssueWithDBID(ctx, projID, rule.SourceIssue)
		if err != nil {
			return nil, err
		}
		if dbID == 0 {
			return nil, model.ErrNotFound("source issue %q not found", rule.SourceIssue)
		}
		srcIssueID = &dbID
	}

	var prNum *int
	if rule.PRNumber > 0 {
		n := rule.PRNumber
		prNum = &n
	}

	fmBytes, err := json.Marshal(ruleFrontmatter{
		Tags:         model.DedupeStrings(rule.Tags),
		Globs:        model.NormalizePaths(rule.Globs),
		SupersededBy: rule.SupersededBy,
		SourceIssue:  rule.SourceIssue,
	})
	if err != nil {
		return nil, err
	}
	pgStatus := normalizePostgresRuleStatus(rule.Status)

	var query string
	var args []any
	if targetProjID == nil {
		query = `
			INSERT INTO rules (project_id, slug, title, body, frontmatter, status, source_issue_id, pr_number)
			VALUES (NULL, $1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (slug) WHERE project_id IS NULL DO UPDATE SET
				title = EXCLUDED.title,
				body = EXCLUDED.body,
				frontmatter = EXCLUDED.frontmatter,
				status = EXCLUDED.status,
				source_issue_id = EXCLUDED.source_issue_id,
				pr_number = EXCLUDED.pr_number,
				updated_at = NOW()
			RETURNING project_id, slug, title, body, frontmatter, status, pr_number, updated_at, $8::text
		`
		args = []any{rule.Key, rule.Title, rule.Body, fmBytes, pgStatus, srcIssueID, prNum, rule.SourceIssue}
	} else {
		query = `
			INSERT INTO rules (project_id, slug, title, body, frontmatter, status, source_issue_id, pr_number)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (project_id, slug) WHERE project_id IS NOT NULL DO UPDATE SET
				title = EXCLUDED.title,
				body = EXCLUDED.body,
				frontmatter = EXCLUDED.frontmatter,
				status = EXCLUDED.status,
				source_issue_id = EXCLUDED.source_issue_id,
				pr_number = EXCLUDED.pr_number,
				updated_at = NOW()
			RETURNING project_id, slug, title, body, frontmatter, status, pr_number, updated_at, $9::text
		`
		args = []any{*targetProjID, rule.Key, rule.Title, rule.Body, fmBytes, pgStatus, srcIssueID, prNum, rule.SourceIssue}
	}

	saved, err := scanRuleRow(s.exec.QueryRow(ctx, query, args...))
	if err != nil {
		return nil, mapPGError("save rule "+rule.Key, err)
	}
	return saved, nil
}

func (s *Store) DeleteRule(ctx context.Context, key string) error {
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return err
	}
	tag, err := s.exec.Exec(ctx, `DELETE FROM rules WHERE (project_id = $1 OR project_id IS NULL) AND slug = $2`, projID, key)
	if err != nil {
		return mapPGError("delete rule "+key, err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound("rule %q not found", key)
	}
	return nil
}

func (s *Store) SearchRules(ctx context.Context, query string) (map[string]float64, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return map[string]float64{}, nil
	}
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.exec.Query(ctx, `
		SELECT slug, ts_rank_cd(search_tsv, websearch_to_tsquery('english', $2)) AS rank
		FROM rules
		WHERE (project_id IS NULL OR project_id = $1)
		  AND status = 'active'
		  AND search_tsv @@ websearch_to_tsquery('english', $2)
		ORDER BY rank DESC, slug ASC
	`, projID, q)
	if err != nil {
		return nil, mapPGError("search rules", err)
	}
	defer rows.Close()

	scores := make(map[string]float64)
	for rows.Next() {
		var slug string
		var score float64
		if err := rows.Scan(&slug, &score); err != nil {
			return nil, err
		}
		if score <= 0 {
			score = 0.001
		}
		scores[slug] = score
	}
	return scores, rows.Err()
}

// --- ADRStore (PR-staged safety: active global + current project by default) ---

func scanADRRow(scanner interface{ Scan(dest ...any) error }) (*model.ADR, error) {
	var (
		projectID *int64
		slug      string
		title     string
		body      string
		fmRaw     []byte
		status    string
		prNum     *int
		createdAt time.Time
		updatedAt time.Time
		srcKey    *string
	)
	err := scanner.Scan(&projectID, &slug, &title, &body, &fmRaw, &status, &prNum, &createdAt, &updatedAt, &srcKey)
	if err != nil {
		return nil, err
	}
	var fm adrFrontmatter
	if len(fmRaw) > 0 {
		_ = json.Unmarshal(fmRaw, &fm)
	}
	sourceIssue := fm.SourceIssue
	if srcKey != nil && *srcKey != "" {
		sourceIssue = *srcKey
	}
	a := &model.ADR{
		ID:           slug,
		Title:        title,
		Status:       status,
		Tags:         fm.Tags,
		Globs:        fm.Globs,
		Supersedes:   fm.Supersedes,
		SupersededBy: fm.SupersededBy,
		SourceIssue:  sourceIssue,
		Summary:      fm.Summary,
		RejectReason: fm.RejectReason,
		CreatedAt:    model.FormatTimeUTC(createdAt),
		UpdatedAt:    model.FormatTimeUTC(updatedAt),
		DecidedAt:    fm.DecidedAt,
		Global:       projectID == nil,
		Body:         body,
	}
	if prNum != nil {
		a.PRNumber = *prNum
	}
	return a, nil
}

func (s *Store) AllADRs(ctx context.Context, opts backend.ADRListOptions) ([]*model.ADR, error) {
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}

	var rows pgx.Rows
	switch {
	case opts.IncludeInactive:
		rows, err = s.exec.Query(ctx, `
			SELECT a.project_id, a.slug, a.title, a.body, a.frontmatter, a.status, a.pr_number, a.created_at, a.updated_at, i.issue_key
			FROM adrs a
			LEFT JOIN issues i ON i.id = a.source_issue_id
			WHERE (a.project_id IS NULL OR a.project_id = $1)
			ORDER BY a.slug ASC
		`, projID)
	case opts.IncludeProposedForKey != "":
		rows, err = s.exec.Query(ctx, `
			SELECT a.project_id, a.slug, a.title, a.body, a.frontmatter, a.status, a.pr_number, a.created_at, a.updated_at, i.issue_key
			FROM adrs a
			LEFT JOIN issues i ON i.id = a.source_issue_id
			WHERE (a.project_id IS NULL OR a.project_id = $1)
			  AND (a.status = 'active' OR (a.status = 'proposed' AND i.issue_key = $2))
			ORDER BY a.slug ASC
		`, projID, opts.IncludeProposedForKey)
	default:
		// PR-staged safety: default queries return ONLY status='active' (global + current project).
		rows, err = s.exec.Query(ctx, `
			SELECT a.project_id, a.slug, a.title, a.body, a.frontmatter, a.status, a.pr_number, a.created_at, a.updated_at, i.issue_key
			FROM adrs a
			LEFT JOIN issues i ON i.id = a.source_issue_id
			WHERE (a.project_id IS NULL OR a.project_id = $1)
			  AND a.status = 'active'
			ORDER BY a.slug ASC
		`, projID)
	}
	if err != nil {
		return nil, mapPGError("list adrs", err)
	}
	defer rows.Close()

	var out []*model.ADR
	for rows.Next() {
		a, err := scanADRRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetADR(ctx context.Context, id string) (*model.ADR, error) {
	normID, err := model.NormalizeADRID(id)
	if err != nil {
		return nil, err
	}
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	a, err := scanADRRow(s.exec.QueryRow(ctx, `
		SELECT a.project_id, a.slug, a.title, a.body, a.frontmatter, a.status, a.pr_number, a.created_at, a.updated_at, i.issue_key
		FROM adrs a
		LEFT JOIN issues i ON i.id = a.source_issue_id
		WHERE (a.project_id = $1 OR a.project_id IS NULL) AND a.slug = $2
		ORDER BY (a.project_id IS NULL) ASC
		LIMIT 1
	`, projID, normID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapPGError("get adr", err)
	}
	return a, nil
}

func (s *Store) NextADRNumber(ctx context.Context) (int, error) {
	adrs, err := s.AllADRs(ctx, backend.ADRListOptions{IncludeInactive: true, IncludeGlobal: true})
	if err != nil {
		return 0, err
	}
	maxNum := 0
	for _, a := range adrs {
		if n, ok := model.ParseADRNumber(a.ID); ok && n > maxNum {
			maxNum = n
		}
	}
	return maxNum + 1, nil
}

func normalizePostgresADRStatus(status string) string {
	switch status {
	case model.ADRAccepted, model.ADRActive:
		return model.ADRActive
	case model.ADRProposed:
		return model.ADRProposed
	case model.ADRSuperseded, model.ADRDeprecated:
		return model.ADRSuperseded
	case model.ADRRejected:
		return model.ADRRejected
	default:
		return model.ADRProposed
	}
}

func (s *Store) SaveADR(ctx context.Context, adr *model.ADR) (*model.ADR, error) {
	normID, err := model.NormalizeADRID(adr.ID)
	if err != nil {
		return nil, err
	}
	adr.ID = normID
	if err := adr.Validate(); err != nil {
		return nil, err
	}

	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	var targetProjID *int64
	if !adr.Global {
		p := projID
		targetProjID = &p
	}

	var srcIssueID *int64
	if adr.SourceIssue != "" {
		_, dbID, err := s.getIssueWithDBID(ctx, projID, adr.SourceIssue)
		if err != nil {
			return nil, err
		}
		if dbID == 0 {
			return nil, model.ErrNotFound("source issue %q not found", adr.SourceIssue)
		}
		srcIssueID = &dbID
	}

	var prNum *int
	if adr.PRNumber > 0 {
		n := adr.PRNumber
		prNum = &n
	}

	fmBytes, err := json.Marshal(adrFrontmatter{
		Tags:         model.DedupeStrings(adr.Tags),
		Globs:        model.NormalizePaths(adr.Globs),
		Supersedes:   adr.Supersedes,
		SupersededBy: adr.SupersededBy,
		SourceIssue:  adr.SourceIssue,
		Summary:      adr.Summary,
		RejectReason: adr.RejectReason,
		DecidedAt:    adr.DecidedAt,
	})
	if err != nil {
		return nil, err
	}
	pgStatus := normalizePostgresADRStatus(adr.Status)

	var query string
	var args []any
	if targetProjID == nil {
		query = `
			INSERT INTO adrs (project_id, slug, title, body, frontmatter, status, source_issue_id, pr_number)
			VALUES (NULL, $1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (slug) WHERE project_id IS NULL DO UPDATE SET
				title = EXCLUDED.title,
				body = EXCLUDED.body,
				frontmatter = EXCLUDED.frontmatter,
				status = EXCLUDED.status,
				source_issue_id = EXCLUDED.source_issue_id,
				pr_number = EXCLUDED.pr_number,
				updated_at = NOW()
			RETURNING project_id, slug, title, body, frontmatter, status, pr_number, created_at, updated_at, $8::text
		`
		args = []any{adr.ID, adr.Title, adr.Body, fmBytes, pgStatus, srcIssueID, prNum, adr.SourceIssue}
	} else {
		query = `
			INSERT INTO adrs (project_id, slug, title, body, frontmatter, status, source_issue_id, pr_number)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (project_id, slug) WHERE project_id IS NOT NULL DO UPDATE SET
				title = EXCLUDED.title,
				body = EXCLUDED.body,
				frontmatter = EXCLUDED.frontmatter,
				status = EXCLUDED.status,
				source_issue_id = EXCLUDED.source_issue_id,
				pr_number = EXCLUDED.pr_number,
				updated_at = NOW()
			RETURNING project_id, slug, title, body, frontmatter, status, pr_number, created_at, updated_at, $9::text
		`
		args = []any{*targetProjID, adr.ID, adr.Title, adr.Body, fmBytes, pgStatus, srcIssueID, prNum, adr.SourceIssue}
	}

	saved, err := scanADRRow(s.exec.QueryRow(ctx, query, args...))
	if err != nil {
		return nil, mapPGError("save adr "+adr.ID, err)
	}
	return saved, nil
}

func (s *Store) SearchADRs(ctx context.Context, query string) (map[string]float64, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return map[string]float64{}, nil
	}
	projID, err := s.resolveProjectID(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.exec.Query(ctx, `
		SELECT slug, ts_rank_cd(search_tsv, websearch_to_tsquery('english', $2)) AS rank
		FROM adrs
		WHERE (project_id IS NULL OR project_id = $1)
		  AND status = 'active'
		  AND search_tsv @@ websearch_to_tsquery('english', $2)
		ORDER BY rank DESC, slug ASC
	`, projID, q)
	if err != nil {
		return nil, mapPGError("search adrs", err)
	}
	defer rows.Close()

	scores := make(map[string]float64)
	for rows.Next() {
		var slug string
		var score float64
		if err := rows.Scan(&slug, &score); err != nil {
			return nil, err
		}
		if score <= 0 {
			score = 0.001
		}
		scores[slug] = score
	}
	return scores, rows.Err()
}

// --- Error mapping helpers ---

func isPermissionDenied(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "42501"
	}
	return false
}

func mapPGError(op string, err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "42501": // insufficient_privilege / RLS policy violation
			return model.ErrConflict("%s denied by database RBAC/RLS policy: %s", op, pgErr.Message)
		case "23505": // unique_violation
			return model.ErrConflict("%s conflict (duplicate key): %s", op, pgErr.Message)
		case "23514": // check_violation (e.g. turn_count <= max_turns)
			return model.ErrConflict("%s violated database constraint (%s): %s", op, pgErr.ConstraintName, pgErr.Message)
		case "23503": // foreign_key_violation
			return model.ErrValidation("%s invalid reference (%s): %s", op, pgErr.ConstraintName, pgErr.Message)
		}
	}
	return fmt.Errorf("%s: %w", op, err)
}

func (s *Store) notifyEvent(ctx context.Context, ev model.Event) error {
	if ev.Timestamp == "" {
		ev.Timestamp = model.FormatTimeUTC(time.Now().UTC())
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = s.exec.Exec(ctx, `SELECT pg_notify($1, $2)`, EventChannel, string(raw))
	return err
}
