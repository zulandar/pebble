package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
	"github.com/zulandar/pebble/internal/model"
	"gopkg.in/yaml.v3"
)

const (
	PebbleDirName = ".pebble"
	ConfigFile    = "config.yaml"
	IssuesDirName = "issues"
	RulesDirName  = "rules"
	CacheDirName  = ".cache"
	IndexDBName   = "index.db"
	WriteLockName = "write.lock"
)

var (
	procLocksMu sync.Mutex
	procLocks   = make(map[string]*sync.Mutex)
)

func getProcLock(lockPath string) *sync.Mutex {
	procLocksMu.Lock()
	defer procLocksMu.Unlock()
	mu, ok := procLocks[lockPath]
	if !ok {
		mu = &sync.Mutex{}
		procLocks[lockPath] = mu
	}
	return mu
}

// Store manages canonical on-disk Markdown files, config, and write locking.
type Store struct {
	Root      string
	PebbleDir string
	Config    model.Config
}

// DerivePrefix computes a 3-letter lowercase prefix from a directory name.
func DerivePrefix(dir string) string {
	base := strings.ToLower(filepath.Base(dir))
	var letters []rune
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			letters = append(letters, r)
		}
	}
	if len(letters) >= 3 {
		return string(letters[:3])
	}
	if len(letters) > 0 {
		return string(letters)
	}
	return "pb"
}

// Init initializes a new Pebble repository in root.
func Init(root, prefix, adrDir string) (*Store, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve path %s: %w", root, err)
	}
	if prefix == "" {
		prefix = DerivePrefix(absRoot)
	} else {
		prefix = strings.ToLower(strings.TrimSpace(prefix))
	}
	if adrDir == "" {
		adrDir = "docs/adr"
	}

	cfg := model.DefaultConfig(prefix, adrDir)
	s := &Store{
		Root:      absRoot,
		PebbleDir: filepath.Join(absRoot, PebbleDirName),
		Config:    cfg,
	}

	dirs := []string{
		s.PebbleDir,
		s.IssuesDir(),
		s.RulesDir(),
		s.CacheDir(),
		s.ADRDir(),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("create directory %s: %w", d, err)
		}
	}

	gitignorePath := filepath.Join(s.PebbleDir, ".gitignore")
	if _, err := os.Stat(gitignorePath); os.IsNotExist(err) {
		if err := AtomicWriteFile(gitignorePath, []byte(".cache/\n"), 0o644); err != nil {
			return nil, fmt.Errorf("write .gitignore: %w", err)
		}
	}

	cfgBytes, err := yaml.Marshal(&cfg)
	if err != nil {
		return nil, fmt.Errorf("marshal config: %w", err)
	}
	cfgBytes = append([]byte{}, cfgBytes...)
	if err := AtomicWriteFile(filepath.Join(s.PebbleDir, ConfigFile), cfgBytes, 0o644); err != nil {
		return nil, fmt.Errorf("write config.yaml: %w", err)
	}

	return s, nil
}

// Open finds the nearest .pebble/config.yaml walking upward from startDir.
func Open(startDir string) (*Store, error) {
	absDir, err := filepath.Abs(startDir)
	if err != nil {
		return nil, fmt.Errorf("resolve directory %s: %w", startDir, err)
	}

	cur := absDir
	for {
		pebbleDir := filepath.Join(cur, PebbleDirName)
		cfgPath := filepath.Join(pebbleDir, ConfigFile)
		if info, err := os.Stat(cfgPath); err == nil && !info.IsDir() {
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", cfgPath, err)
			}
			var cfg model.Config
			if err := yaml.Unmarshal(raw, &cfg); err != nil {
				return nil, fmt.Errorf("parse %s: %w", cfgPath, err)
			}
			if cfg.Prefix == "" {
				cfg.Prefix = DerivePrefix(cur)
			}
			if cfg.ADRDir == "" {
				cfg.ADRDir = "docs/adr"
			}
			if cfg.DefaultLeaseTTL == "" {
				cfg.DefaultLeaseTTL = "2h"
			}
			if cfg.TokenBudget <= 0 {
				cfg.TokenBudget = model.DefaultShowContextTokens
			}
			return &Store{
				Root:      cur,
				PebbleDir: pebbleDir,
				Config:    cfg,
			}, nil
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}

	return nil, model.ErrNotFound("pebble repository not found from %s. Run 'pb init' to initialize one.", absDir)
}

