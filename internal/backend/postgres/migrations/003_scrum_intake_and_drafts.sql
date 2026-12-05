-- 003_scrum_intake_and_drafts.sql
-- Support interactive svc-scrum draft DAG staging, Forgejo Issue linkage, comment watermarks,
-- and extended max_turns budgets (> 5) when human/scrum push-through adds turns.

-- 1. Allow 'draft' status in issues.status (ignored by pebble-orchd dispatch until published).
ALTER TABLE issues DROP CONSTRAINT IF EXISTS issues_status_check;
ALTER TABLE issues ADD CONSTRAINT issues_status_check CHECK (
    status IN (
        'draft',
        'open',
        'triaged',
        'in_progress',
        'in_review',
        'changes_requested',
        'approved',
        'signed_off',
        'blocked',
        'needs_human',
        'closed',
        'deferred'
    )
);

-- 2. Track linked Forgejo Issue numbers and comment watermarks per issue.
ALTER TABLE issues ADD COLUMN IF NOT EXISTS forgejo_issue_number INTEGER;
ALTER TABLE issues ADD COLUMN IF NOT EXISTS forgejo_comment_watermark BIGINT NOT NULL DEFAULT 0 CHECK (forgejo_comment_watermark >= 0);

CREATE UNIQUE INDEX IF NOT EXISTS idx_issues_project_forgejo_issue_unique
    ON issues (project_id, forgejo_issue_number)
    WHERE forgejo_issue_number IS NOT NULL;

-- 3. Relax static <= 5 turn_number ceiling on issue_turns and issue_reviews so bumping
--    issues.max_turns via `pb update --add-turns` / `pebble-scrum push-through` works cleanly.
ALTER TABLE issue_turns DROP CONSTRAINT IF EXISTS issue_turns_turn_number_check;
ALTER TABLE issue_turns ADD CONSTRAINT issue_turns_turn_number_check CHECK (turn_number >= 1);

ALTER TABLE issue_reviews DROP CONSTRAINT IF EXISTS issue_reviews_turn_number_check;
ALTER TABLE issue_reviews ADD CONSTRAINT issue_reviews_turn_number_check CHECK (turn_number >= 1);
