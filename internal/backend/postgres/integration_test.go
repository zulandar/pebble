package postgres_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/backend/postgres"
	"github.com/zulandar/pebble/internal/importer"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/store"
)

func openIntegrationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("PEBBLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PEBBLE_TEST_DATABASE_URL not set; skipping PostgreSQL integration test")
	}
	ctx := context.Background()
	cfg, err := backend.ParsePGXPoolConfig(dsn)
	if err != nil {
		t.Fatalf("ParsePGXPoolConfig: %v", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig: %v", err)
	}
	t.Cleanup(func() { pool.Close() })

	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("postgres ping: %v", err)
	}
	if _, err := postgres.MigratePool(ctx, pool); err != nil {
		t.Fatalf("MigratePool: %v", err)
	}
	return pool
}

func uniqueProjectSlug(t *testing.T, prefix string) string {
	t.Helper()
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
}

func cleanupProject(t *testing.T, pool *pgxpool.Pool, slug string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pool.Exec(ctx, `DELETE FROM projects WHERE slug = $1`, slug)
	})
}

func TestPostgresIntegration_MigrationsAndFTSAndPRStagedVisibility(t *testing.T) {
	pool := openIntegrationPool(t)
	ctx := context.Background()

	// Idempotent second migration run skips all already-applied versions.
	res2, err := postgres.MigratePool(ctx, pool)
	if err != nil {
		t.Fatalf("second MigratePool: %v", err)
	}
	if len(res2.Applied) != 0 || len(res2.Skipped) < 2 {
		t.Fatalf("expected idempotent migration run (0 applied, >=2 skipped), got %+v", res2)
	}

	slug := uniqueProjectSlug(t, "fts")
	cleanupProject(t, pool, slug)
	st := postgres.NewFromPool(pool, model.DefaultConfig("fts", "docs/adr"), t.TempDir(), slug)

	if _, err := st.EnsureProject(ctx, slug, "https://forgejo.local/org/fts.git", "main", nil); err != nil {
		t.Fatalf("EnsureProject: %v", err)
	}

	// Create two issues to verify tsvector title/key weight (A) outranks body-only match (B).
	issTitle, err := st.CreateIssue(ctx, &model.Issue{
		ID:       "FTS-1",
		Title:    "PostgreSQL tsvector ranking calibration",
		Status:   model.StatusOpen,
		Type:     model.TypeTask,
		Priority: 1,
		Body:     "Ensure generated tsvector columns index fast.",
	})
	if err != nil {
		t.Fatalf("CreateIssue FTS-1: %v", err)
	}
	if _, err := st.CreateIssue(ctx, &model.Issue{
		ID:       "FTS-2",
		Title:    "Unrelated UI button spacing",
		Status:   model.StatusOpen,
		Type:     model.TypeTask,
		Priority: 1,
		Body:     "Mentions tsvector once in the body text.",
	}); err != nil {
		t.Fatalf("CreateIssue FTS-2: %v", err)
	}

	scores, err := st.SearchIssues(ctx, "tsvector")
	if err != nil {
		t.Fatalf("SearchIssues: %v", err)
	}
	if scores["FTS-1"] <= scores["FTS-2"] {
		t.Fatalf("expected title match FTS-1 (%.4f) to rank above body-only FTS-2 (%.4f)", scores["FTS-1"], scores["FTS-2"])
	}

	// PR-staged safety: active global + active project rules are returned by default;
	// proposed rule tied to FTS-1 must NOT appear in default AllRules or SearchRules.
	globalKey := fmt.Sprintf("global-peer-auth-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM rules WHERE slug = $1 AND project_id IS NULL`, globalKey)
	})
	if _, err := st.SaveRule(ctx, &model.Rule{
		Key:    globalKey,
		Title:  "Use kernel peer auth",
		Status: model.RuleActive,
		Global: true,
		Body:   "Always authenticate via Unix domain socket SO_PEERCRED.",
	}); err != nil {
		t.Fatalf("SaveRule global: %v", err)
	}
	if _, err := st.SaveRule(ctx, &model.Rule{
		Key:         "staged-fts-rule",
		Title:       "PR staged FTS rule",
		Status:      model.RuleProposed,
		SourceIssue: issTitle.ID,
		PRNumber:    42,
		Body:        "Unmerged PR rule about SO_PEERCRED isolation.",
	}); err != nil {
		t.Fatalf("SaveRule proposed: %v", err)
	}

	activeRules, err := st.AllRules(ctx, backend.RuleListOptions{IncludeGlobal: true})
	if err != nil {
		t.Fatalf("AllRules default: %v", err)
	}
	for _, r := range activeRules {
		if r.Key == "staged-fts-rule" {
			t.Fatalf("PR-staged proposed rule leaked into default AllRules query!")
		}
	}

	searchRules, err := st.SearchRules(ctx, "SO_PEERCRED")
	if err != nil {
		t.Fatalf("SearchRules: %v", err)
	}
	if _, leaked := searchRules["staged-fts-rule"]; leaked {
		t.Fatalf("PR-staged proposed rule leaked into SearchRules!")
	}
	if _, ok := searchRules[globalKey]; !ok {
		t.Fatalf("expected active global rule %q in SearchRules, got %+v", globalKey, searchRules)
	}
}

