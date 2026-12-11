package markdown_test

import (
	"context"
	"testing"
	"time"

	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/backend/markdown"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/store"
)

func TestMarkdownBackendStoreContract(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := store.Init(dir, "md", "docs/adr"); err != nil {
		t.Fatalf("store.Init: %v", err)
	}

	st, err := markdown.Open(dir)
	if err != nil {
		t.Fatalf("markdown.Open: %v", err)
	}
	defer st.Close()

	if st.BackendName() != model.BackendMarkdown {
		t.Fatalf("BackendName = %q, want markdown", st.BackendName())
	}

	now := model.FormatTimeUTC(time.Now().UTC())
	var createdID string
	err = st.WithTx(ctx, func(tx backend.Store) error {
		id, err := tx.GenerateIssueID(ctx, map[string]struct{}{}, "Implement store", "")
		if err != nil {
			return err
		}
		createdID = id
		_, err = tx.CreateIssue(ctx, &model.Issue{
			ID:        id,
			Title:     "Implement store",
			Status:    model.StatusOpen,
			Type:      model.TypeTask,
			Priority:  1,
			Labels:    []string{"storage"},
			Files:     []string{"internal/backend/backend.go"},
			CreatedAt: now,
			UpdatedAt: now,
			Body:      "## Description\nPluggable backend interface.",
		})
		if err != nil {
			return err
		}
		// Read-your-own-writes inside WithTx must see the created issue immediately.
		got, err := tx.GetIssue(ctx, id)
		if err != nil {
			return err
		}
		if got == nil || got.Title != "Implement store" {
			t.Fatalf("expected created issue inside tx, got %+v", got)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithTx create: %v", err)
	}

	// Stage one active rule and one proposed rule tied to createdID.
	if _, err := st.SaveRule(ctx, &model.Rule{
		Key:       "active-rule",
		Title:     "Active storage rule",
		Status:    model.RuleActive,
		Tags:      []string{"storage"},
		UpdatedAt: now,
		Body:      "Always keep markdown backward compatible.",
	}); err != nil {
		t.Fatalf("SaveRule active: %v", err)
	}
	if _, err := st.SaveRule(ctx, &model.Rule{
		Key:         "staged-rule",
		Title:       "PR staged rule",
		Status:      model.RuleProposed,
		Tags:        []string{"storage"},
		SourceIssue: createdID,
		UpdatedAt:   now,
		Body:        "Proposed invariant on PR branch.",
	}); err != nil {
		t.Fatalf("SaveRule proposed: %v", err)
	}

	// Default AllRules returns active only (PR-staged safety).
	activeOnly, err := st.AllRules(ctx, backend.RuleListOptions{})
	if err != nil {
		t.Fatalf("AllRules: %v", err)
	}
	if len(activeOnly) != 1 || activeOnly[0].Key != "active-rule" {
		t.Fatalf("expected only active-rule by default, got %+v", activeOnly)
	}

	// GetIssueContext returns both active matched rules and proposed rules linked to this issue.
	bundle, err := st.GetIssueContext(ctx, createdID, backend.ContextBundleOptions{})
	if err != nil {
		t.Fatalf("GetIssueContext: %v", err)
	}
	if len(bundle.Rules) != 1 || bundle.Rules[0].Key != "active-rule" {
		t.Fatalf("expected 1 active rule in context bundle, got %+v", bundle.Rules)
	}
	if len(bundle.ProposedRules) != 1 || bundle.ProposedRules[0].Key != "staged-rule" {
		t.Fatalf("expected 1 proposed rule in context bundle, got %+v", bundle.ProposedRules)
	}

	// ClaimNextIssue atomically claims the open issue.
	claimed, err := st.ClaimNextIssue(ctx, backend.ClaimOptions{
		Owner: "svc-builder",
		Role:  "svc-builder",
		TTL:   time.Hour,
	})
	if err != nil {
		t.Fatalf("ClaimNextIssue: %v", err)
	}
	if claimed.ID != createdID || claimed.Status != model.StatusInProgress {
		t.Fatalf("unexpected claimed issue: %+v", claimed)
	}

	// Postgres-only operations return deterministic ErrValidation (exit code 1).
	if _, _, err := st.StartTurn(ctx, model.StartTurnRequest{IssueKey: createdID}); err == nil {
		t.Fatalf("expected StartTurn to fail on markdown backend")
	} else if model.ExitCode(err) != model.ExitError {
		t.Fatalf("expected exit code 1, got %d (%v)", model.ExitCode(err), err)
	}
}

func TestMarkdownClaimNextIssueSkipsOverlappingFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := store.Init(dir, "ov", "docs/adr"); err != nil {
		t.Fatalf("store.Init: %v", err)
	}
	st, err := markdown.Open(dir)
	if err != nil {
		t.Fatalf("markdown.Open: %v", err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC)
	nowStr := model.FormatTimeUTC(now)

	mustCreate := func(id string, prio int, files []string) {
		t.Helper()
		_, err := st.CreateIssue(ctx, &model.Issue{
			ID:        id,
			Title:     "Task " + id,
			Status:    model.StatusOpen,
			Type:      model.TypeTask,
			Priority:  prio,
			Files:     files,
			CreatedAt: nowStr,
			UpdatedAt: nowStr,
		})
		if err != nil {
			t.Fatalf("CreateIssue(%s): %v", id, err)
		}
	}

	mustCreate("ov-0001", 1, []string{"internal/handlers/email.go", "internal/router.go"})
	mustCreate("ov-0002", 1, []string{"internal/router.go", "internal/handlers/ticket.go"}) // overlaps ov-0001
	mustCreate("ov-0003", 2, []string{"frontend/src/App.vue"})                            // disjoint from ov-0001

	// 1. First claim picks ov-0001.
	c1, err := st.ClaimNextIssue(ctx, backend.ClaimOptions{Owner: "b1", Role: "svc-builder", Now: now, TTL: time.Hour})
	if err != nil || c1.ID != "ov-0001" {
		t.Fatalf("first claim = (%+v, %v), want ov-0001", c1, err)
	}

	// 2. Second claim must skip ov-0002 (overlaps router.go) and pick disjoint ov-0003.
	c2, err := st.ClaimNextIssue(ctx, backend.ClaimOptions{Owner: "b2", Role: "svc-builder", Now: now, TTL: time.Hour})
	if err != nil || c2.ID != "ov-0003" {
		t.Fatalf("second claim = (%+v, %v), want ov-0003 (skipping overlapping ov-0002)", c2, err)
	}

	// 3. Third claim must return ErrNotFound because ov-0002 still overlaps active ov-0001.
	if c3, err := st.ClaimNextIssue(ctx, backend.ClaimOptions{Owner: "b3", Role: "svc-builder", Now: now, TTL: time.Hour}); err == nil {
		t.Fatalf("expected ErrNotFound while ov-0001 holds router.go lock, got %+v", c3)
	}

	// 4. Moving ov-0001 to in_review keeps the lock active.
	c1.Status = model.StatusInReview
	if _, err := st.UpdateIssue(ctx, c1); err != nil {
		t.Fatalf("UpdateIssue in_review: %v", err)
	}
	if c3, err := st.ClaimNextIssue(ctx, backend.ClaimOptions{Owner: "b3", Role: "svc-builder", Now: now, TTL: time.Hour}); err == nil {
		t.Fatalf("expected ErrNotFound while ov-0001 is in_review, got %+v", c3)
	}

	// 5. Once ov-0001 reaches signed_off, ov-0002 becomes claimable.
	c1.Status = model.StatusSignedOff
	if _, err := st.UpdateIssue(ctx, c1); err != nil {
		t.Fatalf("UpdateIssue signed_off: %v", err)
	}
	c3, err := st.ClaimNextIssue(ctx, backend.ClaimOptions{Owner: "b3", Role: "svc-builder", Now: now, TTL: time.Hour})
	if err != nil || c3.ID != "ov-0002" {
		t.Fatalf("claim after signed_off = (%+v, %v), want ov-0002", c3, err)
	}
}
