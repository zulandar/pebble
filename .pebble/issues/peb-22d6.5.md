---
id: peb-22d6.5
title: 'Wave 5: Tests, Parity Checks & Docs'
status: in_progress
type: feature
priority: 0
parent: peb-22d6
blocked_by:
  - peb-22d6.4
adrs:
  - ADR-0001
labels:
  - wave-5
  - tests
  - docs
files:
  - internal/backend/postgres/integration_test.go
  - internal/cli/orchestration_test.go
  - README.md
verify:
  - go test -race ./...
owner: agent-builder
lease_until: "2026-12-04T21:13:07Z"
created_at: "2026-12-04T16:57:52Z"
updated_at: "2026-12-04T17:13:07Z"
---

## Description
Keep default go test -race ./... fast without requiring Postgres; add comprehensive PEBBLE_TEST_DATABASE_URL-gated Postgres integration tests (FTS ranking, SKIP LOCKED concurrency, 5-turn ceiling & needs_human escalation, fan-in review barrier, transactional signoff rule/ADR promotion, RLS enforcement across roles, Markdown import); update README.md for both standalone Markdown and PostgreSQL+RLS modes.

## Acceptance Criteria
Default go test -race ./... passes fast offline; Postgres integration test suite covers every Wave 5 scenario cleanly when PEBBLE_TEST_DATABASE_URL is set; README.md documents both modes accurately.
