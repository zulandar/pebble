-- 001_initial_schema.sql
-- Multi-project PostgreSQL schema for Pebble with generated tsvector + GIN full-text search,
-- 5-turn execution ceiling, parallel review fan-in barrier, and PR-staged rule/ADR governance.

CREATE TABLE IF NOT EXISTS projects (
    id                 BIGSERIAL PRIMARY KEY,
    slug               TEXT NOT NULL UNIQUE,
    repo_url           TEXT NOT NULL DEFAULT '',
    default_branch     TEXT NOT NULL DEFAULT 'main',
    required_reviewers TEXT[] NOT NULL DEFAULT ARRAY['svc-security', 'svc-qa']::TEXT[],
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS issues (
    id                BIGSERIAL PRIMARY KEY,
    project_id        BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    issue_key         TEXT NOT NULL,
    title             TEXT NOT NULL,
    body              TEXT NOT NULL DEFAULT '',
    issue_type        TEXT NOT NULL DEFAULT 'task',
    priority          INT NOT NULL DEFAULT 2 CHECK (priority BETWEEN 0 AND 4),
    labels            TEXT[] NOT NULL DEFAULT '{}'::TEXT[],
    frontmatter       JSONB NOT NULL DEFAULT '{}'::jsonb,
    status            TEXT NOT NULL DEFAULT 'open' CHECK (
                          status IN (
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
                      ),
    assigned_role     TEXT NOT NULL DEFAULT '',
    turn_count        INT NOT NULL DEFAULT 0 CHECK (turn_count >= 0),
    max_turns         INT NOT NULL DEFAULT 5 CHECK (max_turns >= 1),
    forgejo_pr_number INT,
    pr_branch         TEXT NOT NULL DEFAULT '',
    base_branch       TEXT NOT NULL DEFAULT '',
    active_head_sha   TEXT NOT NULL DEFAULT '',
    search_tsv        tsvector GENERATED ALWAYS AS (
                          setweight(to_tsvector('english', coalesce(issue_key, '')), 'A') ||
                          setweight(to_tsvector('english', coalesce(title, '')), 'A') ||
                          setweight(to_tsvector('english', coalesce(body, '')), 'B')
                      ) STORED,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    closed_at         TIMESTAMPTZ,
    CONSTRAINT issues_project_key_unique UNIQUE (project_id, issue_key),
    CONSTRAINT issues_turn_cap CHECK (turn_count <= max_turns)
);

CREATE INDEX IF NOT EXISTS idx_issues_project_status_priority
    ON issues (project_id, status, priority, created_at);
CREATE INDEX IF NOT EXISTS idx_issues_project_role
    ON issues (project_id, assigned_role);
CREATE INDEX IF NOT EXISTS idx_issues_labels_gin
    ON issues USING GIN (labels);
CREATE INDEX IF NOT EXISTS idx_issues_search_tsv_gin
    ON issues USING GIN (search_tsv);

CREATE TABLE IF NOT EXISTS issue_dependencies (
    issue_id         BIGINT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
    blocker_issue_id BIGINT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
    PRIMARY KEY (issue_id, blocker_issue_id),
    CONSTRAINT issue_dependencies_no_self CHECK (issue_id <> blocker_issue_id)
);

CREATE INDEX IF NOT EXISTS idx_issue_dependencies_blocker
    ON issue_dependencies (blocker_issue_id);

CREATE TABLE IF NOT EXISTS issue_turns (
    id               BIGSERIAL PRIMARY KEY,
    issue_id         BIGINT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
    turn_number      INT NOT NULL CHECK (turn_number BETWEEN 1 AND 5),
    agent_role       TEXT NOT NULL,
    linux_user       TEXT NOT NULL DEFAULT current_user,
    cli_runner       TEXT NOT NULL CHECK (cli_runner IN ('claude', 'codex', 'gemini')),
    model_id         TEXT NOT NULL DEFAULT '',
    effort_level     TEXT NOT NULL DEFAULT 'medium' CHECK (effort_level IN ('low', 'medium', 'high', 'max')),
    decision_payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    session_id       TEXT NOT NULL DEFAULT '',
    log_path         TEXT NOT NULL DEFAULT '',
    cost_usd         NUMERIC(10,6) NOT NULL DEFAULT 0,
    base_sha         TEXT NOT NULL DEFAULT '',
    head_sha         TEXT NOT NULL DEFAULT '',
    outcome          TEXT NOT NULL DEFAULT '',
    started_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at     TIMESTAMPTZ,
    CONSTRAINT issue_turns_issue_turn_unique UNIQUE (issue_id, turn_number)
);

CREATE INDEX IF NOT EXISTS idx_issue_turns_issue_id
    ON issue_turns (issue_id, turn_number DESC);

CREATE TABLE IF NOT EXISTS issue_reviews (
    id            BIGSERIAL PRIMARY KEY,
    issue_id      BIGINT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
    turn_number   INT NOT NULL CHECK (turn_number BETWEEN 1 AND 5),
    pr_number     INT,
    head_sha      TEXT NOT NULL,
    reviewer_role TEXT NOT NULL,
    linux_user    TEXT NOT NULL DEFAULT current_user,
    verdict       TEXT NOT NULL CHECK (verdict IN ('approved', 'changes_requested', 'comment')),
    summary       TEXT NOT NULL DEFAULT '',
    findings      JSONB NOT NULL DEFAULT '[]'::jsonb,
    session_id    TEXT NOT NULL DEFAULT '',
    log_path      TEXT NOT NULL DEFAULT '',
    cost_usd      NUMERIC(10,6) NOT NULL DEFAULT 0,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT issue_reviews_fanin_unique UNIQUE (issue_id, turn_number, head_sha, reviewer_role)
);

CREATE INDEX IF NOT EXISTS idx_issue_reviews_barrier
    ON issue_reviews (issue_id, turn_number, head_sha);

CREATE TABLE IF NOT EXISTS rules (
    id              BIGSERIAL PRIMARY KEY,
    project_id      BIGINT REFERENCES projects(id) ON DELETE CASCADE,
    slug            TEXT NOT NULL,
    title           TEXT NOT NULL,
    body            TEXT NOT NULL DEFAULT '',
    frontmatter     JSONB NOT NULL DEFAULT '{}'::jsonb,
    status          TEXT NOT NULL DEFAULT 'proposed' CHECK (
                        status IN ('proposed', 'active', 'superseded', 'rejected')
                    ),
    source_issue_id BIGINT REFERENCES issues(id) ON DELETE SET NULL,
    pr_number       INT,
    search_tsv      tsvector GENERATED ALWAYS AS (
                        setweight(to_tsvector('english', coalesce(slug, '')), 'A') ||
                        setweight(to_tsvector('english', coalesce(title, '')), 'A') ||
                        setweight(to_tsvector('english', coalesce(body, '')), 'B')
                    ) STORED,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_rules_global_slug_unique
    ON rules (slug) WHERE project_id IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_rules_project_slug_unique
    ON rules (project_id, slug) WHERE project_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_rules_project_status
    ON rules (project_id, status);
CREATE INDEX IF NOT EXISTS idx_rules_source_issue
    ON rules (source_issue_id) WHERE source_issue_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_rules_search_tsv_gin
    ON rules USING GIN (search_tsv);

CREATE TABLE IF NOT EXISTS adrs (
    id              BIGSERIAL PRIMARY KEY,
    project_id      BIGINT REFERENCES projects(id) ON DELETE CASCADE,
    slug            TEXT NOT NULL,
    title           TEXT NOT NULL,
    body            TEXT NOT NULL DEFAULT '',
    frontmatter     JSONB NOT NULL DEFAULT '{}'::jsonb,
    status          TEXT NOT NULL DEFAULT 'proposed' CHECK (
                        status IN ('proposed', 'active', 'superseded', 'rejected')
                    ),
    source_issue_id BIGINT REFERENCES issues(id) ON DELETE SET NULL,
    pr_number       INT,
    search_tsv      tsvector GENERATED ALWAYS AS (
                        setweight(to_tsvector('english', coalesce(slug, '')), 'A') ||
                        setweight(to_tsvector('english', coalesce(title, '')), 'A') ||
                        setweight(to_tsvector('english', coalesce(body, '')), 'B')
                    ) STORED,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_adrs_global_slug_unique
    ON adrs (slug) WHERE project_id IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_adrs_project_slug_unique
    ON adrs (project_id, slug) WHERE project_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_adrs_project_status
    ON adrs (project_id, status);
CREATE INDEX IF NOT EXISTS idx_adrs_source_issue
    ON adrs (source_issue_id) WHERE source_issue_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_adrs_search_tsv_gin
    ON adrs USING GIN (search_tsv);
