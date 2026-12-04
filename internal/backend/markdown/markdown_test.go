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
