---
id: peb-22d6
title: Dual-Backend PostgreSQL Multi-Project Orchestration
status: closed
type: epic
priority: 0
adrs:
  - ADR-0001
labels:
  - postgres
  - architecture
  - orchestration
created_at: "2026-12-04T16:57:52Z"
updated_at: "2026-12-04T17:16:45Z"
closed_at: "2026-12-04T17:16:45Z"
close_reason: All five dual-backend PostgreSQL orchestration waves completed and verified
verified_commit: 1d75974
---

## Description
Evolve Pebble into a dual-backend system supporting both standalone Markdown+SQLite and multi-project PostgreSQL (pgx/v5) with RLS, SKIP LOCKED queuing, review barriers, and PR-staged rules/ADRs.

## Acceptance Criteria
All five waves implemented, tested with go test -race ./..., and documented in README.md.