func TestPostgresIntegration_SkipLockedConcurrentClaims(t *testing.T) {
	pool := openIntegrationPool(t)
	ctx := context.Background()
	slug := uniqueProjectSlug(t, "queue")
	cleanupProject(t, pool, slug)

	st := postgres.NewFromPool(pool, model.DefaultConfig("q", "docs/adr"), t.TempDir(), slug)
	if _, err := st.EnsureProject(ctx, slug, "", "main", nil); err != nil {
		t.Fatalf("EnsureProject: %v", err)
	}

	// Create 4 ready triaged issues + 1 blocked issue.
	const numReady = 4
	for i := 1; i <= numReady; i++ {
		if _, err := st.CreateIssue(ctx, &model.Issue{
			ID:           fmt.Sprintf("Q-%d", i),
			Title:        fmt.Sprintf("Ready task %d", i),
			Status:       model.StatusTriaged,
			Type:         model.TypeTask,
			Priority:     1,
			AssignedRole: "svc-builder",
		}); err != nil {
			t.Fatalf("CreateIssue Q-%d: %v", i, err)
		}
	}
	if _, err := st.CreateIssue(ctx, &model.Issue{
		ID:           "Q-BLOCKED",
		Title:        "Blocked by Q-1",
		Status:       model.StatusTriaged,
		Type:         model.TypeTask,
		Priority:     0,
		BlockedBy:    []string{"Q-1"},
		AssignedRole: "svc-builder",
	}); err != nil {
		t.Fatalf("CreateIssue Q-BLOCKED: %v", err)
	}

	// 12 concurrent workers racing on SKIP LOCKED claim.
	const workers = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	claimed := make(map[string]int)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			wStore := postgres.NewFromPool(pool, model.DefaultConfig("q", "docs/adr"), "", slug)
			iss, err := wStore.ClaimNextIssue(ctx, backend.ClaimOptions{
				Role:  "svc-builder",
				Owner: fmt.Sprintf("builder-%d", id),
				TTL:   time.Hour,
			})
			if err != nil {
				return
			}
			mu.Lock()
			claimed[iss.ID]++
			mu.Unlock()
		}(w)
	}
	wg.Wait()

	if len(claimed) != numReady {
		t.Fatalf("expected exactly %d unique claims, got %d: %v", numReady, len(claimed), claimed)
	}
	if claimed["Q-BLOCKED"] != 0 {
		t.Fatalf("blocked issue Q-BLOCKED was claimed before blocker resolved!")
	}
	for id, cnt := range claimed {
		if cnt != 1 {
			t.Fatalf("issue %s double-claimed %d times", id, cnt)
		}
	}
}

