---
id: ADR-0001
title: Dual-Backend Pluggable Store with PostgreSQL Multi-Project RLS Orchestration
status: proposed
tags:
  - architecture
  - storage
  - postgres
  - security
  - rls
  - orchestration
globs:
  - internal/backend/**
  - internal/cli/**
  - internal/model/**
summary: Introduce a pluggable backend.Store interface preserving standalone Markdown+SQLite as the default while adding a first-class PostgreSQL (pgx/v5) backend with multi-project tsvector search, OS peer-auth + RLS separation of duties, SKIP LOCKED task claiming, and PR-staged governance for rules and ADRs.
created_at: "2026-12-04T16:57:05Z"
updated_at: "2026-12-04T16:57:05Z"
---

## Context
Pebble currently couples CLI handlers directly to on-disk Markdown files (.pebble/) and a local SQLite FTS5 cache (.pebble/.cache/index.db). While ideal for single-worktree human and agent workflows, multi-project autonomous agent orchestration across OS-isolated Linux service accounts (svc-scrum, svc-builder, svc-qa, svc-security, svc-merger) requires shared multi-project state, non-blocking concurrent work claiming, database-enforced separation of duties without secret files, parallel review fan-in barriers, and PR-staged isolation of unmerged rules and ADRs.

## Decision
1. Decouple CLI handlers from concrete storage via `internal/backend.Store` (composed of `IssueStore`, `RuleStore`, `ADRStore`, and `OrchestrationStore`) with config resolution across `.pebble/config.yaml` and `PEBBLE_BACKEND`/`PEBBLE_DATABASE_URL`/`PEBBLE_PROJECT` env vars, supporting ephemeral clones without a `.pebble/` directory in `postgres` mode.
2. Keep Markdown+SQLite as the default `markdown` backend with 100% backward compatibility.
3. Add a PostgreSQL backend using `jackc/pgx/v5` (`pgxpool`) with native Unix domain socket support (`host=/var/run/postgresql` or `/run/postgresql`) for OS kernel `peer` (`SO_PEERCRED`) authentication and zero password files.
4. Ship embedded SQL migrations for multi-project tables (`projects`, `issues`, `issue_dependencies`, `issue_turns`, `issue_reviews`, `rules`, `adrs`) with `GENERATED ALWAYS AS (...) STORED` `tsvector` + GIN full-text search, a 5-turn hard ceiling (`CHECK (turn_count <= max_turns)`), and unique `(issue_id, turn_number, head_sha, reviewer_role)` review barriers.
5. Provide embedded RBAC/RLS SQL (`pb db setup-roles`) enforcing role separation keyed on `current_user` across `svc-scrum`, `svc-builder`, `svc-qa`, `svc-security`, and `svc-merger` so builders can only stage `proposed` rules/ADRs and cannot self-review or sign off, reviewers can only submit reviews for their own role, and mergers atomically sign off `approved` issues and promote staged rules/ADRs to `active` in a single transaction.
6. Enforce PR-staged safety on `rules` and `adrs`: default queries return only `status = 'active'` (global `project_id IS NULL` + current project), while issue context hydrates staged `status = 'proposed'` items linked via `source_issue_id`.

## Alternatives Considered
1. Git-only shared branch synchronization: high merge-conflict overhead for concurrent agents, no database-enforced RBAC/RLS, and fragile parallel review barriers.
2. Central HTTP API server wrapping SQLite: requires managing a long-lived daemon and auth tokens instead of leveraging PostgreSQL `peer` auth, transactional RLS, `SKIP LOCKED`, and `LISTEN`/`NOTIFY`.
3. Replacing Markdown entirely with Postgres: breaks standalone Git-native workflows and existing repositories.

## Consequences
- Positive: Zero-regression backward compatibility for standalone repos; strong kernel-level + RLS separation of duties for autonomous agent fleets; atomic `SKIP LOCKED` claiming and transactional PR-staged knowledge promotion; zero CGO preserved (`pgx/v5` is pure Go).
- Negative: Adds `jackc/pgx/v5` dependency and dual-backend maintenance surface; Postgres-only orchestration commands require explicit backend checks and gated integration tests (`PEBBLE_TEST_DATABASE_URL`).
