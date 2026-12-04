# `pebble` (`pb`)

A lean, dual-backend, dependency-aware **issue tracker + Architecture Decision Record (ADR) & scoped-rule system** built for LLM coding agents and human readability.

Pebble supports two storage backends behind a clean pluggable Go `backend.Store` interface:

1. **Standalone Markdown + SQLite (`markdown`, default):** Small, Git-diffable Markdown files with deterministic YAML frontmatter (`.pebble/issues/`, `docs/adr/`, `.pebble/rules/`) accelerated by a `.gitignore`d pure-Go SQLite + FTS5 cache (`.pebble/.cache/index.db`).
2. **Multi-Project PostgreSQL (`postgres`, `jackc/pgx/v5`):** Shared multi-project database designed for OS-isolated autonomous AI agent orchestration (`svc-scrum`, `svc-builder`, `svc-qa`, `svc-security`, `svc-merger`) featuring:
   - **Zero-secret Linux `peer` (`SO_PEERCRED`) auth** over Unix domain sockets (`host=/var/run/postgresql` or `/run/postgresql`)
   - **Ephemeral Git clone support** with no `.pebble/` directory required in target repos
   - **Generated `tsvector` + GIN full-text search** (no custom cache rebuild logic)
   - **Database-enforced RBAC & Row-Level Security (RLS)** keyed on `current_user` (`pb db setup-roles`)
   - **Atomic `SELECT ... FOR UPDATE SKIP LOCKED` task claiming** + `pg_notify('pebble_events', ...)` / `LISTEN`
   - **5-turn hard ceiling** (`CHECK (turn_count <= max_turns)`) with automatic `needs_human` escalation
   - **Parallel review fan-in barrier** per `(issue_id, turn_number, head_sha, reviewer_role)`
   - **PR-staged rule & ADR governance**: builders stage `proposed` rules/ADRs tied to `source_issue_id`, default queries return only `status = 'active'` (global + current project), and `pb issue signoff` atomically promotes staged rules/ADRs to `active` in the merge transaction.

- **Progressive disclosure:** Compact summaries by default; Decision-only ADR injection when hydrating issue context (`pb show`, `pb next`, `pb context`).
- **Zero-CGO cross-platform binary:** Builds cleanly with `CGO_ENABLED=0` for Linux, macOS, and Windows 11 (both `modernc.org/sqlite` and `jackc/pgx/v5` are pure Go).

---

## Install

### Windows (PowerShell 5.1 & PowerShell 7)

Install the latest GitHub Release (no admin required; updates User `PATH` idempotently):

```powershell
irm https://raw.githubusercontent.com/zulandar/pebble/main/scripts/install.ps1 | iex
```

Build and install locally from source (requires Go 1.23+; works even before a GitHub Release is published):

```powershell
# From a local checkout:
.\scripts\install.ps1 -FromSource

# Or directly from GitHub without cloning:
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/zulandar/pebble/main/scripts/install.ps1))) -FromSource
```

### Linux & macOS

Install the latest GitHub Release into `~/.local/bin`:

```sh
curl -fsSL https://raw.githubusercontent.com/zulandar/pebble/main/scripts/install.sh | sh
```

Build and install locally from source (requires Go 1.23+):

```sh
# From a local checkout:
./scripts/install.sh --from-source

# Or directly from GitHub:
curl -fsSL https://raw.githubusercontent.com/zulandar/pebble/main/scripts/install.sh | sh -s -- --from-source
```

### Build Manually with `ldflags`

```bash
CGO_ENABLED=0 go build -ldflags "-s -w -X github.com/zulandar/pebble/internal/version.Version=v0.2.0 -X github.com/zulandar/pebble/internal/version.Commit=$(git rev-parse --short HEAD) -X github.com/zulandar/pebble/internal/version.Date=$(date -u +%Y-%m-%dT%H:%M:%SZ)" -o pb ./cmd/pb
```

---

## Backend Configuration & Precedence

Pebble resolves backend configuration in order of precedence:

