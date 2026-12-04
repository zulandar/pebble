-- setup_roles.sql
-- Idempotent RBAC & Row-Level Security (RLS) setup for OS-isolated Linux service accounts
-- authenticating via PostgreSQL kernel peer (SO_PEERCRED) authentication.

DO $$
DECLARE
    r TEXT;
BEGIN
    FOREACH r IN ARRAY ARRAY['svc-scrum', 'svc-builder', 'svc-qa', 'svc-security', 'svc-merger']
    LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r) THEN
            EXECUTE format('CREATE ROLE %I LOGIN', r);
        END IF;
    END LOOP;
END
$$;

-- Least-privilege table grants.
REVOKE ALL ON projects, issues, issue_dependencies, issue_turns, issue_reviews, rules, adrs FROM PUBLIC;
REVOKE ALL ON projects, issues, issue_dependencies, issue_turns, issue_reviews, rules, adrs
    FROM "svc-scrum", "svc-builder", "svc-qa", "svc-security", "svc-merger";

GRANT USAGE ON SCHEMA public TO "svc-scrum", "svc-builder", "svc-qa", "svc-security", "svc-merger";
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO "svc-scrum", "svc-builder", "svc-qa", "svc-security", "svc-merger";

-- Read access for all orchestration roles.
GRANT SELECT ON projects, issues, issue_dependencies, issue_turns, issue_reviews, rules, adrs
    TO "svc-scrum", "svc-builder", "svc-qa", "svc-security", "svc-merger";

-- svc-scrum: triage/router (create/update issues, dependencies, routing metadata, escalate).
GRANT INSERT, UPDATE ON projects TO "svc-scrum";
GRANT INSERT, UPDATE ON issues TO "svc-scrum";
GRANT INSERT, UPDATE, DELETE ON issue_dependencies TO "svc-scrum";
GRANT INSERT, UPDATE ON issue_turns TO "svc-scrum";

-- svc-builder: claim eligible issues, write own turns, stage proposed rules/ADRs tied to source_issue_id.
-- Explicitly NO write grants on issue_reviews or DELETE on any table.
GRANT UPDATE ON issues TO "svc-builder";
GRANT INSERT, UPDATE ON issue_turns TO "svc-builder";
GRANT INSERT, UPDATE ON rules, adrs TO "svc-builder";

-- svc-qa and svc-security: submit reviews only (explicitly NO write grants on issues/rules/adrs).
GRANT INSERT, UPDATE ON issue_reviews TO "svc-qa", "svc-security";

-- svc-merger: sign off approved issues (or escalate Turn 5 exhaustion) and promote proposed rules/ADRs.
GRANT UPDATE ON issues TO "svc-merger";
GRANT UPDATE ON rules, adrs TO "svc-merger";

-- Enable Row-Level Security on core tables.
ALTER TABLE issues ENABLE ROW LEVEL SECURITY;
ALTER TABLE issue_turns ENABLE ROW LEVEL SECURITY;
ALTER TABLE issue_reviews ENABLE ROW LEVEL SECURITY;
ALTER TABLE rules ENABLE ROW LEVEL SECURITY;
ALTER TABLE adrs ENABLE ROW LEVEL SECURITY;

-- ===== issues RLS policies =====
DROP POLICY IF EXISTS pebble_issues_select_all ON issues;
CREATE POLICY pebble_issues_select_all ON issues
    FOR SELECT
    TO "svc-scrum", "svc-builder", "svc-qa", "svc-security", "svc-merger"
    USING (true);

DROP POLICY IF EXISTS pebble_issues_scrum_insert ON issues;
CREATE POLICY pebble_issues_scrum_insert ON issues
    FOR INSERT
    TO "svc-scrum"
    WITH CHECK (status <> 'signed_off');

DROP POLICY IF EXISTS pebble_issues_scrum_update ON issues;
CREATE POLICY pebble_issues_scrum_update ON issues
    FOR UPDATE
    TO "svc-scrum"
    USING (true)
    WITH CHECK (status <> 'signed_off');

DROP POLICY IF EXISTS pebble_issues_builder_update ON issues;
CREATE POLICY pebble_issues_builder_update ON issues
    FOR UPDATE
    TO "svc-builder"
    USING (
        status IN ('triaged', 'changes_requested', 'in_progress')
        AND turn_count <= max_turns
    )
    WITH CHECK (
        status IN ('in_progress', 'in_review', 'needs_human')
        AND status NOT IN ('signed_off', 'approved')
        AND turn_count <= max_turns
    );

DROP POLICY IF EXISTS pebble_issues_merger_signoff ON issues;
CREATE POLICY pebble_issues_merger_signoff ON issues
    FOR UPDATE
    TO "svc-merger"
    USING (status = 'approved')
    WITH CHECK (status = 'signed_off');

DROP POLICY IF EXISTS pebble_issues_merger_escalate ON issues;
CREATE POLICY pebble_issues_merger_escalate ON issues
    FOR UPDATE
    TO "svc-merger"
    USING (turn_count >= max_turns AND status <> 'signed_off')
    WITH CHECK (status = 'needs_human');

