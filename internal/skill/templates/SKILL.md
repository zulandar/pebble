---
name: pebble
description: Use when working in a repository with Pebble (.pebble/) for local issue tracking, dependency-aware ready work, Architecture Decision Records (ADRs), and glob/tag-scoped engineering rules. Trigger when starting a session, finding ready tasks, claiming/closing work, recording architectural decisions, or looking up repo rules for specific files.
---

# Pebble (`pb`) Agent Workflow

Pebble stores issues (`.pebble/issues/`), ADRs (`docs/adr/`), and scoped rules (`.pebble/rules/`) as plain-text Git-tracked Markdown files accelerated by a disposable SQLite+FTS5 index.

## 1. Session Start & Post-Compaction Recovery

Run `pb prime` first to recover full project state within ~600 tokens (counts, proposed ADRs awaiting human ratification, active `in_progress` work, and top ready tasks):

```bash
pb prime
```

## 2. Finding & Claiming Ready Work

- Inspect transitively unblocked work sorted by priority and downstream impact:
  ```bash
  pb ready --limit 10
  ```
- Claim the highest-priority ready issue and hydrate its Decision-only ADRs & matching rules in one turn:
  ```bash
  pb next --claim --owner <agent-name> --ttl 2h
  ```
- Inspect any specific issue with its parent, blockers, and matched knowledge:
  ```bash
  pb show <id>
  ```

## 3. Planning Subtasks & Dependencies

- Prefer `pb batch` with `$ref` placeholders to atomically create an epic, subtasks, and `blocked_by` edges in one call (validates all refs and DAG cycle-freedom before writing):
  ```bash
  pb batch <<'EOF'
  create:
    - ref: $epic
      title: Feature Rollout
      type: epic
      priority: 1
    - ref: $impl
      title: Implement core handler
      parent: $epic
      files: [internal/handler/handler.go]
      verify: ["go test ./internal/handler/..."]
    - ref: $docs
      title: Update docs
      parent: $epic
      blocked_by: [$impl]
  EOF
  ```
- For single issues, use `pb new "<title>" --type task --priority 1 --parent <id> --blocked-by <id> --file <path> --verify "<cmd>"`.
- Append timestamped progress notes with `pb update <id> --note "..."`.

## 4. Closing with Verification

Close issues only after running their verification commands and capturing the commit:

```bash
pb close <id> --run-verify --commit auto --reason "verified" --suggest-next
```

## 5. Scoped Knowledge: ADRs & Rules

- Before editing files, query active constraints (ADRs return Decision-only summaries by default):
  ```bash
  pb context --file <path>
  pb adr show ADR-0001   # Only when full rationale/alternatives are needed
  ```
- Record formal architectural decisions (defaults to `status: proposed` for human ratification):
  ```bash
  pb adr new "<title>" --summary "<1-2 sentence decision>" --context "..." --decision "..." --tags a,b --globs "src/**"
  ```
- Record concise empirical gotchas/invariants without ADR boilerplate:
  ```bash
  pb rule set <slug-key> --title "<title>" --tags a,b --globs "src/**" --body "<1-paragraph rule>"
  ```

## Guardrails

- **Source of truth:** Track tasks in Pebble (`pb`), never invent ad-hoc Markdown TODO files.
- **Human-in-the-loop ADRs:** Never pass `--accept` to `pb adr new` or run `pb adr accept` without explicit user approval.
- **Machine-readable parsing:** Pass `--json` when scripting or parsing CLI output; stdout is strict JSON and errors go to stderr.
- **Cache safety:** Never edit `.pebble/.cache/index.db` manually; it rebuilds automatically from Markdown files.