func (s *Store) IssuesDir() string { return filepath.Join(s.PebbleDir, IssuesDirName) }
func (s *Store) RulesDir() string  { return filepath.Join(s.PebbleDir, RulesDirName) }
func (s *Store) CacheDir() string  { return filepath.Join(s.PebbleDir, CacheDirName) }
func (s *Store) IndexDBPath() string {
	return filepath.Join(s.CacheDir(), IndexDBName)
}
func (s *Store) WriteLockPath() string {
	return filepath.Join(s.CacheDir(), WriteLockName)
}
func (s *Store) ADRDir() string {
	if filepath.IsAbs(s.Config.ADRDir) {
		return s.Config.ADRDir
	}
	return filepath.Join(s.Root, filepath.FromSlash(s.Config.ADRDir))
}

func (s *Store) IssuePath(id string) string {
	return filepath.Join(s.IssuesDir(), id+".md")
}

func (s *Store) RulePath(key string) string {
	return filepath.Join(s.RulesDir(), key+".md")
}

// WithWriteLock acquires both an in-process mutex and a cross-process file lock
// on .pebble/.cache/write.lock for atomic mutations.
func (s *Store) WithWriteLock(fn func() error) error {
	if err := os.MkdirAll(s.CacheDir(), 0o755); err != nil {
		return fmt.Errorf("create cache dir: %w", err)
	}
	lockPath := s.WriteLockPath()

	mu := getProcLock(lockPath)
	mu.Lock()
	defer mu.Unlock()

	fl := flock.New(lockPath)
	if err := fl.Lock(); err != nil {
		return model.ErrConflict("failed to acquire write lock %s: %v", lockPath, err)
	}
	defer func() {
		_ = fl.Unlock()
	}()

	return fn()
}

// GenerateIssueID creates a collision-free issue ID.
// Top-level: <prefix>-<4-char lowercase hex hash>.
// Child (--parent): <parent>.<N> where N is the next unused positive integer.
func (s *Store) GenerateIssueID(existing map[string]struct{}, title, parent string) (string, error) {
	if parent != "" {
		for n := 1; ; n++ {
			cand := fmt.Sprintf("%s.%d", parent, n)
			if _, exists := existing[cand]; !exists {
				return cand, nil
			}
		}
	}

	prefix := s.Config.Prefix
	if prefix == "" {
		prefix = "pb"
	}

	for attempt := 0; attempt < 64; attempt++ {
		var entropy [8]byte
		_, _ = rand.Read(entropy[:])
		h := sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%x|%d", time.Now().UnixNano(), title, entropy, attempt)))
		short := hex.EncodeToString(h[:])[:4]
		cand := fmt.Sprintf("%s-%s", prefix, short)
		if _, exists := existing[cand]; !exists {
			return cand, nil
		}
	}
	// Fallback to 6 hex chars if 4-char space is saturated.
	for attempt := 0; attempt < 64; attempt++ {
		var entropy [8]byte
		_, _ = rand.Read(entropy[:])
		h := sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%x|long|%d", time.Now().UnixNano(), title, entropy, attempt)))
		short := hex.EncodeToString(h[:])[:6]
		cand := fmt.Sprintf("%s-%s", prefix, short)
		if _, exists := existing[cand]; !exists {
			return cand, nil
		}
	}
	return "", fmt.Errorf("unable to generate unique issue ID")
}

// ListIssuePaths returns sorted paths of all .md files in .pebble/issues/.
func (s *Store) ListIssuePaths() ([]string, error) {
	return listMarkdownFiles(s.IssuesDir())
}

// ListADRPaths returns sorted paths of all .md files in <adr_dir>/.
func (s *Store) ListADRPaths() ([]string, error) {
	return listMarkdownFiles(s.ADRDir())
}