-- ===== issue_turns RLS policies =====
DROP POLICY IF EXISTS pebble_turns_select_all ON issue_turns;
CREATE POLICY pebble_turns_select_all ON issue_turns
    FOR SELECT
    TO "svc-scrum", "svc-builder", "svc-qa", "svc-security", "svc-merger"
    USING (true);

DROP POLICY IF EXISTS pebble_turns_builder_insert ON issue_turns;
CREATE POLICY pebble_turns_builder_insert ON issue_turns
    FOR INSERT
    TO "svc-builder"
    WITH CHECK (linux_user = current_user);

DROP POLICY IF EXISTS pebble_turns_builder_update ON issue_turns;
CREATE POLICY pebble_turns_builder_update ON issue_turns
    FOR UPDATE
    TO "svc-builder"
    USING (linux_user = current_user)
    WITH CHECK (linux_user = current_user);

DROP POLICY IF EXISTS pebble_turns_scrum_insert ON issue_turns;
CREATE POLICY pebble_turns_scrum_insert ON issue_turns
    FOR INSERT
    TO "svc-scrum"
    WITH CHECK (linux_user = current_user);

DROP POLICY IF EXISTS pebble_turns_scrum_update ON issue_turns;
CREATE POLICY pebble_turns_scrum_update ON issue_turns
    FOR UPDATE
    TO "svc-scrum"
    USING (linux_user = current_user)
    WITH CHECK (linux_user = current_user);

-- ===== issue_reviews RLS policies =====
DROP POLICY IF EXISTS pebble_reviews_select_all ON issue_reviews;
CREATE POLICY pebble_reviews_select_all ON issue_reviews
    FOR SELECT
    TO "svc-scrum", "svc-builder", "svc-qa", "svc-security", "svc-merger"
    USING (true);

DROP POLICY IF EXISTS pebble_reviews_reviewer_insert ON issue_reviews;
CREATE POLICY pebble_reviews_reviewer_insert ON issue_reviews
    FOR INSERT
    TO "svc-qa", "svc-security"
    WITH CHECK (reviewer_role = current_user AND linux_user = current_user);

DROP POLICY IF EXISTS pebble_reviews_reviewer_update ON issue_reviews;
CREATE POLICY pebble_reviews_reviewer_update ON issue_reviews
    FOR UPDATE
    TO "svc-qa", "svc-security"
    USING (reviewer_role = current_user AND linux_user = current_user)
    WITH CHECK (reviewer_role = current_user AND linux_user = current_user);

-- ===== rules RLS policies =====
DROP POLICY IF EXISTS pebble_rules_select_all ON rules;
CREATE POLICY pebble_rules_select_all ON rules
    FOR SELECT
    TO "svc-scrum", "svc-builder", "svc-qa", "svc-security", "svc-merger"
    USING (true);

DROP POLICY IF EXISTS pebble_rules_builder_insert ON rules;
CREATE POLICY pebble_rules_builder_insert ON rules
    FOR INSERT
    TO "svc-builder"
    WITH CHECK (status = 'proposed' AND source_issue_id IS NOT NULL);

DROP POLICY IF EXISTS pebble_rules_builder_update ON rules;
CREATE POLICY pebble_rules_builder_update ON rules
    FOR UPDATE
    TO "svc-builder"
    USING (status = 'proposed' AND source_issue_id IS NOT NULL)
    WITH CHECK (status = 'proposed' AND source_issue_id IS NOT NULL);

DROP POLICY IF EXISTS pebble_rules_merger_promote ON rules;
CREATE POLICY pebble_rules_merger_promote ON rules
    FOR UPDATE
    TO "svc-merger"
    USING (status = 'proposed' AND source_issue_id IS NOT NULL)
    WITH CHECK (status = 'active' AND source_issue_id IS NOT NULL);

-- ===== adrs RLS policies =====
DROP POLICY IF EXISTS pebble_adrs_select_all ON adrs;
CREATE POLICY pebble_adrs_select_all ON adrs
    FOR SELECT
    TO "svc-scrum", "svc-builder", "svc-qa", "svc-security", "svc-merger"
    USING (true);

DROP POLICY IF EXISTS pebble_adrs_builder_insert ON adrs;
CREATE POLICY pebble_adrs_builder_insert ON adrs
    FOR INSERT
    TO "svc-builder"
    WITH CHECK (status = 'proposed' AND source_issue_id IS NOT NULL);

DROP POLICY IF EXISTS pebble_adrs_builder_update ON adrs;
CREATE POLICY pebble_adrs_builder_update ON adrs
    FOR UPDATE
    TO "svc-builder"
    USING (status = 'proposed' AND source_issue_id IS NOT NULL)
    WITH CHECK (status = 'proposed' AND source_issue_id IS NOT NULL);

DROP POLICY IF EXISTS pebble_adrs_merger_promote ON adrs;
CREATE POLICY pebble_adrs_merger_promote ON adrs
    FOR UPDATE
    TO "svc-merger"
    USING (status = 'proposed' AND source_issue_id IS NOT NULL)
    WITH CHECK (status = 'active' AND source_issue_id IS NOT NULL);
