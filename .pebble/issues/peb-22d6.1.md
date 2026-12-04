---
id: peb-22d6.1
title: 'Wave 1: Pluggable Store Architecture & Config Resolution'
status: closed
type: feature
priority: 0
parent: peb-22d6
adrs:
  - ADR-0001
labels:
  - wave-1
  - storage
  - config
files:
  - internal/backend/backend.go
  - internal/backend/config.go
  - internal/backend/markdown/markdown.go
  - internal/model/types.go
  - internal/cli/root.go
verify:
  - go test -race ./...
owner: agent-builder
created_at: "2026-12-04T16:57:52Z"
updated_at: "2026-12-04T17:04:39Z"
closed_at: "2026-12-04T17:04:39Z"
close_reason: Pluggable Store interfaces, config/env resolution, ephemeral clone support, Unix socket pgx config, and Markdown backend wrapper verified with go test -race ./...
verified_commit: 22d71cb
---

## Description
Extract clean backend.Store interfaces (IssueStore, RuleStore, ADRStore, OrchestrationStore), wrap Markdown+SQLite as the default markdown backend, add config/env resolution (PEBBLE_BACKEND, PEBBLE_DATABASE_URL, PEBBLE_PROJECT), support ephemeral clones without .pebble/ in postgres mode, and add pgx/v5 Unix domain socket DSN support for OS peer auth.

## Acceptance Criteria
Existing CLI commands operate through backend.Store with 100% backward compatibility; ephemeral clone config resolution and Unix socket pgxpool config parsing are unit-tested; go test -race ./... passes.
