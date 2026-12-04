---
id: peb-0f0f
title: Pre-flight hardening for pebble-orchd subprocess & Postgres RLS contract
status: in_progress
type: chore
priority: 0
adrs:
  - ADR-0001
labels:
  - hardening
  - postgres
  - rls
  - cli
files:
  - internal/backend/postgres/migrations/001_initial_schema.sql
  - internal/backend/postgres/migrations/002_review_barrier_trigger.sql
  - internal/backend/postgres/rbac/setup_roles.sql
  - internal/backend/postgres/orchestration.go
  - internal/cli/orchestration_cmds.go
  - README.md
verify:
  - go test -race -count=1 ./...
owner: agent-hardening
lease_until: "2026-12-04T21:45:30Z"
created_at: "2026-12-04T17:45:30Z"
updated_at: "2026-12-04T17:45:30Z"
---

## Description
Pre-flight hardening pass before freezing /usr/local/bin/pb for pebble-orchd: harden SECURITY DEFINER search_path & stale-SHA review barrier guard, add pre-turn and mid-turn crash/OOM recovery (pb issue recover + head_sha-less failed turn complete), provision read-only svc-orch role, freeze --json error & empty-queue contract, add live Postgres integration tests, and ratify ADR-0001.

## Acceptance Criteria
All 5 pre-flight checks implemented and verified with offline race tests, live PostgreSQL 16 integration tests, zero-CGO build, updated docs, and ratified ADR-0001.