func TestPostgresIntegration_FiveTurnCapAndReviewBarrierAndSignoff(t *testing.T) {
	pool := openIntegrationPool(t)
	ctx := context.Background()
	slug := uniqueProjectSlug(t, "orch")
	cleanupProject(t, pool, slug)

	st := postgres.NewFromPool(pool, model.DefaultConfig("orch", "docs/adr"), t.TempDir(), slug)
	if _, err := st.EnsureProject(ctx, slug, "", "main", []string{"svc-security", "svc-qa"}); err != nil {
		t.Fatalf("EnsureProject: %v", err)
	}

	// Listen for pg_notify events concurrently.
	listenCtx, cancelListen := context.WithCancel(ctx)
	defer cancelListen()
	eventCh := make(chan model.Event, 32)
	go func() {
		_ = st.Listen(listenCtx, func(ev model.Event) error {
			if ev.Project == slug {
				select {
				case eventCh <- ev:
				default:
				}
			}
			return nil
		})
	}()
	time.Sleep(100 * time.Millisecond)

	// --- Scenario A: 5-turn hard cap & needs_human escalation ---
	if _, err := st.CreateIssue(ctx, &model.Issue{
		ID:       "ORCH-CAP",
		Title:    "Tricky bug hitting 5-turn ceiling",
		Status:   model.StatusTriaged,
		Type:     model.TypeBug,
		Priority: 1,
	}); err != nil {
		t.Fatalf("CreateIssue ORCH-CAP: %v", err)
	}

	for turn := 1; turn <= 5; turn++ {
		tr, _, err := st.StartTurn(ctx, model.StartTurnRequest{
			IssueKey:        "ORCH-CAP",
			AgentRole:       "svc-builder",
			CLIRunner:       model.RunnerGemini,
			ModelID:         "gemini-2.5-pro",
			EffortLevel:     model.EffortHigh,
			DecisionPayload: json.RawMessage(`{"effort_score":0.9,"guardrail_ok":true}`),
		})
		if err != nil {
			t.Fatalf("StartTurn %d: %v", turn, err)
		}
		if tr.TurnNumber != turn {
			t.Fatalf("expected turn %d, got %d", turn, tr.TurnNumber)
		}
		_, issAfter, err := st.CompleteTurn(ctx, model.CompleteTurnRequest{
			IssueKey: "ORCH-CAP",
			HeadSHA:  fmt.Sprintf("sha-cap-%d", turn),
			Outcome:  "failed",
			CostUSD:  0.15,
		})
		if err != nil {
			t.Fatalf("CompleteTurn %d: %v", turn, err)
		}
		if turn < 5 && issAfter.Status != model.StatusTriaged {
			t.Fatalf("turn %d failed (no PR/prior reviews) should return to triaged, got %q", turn, issAfter.Status)
		}
		if turn == 5 && issAfter.Status != model.StatusNeedsHuman {
			t.Fatalf("turn 5 failed must escalate to needs_human, got %q", issAfter.Status)
		}
	}

	// Turn 6 must be rejected with exit code 2 conflict.
	if _, _, err := st.StartTurn(ctx, model.StartTurnRequest{
		IssueKey:  "ORCH-CAP",
		CLIRunner: model.RunnerClaude,
	}); model.ExitCode(err) != model.ExitConflict {
		t.Fatalf("expected ExitConflict on 6th turn, got code=%d err=%v", model.ExitCode(err), err)
	}

	// --- Scenario B: Review fan-in barrier + transactional signoff promotion ---
	if _, err := st.CreateIssue(ctx, &model.Issue{
		ID:       "ORCH-1",
		Title:    "Implement fan-in review workflow",
		Status:   model.StatusTriaged,
		Type:     model.TypeFeature,
		Priority: 0,
	}); err != nil {
		t.Fatalf("CreateIssue ORCH-1: %v", err)
	}

	// Stage proposed rule & proposed ADR linked to ORCH-1.
	if _, err := st.SaveRule(ctx, &model.Rule{
		Key:         "orch-staged-rule",
		Title:       "Staged rule",
		Status:      model.RuleProposed,
		SourceIssue: "ORCH-1",
		Body:        "Promoted on signoff.",
	}); err != nil {
		t.Fatalf("SaveRule staged: %v", err)
	}
	if _, err := st.SaveADR(ctx, &model.ADR{
		ID:          "ADR-0001",
		Title:       "Staged ADR",
		Status:      model.ADRProposed,
		SourceIssue: "ORCH-1",
		Summary:     "Promoted on signoff.",
	}); err != nil {
		t.Fatalf("SaveADR staged: %v", err)
	}

	if _, _, err := st.StartTurn(ctx, model.StartTurnRequest{
		IssueKey:  "ORCH-1",
		AgentRole: "svc-builder",
		CLIRunner: model.RunnerClaude,
		PRNumber:  99,
		PRBranch:  "feat/orch-1",
	}); err != nil {
		t.Fatalf("StartTurn ORCH-1: %v", err)
	}
	if _, _, err := st.CompleteTurn(ctx, model.CompleteTurnRequest{
		IssueKey: "ORCH-1",
		HeadSHA:  "abc111",
		Outcome:  "in_review",
	}); err != nil {
		t.Fatalf("CompleteTurn ORCH-1: %v", err)
	}

	// First reviewer submits approved -> barrier still pending.
	if _, err := st.SubmitReview(ctx, model.SubmitReviewRequest{
		IssueKey:     "ORCH-1",
		HeadSHA:      "abc111",
		ReviewerRole: "svc-security",
		Verdict:      model.VerdictApproved,
		Summary:      "Security clean",
	}); err != nil {
		t.Fatalf("SubmitReview security: %v", err)
	}
	// Duplicate submission by same reviewer for same (turn, sha) must conflict.
	if _, err := st.SubmitReview(ctx, model.SubmitReviewRequest{
		IssueKey:     "ORCH-1",
		HeadSHA:      "abc111",
		ReviewerRole: "svc-security",
		Verdict:      model.VerdictApproved,
	}); model.ExitCode(err) != model.ExitConflict {
		t.Fatalf("expected conflict on duplicate review, got code=%d err=%v", model.ExitCode(err), err)
	}

	bar, err := st.CheckReviewBarrier(ctx, "ORCH-1", "abc111", 1)
	if err != nil {
		t.Fatalf("CheckReviewBarrier pending: %v", err)
	}
	if bar.Complete || bar.Outcome != "pending" {
		t.Fatalf("expected pending barrier, got %+v", bar)
	}

	// Second reviewer submits approved -> barrier completes and trigger moves ORCH-1 to approved!
	if _, err := st.SubmitReview(ctx, model.SubmitReviewRequest{
		IssueKey:     "ORCH-1",
		HeadSHA:      "abc111",
		ReviewerRole: "svc-qa",
		Verdict:      model.VerdictApproved,
		Summary:      "QA green",
	}); err != nil {
		t.Fatalf("SubmitReview qa: %v", err)
	}

	bar, err = st.CheckReviewBarrier(ctx, "ORCH-1", "abc111", 1)
	if err != nil {
		t.Fatalf("CheckReviewBarrier complete: %v", err)
	}
	if !bar.Complete || bar.Outcome != model.VerdictApproved {
		t.Fatalf("expected approved barrier, got %+v", bar)
	}

	issCheck, err := st.GetIssue(ctx, "ORCH-1")
	if err != nil || issCheck.Status != model.StatusApproved {
		t.Fatalf("expected trigger to move ORCH-1 to approved, got status=%q err=%v", issCheck.Status, err)
	}

	// Transactional signoff transitions ORCH-1 -> signed_off and promotes staged rule + ADR to active.
	so, err := st.SignoffIssue(ctx, model.SignoffRequest{
		IssueKey: "ORCH-1",
		MergeSHA: "merge999",
		Reason:   "all checks green",
	})
	if err != nil {
		t.Fatalf("SignoffIssue: %v", err)
	}
	if so.Issue.Status != model.StatusSignedOff {
		t.Fatalf("expected signed_off, got %q", so.Issue.Status)
	}
	if len(so.PromotedRules) != 1 || so.PromotedRules[0] != "orch-staged-rule" {
		t.Fatalf("expected orch-staged-rule promoted, got %+v", so.PromotedRules)
	}
	if len(so.PromotedADRs) != 1 || so.PromotedADRs[0] != "ADR-0001" {
		t.Fatalf("expected ADR-0001 promoted, got %+v", so.PromotedADRs)
	}

	// Verify promoted rule is now visible in default active-only query.
	rulesNow, err := st.AllRules(ctx, backend.RuleListOptions{IncludeGlobal: true})
	if err != nil {
		t.Fatalf("AllRules post-signoff: %v", err)
	}
	foundPromoted := false
	for _, r := range rulesNow {
		if r.Key == "orch-staged-rule" && r.Status == model.RuleActive {
			foundPromoted = true
		}
	}
	if !foundPromoted {
		t.Fatalf("expected orch-staged-rule to be active after signoff, got %+v", rulesNow)
	}

	// Verify pg_notify delivered events to Listen helper.
	select {
	case ev := <-eventCh:
		if ev.Type == "" {
			t.Fatalf("received empty event type: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for pg_notify event on pebble_events")
	}
}

func TestPostgresIntegration_RLSRoleEnforcement(t *testing.T) {
	pool := openIntegrationPool(t)
	ctx := context.Background()

	if _, err := postgres.SetupRolesPool(ctx, pool); err != nil {
		t.Fatalf("SetupRolesPool: %v", err)
	}
	// Run a second time to verify idempotency.
	if _, err := postgres.SetupRolesPool(ctx, pool); err != nil {
		t.Fatalf("second SetupRolesPool: %v", err)
	}

	slug := uniqueProjectSlug(t, "rls")
	cleanupProject(t, pool, slug)
	adminStore := postgres.NewFromPool(pool, model.DefaultConfig("rls", "docs/adr"), t.TempDir(), slug)
	proj, err := adminStore.EnsureProject(ctx, slug, "", "main", []string{"svc-security", "svc-qa"})
	if err != nil {
		t.Fatalf("EnsureProject: %v", err)
	}

	// Helper to run SQL statements inside a transaction under `SET LOCAL ROLE "<role>"`.
	withRole := func(role string, fn func(tx pgx.Tx) error) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL ROLE %q`, role)); err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	// 1. svc-scrum creates and triages an issue (allowed), but cannot create signed_off issue (blocked).
	var issueDBID int64
	if err := withRole("svc-scrum", func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			INSERT INTO issues (project_id, issue_key, title, status, assigned_role)
			VALUES ($1, 'RLS-1', 'RLS separation test', 'triaged', 'svc-builder')
			RETURNING id
		`, proj.ID).Scan(&issueDBID)
	}); err != nil {
		t.Fatalf("svc-scrum insert triaged issue should succeed: %v", err)
	}

	if err := withRole("svc-scrum", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE issues SET status = 'signed_off' WHERE id = $1`, issueDBID)
		return err
	}); err == nil {
		t.Fatalf("svc-scrum MUST be blocked from setting status = 'signed_off'")
	}

	// 2. svc-builder claims issue, creates its own turn, stages a proposed rule & ADR tied to source_issue_id.
	if err := withRole("svc-builder", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE issues SET status = 'in_progress', turn_count = 1 WHERE id = $1`, issueDBID); err != nil {
			return fmt.Errorf("builder claim/start: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO issue_turns (issue_id, turn_number, agent_role, cli_runner, effort_level)
			VALUES ($1, 1, 'svc-builder', 'claude', 'high')
		`, issueDBID); err != nil {
			return fmt.Errorf("builder insert turn: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO rules (project_id, slug, title, body, status, source_issue_id)
			VALUES ($1, 'rls-builder-rule', 'Builder staged rule', 'Body', 'proposed', $2)
		`, proj.ID, issueDBID); err != nil {
			return fmt.Errorf("builder stage proposed rule: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO adrs (project_id, slug, title, body, status, source_issue_id)
			VALUES ($1, 'ADR-0001', 'Builder staged ADR', 'Body', 'proposed', $2)
		`, proj.ID, issueDBID); err != nil {
			return fmt.Errorf("builder stage proposed adr: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("svc-builder legitimate workflow failed: %v", err)
	}

	// 3. svc-builder MUST be blocked from: setting signed_off while in_progress (WITH CHECK error),
	//    inserting issue_reviews, inserting active rules, or mutating once in_review (USING filter).
	if err := withRole("svc-builder", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE issues SET status = 'signed_off' WHERE id = $1`, issueDBID)
		return err
	}); err == nil {
		t.Fatalf("svc-builder MUST be rejected by RLS WITH CHECK when setting status='signed_off'")
	}

	if err := withRole("svc-builder", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE issues SET status = 'in_review', active_head_sha = 'deadbeef' WHERE id = $1`, issueDBID)
		return err
	}); err != nil {
		t.Fatalf("svc-builder move to in_review failed: %v", err)
	}

	if err := withRole("svc-builder", func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE issues SET status = 'signed_off' WHERE id = $1`, issueDBID)
		if err != nil {
			return nil // rejected with error
		}
		if tag.RowsAffected() != 0 {
			return fmt.Errorf("expected 0 rows affected once in_review, got %d", tag.RowsAffected())
		}
		return nil
	}); err != nil {
		t.Fatalf("svc-builder MUST be blocked from mutating in_review issue: %v", err)
	}

	if err := withRole("svc-builder", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO issue_reviews (issue_id, turn_number, head_sha, reviewer_role, verdict)
			VALUES ($1, 1, 'deadbeef', 'svc-security', 'approved')
		`, issueDBID)
		return err
	}); err == nil {
		t.Fatalf("svc-builder MUST be blocked from inserting into issue_reviews")
	}

	if err := withRole("svc-builder", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO rules (project_id, slug, title, body, status, source_issue_id)
			VALUES ($1, 'rls-illegal-active', 'Illegal', 'Body', 'active', $2)
		`, proj.ID, issueDBID)
		return err
	}); err == nil {
		t.Fatalf("svc-builder MUST be blocked from inserting status='active' rules")
	}

	// 4. svc-security and svc-qa: blocked from impersonating each other and blocked from updating issues;
	//    allowed to submit their own reviews, which triggers barrier -> approved!
	if err := withRole("svc-qa", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO issue_reviews (issue_id, turn_number, head_sha, reviewer_role, verdict)
			VALUES ($1, 1, 'deadbeef', 'svc-security', 'approved')
		`, issueDBID)
		return err
	}); err == nil {
		t.Fatalf("svc-qa MUST be blocked from submitting a review as svc-security")
	}

	if err := withRole("svc-qa", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE issues SET status = 'signed_off' WHERE id = $1`, issueDBID)
		return err
	}); err == nil {
		t.Fatalf("svc-qa MUST be blocked from signing off issues")
	}

	if err := withRole("svc-security", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO issue_reviews (issue_id, turn_number, head_sha, reviewer_role, verdict)
			VALUES ($1, 1, 'deadbeef', 'svc-security', 'approved')
		`, issueDBID)
		return err
	}); err != nil {
		t.Fatalf("svc-security own review failed: %v", err)
	}

	// svc-merger cannot sign off while issue is still in_review (before svc-qa submits)!
	if err := withRole("svc-merger", func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE issues SET status = 'signed_off' WHERE id = $1`, issueDBID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 0 {
			return fmt.Errorf("expected 0 rows affected while issue is in_review, got %d", tag.RowsAffected())
		}
		return nil
	}); err != nil {
		t.Fatalf("svc-merger pre-approval guard check failed: %v", err)
	}

	if err := withRole("svc-qa", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO issue_reviews (issue_id, turn_number, head_sha, reviewer_role, verdict)
			VALUES ($1, 1, 'deadbeef', 'svc-qa', 'approved')
		`, issueDBID)
		return err
	}); err != nil {
		t.Fatalf("svc-qa own review failed: %v", err)
	}

	// 5. svc-merger atomically signs off approved issue AND promotes linked proposed rule + ADR to active!
	if err := withRole("svc-merger", func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE issues SET status = 'signed_off', closed_at = NOW() WHERE id = $1`, issueDBID)
		if err != nil {
			return fmt.Errorf("merger signoff: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("expected 1 issue signed off, got %d", tag.RowsAffected())
		}
		rTag, err := tx.Exec(ctx, `UPDATE rules SET status = 'active' WHERE source_issue_id = $1 AND status = 'proposed'`, issueDBID)
		if err != nil {
			return fmt.Errorf("merger promote rule: %w", err)
		}
		if rTag.RowsAffected() != 1 {
			return fmt.Errorf("expected 1 rule promoted, got %d", rTag.RowsAffected())
		}
		aTag, err := tx.Exec(ctx, `UPDATE adrs SET status = 'active' WHERE source_issue_id = $1 AND status = 'proposed'`, issueDBID)
		if err != nil {
			return fmt.Errorf("merger promote adr: %w", err)
		}
		if aTag.RowsAffected() != 1 {
			return fmt.Errorf("expected 1 adr promoted, got %d", aTag.RowsAffected())
		}
		return nil
	}); err != nil {
		t.Fatalf("svc-merger atomic signoff + promotion failed: %v", err)
	}
}