1. CLI flags (`--backend`, `--project`, `--database-url` on `db` commands)
2. Environment variables (`PEBBLE_BACKEND`, `PEBBLE_DATABASE_URL`, `PEBBLE_PROJECT`)
3. `.pebble/config.yaml` (`backend`, `database_url`, `project`)
4. Defaults: `markdown` when no PostgreSQL config is set

In `postgres` mode, `.pebble/` does **not** need to exist in the repository, so autonomous agents can run `pb` directly inside ephemeral `git clone` workspaces.

---

## Mode 1: Standalone Markdown + SQLite (Default)

### Quickstart

```bash
# 1. Initialize in any Git repository
pb init --prefix app --adr-dir docs/adr
pb skill install --agents-md

# 2. Draft and ratify an ADR (Decision-only summary is injected into matching issues)
pb adr new "Use pure-Go SQLite for disposable cache" \
  --summary "Use modernc.org/sqlite for local caches so builds remain CGO_ENABLED=0." \
  --context "CGO complicates cross-platform Windows/macOS builds." \
  --decision "Store source of truth in Markdown and index via modernc.org/sqlite." \
  --tags storage,build \
  --globs "internal/index/**"
pb adr accept ADR-0001

# 3. Record a lightweight scoped gotcha/invariant as a Rule
pb rule set sqlite-fts-escaping \
  --title "Quote FTS5 query tokens" \
  --tags search,sqlite \
  --globs "internal/index/**" \
  --body "Always quote whitespace tokens before passing user queries to FTS5 MATCH."

# 4. Create an epic + subtasks + blockers atomically in one call
pb batch <<'EOF'
create:
  - ref: $epic
    title: Storage & Index Hardening
    type: epic
    priority: 0
  - ref: $sync
    title: Add corruption auto-recovery
    type: task
    priority: 0
    parent: $epic
    adrs: [ADR-0001]
    files: [internal/index/index.go]
    verify: ["go test ./internal/index/..."]
  - ref: $bench
    title: Benchmark warm query latency
    type: task
    priority: 1
    parent: $epic
    blocked_by: [$sync]
EOF

# 5. Session bootstrap / compaction recovery (strictly capped token budget)
pb prime --max-tokens 600

# 6. Atomically claim the #1 ready issue with scoped ADRs & rules
pb next --claim --owner agent-1 --ttl 2h

# 7. Record progress, verify, and close with newly unblocked suggestions
pb update <id> --note "Implemented auto-rebuild on corrupt DB"
pb close <id> --run-verify --commit auto --reason "verified" --suggest-next
```

### Standalone Storage Layout

```text
<repo>/
├── docs/adr/                         # Configurable via .pebble/config.yaml `adr_dir`
│   └── 0001-use-pure-go-sqlite.md    # Standard human- & PR-friendly ADRs
└── .pebble/
    ├── .gitignore                    # Ignores .cache/
    ├── config.yaml                   # prefix, adr_dir, default_lease_ttl, token_budget, backend
    ├── issues/
    │   ├── app-a7f2.md
    │   └── app-a7f2.1.md             # Child issue under parent epic app-a7f2
    ├── rules/
    │   └── sqlite-fts-escaping.md    # Scoped empirical gotchas/invariants
    └── .cache/                       # Gitignored & disposable
        ├── index.db                  # Auto-rebuilt SQLite + FTS5 index
        └── write.lock                # Cross-process atomic mutation lock
```

---

## Mode 2: Multi-Project PostgreSQL + RLS Orchestration

### 1. Provision Schema & OS-Isolated Service Roles

Connect as a database admin (or via Unix domain socket `peer` auth) and run embedded migrations + RBAC/RLS setup:

```bash
export PEBBLE_BACKEND=postgres
export PEBBLE_DATABASE_URL="host=/var/run/postgresql dbname=pebble"
export PEBBLE_PROJECT="payments-api"

# Apply embedded multi-project schema + review barrier trigger (idempotent)
pb db migrate --json

# Provision Linux service account roles, least-privilege grants, and RLS policies (idempotent)
pb db setup-roles --json
```

### 2. RBAC & Row-Level Security Separation of Duties

PostgreSQL `peer` (`SO_PEERCRED`) authentication maps each Linux service account directly to `current_user` with zero passwords or secret files in agent home directories:

