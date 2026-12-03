# `pebble` (`pb`)

A lean, Git-native, dependency-aware **issue tracker + Architecture Decision Record (ADR) & scoped-rule system** built for LLM coding agents and human readability.

- **Plain-text source of truth:** Small, Git-diffable Markdown files with deterministic YAML frontmatter (`.pebble/issues/`, `docs/adr/`, `.pebble/rules/`).
- **Disposable fast index:** `.gitignore`d pure-Go SQLite + FTS5 cache (`.pebble/.cache/index.db`) with automatic mtime/size incremental sync and transparent rebuild on deletion or corruption.
- **Progressive disclosure:** Compact summaries by default; Decision-only ADR injection when hydrating issue context (`pb show`, `pb next`, `pb context`).
- **Zero-CGO cross-platform binary:** Builds cleanly with `CGO_ENABLED=0` for Linux, macOS, and Windows 11.

---

## Install & Build

```bash
CGO_ENABLED=0 go build -o pb ./cmd/pb
```

Or install directly into `$GOPATH/bin`:

```bash
CGO_ENABLED=0 go install ./cmd/pb
```

---

## Quickstart

```bash
# 1. Initialize in any Git repository
pb init --prefix app --adr-dir docs/adr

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

---

## Storage Layout

```text
<repo>/
├── docs/adr/                         # Configurable via .pebble/config.yaml `adr_dir`
│   └── 0001-use-pure-go-sqlite.md    # Standard human- & PR-friendly ADRs
└── .pebble/
    ├── .gitignore                    # Ignores .cache/
    ├── config.yaml                   # prefix, adr_dir, default_lease_ttl, token_budget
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

## CLI Reference

Every command supports `--json` for strict machine-readable output on stdout (diagnostics go to stderr).

| Command | Purpose |
| --- | --- |
| `pb init [--prefix ...] [--adr-dir docs/adr]` | Initialize `.pebble/` and ADR directory |
| `pb prime [--max-tokens 600]` | Compact session bootstrap & compaction recovery |
| `pb ready [--limit 10] [--type] [--label] [--parent] [--fields] [--full]` | Transitively ready issues sorted by priority & impact |
| `pb list [--status] [--type] [--label] [--parent] [--query "..."]` | Filter or FTS5-search issues |
| `pb show <id> [--no-context] [--full-context]` | Full issue + parent/deps + active ADRs (Decision-only) & rules |
| `pb next [--claim] [--owner] [--ttl 2h] [--label] [--type]` | Select & atomically claim #1 ready issue + scoped context |
| `pb new <title> [flags]` | Create a new issue (validates refs & cycle-freedom) |
| `pb update <id> [flags]` | Update fields, blockers, ADRs, claim/unclaim, defer, or append notes |
| `pb close <id...> [--reason] [--commit sha\|auto] [--run-verify] [--suggest-next]` | Verify and close one or more issues atomically |
| `pb batch [--file path\|-] [--dry-run]` | Atomic multi-issue create/update via YAML/JSON with `$ref`s |
| `pb adr <new\|list\|show\|accept\|reject\|supersede>` | Full ADR lifecycle with human-in-the-loop ratification |
| `pb rule <set\|get\|list\|rm\|supersede>` | Manage lightweight rules (can graduate to an ADR via `supersede --by ADR-NNNN`) |
| `pb context [--issue] [--file]... [--tag]... [--query "..."] [--full]` | Unified ranked retrieval across active ADRs & rules |
| `pb import beads <issues.jsonl>` | Migrate issues from `bd export` JSONL |

**Exit Codes:** `0` success, `1` validation/usage/not-found, `2` lock/lease/blocker conflict, `3` verification command failed.

---

## Drop-In LLM `SKILL.md` Snippet

Drop this snippet into your agent skill or project instructions (`SKILL.md` / `AGENTS.md`):

````markdown
---
name: pebble
description: Track tasks, dependencies, ADRs, and scoped codebase rules using the `pb` CLI.
---

# Working with Pebble (`pb`)

1. **Start of session / after compaction:** Run `pb prime` to see counts, pending proposed ADRs, active work, and top ready issues in <600 tokens.
2. **Claim next task:** Run `pb next --claim --owner <your-name>` to atomically claim the #1 transitively ready issue and hydrate its Decision-only ADRs and scoped rules.
3. **Inspect scoped constraints before editing files:** Run `pb context --file <path>` (or `pb show <id>`). Run `pb adr show <ADR-ID>` only if you need the full rationale beyond the Decision summary.
4. **Create structured plans in one turn:** Use `pb batch` with `$ref` placeholders for epics, subtasks, and `blocked_by` edges.
5. **Capture durable knowledge:**
   - Quick empirical gotcha/invariant -> `pb rule set <slug> --title "..." --globs "..." --tags "..." --body "..."`
   - Formal architectural decision (human-ratified) -> `pb adr new "<title>" --summary "..." --context "..." --decision "..." --globs "..."` (stays `proposed` until human runs `pb adr accept`).
6. **Finish work:** Run `pb close <id> --run-verify --commit auto --reason "..." --suggest-next`.
7. **Always use `--json` when parsing outputs programmatically.** Never manually edit `.pebble/.cache/index.db`.
````