func TestPostgresIntegration_MarkdownImportIdempotent(t *testing.T) {
	pool := openIntegrationPool(t)
	ctx := context.Background()
	slug := uniqueProjectSlug(t, "imp")
	cleanupProject(t, pool, slug)

	// Build a real on-disk Markdown Pebble repository.
	srcDir := t.TempDir()
	fs, err := store.Init(srcDir, "imp", "docs/adr")
	if err != nil {
		t.Fatalf("store.Init: %v", err)
	}
	now := model.FormatTimeUTC(time.Now().UTC())
	if err := fs.WriteIssue(&model.Issue{
		ID:        "imp-a1b2",
		Title:     "Foundation task",
		Status:    model.StatusOpen,
		Type:      model.TypeTask,
		Priority:  0,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("WriteIssue 1: %v", err)
	}
	if err := fs.WriteIssue(&model.Issue{
		ID:        "imp-c3d4",
		Title:     "Dependent task",
		Status:    model.StatusOpen,
		Type:      model.TypeTask,
		Priority:  1,
		BlockedBy: []string{"imp-a1b2"},
		ADRs:      []string{"ADR-0001"},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("WriteIssue 2: %v", err)
	}
	if err := fs.WriteADR(&model.ADR{
		ID:        "ADR-0001",
		Title:     "Adopted decision",
		Status:    model.ADRAccepted,
		Summary:   "Use pure Go.",
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("WriteADR: %v", err)
	}
	if err := fs.WriteRule(&model.Rule{
		Key:       "imp-rule",
		Title:     "Imported invariant",
		Status:    model.RuleActive,
		UpdatedAt: now,
		Body:      "Keep tests fast.",
	}); err != nil {
		t.Fatalf("WriteRule: %v", err)
	}

	pgStore := postgres.NewFromPool(pool, model.DefaultConfig("imp", "docs/adr"), srcDir, slug)

	res1, err := importer.ImportMarkdownToStore(ctx, srcDir, pgStore, importer.MarkdownImportOptions{
		ProjectSlug: slug,
	})
	if err != nil {
		t.Fatalf("ImportMarkdownToStore run 1: %v", err)
	}
	if res1.IssuesCreated != 2 || res1.ADRsImported != 1 || res1.RulesImported != 1 {
		t.Fatalf("unexpected import run 1 result: %+v", res1)
	}

	// Second import must be 100% idempotent (updates, 0 duplicates).
	res2, err := importer.ImportMarkdownToStore(ctx, srcDir, pgStore, importer.MarkdownImportOptions{
		ProjectSlug: slug,
	})
	if err != nil {
		t.Fatalf("ImportMarkdownToStore run 2: %v", err)
	}
	if res2.IssuesCreated != 0 || res2.IssuesUpdated != 2 {
		t.Fatalf("expected idempotent run 2 (0 created, 2 updated), got %+v", res2)
	}

	// Verify dependency edge was populated so imp-c3d4 is blocked by imp-a1b2 in SQL SKIP LOCKED.
	claimed, err := pgStore.ClaimNextIssue(ctx, backend.ClaimOptions{Owner: "importer-test"})
	if err != nil {
		t.Fatalf("ClaimNextIssue after import: %v", err)
	}
	if claimed.ID != "imp-a1b2" {
		t.Fatalf("expected unblocked imp-a1b2 to be claimed first, got %q", claimed.ID)
	}
}

func TestPostgresIntegration_HardeningChecks(t *testing.T) {
	pool := openIntegrationPool(t)
	ctx := context.Background()

	if _, err := postgres.SetupRolesPool(ctx, pool); err != nil {
		t.Fatalf("SetupRolesPool: %v", err)
	}

	// 1. Assert every SECURITY DEFINER function in public explicitly locks search_path=pg_catalog, public.
	rows, err := pool.Query(ctx, `
		SELECT p.proname, p.proconfig
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = 'public' AND p.prosecdef = true
	`)
	if err != nil {
		t.Fatalf("query pg_proc: %v", err)
	}
	secDefCount := 0
	for rows.Next() {
		var name string
		var config []string
		if err := rows.Scan(&name, &config); err != nil {
			rows.Close()
			t.Fatalf("scan pg_proc: %v", err)
		}
		secDefCount++
		hasLockedPath := false
		for _, c := range config {
			if c == "search_path=pg_catalog, public" {
				hasLockedPath = true
				break
			}
		}
		if !hasLockedPath {
			rows.Close()
			t.Fatalf("SECURITY DEFINER function %q missing locked search_path=pg_catalog, public (proconfig=%v)", name, config)
		}
	}
	rows.Close()
	if secDefCount == 0 {
		t.Fatalf("expected at least 1 SECURITY DEFINER function (pebble_apply_review_barrier)")
	}

	// 2. Stale-SHA review race guard: a late Turn 1 review arriving after Turn 2 pushed a new
	//    active_head_sha MUST NOT clobber Turn 2's status, and barrier reports is_active_sha accurately.
	slug := uniqueProjectSlug(t, "harden")
	cleanupProject(t, pool, slug)
	st := postgres.NewFromPool(pool, model.DefaultConfig("hrd", "docs/adr"), t.TempDir(), slug)
	if _, err := st.EnsureProject(ctx, slug, "", "main", []string{"svc-security", "svc-qa"}); err != nil {
		t.Fatalf("EnsureProject: %v", err)
	}

	// Verify empty-queue ClaimNextIssue returns ErrNotFound (which `pb issue claim --json` maps to exit 0 + {claimed:false, issue:null}).
	if _, err := st.ClaimNextIssue(ctx, backend.ClaimOptions{Role: "svc-builder"}); !model.IsNotFound(err) {
		t.Fatalf("expected IsNotFound on empty queue, got %v", err)
	}

	if _, err := st.CreateIssue(ctx, &model.Issue{
		ID:       "HRD-STALE",
		Title:    "Stale SHA race test",
		Status:   model.StatusTriaged,
		Type:     model.TypeTask,
		Priority: 1,
	}); err != nil {
		t.Fatalf("CreateIssue HRD-STALE: %v", err)
	}

	// Turn 1 pushes sha-turn1; svc-security requests changes (leaving svc-qa pending on Turn 1).
	if _, _, err := st.StartTurn(ctx, model.StartTurnRequest{IssueKey: "HRD-STALE", CLIRunner: model.RunnerClaude}); err != nil {
		t.Fatalf("turn 1 start: %v", err)
	}
	if _, _, err := st.CompleteTurn(ctx, model.CompleteTurnRequest{IssueKey: "HRD-STALE", HeadSHA: "sha-turn1", Outcome: model.OutcomeInReview}); err != nil {
		t.Fatalf("turn 1 complete: %v", err)
	}
	if _, err := st.SubmitReview(ctx, model.SubmitReviewRequest{
		IssueKey:     "HRD-STALE",
		TurnNumber:   1,
		HeadSHA:      "sha-turn1",
		ReviewerRole: "svc-security",
		Verdict:      model.VerdictChangesRequested,
	}); err != nil {
		t.Fatalf("turn 1 security review: %v", err)
	}

	// Turn 2 starts and pushes sha-turn2 -> active_head_sha is now sha-turn2, status = in_review.
	if _, _, err := st.StartTurn(ctx, model.StartTurnRequest{IssueKey: "HRD-STALE", CLIRunner: model.RunnerClaude}); err != nil {
		t.Fatalf("turn 2 start: %v", err)
	}
	if _, _, err := st.CompleteTurn(ctx, model.CompleteTurnRequest{IssueKey: "HRD-STALE", HeadSHA: "sha-turn2", Outcome: model.OutcomeInReview}); err != nil {
		t.Fatalf("turn 2 complete: %v", err)
	}

	// Late Turn 1 svc-qa review arrives for sha-turn1 -> MUST NOT clobber Turn 2's in_review status!
	if _, err := st.SubmitReview(ctx, model.SubmitReviewRequest{
		IssueKey:     "HRD-STALE",
		TurnNumber:   1,
		HeadSHA:      "sha-turn1",
		ReviewerRole: "svc-qa",
		Verdict:      model.VerdictChangesRequested,
	}); err != nil {
		t.Fatalf("late turn 1 qa review: %v", err)
	}

	issAfterLate, err := st.GetIssue(ctx, "HRD-STALE")
	if err != nil {
		t.Fatalf("GetIssue HRD-STALE: %v", err)
	}
	if issAfterLate.Status != model.StatusInReview || issAfterLate.ActiveHeadSHA != "sha-turn2" {
		t.Fatalf("stale Turn 1 review clobbered Turn 2 state! status=%q active_head_sha=%q", issAfterLate.Status, issAfterLate.ActiveHeadSHA)
	}

	staleBar, err := st.CheckReviewBarrier(ctx, "HRD-STALE", "sha-turn1", 1)
	if err != nil {
		t.Fatalf("CheckReviewBarrier stale: %v", err)
	}
	if staleBar.IsActiveSHA {
		t.Fatalf("expected is_active_sha=false for stale sha-turn1, got %+v", staleBar)
	}
	activeBar, err := st.CheckReviewBarrier(ctx, "HRD-STALE", "sha-turn2", 2)
	if err != nil {
		t.Fatalf("CheckReviewBarrier active: %v", err)
	}
	if !activeBar.IsActiveSHA || activeBar.Complete {
		t.Fatalf("expected is_active_sha=true and complete=false for sha-turn2, got %+v", activeBar)
	}

	// 3. Crash recovery paths (pre-turn orphaned claim, mid-turn svc-builder timed_out without head_sha,
	//    mid-turn svc-scrum RecoverIssue closing builder's crashed turn, and Turn 5 -> needs_human).
	if _, err := st.CreateIssue(ctx, &model.Issue{
		ID:           "HRD-REC",
		Title:        "Crash recovery integration",
		Status:       model.StatusTriaged,
		Type:         model.TypeTask,
		Priority:     0,
		AssignedRole: "svc-builder",
	}); err != nil {
		t.Fatalf("CreateIssue HRD-REC: %v", err)
	}

	// 3a. Pre-turn orphaned claim: claim -> recover -> triaged, turn_count=0!
	claimed, err := st.ClaimNextIssue(ctx, backend.ClaimOptions{Role: "svc-builder", Owner: "svc-builder"})
	if err != nil || claimed.ID != "HRD-REC" {
		t.Fatalf("ClaimNextIssue HRD-REC: %+v err=%v", claimed, err)
	}
	recPre, err := st.RecoverIssue(ctx, model.RecoverIssueRequest{
		IssueKey: "HRD-REC",
		Reason:   "unit killed before turn start",
	})
	if err != nil {
		t.Fatalf("RecoverIssue pre-turn: %v", err)
	}
	if recPre.Mode != "pre_turn" || recPre.NewStatus != model.StatusTriaged || recPre.Issue.TurnCount != 0 || recPre.RecoveredTurn != nil {
		t.Fatalf("unexpected pre-turn recovery: %+v", recPre)
	}

	// 3b. Mid-turn timed_out via CompleteTurn without head_sha (stores NULL in SQL and returns to triaged).
	// Also verifies reviewable outcome without head_sha is rejected.
	if _, err := st.ClaimNextIssue(ctx, backend.ClaimOptions{Role: "svc-builder", Owner: "svc-builder"}); err != nil {
		t.Fatalf("re-claim HRD-REC: %v", err)
	}
	if _, _, err := st.StartTurn(ctx, model.StartTurnRequest{IssueKey: "HRD-REC", AgentRole: "svc-builder", LinuxUser: "svc-builder", CLIRunner: model.RunnerGemini}); err != nil {
		t.Fatalf("turn 1 start: %v", err)
	}
	if _, _, err := st.CompleteTurn(ctx, model.CompleteTurnRequest{IssueKey: "HRD-REC", Outcome: model.OutcomeCompleted}); err == nil {
		t.Fatalf("expected CompleteTurn with outcome=completed and empty head_sha to fail")
	}
	t1Done, issT1, err := st.CompleteTurn(ctx, model.CompleteTurnRequest{
		IssueKey: "HRD-REC",
		Outcome:  model.OutcomeTimedOut,
		LogPath:  "/var/log/pb/t1.log",
	})
	if err != nil {
		t.Fatalf("CompleteTurn timed_out without head_sha: %v", err)
	}
	if t1Done.HeadSHA != nil || issT1.Status != model.StatusTriaged || issT1.TurnCount != 1 {
		t.Fatalf("expected head_sha=nil, status=triaged, turn_count=1; got turn=%+v iss=%+v", t1Done, issT1)
	}

	// 3c. Mid-turn external SIGKILL recovery under RLS role `svc-scrum` closing `svc-builder`'s open turn!
	withRoleTx := func(role string, fn func(tx pgx.Tx) error) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL ROLE %q`, role)); err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	// Builder claims and starts Turn 2 (leaving it open/unfinished as if SIGKILLed).
	if err := withRoleTx("svc-builder", func(tx pgx.Tx) error {
		var dbID int64
		if err := tx.QueryRow(ctx, `UPDATE issues SET status = 'in_progress', turn_count = 2 WHERE issue_key = 'HRD-REC' RETURNING id`).Scan(&dbID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO issue_turns (issue_id, turn_number, agent_role, cli_runner, effort_level) VALUES ($1, 2, 'svc-builder', 'claude', 'high')`, dbID)
		return err
	}); err != nil {
		t.Fatalf("svc-builder start turn 2 under RLS: %v", err)
	}

	// svc-scrum closes builder's crashed turn (completed_at IS NULL) and resets issue to triaged under RLS!
	if err := withRoleTx("svc-scrum", func(tx pgx.Tx) error {
		var dbID int64
		if err := tx.QueryRow(ctx, `SELECT id FROM issues WHERE issue_key = 'HRD-REC'`).Scan(&dbID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE issue_turns SET completed_at = NOW(), outcome = 'aborted', log_path = '/var/log/pb/oom.log' WHERE issue_id = $1 AND completed_at IS NULL`, dbID)
		if err != nil {
			return fmt.Errorf("scrum close crashed turn: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("expected 1 crashed turn closed by svc-scrum, got %d", tag.RowsAffected())
		}
		_, err = tx.Exec(ctx, `UPDATE issues SET status = 'triaged', updated_at = NOW() WHERE id = $1`, dbID)
		return err
	}); err != nil {
		t.Fatalf("svc-scrum mid-turn RLS recovery failed: %v", err)
	}

	// Verify svc-builder can also transition its own crashed Turn 3 back to triaged under RLS!
	if err := withRoleTx("svc-builder", func(tx pgx.Tx) error {
		var dbID int64
		if err := tx.QueryRow(ctx, `UPDATE issues SET status = 'in_progress', turn_count = 3 WHERE issue_key = 'HRD-REC' RETURNING id`).Scan(&dbID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_turns (issue_id, turn_number, agent_role, cli_runner, effort_level) VALUES ($1, 3, 'svc-builder', 'codex', 'medium')`, dbID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE issue_turns SET completed_at = NOW(), outcome = 'timed_out', head_sha = NULL WHERE issue_id = $1 AND turn_number = 3`, dbID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE issues SET status = 'triaged', updated_at = NOW() WHERE id = $1`, dbID)
		return err
	}); err != nil {
		t.Fatalf("svc-builder timed_out recovery under RLS failed: %v", err)
	}

	// Advance HRD-REC to Turn 5 and verify mid-turn RecoverIssue escalates to needs_human!
	for turn := 4; turn <= 5; turn++ {
		if _, _, err := st.StartTurn(ctx, model.StartTurnRequest{IssueKey: "HRD-REC", CLIRunner: model.RunnerCodex}); err != nil {
			t.Fatalf("turn %d start: %v", turn, err)
		}
		if turn < 5 {
			if _, _, err := st.CompleteTurn(ctx, model.CompleteTurnRequest{IssueKey: "HRD-REC", Outcome: model.OutcomeAborted}); err != nil {
				t.Fatalf("turn %d abort: %v", turn, err)
			}
		}
	}
	recTurn5, err := st.RecoverIssue(ctx, model.RecoverIssueRequest{
		IssueKey: "HRD-REC",
		Reason:   "Turn 5 OOMKilled",
		Outcome:  model.OutcomeTimedOut,
	})
	if err != nil {
		t.Fatalf("RecoverIssue turn 5: %v", err)
	}
	if recTurn5.Mode != "mid_turn" || recTurn5.NewStatus != model.StatusNeedsHuman || recTurn5.Issue.TurnCount != 5 {
		t.Fatalf("expected Turn 5 recovery to escalate to needs_human, got %+v", recTurn5)
	}

	// 4. Verify read-only `svc-orch` role: SELECT succeeds across all 7 tables, while INSERT/UPDATE/DELETE fail.
	tables := []string{"projects", "issues", "issue_dependencies", "issue_turns", "issue_reviews", "rules", "adrs"}
	if err := withRoleTx("svc-orch", func(tx pgx.Tx) error {
		for _, tbl := range tables {
			var cnt int
			if err := tx.QueryRow(ctx, "SELECT COUNT(*) FROM "+tbl).Scan(&cnt); err != nil {
				return fmt.Errorf("svc-orch SELECT on %s failed: %w", tbl, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("svc-orch read visibility failed: %v", err)
	}

	if err := withRoleTx("svc-orch", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO projects (slug) VALUES ('illegal-orch-proj')`)
		return err
	}); err == nil {
		t.Fatalf("svc-orch MUST be blocked from INSERT")
	}
	if err := withRoleTx("svc-orch", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE issues SET status = 'signed_off' WHERE issue_key = 'HRD-REC'`)
		return err
	}); err == nil {
		t.Fatalf("svc-orch MUST be blocked from UPDATE")
	}
	if err := withRoleTx("svc-orch", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM issues WHERE issue_key = 'HRD-REC'`)
		return err
	}); err == nil {
		t.Fatalf("svc-orch MUST be blocked from DELETE")
	}
}
