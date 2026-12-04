---
id: peb-22d6.2
title: 'Wave 2: PostgreSQL Schema, Embedded Migrations & Full-Text Search'
status: closed
type: feature
priority: 0
parent: peb-22d6
blocked_by:
  - peb-22d6.1
adrs:
  - ADR-0001
labels:
  - wave-2
  - postgres
  - migrations
  - fts
files:
  - internal/backend/postgres/migrations/001_initial_schema.sql
  - internal/backend/postgres/migrate.go
  - internal/backend/postgres/store.go
  - internal/cli/db_cmds.go
verify:
  - go test -race ./...
owner: agent-builder
created_at: "2026-12-04T16:57:52Z"
updated_at: "2026-12-04T17:07:30Z"
closed_at: "2026-12-04T17:07:30Z"
close_reason: Multi-project Postgres schema, embedded migrations, pb db migrate, tsvector+GIN FTS, and PR-staged rule/ADR visibility verified with go test -race ./...
verified_commit: 3e1256c
---

## Description
Create embedded SQL migrations and pb db migrate command. Implement multi-project tables (projects, issues, issue_dependencies, issue_turns, issue_reviews, rules, adrs) with GENERATED ALWAYS AS tsvector STORED + GIN full-text search, 5-turn cap check constraints, unique review fan-in barrier constraint, and PR-staged safety (default active-only global+project queries for rules/ADRs).

## Acceptance Criteria
Embedded migrations validate cleanly; pb db migrate works with --json; Postgres IssueStore, RuleStore, and ADRStore implement CRUD, tsvector search, and PR-staged visibility; go test -race ./... passes.