// ListRulePaths returns sorted paths of all .md files in .pebble/rules/.
func (s *Store) ListRulePaths() ([]string, error) {
	return listMarkdownFiles(s.RulesDir())
}

func listMarkdownFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read directory %s: %w", dir, err)
	}
	var paths []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".md") {
			continue
		}
		// Ignore temporary files.
		if strings.Contains(name, ".tmp.") {
			continue
		}
		paths = append(paths, filepath.Join(dir, name))
	}
	sort.Strings(paths)
	return paths, nil
}

// ReadIssue parses an issue Markdown file.
func ReadIssue(path string) (*model.Issue, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fm, body, hasFM, err := SplitFrontmatter(raw)
	if err != nil {
		return nil, fmt.Errorf("parse issue %s: %w", path, err)
	}
	if !hasFM {
		return nil, fmt.Errorf("issue file %s missing YAML frontmatter", path)
	}
	var issue model.Issue
	if err := yaml.Unmarshal(fm, &issue); err != nil {
		return nil, fmt.Errorf("unmarshal issue %s: %w", path, err)
	}
	issue.Files = model.NormalizePaths(issue.Files)
	issue.Labels = model.DedupeStrings(issue.Labels)
	issue.BlockedBy = model.DedupeStrings(issue.BlockedBy)
	issue.ADRs = normalizeADRIDList(issue.ADRs)
	issue.Body = body
	issue.Path = path
	return &issue, nil
}

