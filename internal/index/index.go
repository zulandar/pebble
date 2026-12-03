package index

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/store"
	_ "modernc.org/sqlite"
)

const schemaVersion = "1"

// Index wraps the disposable SQLite + FTS5 cache at .pebble/.cache/index.db.
type Index struct {
	db    *sql.DB
	store *store.Store
}

type fileRecord struct {
	path     string
	kind     string
	entityID string
	mtimeNS  int64
	size     int64
}

type diskFile struct {
	absPath  string
	normPath string
	kind     string
	mtimeNS  int64
	size     int64
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS files (
	path TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	entity_id TEXT NOT NULL,
	mtime_ns INTEGER NOT NULL,
	size INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS issues (
	id TEXT PRIMARY KEY,
	path TEXT NOT NULL,
	title TEXT NOT NULL,
	status TEXT NOT NULL,
	type TEXT NOT NULL,
	priority INTEGER NOT NULL,
	parent TEXT NOT NULL,
	discovered_from TEXT NOT NULL,
	owner TEXT NOT NULL,
	lease_until TEXT NOT NULL,
	defer_until TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	closed_at TEXT NOT NULL,
	close_reason TEXT NOT NULL,
	verified_commit TEXT NOT NULL,
	body TEXT NOT NULL,
	raw_json TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS issue_blockers (
	issue_id TEXT NOT NULL,
	blocker_id TEXT NOT NULL,
	PRIMARY KEY (issue_id, blocker_id)
);
CREATE INDEX IF NOT EXISTS idx_issue_blockers_blocker ON issue_blockers(blocker_id);

CREATE TABLE IF NOT EXISTS issue_labels (
	issue_id TEXT NOT NULL,
	label TEXT NOT NULL,
	PRIMARY KEY (issue_id, label)
);

CREATE TABLE IF NOT EXISTS issue_files (
	issue_id TEXT NOT NULL,
	file_path TEXT NOT NULL,
	PRIMARY KEY (issue_id, file_path)
);

CREATE TABLE IF NOT EXISTS issue_adrs (
	issue_id TEXT NOT NULL,
	adr_id TEXT NOT NULL,
	PRIMARY KEY (issue_id, adr_id)
);

CREATE VIRTUAL TABLE IF NOT EXISTS issues_fts USING fts5(
	id UNINDEXED,
	title,
	body,
	labels,
	files
);

CREATE TABLE IF NOT EXISTS adrs (
	id TEXT PRIMARY KEY,
	path TEXT NOT NULL,
	title TEXT NOT NULL,
	status TEXT NOT NULL,
	supersedes TEXT NOT NULL,
	superseded_by TEXT NOT NULL,
	source_issue TEXT NOT NULL,
	summary TEXT NOT NULL,
	decision TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	decided_at TEXT NOT NULL,
	body TEXT NOT NULL,
	raw_json TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS adr_tags (
	adr_id TEXT NOT NULL,
	tag TEXT NOT NULL,
	PRIMARY KEY (adr_id, tag)
);

CREATE TABLE IF NOT EXISTS adr_globs (
	adr_id TEXT NOT NULL,
	glob TEXT NOT NULL,
	PRIMARY KEY (adr_id, glob)
);

CREATE VIRTUAL TABLE IF NOT EXISTS adrs_fts USING fts5(
	id UNINDEXED,
	title,
	summary,
	decision,
	body,
	tags,
	globs
);

CREATE TABLE IF NOT EXISTS rules (
	key TEXT PRIMARY KEY,
	path TEXT NOT NULL,
	title TEXT NOT NULL,
	status TEXT NOT NULL,
	superseded_by TEXT NOT NULL,
	source_issue TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	body TEXT NOT NULL,
	byte_size INTEGER NOT NULL,
	raw_json TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS rule_tags (
	rule_key TEXT NOT NULL,
	tag TEXT NOT NULL,
	PRIMARY KEY (rule_key, tag)
);

CREATE TABLE IF NOT EXISTS rule_globs (
	rule_key TEXT NOT NULL,
	glob TEXT NOT NULL,
	PRIMARY KEY (rule_key, glob)
);

CREATE VIRTUAL TABLE IF NOT EXISTS rules_fts USING fts5(
	key UNINDEXED,
	title,
	body,
	tags,
	globs
);
`

// OpenAndSync opens the disposable SQLite index, transparently rebuilding it if
// missing or corrupt, and incrementally syncs all modified Markdown files.
func OpenAndSync(s *store.Store) (*Index, error) {
	if err := os.MkdirAll(s.CacheDir(), 0o755); err != nil {
		return nil, fmt.Errorf("create cache directory: %w", err)
	}

	idx, err := openExistingOrNew(s)
	if err == nil {
		if syncErr := idx.Sync(); syncErr == nil {
			return idx, nil
		}
		_ = idx.Close()
	}

	// Rebuild cleanly from Markdown files on any open/corruption/schema failure.
	removeDBFiles(s.IndexDBPath())
	idx, err = createFresh(s)
	if err != nil {
		return nil, fmt.Errorf("rebuild index: %w", err)
	}
	if err := idx.Sync(); err != nil {
		_ = idx.Close()
		return nil, fmt.Errorf("sync rebuilt index: %w", err)
	}
	return idx, nil
}

func removeDBFiles(dbPath string) {
	_ = os.Remove(dbPath)
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")
	_ = os.Remove(dbPath + "-journal")
}

func openSQLite(dbPath string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	pragmas := []string{
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return db, nil
}

func openExistingOrNew(s *store.Store) (*Index, error) {
	dbPath := s.IndexDBPath()
	_, statErr := os.Stat(dbPath)
	if os.IsNotExist(statErr) {
		return createFresh(s)
	}

	db, err := openSQLite(dbPath)
	if err != nil {
		return nil, err
	}

	var ver string
	err = db.QueryRow("SELECT value FROM meta WHERE key = 'schema_version'").Scan(&ver)
	if err != nil || ver != schemaVersion {
		_ = db.Close()
		return nil, fmt.Errorf("schema mismatch or unreadable meta table")
	}

	// Lightweight integrity probe on core tables.
	var cnt int
	if err := db.QueryRow("SELECT count(*) FROM files").Scan(&cnt); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Index{db: db, store: s}, nil
}

func createFresh(s *store.Store) (*Index, error) {
	db, err := openSQLite(s.IndexDBPath())
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.Exec("INSERT OR REPLACE INTO meta(key, value) VALUES ('schema_version', ?)", schemaVersion); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Index{db: db, store: s}, nil
}

func (idx *Index) Close() error {
	if idx == nil || idx.db == nil {
		return nil
	}
	return idx.db.Close()
}

// Sync incrementally reconciles on-disk Markdown files with the SQLite index.
func (idx *Index) Sync() error {
	diskFiles, err := idx.scanDisk()
	if err != nil {
		return err
	}

	existing := make(map[string]fileRecord)
	rows, err := idx.db.Query("SELECT path, kind, entity_id, mtime_ns, size FROM files")
	if err != nil {
		return err
	}
	for rows.Next() {
		var r fileRecord
		if err := rows.Scan(&r.path, &r.kind, &r.entityID, &r.mtimeNS, &r.size); err != nil {
			_ = rows.Close()
			return err
		}
		existing[r.path] = r
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	var toUpsert []diskFile
	for normPath, df := range diskFiles {
		rec, ok := existing[normPath]
		if !ok || rec.mtimeNS != df.mtimeNS || rec.size != df.size {
			toUpsert = append(toUpsert, df)
		}
	}

	var toDelete []fileRecord
	for normPath, rec := range existing {
		if _, ok := diskFiles[normPath]; !ok {
			toDelete = append(toDelete, rec)
		}
	}

	if len(toUpsert) == 0 && len(toDelete) == 0 {
		return nil
	}

	tx, err := idx.db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback()
	}()

	for _, rec := range toDelete {
		if err := deleteEntity(tx, rec); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM files WHERE path = ?", rec.path); err != nil {
			return err
		}
	}

	for _, df := range toUpsert {
		if oldRec, ok := existing[df.normPath]; ok {
			if err := deleteEntity(tx, oldRec); err != nil {
				return err
			}
		}

		switch df.kind {
		case "issue":
			issue, err := store.ReadIssue(df.absPath)
			if err != nil {
				// Record unparseable file as ignored so a stray file doesn't crash index sync.
				if _, err2 := tx.Exec(
					"INSERT OR REPLACE INTO files(path, kind, entity_id, mtime_ns, size) VALUES (?, 'ignored', '', ?, ?)",
					df.normPath, df.mtimeNS, df.size,
				); err2 != nil {
					return err2
				}
				continue
			}
			if err := upsertIssue(tx, issue, df); err != nil {
				return err
			}

		case "adr":
			adr, ok, err := store.ReadADR(df.absPath)
			if err != nil || !ok {
				// Ignore non-ADR Markdown files inside <adr_dir> (e.g., README.md).
				if _, err2 := tx.Exec(
					"INSERT OR REPLACE INTO files(path, kind, entity_id, mtime_ns, size) VALUES (?, 'ignored', '', ?, ?)",
					df.normPath, df.mtimeNS, df.size,
				); err2 != nil {
					return err2
				}
				continue
			}
			if err := upsertADR(tx, adr, df); err != nil {
				return err
			}

		case "rule":
			rule, err := store.ReadRule(df.absPath)
			if err != nil {
				if _, err2 := tx.Exec(
					"INSERT OR REPLACE INTO files(path, kind, entity_id, mtime_ns, size) VALUES (?, 'ignored', '', ?, ?)",
					df.normPath, df.mtimeNS, df.size,
				); err2 != nil {
					return err2
				}
				continue
			}
			if err := upsertRule(tx, rule, df); err != nil {
				return err
			}
		}
	}

	return tx.Commit()
}

func (idx *Index) scanDisk() (map[string]diskFile, error) {
	out := make(map[string]diskFile)

	addKind := func(paths []string, kind string) error {
		for _, p := range paths {
			info, err := os.Stat(p)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return err
			}
			norm := filepath.ToSlash(p)
			out[norm] = diskFile{
				absPath:  p,
				normPath: norm,
				kind:     kind,
				mtimeNS:  info.ModTime().UnixNano(),
				size:     info.Size(),
			}
		}
		return nil
	}

	issuePaths, err := idx.store.ListIssuePaths()
	if err != nil {
		return nil, err
	}
	if err := addKind(issuePaths, "issue"); err != nil {
		return nil, err
	}

	adrPaths, err := idx.store.ListADRPaths()
	if err != nil {
		return nil, err
	}
	if err := addKind(adrPaths, "adr"); err != nil {
		return nil, err
	}

	rulePaths, err := idx.store.ListRulePaths()
	if err != nil {
		return nil, err
	}
	if err := addKind(rulePaths, "rule"); err != nil {
		return nil, err
	}

	return out, nil
}

func deleteEntity(tx *sql.Tx, rec fileRecord) error {
	if rec.entityID == "" {
		return nil
	}
	switch rec.kind {
	case "issue":
		for _, q := range []string{
			"DELETE FROM issues WHERE id = ?",
			"DELETE FROM issue_blockers WHERE issue_id = ?",
			"DELETE FROM issue_labels WHERE issue_id = ?",
			"DELETE FROM issue_files WHERE issue_id = ?",
			"DELETE FROM issue_adrs WHERE issue_id = ?",
			"DELETE FROM issues_fts WHERE id = ?",
		} {
			if _, err := tx.Exec(q, rec.entityID); err != nil {
				return err
			}
		}
	case "adr":
		for _, q := range []string{
			"DELETE FROM adrs WHERE id = ?",
			"DELETE FROM adr_tags WHERE adr_id = ?",
			"DELETE FROM adr_globs WHERE adr_id = ?",
			"DELETE FROM adrs_fts WHERE id = ?",
		} {
			if _, err := tx.Exec(q, rec.entityID); err != nil {
				return err
			}
		}
	case "rule":
		for _, q := range []string{
			"DELETE FROM rules WHERE key = ?",
			"DELETE FROM rule_tags WHERE rule_key = ?",
			"DELETE FROM rule_globs WHERE rule_key = ?",
			"DELETE FROM rules_fts WHERE key = ?",
		} {
			if _, err := tx.Exec(q, rec.entityID); err != nil {
				return err
			}
		}
	}
	return nil
}

func upsertIssue(tx *sql.Tx, issue *model.Issue, df diskFile) error {
	// Ensure clean replacement if same ID existed.
	if err := deleteEntity(tx, fileRecord{kind: "issue", entityID: issue.ID}); err != nil {
		return err
	}
	rawJSON, err := json.Marshal(issue)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`
		INSERT OR REPLACE INTO issues(
			id, path, title, status, type, priority, parent, discovered_from,
			owner, lease_until, defer_until, created_at, updated_at, closed_at,
			close_reason, verified_commit, body, raw_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		issue.ID, df.normPath, issue.Title, issue.Status, issue.Type, issue.Priority,
		issue.Parent, issue.DiscoveredFrom, issue.Owner, issue.LeaseUntil, issue.DeferUntil,
		issue.CreatedAt, issue.UpdatedAt, issue.ClosedAt, issue.CloseReason,
		issue.VerifiedCommit, issue.Body, string(rawJSON),
	)
	if err != nil {
		return err
	}

	for _, b := range issue.BlockedBy {
		if _, err := tx.Exec("INSERT OR IGNORE INTO issue_blockers(issue_id, blocker_id) VALUES (?, ?)", issue.ID, b); err != nil {
			return err
		}
	}
	for _, l := range issue.Labels {
		if _, err := tx.Exec("INSERT OR IGNORE INTO issue_labels(issue_id, label) VALUES (?, ?)", issue.ID, l); err != nil {
			return err
		}
	}
	for _, f := range issue.Files {
		if _, err := tx.Exec("INSERT OR IGNORE INTO issue_files(issue_id, file_path) VALUES (?, ?)", issue.ID, f); err != nil {
			return err
		}
	}
	for _, a := range issue.ADRs {
		if _, err := tx.Exec("INSERT OR IGNORE INTO issue_adrs(issue_id, adr_id) VALUES (?, ?)", issue.ID, a); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(
		"INSERT INTO issues_fts(id, title, body, labels, files) VALUES (?, ?, ?, ?, ?)",
		issue.ID, issue.Title, issue.Body, strings.Join(issue.Labels, " "), strings.Join(issue.Files, " "),
	); err != nil {
		return err
	}

	_, err = tx.Exec(
		"INSERT OR REPLACE INTO files(path, kind, entity_id, mtime_ns, size) VALUES (?, 'issue', ?, ?, ?)",
		df.normPath, issue.ID, df.mtimeNS, df.size,
	)
	return err
}

func upsertADR(tx *sql.Tx, adr *model.ADR, df diskFile) error {
	if err := deleteEntity(tx, fileRecord{kind: "adr", entityID: adr.ID}); err != nil {
		return err
	}
	rawJSON, err := json.Marshal(adr)
	if err != nil {
		return err
	}
	decision := adr.DecisionSummary()
	_, err = tx.Exec(`
		INSERT OR REPLACE INTO adrs(
			id, path, title, status, supersedes, superseded_by, source_issue,
			summary, decision, created_at, updated_at, decided_at, body, raw_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		adr.ID, df.normPath, adr.Title, adr.Status, adr.Supersedes, adr.SupersededBy,
		adr.SourceIssue, adr.Summary, decision, adr.CreatedAt, adr.UpdatedAt,
		adr.DecidedAt, adr.Body, string(rawJSON),
	)
	if err != nil {
		return err
	}

	for _, t := range adr.Tags {
		if _, err := tx.Exec("INSERT OR IGNORE INTO adr_tags(adr_id, tag) VALUES (?, ?)", adr.ID, t); err != nil {
			return err
		}
	}
	for _, g := range adr.Globs {
		if _, err := tx.Exec("INSERT OR IGNORE INTO adr_globs(adr_id, glob) VALUES (?, ?)", adr.ID, g); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(
		"INSERT INTO adrs_fts(id, title, summary, decision, body, tags, globs) VALUES (?, ?, ?, ?, ?, ?, ?)",
		adr.ID, adr.Title, adr.Summary, decision, adr.Body, strings.Join(adr.Tags, " "), strings.Join(adr.Globs, " "),
	); err != nil {
		return err
	}

	_, err = tx.Exec(
		"INSERT OR REPLACE INTO files(path, kind, entity_id, mtime_ns, size) VALUES (?, 'adr', ?, ?, ?)",
		df.normPath, adr.ID, df.mtimeNS, df.size,
	)
	return err
}

func upsertRule(tx *sql.Tx, rule *model.Rule, df diskFile) error {
	if err := deleteEntity(tx, fileRecord{kind: "rule", entityID: rule.Key}); err != nil {
		return err
	}
	rawJSON, err := json.Marshal(rule)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`
		INSERT OR REPLACE INTO rules(
			key, path, title, status, superseded_by, source_issue,
			updated_at, body, byte_size, raw_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rule.Key, df.normPath, rule.Title, rule.Status, rule.SupersededBy,
		rule.SourceIssue, rule.UpdatedAt, rule.Body, rule.ByteSize, string(rawJSON),
	)
	if err != nil {
		return err
	}

	for _, t := range rule.Tags {
		if _, err := tx.Exec("INSERT OR IGNORE INTO rule_tags(rule_key, tag) VALUES (?, ?)", rule.Key, t); err != nil {
			return err
		}
	}
	for _, g := range rule.Globs {
		if _, err := tx.Exec("INSERT OR IGNORE INTO rule_globs(rule_key, glob) VALUES (?, ?)", rule.Key, g); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(
		"INSERT INTO rules_fts(key, title, body, tags, globs) VALUES (?, ?, ?, ?, ?)",
		rule.Key, rule.Title, rule.Body, strings.Join(rule.Tags, " "), strings.Join(rule.Globs, " "),
	); err != nil {
		return err
	}

	_, err = tx.Exec(
		"INSERT OR REPLACE INTO files(path, kind, entity_id, mtime_ns, size) VALUES (?, 'rule', ?, ?, ?)",
		df.normPath, rule.Key, df.mtimeNS, df.size,
	)
	return err
}

// AllIssues loads all indexed issues directly from SQLite.
func (idx *Index) AllIssues() ([]*model.Issue, error) {
	rows, err := idx.db.Query("SELECT path, raw_json FROM issues ORDER BY created_at ASC, id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*model.Issue
	for rows.Next() {
		var p, raw string
		if err := rows.Scan(&p, &raw); err != nil {
			return nil, err
		}
		var issue model.Issue
		if err := json.Unmarshal([]byte(raw), &issue); err != nil {
			return nil, err
		}
		issue.Path = filepath.FromSlash(p)
		out = append(out, &issue)
	}
	return out, rows.Err()
}

// GetIssue loads a single issue by ID, or returns nil if not found.
func (idx *Index) GetIssue(id string) (*model.Issue, error) {
	var p, raw string
	err := idx.db.QueryRow("SELECT path, raw_json FROM issues WHERE id = ?", id).Scan(&p, &raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var issue model.Issue
	if err := json.Unmarshal([]byte(raw), &issue); err != nil {
		return nil, err
	}
	issue.Path = filepath.FromSlash(p)
	return &issue, nil
}

// AllADRs loads all indexed ADRs directly from SQLite.
func (idx *Index) AllADRs() ([]*model.ADR, error) {
	rows, err := idx.db.Query("SELECT path, raw_json FROM adrs ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*model.ADR
	for rows.Next() {
		var p, raw string
		if err := rows.Scan(&p, &raw); err != nil {
			return nil, err
		}
		var adr model.ADR
		if err := json.Unmarshal([]byte(raw), &adr); err != nil {
			return nil, err
		}
		adr.Path = filepath.FromSlash(p)
		out = append(out, &adr)
	}
	return out, rows.Err()
}

// GetADR loads a single ADR by normalized ID, or returns nil if not found.
func (idx *Index) GetADR(id string) (*model.ADR, error) {
	normID, err := model.NormalizeADRID(id)
	if err != nil {
		return nil, err
	}
	var p, raw string
	err = idx.db.QueryRow("SELECT path, raw_json FROM adrs WHERE id = ?", normID).Scan(&p, &raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var adr model.ADR
	if err := json.Unmarshal([]byte(raw), &adr); err != nil {
		return nil, err
	}
	adr.Path = filepath.FromSlash(p)
	return &adr, nil
}

// AllRules loads all indexed rules directly from SQLite.
func (idx *Index) AllRules() ([]*model.Rule, error) {
	rows, err := idx.db.Query("SELECT path, raw_json FROM rules ORDER BY key ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*model.Rule
	for rows.Next() {
		var p, raw string
		if err := rows.Scan(&p, &raw); err != nil {
			return nil, err
		}
		var rule model.Rule
		if err := json.Unmarshal([]byte(raw), &rule); err != nil {
			return nil, err
		}
		rule.Path = filepath.FromSlash(p)
		out = append(out, &rule)
	}
	return out, rows.Err()
}

// GetRule loads a single rule by key, or returns nil if not found.
func (idx *Index) GetRule(key string) (*model.Rule, error) {
	var p, raw string
	err := idx.db.QueryRow("SELECT path, raw_json FROM rules WHERE key = ?", key).Scan(&p, &raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rule model.Rule
	if err := json.Unmarshal([]byte(raw), &rule); err != nil {
		return nil, err
	}
	rule.Path = filepath.FromSlash(p)
	return &rule, nil
}

// sanitizeFTSQuery safely quotes each whitespace-delimited token for SQLite FTS5 MATCH.
func sanitizeFTSQuery(q string) string {
	fields := strings.Fields(strings.TrimSpace(q))
	if len(fields) == 0 {
		return ""
	}
	quoted := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.ReplaceAll(f, `"`, `""`)
		quoted = append(quoted, `"`+clean+`"`)
	}
	return strings.Join(quoted, " ")
}

// SearchIssuesFTS searches issues via FTS5, returning issue_id -> positive relevance score.
func (idx *Index) SearchIssuesFTS(query string) (map[string]float64, error) {
	ftsQ := sanitizeFTSQuery(query)
	if ftsQ == "" {
		return map[string]float64{}, nil
	}
	rows, err := idx.db.Query("SELECT id, -bm25(issues_fts) FROM issues_fts WHERE issues_fts MATCH ?", ftsQ)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scores := make(map[string]float64)
	for rows.Next() {
		var id string
		var score float64
		if err := rows.Scan(&id, &score); err != nil {
			return nil, err
		}
		if score <= 0 {
			score = 0.001
		}
		scores[id] = score
	}
	return scores, rows.Err()
}

// SearchADRsFTS searches ADRs via FTS5, returning adr_id -> positive relevance score.
func (idx *Index) SearchADRsFTS(query string) (map[string]float64, error) {
	ftsQ := sanitizeFTSQuery(query)
	if ftsQ == "" {
		return map[string]float64{}, nil
	}
	rows, err := idx.db.Query("SELECT id, -bm25(adrs_fts) FROM adrs_fts WHERE adrs_fts MATCH ?", ftsQ)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scores := make(map[string]float64)
	for rows.Next() {
		var id string
		var score float64
		if err := rows.Scan(&id, &score); err != nil {
			return nil, err
		}
		if score <= 0 {
			score = 0.001
		}
		scores[id] = score
	}
	return scores, rows.Err()
}

// SearchRulesFTS searches rules via FTS5, returning rule_key -> positive relevance score.
func (idx *Index) SearchRulesFTS(query string) (map[string]float64, error) {
	ftsQ := sanitizeFTSQuery(query)
	if ftsQ == "" {
		return map[string]float64{}, nil
	}
	rows, err := idx.db.Query("SELECT key, -bm25(rules_fts) FROM rules_fts WHERE rules_fts MATCH ?", ftsQ)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scores := make(map[string]float64)
	for rows.Next() {
		var key string
		var score float64
		if err := rows.Scan(&key, &score); err != nil {
			return nil, err
		}
		if score <= 0 {
			score = 0.001
		}
		scores[key] = score
	}
	return scores, rows.Err()
}
