---
id: peb-22d6.3
title: 'Wave 3: Database-Enforced RBAC / Row-Level Security & Atomic Task Queue'
status: closed
type: feature
priority: 0
parent: peb-22d6
blocked_by:
  - peb-22d6.2
adrs:
  - ADR-0001
labels:
  - wave-3
  - postgres
  - security
  - rls
  - queue
files:
  - internal/backend/postgres/rbac/setup_roles.sql
  - internal/backend/postgres/rbac.go
  - internal/backend/postgres/orchestration.go
  - internal/backend/postgres/events.go
  - internal/cli/db_cmds.go
verify:
  - go test -race ./...
owner: agent-builder
created_at: "2026-12-04T16:57:52Z"
updated_at: "2026-12-04T17:10:30Z"
closed_at: "2026-12-04T17:10:30Z"
close_reason: RBAC/RLS policies for all 5 service roles, SKIP LOCKED claim, review barrier trigger, transactional signoff, and pg_notify/LISTEN verified with go test -race ./...
verified_commit: 8dc1cef
---

## Description
Add idempotent pb db setup-roles backed by embedded SQL defining grants and RLS policies keyed on current_user for svc-scrum, svc-builder, svc-qa, svc-security, and svc-merger. Implement atomic SKIP LOCKED claiming, transactional signoff with proposed rule/ADR promotion, pg_notify('pebble_events', ...) notifications, and a Go Listen helper on pgx.

## Acceptance Criteria
Embedded RBAC/RLS SQL enforces role separation across all 5 service accounts; SKIP LOCKED claiming respects dependencies, role eligibility, and turn_count < max_turns; pg_notify + Listen helper implemented; go test -race ./... passes.