| Linux Role | Permitted Operations | Database-Enforced Blocks |
| --- | --- | --- |
| `svc-scrum` | Create/triage/update issues, dependencies, Gemini Decisions routing metadata, escalate to `blocked` / `needs_human` | Cannot set `status = 'signed_off'` |
| `svc-builder` | Claim `triaged`/`changes_requested` issues (`turn_count < max_turns`), write own `issue_turns`, stage `rules`/`adrs` with `status = 'proposed'` + `source_issue_id`, move issue to `in_review` | Blocked from inserting `issue_reviews`, promoting rules/ADRs to `active`, or setting `approved` / `signed_off` |
| `svc-qa`, `svc-security` | Read full issue context (including PR-staged `proposed` rules/ADRs) and submit `issue_reviews` where `reviewer_role = current_user` | Blocked from impersonating another reviewer or updating/signing off `issues` |
| `svc-merger` | Transition `approved` issues to `signed_off` and atomically promote linked `proposed` rules/ADRs to `active` in one DB transaction (or mark Turn 5 exhaustion as `needs_human`) | Cannot sign off issues whose review barrier has not reached `approved` |

### 3. Headless Agent Orchestration Workflow

All orchestration commands emit strict `--json` on stdout with deterministic exit codes (`0` success, `1` validation/not-found, `2` lock/RLS/cap/barrier conflict, `3` verify failed):

```bash
# Builder (running as OS user svc-builder inside an ephemeral git clone):
pb issue claim --role svc-builder --json
pb context PAY-42 --json
pb turn start PAY-42 --role svc-builder --runner claude --model claude-sonnet-4-6 \
  --effort high --decision-json '{"effort_score":0.82,"guardrail_ok":true}' \
  --base-sha "$BASE_SHA" --pr-number 17 --pr-branch feat/pay-42 --json

# Stage a PR-scoped rule without polluting other agents working on main:
pb rule set jwt-alg-whitelist --title "Whitelist JWT alg" \
  --status proposed --source-issue PAY-42 --pr-number 17 \
  --body "Pin EdDSA/RS256 only." --json

# Push PR commit and complete the turn (moves issue to in_review; Turn 5 failure -> needs_human):
pb turn complete PAY-42 --head-sha "$HEAD_SHA" --outcome in_review --cost-usd 0.42 --json

# Parallel reviewers (svc-security and svc-qa):
pb review submit PAY-42 --sha "$HEAD_SHA" --verdict approved \
  --summary "No security findings" --findings '[]' --json
pb review barrier PAY-42 --sha "$HEAD_SHA" --json

# Merger (svc-merger) after review barrier completes as approved:
pb issue signoff PAY-42 --merge-sha "$MERGE_SHA" --reason "merged to main" --json
```

### 4. One-Command Markdown-to-PostgreSQL Migration

Import an existing Git-tracked Pebble repository into PostgreSQL idempotently:

```bash
PEBBLE_BACKEND=postgres PEBBLE_DATABASE_URL="host=/var/run/postgresql dbname=pebble" \
  pb import markdown --project payments-api --dir . --json
```

---

## Agent Skill Setup (`pb skill`)

Pebble embeds its canonical `SKILL.md` directly inside the `pb` binary (works completely offline and never touches global configs unless explicitly requested with `--global`):

```bash
pb skill install                  # <repo-root>/.agents/skills/pebble/SKILL.md
pb skill install --target claude  # <repo-root>/.claude/skills/pebble/SKILL.md
pb skill install --target all --agents-md
pb skill status --target all
pb skill print
```

---

## CLI Reference

Every command supports `--json` for strict machine-readable output on stdout (diagnostics go to stderr), `-C`/`--cwd`, `--backend`, and `--project`.