func normalizeADRIDList(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		s := strings.TrimSpace(id)
		if s == "" {
			continue
		}
		if norm, err := model.NormalizeADRID(s); err == nil {
			s = norm
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// WriteIssue writes an issue to .pebble/issues/<id>.md atomically with canonical frontmatter.
func (s *Store) WriteIssue(issue *model.Issue) error {
	issue.Files = model.NormalizePaths(issue.Files)
	issue.Labels = model.DedupeStrings(issue.Labels)
	issue.BlockedBy = model.DedupeStrings(issue.BlockedBy)
	issue.ADRs = normalizeADRIDList(issue.ADRs)
	if err := issue.Validate(); err != nil {
		return err
	}
	data, err := MarshalFrontmatter(issue, issue.Body)
	if err != nil {
		return err
	}
	path := s.IssuePath(issue.ID)
	if err := AtomicWriteFile(path, data, 0o644); err != nil {
		return err
	}
	issue.Path = path
	return nil
}

// ReadADR parses an ADR Markdown file.
// Returns (nil, false, nil) if the file is a non-ADR Markdown file (e.g., README.md or lacking id: ADR-...).
func ReadADR(path string) (*model.ADR, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	fm, body, hasFM, err := SplitFrontmatter(raw)
	if err != nil {
		// Treat non-ADR markdown files gracefully if they don't have frontmatter.
		return nil, false, nil
	}
	if !hasFM {
		return nil, false, nil
	}
	var adr model.ADR
	if err := yaml.Unmarshal(fm, &adr); err != nil {
		return nil, false, nil
	}
	if !model.IsADRID(adr.ID) {
		return nil, false, nil
	}
	normID, err := model.NormalizeADRID(adr.ID)
	if err != nil {
		return nil, false, nil
	}
	adr.ID = normID
	adr.Tags = model.DedupeStrings(adr.Tags)
	adr.Globs = model.NormalizePaths(adr.Globs)
	if adr.Supersedes != "" {
		if norm, err := model.NormalizeADRID(adr.Supersedes); err == nil {
			adr.Supersedes = norm
		}
	}
	if adr.SupersededBy != "" {
		if norm, err := model.NormalizeADRID(adr.SupersededBy); err == nil {
			adr.SupersededBy = norm
		}
	}
	adr.Body = body
	adr.Path = path
	return &adr, true, nil
}

var adrFileNumPattern = regexp.MustCompile(`^(\d+)-`)

// NextADRNumber returns the next sequential ADR number by scanning <adr_dir>.
func (s *Store) NextADRNumber() (int, error) {
	paths, err := s.ListADRPaths()
	if err != nil {
		return 0, err
	}
	maxNum := 0
	for _, p := range paths {
		base := filepath.Base(p)
		if m := adrFileNumPattern.FindStringSubmatch(base); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n > maxNum {
				maxNum = n
			}
		}
		if adr, ok, err := ReadADR(p); err == nil && ok {
			if n, ok2 := model.ParseADRNumber(adr.ID); ok2 && n > maxNum {
				maxNum = n
			}
		}
	}
	return maxNum + 1, nil
}

// FindADR loads an ADR by ID (accepts ADR-0001, adr-1, 1) from <adr_dir>.
func (s *Store) FindADR(rawID string) (*model.ADR, error) {
	normID, err := model.NormalizeADRID(rawID)
	if err != nil {
		return nil, err
	}
	paths, err := s.ListADRPaths()
	if err != nil {
		return nil, err
	}
	var allIDs []string
	for _, p := range paths {
		adr, ok, err := ReadADR(p)
		if err != nil || !ok {
			continue
		}
		if adr.ID == normID {
			return adr, nil
		}
		allIDs = append(allIDs, adr.ID)
	}
	if closest := model.ClosestMatch(normID, allIDs, 2); closest != "" {
		return nil, model.ErrNotFound("ADR %q not found. Did you mean %q? Run 'pb adr list' to see existing ADRs.", normID, closest)
	}
	return nil, model.ErrNotFound("ADR %q not found. Run 'pb adr list' to see existing ADRs.", normID)
}

// WriteADR writes an ADR atomically. If adr.Path is set, updates that file;
// otherwise creates <adr_dir>/<NNNN>-<slug>.md.
func (s *Store) WriteADR(adr *model.ADR) error {
	normID, err := model.NormalizeADRID(adr.ID)
	if err != nil {
		return err
	}
	adr.ID = normID
	adr.Tags = model.DedupeStrings(adr.Tags)
	adr.Globs = model.NormalizePaths(adr.Globs)
	if err := adr.Validate(); err != nil {
		return err
	}
	data, err := MarshalFrontmatter(adr, adr.Body)
	if err != nil {
		return err
	}
	path := adr.Path
	if path == "" {
		num, _ := model.ParseADRNumber(adr.ID)
		slug := model.Slugify(adr.Title)
		path = filepath.Join(s.ADRDir(), fmt.Sprintf("%04d-%s.md", num, slug))
	}
	if err := AtomicWriteFile(path, data, 0o644); err != nil {
		return err
	}
	adr.Path = path
	return nil
}

// ReadRule parses a rule Markdown file.
func ReadRule(path string) (*model.Rule, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fm, body, hasFM, err := SplitFrontmatter(raw)
	if err != nil {
		return nil, fmt.Errorf("parse rule %s: %w", path, err)
	}
	if !hasFM {
		return nil, fmt.Errorf("rule file %s missing YAML frontmatter", path)
	}
	var rule model.Rule
	if err := yaml.Unmarshal(fm, &rule); err != nil {
		return nil, fmt.Errorf("unmarshal rule %s: %w", path, err)
	}
	rule.Tags = model.DedupeStrings(rule.Tags)
	rule.Globs = model.NormalizePaths(rule.Globs)
	rule.Body = body
	rule.ByteSize = len(body)
	rule.Path = path
	return &rule, nil
}

// WriteRule writes a rule to .pebble/rules/<key>.md atomically.
func (s *Store) WriteRule(rule *model.Rule) error {
	rule.Tags = model.DedupeStrings(rule.Tags)
	rule.Globs = model.NormalizePaths(rule.Globs)
	if err := rule.Validate(); err != nil {
		return err
	}
	data, err := MarshalFrontmatter(rule, rule.Body)
	if err != nil {
		return err
	}
	path := s.RulePath(rule.Key)
	if err := AtomicWriteFile(path, data, 0o644); err != nil {
		return err
	}
	rule.ByteSize = len(rule.Body)
	rule.Path = path
	return nil
}

// DeleteRule deletes .pebble/rules/<key>.md.
func (s *Store) DeleteRule(key string) error {
	path := s.RulePath(key)
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return model.ErrNotFound("rule %q not found. Run 'pb rule list' to see existing rules.", key)
		}
		return err
	}
	return nil
}

