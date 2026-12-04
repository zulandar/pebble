---
id: peb-22d6.4
title: 'Wave 4: Headless Orchestration CLI Commands & One-Command Migration'
status: in_progress
type: feature
priority: 0
parent: peb-22d6
blocked_by:
  - peb-22d6.3
adrs:
  - ADR-0001
labels:
  - wave-4
  - cli
  - orchestration
  - import
files:
  - internal/cli/orchestration_cmds.go
  - internal/cli/knowledge_cmds.go
  - internal/cli/import_cmd.go
  - internal/importer/markdown.go
  - internal/render/orchestration.go
verify:
  - go test -race ./...
owner: agent-builder
lease_until: "2026-12-04T21:10:30Z"
created_at: "2026-12-04T16:57:52Z"
updated_at: "2026-12-04T17:10:30Z"
---

## Description
Implement --json headless CLI commands with deterministic exit codes: pb context <issue-key>, pb issue claim, pb issue signoff, pb turn start/complete, pb review submit/barrier, and pb import markdown [--project] [--dir].

## Acceptance Criteria
All orchestration commands work with --json and deterministic exit codes, preserve backward compatibility for existing pb context flags, deduplicate latest-turn review findings, and idempotently import Markdown repos into Postgres; go test -race ./... passes.