| Command | Purpose |
| --- | --- |
| `pb init [--prefix ...] [--adr-dir docs/adr]` | Initialize local Markdown `.pebble/` and ADR directory |
| `pb prime [--max-tokens 600]` | Compact session bootstrap & compaction recovery |
| `pb ready [--limit 10] [--type] [--label] [--parent] [--fields] [--full]` | Transitively ready issues sorted by priority & impact |
| `pb list [--status] [--type] [--label] [--parent] [--query "..."]` | Filter or full-text search issues (SQLite FTS5 / Postgres `tsvector`) |
| `pb show <id> [--no-context] [--full-context]` | Full issue + parent/deps + active ADRs (Decision-only) & rules |
| `pb next [--claim] [--owner] [--ttl 2h] [--label] [--type]` | Select & atomically claim #1 ready issue + scoped context |
| `pb new <title> [flags]` | Create a new issue (validates refs & cycle-freedom) |
| `pb update <id> [flags]` | Update fields, blockers, ADRs, role, claim/unclaim, defer, or append notes |
| `pb close <id...> [--reason] [--commit sha\|auto] [--run-verify] [--suggest-next]` | Verify and close one or more issues atomically |
| `pb batch [--file path\|-] [--dry-run]` | Atomic multi-issue create/update via YAML/JSON with `$ref`s |
| `pb adr <new\|list\|show\|accept\|reject\|supersede>` | Full ADR lifecycle (`--status`, `--source-issue`, `--pr-number`, `--global`) |
| `pb rule <set\|get\|list\|rm\|supersede>` | Manage scoped rules (`--status proposed\|active`, `--source-issue`, `--pr-number`, `--global`) |
| `pb context [issue-key] [--issue] [--file]... [--tag]... [--query "..."] [--full]` | Single-call issue context bundle (with staged rules/ADRs + deduplicated latest findings) or filtered knowledge retrieval |
| `pb issue claim [--role <role>] [--json]` | Atomically claim next eligible ready issue via `SKIP LOCKED` |
| `pb issue signoff <issue-key> [--merge-sha <sha>] [--json]` | Atomically sign off an `approved` issue and promote linked `proposed` rules/ADRs to `active` |
| `pb turn start <issue-key> [--runner] [--model] [--effort] [--decision-json] [--json]` | Increment/validate 5-turn cap and record turn start |
| `pb turn complete <issue-key> [--head-sha] [--outcome] [--cost-usd] [--json]` | Complete turn, update `active_head_sha`, move to `in_review` (or `needs_human` on Turn 5 failure) |
| `pb review submit <issue-key> --sha <sha> --verdict <approved\|changes_requested\|comment> [--findings]` | Submit reviewer verdict for `(issue, turn, head_sha, reviewer_role)` |
| `pb review barrier <issue-key> [--sha <sha>] [--json]` | Evaluate parallel review fan-in barrier across `required_reviewers` |
| `pb db migrate [--database-url ...] [--json]` | Apply embedded PostgreSQL schema migrations idempotently |
| `pb db setup-roles [--database-url ...] [--json]` | Provision PostgreSQL service roles, grants, and RLS policies idempotently |
| `pb import beads <issues.jsonl>` | Migrate issues from `bd export` JSONL into local Markdown |
| `pb import markdown [--project <slug>] [--dir .] [--json]` | Idempotently migrate a Markdown Pebble repo into PostgreSQL |
| `pb skill <install\|print\|status>` | Install/inspect embedded `SKILL.md` (`--target agents\|claude\|all`, `--agents-md`) |
| `pb version [--json]` | Print version, commit, build date, and platform |

**Exit Codes:** `0` success, `1` validation/usage/not-found, `2` lock/lease/blocker/RLS/turn-cap conflict, `3` verification command failed.

---

## Testing

Default unit tests run fast and offline without requiring a PostgreSQL server:

```bash
go test -race ./...
```

To run the full PostgreSQL integration test suite (covering `tsvector` FTS ranking, `SKIP LOCKED` concurrency, 5-turn ceiling & `needs_human` escalation, parallel review fan-in barriers, transactional rule/ADR promotion on `signoff`, `LISTEN`/`NOTIFY`, RLS enforcement across all service roles, and Markdown-to-Postgres import):

```bash
PEBBLE_TEST_DATABASE_URL="postgres://postgres:postgres@127.0.0.1:5432/pebble_test?sslmode=disable" \
  go test -v -race ./internal/backend/postgres/...
```