// BuildIssueBody constructs the standard Markdown sections for a new issue.
func BuildIssueBody(desc, acceptance string) string {
	var parts []string
	desc = strings.TrimSpace(desc)
	acceptance = strings.TrimSpace(acceptance)
	if desc != "" {
		parts = append(parts, "## Description\n"+desc)
	}
	if acceptance != "" {
		parts = append(parts, "## Acceptance Criteria\n"+acceptance)
	}
	return strings.Join(parts, "\n\n")
}

// UpdateIssueBody updates ## Description, ## Acceptance Criteria, and/or appends to ## Notes.
func UpdateIssueBody(body, desc, acceptance, note string, now time.Time) string {
	result := strings.ReplaceAll(body, "\r\n", "\n")
	if desc != "" {
		result = upsertSection(result, "Description", strings.TrimSpace(desc))
	}
	if acceptance != "" {
		result = upsertSection(result, "Acceptance Criteria", strings.TrimSpace(acceptance))
	}
	if strings.TrimSpace(note) != "" {
		dateStr := now.UTC().Format("2006-01-02")
		line := fmt.Sprintf("- %s: %s", dateStr, strings.TrimSpace(note))
		result = appendSectionLine(result, "Notes", line)
	}
	return strings.Trim(result, "\n")
}

// BuildADRBody builds the standard ADR sections.
func BuildADRBody(context, decision, alternatives, consequences string) string {
	var sections []string
	if s := strings.TrimSpace(context); s != "" {
		sections = append(sections, "## Context\n"+s)
	}
	if s := strings.TrimSpace(decision); s != "" {
		sections = append(sections, "## Decision\n"+s)
	}
	if s := strings.TrimSpace(alternatives); s != "" {
		sections = append(sections, "## Alternatives Considered\n"+s)
	}
	if s := strings.TrimSpace(consequences); s != "" {
		sections = append(sections, "## Consequences\n"+s)
	}
	return strings.Join(sections, "\n\n")
}

func upsertSection(body, heading, content string) string {
	header := "## " + heading
	lines := strings.Split(body, "\n")
	start := -1
	end := len(lines)
	for i, l := range lines {
		if strings.TrimSpace(l) == header {
			start = i
			for j := i + 1; j < len(lines); j++ {
				if strings.HasPrefix(lines[j], "## ") {
					end = j
					break
				}
			}
			break
		}
	}
	if start >= 0 {
		var out []string
		out = append(out, lines[:start]...)
		out = append(out, header, content)
		if end < len(lines) {
			out = append(out, "")
			out = append(out, lines[end:]...)
		}
		return strings.Trim(strings.Join(out, "\n"), "\n")
	}
	trimmed := strings.Trim(body, "\n")
	if trimmed == "" {
		return header + "\n" + content
	}
	return trimmed + "\n\n" + header + "\n" + content
}

func appendSectionLine(body, heading, line string) string {
	header := "## " + heading
	lines := strings.Split(body, "\n")
	start := -1
	end := len(lines)
	for i, l := range lines {
		if strings.TrimSpace(l) == header {
			start = i
			for j := i + 1; j < len(lines); j++ {
				if strings.HasPrefix(lines[j], "## ") {
					end = j
					break
				}
			}
			break
		}
	}
	if start >= 0 {
		insertAt := end
		for insertAt > start+1 && strings.TrimSpace(lines[insertAt-1]) == "" {
			insertAt--
		}
		var out []string
		out = append(out, lines[:insertAt]...)
		out = append(out, line)
		if insertAt < len(lines) {
			out = append(out, lines[insertAt:]...)
		}
		return strings.Trim(strings.Join(out, "\n"), "\n")
	}
	trimmed := strings.Trim(body, "\n")
	if trimmed == "" {
		return header + "\n" + line
	}
	return trimmed + "\n\n" + header + "\n" + line
}
