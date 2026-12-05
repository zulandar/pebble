package postgres

import (
	"strings"
	"testing"

	"github.com/zulandar/pebble/internal/model"
)

func TestEmbeddedMigrationsContainRequiredSchema(t *testing.T) {
	migs, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("EmbeddedMigrations: %v", err)
	}
	if len(migs) == 0 {
		t.Fatalf("expected at least 1 embedded migration")
	}
	sql := migs[0].SQL

	requiredSnippets := []string{
		"CREATE TABLE IF NOT EXISTS projects",
		"required_reviewers TEXT[] NOT NULL DEFAULT ARRAY['svc-security', 'svc-qa']::TEXT[]",
		"CREATE TABLE IF NOT EXISTS issues",
		"CHECK (turn_count <= max_turns)",
		"forgejo_pr_number",
		"active_head_sha",
		"search_tsv",
		"GENERATED ALWAYS AS",
		"STORED",
		"USING GIN (search_tsv)",
		"CREATE TABLE IF NOT EXISTS issue_dependencies",
		"CREATE TABLE IF NOT EXISTS issue_turns",
		"CHECK (turn_number BETWEEN 1 AND 5)",
		"decision_payload",
		"UNIQUE (issue_id, turn_number)",
		"CREATE TABLE IF NOT EXISTS issue_reviews",
		"UNIQUE (issue_id, turn_number, head_sha, reviewer_role)",
		"CREATE TABLE IF NOT EXISTS rules",
		"CREATE TABLE IF NOT EXISTS adrs",
		"WHERE project_id IS NULL",
		"WHERE project_id IS NOT NULL",
	}

	for _, needle := range requiredSnippets {
		if !strings.Contains(sql, needle) {
			t.Errorf("migration %s missing required SQL snippet: %q", migs[0].Name, needle)
		}
	}

	if len(migs) < 3 {
		t.Fatalf("expected at least 3 embedded migrations (including 003_scrum_intake_and_drafts.sql), got %d", len(migs))
	}
	mig003 := migs[2]
	if mig003.Name != "003_scrum_intake_and_drafts.sql" {
		t.Fatalf("expected migration[2] to be 003_scrum_intake_and_drafts.sql, got %q", mig003.Name)
	}
	for _, needle := range []string{
		"'draft'",
		"forgejo_issue_number INTEGER",
		"forgejo_comment_watermark BIGINT NOT NULL DEFAULT 0",
		"ON issues (project_id, forgejo_issue_number)",
		"WHERE forgejo_issue_number IS NOT NULL",
		"CHECK (turn_number >= 1)",
	} {
		if !strings.Contains(mig003.SQL, needle) {
			t.Errorf("migration %s missing required SQL snippet: %q", mig003.Name, needle)
		}
	}
}

func TestGenerateProjectIssueKey(t *testing.T) {
	existing := map[string]struct{}{
		"PROJ-1":   {},
		"PROJ-41":  {},
		"PROJ-41.1": {},
	}
	got := GenerateProjectIssueKey("my-proj", "proj", existing, "")
	if got != "PROJ-42" {
		t.Fatalf("GenerateProjectIssueKey top-level = %q, want PROJ-42", got)
	}

	child := GenerateProjectIssueKey("my-proj", "proj", existing, "PROJ-41")
	if child != "PROJ-41.2" {
		t.Fatalf("GenerateProjectIssueKey child = %q, want PROJ-41.2", child)
	}
}

func TestNormalizePostgresStatuses(t *testing.T) {
	if got := normalizePostgresADRStatus(model.ADRAccepted); got != model.ADRActive {
		t.Fatalf("accepted ADR should map to active in postgres, got %q", got)
	}
	if got := normalizePostgresADRStatus(model.ADRProposed); got != model.ADRProposed {
		t.Fatalf("proposed ADR should stay proposed, got %q", got)
	}
	if got := normalizePostgresRuleStatus(model.RuleActive); got != model.RuleActive {
		t.Fatalf("active rule should stay active, got %q", got)
	}
	if got := normalizePostgresRuleStatus(model.RuleProposed); got != model.RuleProposed {
		t.Fatalf("proposed rule should stay proposed, got %q", got)
	}
}
