package postgres

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zulandar/pebble/internal/model"
)

func TestSetupRolesSQLCoversAllRolesAndRLSPolicies(t *testing.T) {
	sqlText, err := SetupRolesSQL()
	if err != nil {
		t.Fatalf("SetupRolesSQL: %v", err)
	}

	required := []string{
		`'svc-orch'`,
		`'svc-scrum'`,
		`'svc-builder'`,
		`'svc-qa'`,
		`'svc-security'`,
		`'svc-merger'`,
		`GRANT CONNECT ON DATABASE`,
		`REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM "svc-orch"`,
		`ALTER TABLE issues ENABLE ROW LEVEL SECURITY`,
		`ALTER TABLE issue_turns ENABLE ROW LEVEL SECURITY`,
		`ALTER TABLE issue_reviews ENABLE ROW LEVEL SECURITY`,
		`ALTER TABLE rules ENABLE ROW LEVEL SECURITY`,
		`ALTER TABLE adrs ENABLE ROW LEVEL SECURITY`,
		`pebble_issues_builder_update`,
		`status NOT IN ('signed_off', 'approved')`,
		`pebble_issues_merger_signoff`,
		`pebble_issues_merger_escalate`,
		`pebble_turns_scrum_update`,
		`linux_user = current_user OR completed_at IS NULL`,
		`pebble_reviews_reviewer_insert`,
		`reviewer_role = current_user AND linux_user = current_user`,
		`pebble_rules_builder_insert`,
		`status = 'proposed' AND source_issue_id IS NOT NULL`,
		`pebble_rules_merger_promote`,
		`pebble_adrs_builder_insert`,
		`pebble_adrs_merger_promote`,
	}

	for _, needle := range required {
		if !strings.Contains(sqlText, needle) {
			t.Errorf("setup_roles.sql missing required clause: %q", needle)
		}
	}
}

func TestMigrationsIncludeReviewBarrierTrigger(t *testing.T) {
	migs, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("EmbeddedMigrations: %v", err)
	}
	if len(migs) < 2 {
		t.Fatalf("expected at least 2 migrations, got %d", len(migs))
	}
	if !strings.Contains(migs[1].SQL, "pebble_apply_review_barrier") ||
		!strings.Contains(migs[1].SQL, "SECURITY DEFINER") ||
		!strings.Contains(migs[1].SQL, "SET search_path = pg_catalog, public") ||
		!strings.Contains(migs[1].SQL, "NEW.head_sha <> v_active_head_sha") {
		t.Fatalf("expected 002 migration to define SECURITY DEFINER review barrier trigger with locked search_path and stale-SHA guard")
	}
}

func TestConsolidateFindingsDeduplicatesAcrossReviewers(t *testing.T) {
	reviews := []*model.IssueReview{
		{
			ReviewerRole: "svc-security",
			Findings: json.RawMessage(`[
				{"severity":"high","file":"./internal/auth.go","line":42,"message":"Unsanitized SQL input"},
				{"severity":"medium","file":"internal/api.go","line":10,"message":"Missing rate limit"}
			]`),
		},
		{
			ReviewerRole: "svc-qa",
			Findings: json.RawMessage(`[
				{"severity":"high","file":"internal/auth.go","line":42,"message":"Unsanitized SQL input","suggestion":"Use parameterized query"},
				{"severity":"low","file":"internal/api_test.go","line":5,"message":"Add edge case test"}
			]`),
		},
	}

	got := model.ConsolidateFindings(reviews)
	if len(got) != 3 {
		t.Fatalf("expected 3 deduplicated findings, got %d: %+v", len(got), got)
	}
	if got[0].File != "internal/auth.go" || len(got[0].Reviewers) != 2 {
		t.Fatalf("expected first finding merged across 2 reviewers, got %+v", got[0])
	}
	if got[0].Suggestion != "Use parameterized query" {
		t.Fatalf("expected suggestion preserved on merge, got %q", got[0].Suggestion)
	}
}
