package model

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Backend names.
const (
	BackendMarkdown = "markdown"
	BackendPostgres = "postgres"
)

// Issue status values.
const (
	StatusDraft            = "draft"
	StatusOpen             = "open"
	StatusTriaged          = "triaged"
	StatusInProgress       = "in_progress"
	StatusInReview         = "in_review"
	StatusChangesRequested = "changes_requested"
	StatusApproved         = "approved"
	StatusSignedOff        = "signed_off"
	StatusBlocked          = "blocked"
	StatusNeedsHuman       = "needs_human"
	StatusClosed           = "closed"
	StatusDeferred         = "deferred"
)

// Issue type values.
const (
	TypeTask    = "task"
	TypeBug     = "bug"
	TypeFeature = "feature"
	TypeEpic    = "epic"
	TypeChore   = "chore"
)

// ADR status values.
const (
	ADRProposed   = "proposed"
	ADRAccepted   = "accepted"
	ADRActive     = "active"
	ADRDeprecated = "deprecated"
	ADRSuperseded = "superseded"
	ADRRejected   = "rejected"
)

// Rule status values.
const (
	RuleProposed   = "proposed"
	RuleActive     = "active"
	RuleSuperseded = "superseded"
	RuleDeprecated = "deprecated"
	RuleRejected   = "rejected"
)

// DefaultShowContextTokens is the default knowledge-section token cap for `pb show` and `pb next`.
const DefaultShowContextTokens = 800

// Config represents .pebble/config.yaml.
type Config struct {
	Prefix          string `yaml:"prefix" json:"prefix"`
	ADRDir          string `yaml:"adr_dir" json:"adr_dir"`
	DefaultLeaseTTL string `yaml:"default_lease_ttl" json:"default_lease_ttl"`
	TokenBudget     int    `yaml:"token_budget" json:"token_budget"`
	Backend         string `yaml:"backend,omitempty" json:"backend,omitempty"`
	DatabaseURL     string `yaml:"database_url,omitempty" json:"database_url,omitempty"`
	Project         string `yaml:"project,omitempty" json:"project,omitempty"`
}

func DefaultConfig(prefix, adrDir string) Config {
	if prefix == "" {
		prefix = "pb"
	}
	if adrDir == "" {
		adrDir = "docs/adr"
	}
	return Config{
		Prefix:          prefix,
		ADRDir:          NormalizePath(adrDir),
		DefaultLeaseTTL: "2h",
		TokenBudget:     DefaultShowContextTokens,
	}
}

func (c Config) LeaseTTL() time.Duration {
	if c.DefaultLeaseTTL == "" {
		return 2 * time.Hour
	}
	d, err := time.ParseDuration(c.DefaultLeaseTTL)
	if err != nil || d <= 0 {
		return 2 * time.Hour
	}
	return d
}

// Issue represents a Pebble issue stored in .pebble/issues/<id>.md.
type Issue struct {
	ID             string   `yaml:"id" json:"id"`
	Title          string   `yaml:"title" json:"title"`
	Status         string   `yaml:"status" json:"status"`
	Type           string   `yaml:"type" json:"type"`
	Priority       int      `yaml:"priority" json:"priority"`
	Parent         string   `yaml:"parent,omitempty" json:"parent,omitempty"`
	BlockedBy      []string `yaml:"blocked_by,omitempty" json:"blocked_by,omitempty"`
	DiscoveredFrom string   `yaml:"discovered_from,omitempty" json:"discovered_from,omitempty"`
	ADRs           []string `yaml:"adrs,omitempty" json:"adrs,omitempty"`
	Labels         []string `yaml:"labels,omitempty" json:"labels,omitempty"`
	Files          []string `yaml:"files,omitempty" json:"files,omitempty"`
	Verify         []string `yaml:"verify,omitempty" json:"verify,omitempty"`
	Owner          string   `yaml:"owner,omitempty" json:"owner,omitempty"`
	LeaseUntil     string   `yaml:"lease_until,omitempty" json:"lease_until,omitempty"`
	DeferUntil     string   `yaml:"defer_until,omitempty" json:"defer_until,omitempty"`
	CreatedAt      string   `yaml:"created_at" json:"created_at"`
	UpdatedAt      string   `yaml:"updated_at" json:"updated_at"`
	ClosedAt       string   `yaml:"closed_at,omitempty" json:"closed_at,omitempty"`
	CloseReason    string   `yaml:"close_reason,omitempty" json:"close_reason,omitempty"`
	VerifiedCommit string   `yaml:"verified_commit,omitempty" json:"verified_commit,omitempty"`

	// Multi-project orchestration metadata (primarily used by the PostgreSQL backend).
	AssignedRole            string `yaml:"assigned_role,omitempty" json:"assigned_role,omitempty"`
	TurnCount               int    `yaml:"turn_count,omitempty" json:"turn_count,omitempty"`
	MaxTurns                int    `yaml:"max_turns,omitempty" json:"max_turns,omitempty"`
	ForgejoPRNumber         int    `yaml:"forgejo_pr_number,omitempty" json:"forgejo_pr_number,omitempty"`
	ForgejoIssueNumber      int    `yaml:"forgejo_issue_number,omitempty" json:"forgejo_issue_number,omitempty"`
	ForgejoCommentWatermark int64  `yaml:"forgejo_comment_watermark,omitempty" json:"forgejo_comment_watermark,omitempty"`
	PRBranch                string `yaml:"pr_branch,omitempty" json:"pr_branch,omitempty"`
	BaseBranch              string `yaml:"base_branch,omitempty" json:"base_branch,omitempty"`
	ActiveHeadSHA           string `yaml:"active_head_sha,omitempty" json:"active_head_sha,omitempty"`

	Body string `yaml:"-" json:"body,omitempty"`
	Path string `yaml:"-" json:"-"`
}

// ADR represents an Architecture Decision Record stored in <adr_dir>/NNNN-slug.md.
type ADR struct {
	ID           string   `yaml:"id" json:"id"`
	Title        string   `yaml:"title" json:"title"`
	Status       string   `yaml:"status" json:"status"`
	Tags         []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	Globs        []string `yaml:"globs,omitempty" json:"globs,omitempty"`
	Supersedes   string   `yaml:"supersedes,omitempty" json:"supersedes,omitempty"`
	SupersededBy string   `yaml:"superseded_by,omitempty" json:"superseded_by,omitempty"`
	SourceIssue  string   `yaml:"source_issue,omitempty" json:"source_issue,omitempty"`
	Summary      string   `yaml:"summary,omitempty" json:"summary,omitempty"`
	RejectReason string   `yaml:"reject_reason,omitempty" json:"reject_reason,omitempty"`
	CreatedAt    string   `yaml:"created_at" json:"created_at"`
	UpdatedAt    string   `yaml:"updated_at" json:"updated_at"`
	DecidedAt    string   `yaml:"decided_at,omitempty" json:"decided_at,omitempty"`
	PRNumber     int      `yaml:"pr_number,omitempty" json:"pr_number,omitempty"`
	Global       bool     `yaml:"global,omitempty" json:"global,omitempty"`

	Body string `yaml:"-" json:"body,omitempty"`
	Path string `yaml:"-" json:"-"`
}

// Rule represents a lightweight scoped invariant stored in .pebble/rules/<key>.md.
type Rule struct {
	Key          string   `yaml:"key" json:"key"`
	Title        string   `yaml:"title" json:"title"`
	Status       string   `yaml:"status" json:"status"`
	Tags         []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	Globs        []string `yaml:"globs,omitempty" json:"globs,omitempty"`
	SupersededBy string   `yaml:"superseded_by,omitempty" json:"superseded_by,omitempty"`
	SourceIssue  string   `yaml:"source_issue,omitempty" json:"source_issue,omitempty"`
	UpdatedAt    string   `yaml:"updated_at" json:"updated_at"`
	PRNumber     int      `yaml:"pr_number,omitempty" json:"pr_number,omitempty"`
	Global       bool     `yaml:"global,omitempty" json:"global,omitempty"`

	Body     string `yaml:"-" json:"body,omitempty"`
	ByteSize int    `yaml:"-" json:"byte_size,omitempty"`
	Path     string `yaml:"-" json:"-"`
}

// BatchSpec represents YAML/JSON input to `pb batch`.
type BatchSpec struct {
	Create []BatchCreateItem `yaml:"create" json:"create"`
	Update []BatchUpdateItem `yaml:"update" json:"update"`
}

// BatchCreateItem defines one issue to create in a batch.
type BatchCreateItem struct {
	Ref            string   `yaml:"ref" json:"ref"`
	Title          string   `yaml:"title" json:"title"`
	Type           string   `yaml:"type" json:"type"`
	Priority       *int     `yaml:"priority" json:"priority"`
	Status         string   `yaml:"status" json:"status"`
	Parent         string   `yaml:"parent" json:"parent"`
	BlockedBy      []string `yaml:"blocked_by" json:"blocked_by"`
	DiscoveredFrom string   `yaml:"discovered_from" json:"discovered_from"`
	ADRs           []string `yaml:"adrs" json:"adrs"`
	Labels         []string `yaml:"labels" json:"labels"`
	Files          []string `yaml:"files" json:"files"`
	Verify         []string `yaml:"verify" json:"verify"`
	DeferUntil     string   `yaml:"defer_until" json:"defer_until"`
	Description    string   `yaml:"desc" json:"desc"`
	Acceptance     string   `yaml:"acceptance" json:"acceptance"`
	Body           string   `yaml:"body" json:"body"`
}

// BatchUpdateItem defines one issue update in a batch.
type BatchUpdateItem struct {
	ID          string   `yaml:"id" json:"id"`
	Title       string   `yaml:"title" json:"title"`
	Status      string   `yaml:"status" json:"status"`
	Priority    *int     `yaml:"priority" json:"priority"`
	DeferUntil  *string  `yaml:"defer_until" json:"defer_until"`
	AddLabels   []string `yaml:"add_labels" json:"add_labels"`
	RmLabels    []string `yaml:"rm_labels" json:"rm_labels"`
	AddBlockers []string `yaml:"add_blockers" json:"add_blockers"`
	RmBlockers  []string `yaml:"rm_blockers" json:"rm_blockers"`
	AddADRs     []string `yaml:"add_adrs" json:"add_adrs"`
	RmADRs      []string `yaml:"rm_adrs" json:"rm_adrs"`
	AddFiles    []string `yaml:"add_files" json:"add_files"`
	AddVerify   []string `yaml:"add_verify" json:"add_verify"`
	Note        string   `yaml:"note" json:"note"`
}

func ValidIssueStatus(s string) bool {
	switch s {
	case StatusDraft, StatusOpen, StatusTriaged, StatusInProgress, StatusInReview,
		StatusChangesRequested, StatusApproved, StatusSignedOff,
		StatusBlocked, StatusNeedsHuman, StatusClosed, StatusDeferred:
		return true
	}
	return false
}

// IsTerminalIssueStatus reports whether an issue is completed (closed or signed_off).
func IsTerminalIssueStatus(s string) bool {
	return s == StatusClosed || s == StatusSignedOff
}

func ValidIssueType(t string) bool {
	switch t {
	case TypeTask, TypeBug, TypeFeature, TypeEpic, TypeChore:
		return true
	}
	return false
}

func ValidADRStatus(s string) bool {
	switch s {
	case ADRProposed, ADRAccepted, ADRActive, ADRDeprecated, ADRSuperseded, ADRRejected:
		return true
	}
	return false
}

// IsActiveADRStatus reports whether an ADR is active/ratified (accepted in Markdown or active in Postgres).
func IsActiveADRStatus(s string) bool {
	return s == ADRAccepted || s == ADRActive
}

func ValidRuleStatus(s string) bool {
	switch s {
	case RuleProposed, RuleActive, RuleSuperseded, RuleDeprecated, RuleRejected:
		return true
	}
	return false
}

func (i *Issue) Validate() error {
	if strings.TrimSpace(i.ID) == "" {
		return ErrValidation("issue id is required")
	}
	if strings.TrimSpace(i.Title) == "" {
		return ErrValidation("issue title is required")
	}
	if !ValidIssueStatus(i.Status) {
		return ErrValidation("invalid issue status %q", i.Status)
	}
	if !ValidIssueType(i.Type) {
		return ErrValidation("invalid issue type %q (must be task, bug, feature, epic, or chore)", i.Type)
	}
	if i.Priority < 0 || i.Priority > 4 {
		return ErrValidation("invalid priority %d (must be between 0 and 4)", i.Priority)
	}
	return nil
}

func (a *ADR) Validate() error {
	if strings.TrimSpace(a.ID) == "" {
		return ErrValidation("ADR id is required")
	}
	if strings.TrimSpace(a.Title) == "" {
		return ErrValidation("ADR title is required")
	}
	if !ValidADRStatus(a.Status) {
		return ErrValidation("invalid ADR status %q (must be proposed, accepted, deprecated, superseded, or rejected)", a.Status)
	}
	return nil
}

var ruleKeyRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func ValidateRuleKey(key string) error {
	if !ruleKeyRegex.MatchString(key) {
		return ErrValidation("invalid rule key %q (must be lowercase alphanumeric with hyphens or underscores, starting with a-z or 0-9)", key)
	}
	return nil
}

func (r *Rule) Validate() error {
	if err := ValidateRuleKey(r.Key); err != nil {
		return err
	}
	if strings.TrimSpace(r.Title) == "" {
		return ErrValidation("rule title is required")
	}
	if !ValidRuleStatus(r.Status) {
		return ErrValidation("invalid rule status %q (must be active, superseded, or deprecated)", r.Status)
	}
	return nil
}

// NormalizePath converts Windows backslashes to forward slashes and cleans leading "./".
func NormalizePath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.ReplaceAll(p, "\\", "/")
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	return p
}

// NormalizePaths normalizes and deduplicates a slice of paths/globs while preserving order.
func NormalizePaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		n := NormalizePath(p)
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// IsActiveFileLockStatus reports whether an issue in this status holds an active
// unmerged branch/PR whose declared files should not be edited concurrently by
// another builder in the same project.
func IsActiveFileLockStatus(status string) bool {
	switch status {
	case StatusInProgress, StatusInReview, StatusApproved:
		return true
	default:
		return false
	}
}

func cleanOverlapPath(p string) string {
	n := NormalizePath(p)
	for {
		switch {
		case strings.HasSuffix(n, "/**"):
			n = strings.TrimSuffix(n, "/**")
		case strings.HasSuffix(n, "/*"):
			n = strings.TrimSuffix(n, "/*")
		case strings.HasSuffix(n, "/"):
			n = strings.TrimSuffix(n, "/")
		default:
			goto done
		}
	}
done:
	if n == "" || n == "." || n == "*" || n == "**" {
		return ""
	}
	return n
}

// PathsOverlap reports whether two normalized repository paths or directory scopes
// refer to the same file or one contains the other as a directory prefix.
func PathsOverlap(a, b string) bool {
	pa := cleanOverlapPath(a)
	pb := cleanOverlapPath(b)
	if pa == "" || pb == "" {
		return false
	}
	if pa == pb {
		return true
	}
	return strings.HasPrefix(pa, pb+"/") || strings.HasPrefix(pb, pa+"/")
}

// FilesOverlap reports whether any path/scope in a overlaps any path/scope in b.
// Empty slices never overlap.
func FilesOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for _, pa := range a {
		for _, pb := range b {
			if PathsOverlap(pa, pb) {
				return true
			}
		}
	}
	return false
}

// DedupeStrings trims and deduplicates strings while preserving order.
func DedupeStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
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

var adrIDPattern = regexp.MustCompile(`^(?:(?i)adr[-_]?)?(\d+)$`)

// NormalizeADRID accepts "ADR-0001", "adr-1", "0001", "1" and returns "ADR-0001".
func NormalizeADRID(input string) (string, error) {
	s := strings.TrimSpace(input)
	m := adrIDPattern.FindStringSubmatch(s)
	if m == nil {
		return "", ErrValidation("invalid ADR ID %q (expected format like ADR-0001, adr-1, or 1)", input)
	}
	num, err := strconv.Atoi(m[1])
	if err != nil || num <= 0 {
		return "", ErrValidation("invalid ADR number in %q", input)
	}
	return fmt.Sprintf("ADR-%04d", num), nil
}

// ParseADRNumber extracts the numeric sequence from a normalized or raw ADR ID.
func ParseADRNumber(input string) (int, bool) {
	s := strings.TrimSpace(input)
	m := adrIDPattern.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	num, err := strconv.Atoi(m[1])
	if err != nil || num <= 0 {
		return 0, false
	}
	return num, true
}

// IsADRID reports whether s looks like an explicit ADR identifier (e.g. ADR-0001 or adr-2).
func IsADRID(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(strings.ToUpper(s), "ADR-") && adrIDPattern.MatchString(s)
}

var nonSlugChars = regexp.MustCompile(`[^a-z0-9]+`)

// Slugify converts a title into a clean lowercase hyphenated slug.
func Slugify(title string) string {
	s := strings.ToLower(strings.TrimSpace(title))
	s = nonSlugChars.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 60 {
		s = strings.TrimRight(s[:60], "-")
	}
	if s == "" {
		return "untitled"
	}
	return s
}

// FormatTimeUTC formats a time in canonical RFC3339 UTC.
func FormatTimeUTC(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format(time.RFC3339)
}

// ParseTimeFlexible parses RFC3339, RFC3339Nano, or YYYY-MM-DD (UTC midnight).
func ParseTimeFlexible(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, ErrValidation("invalid timestamp %q (expected RFC3339 or YYYY-MM-DD)", s)
}

// IsLeaseExpired returns true if the issue has a lease_until timestamp that is at or before now.
func (i *Issue) IsLeaseExpired(now time.Time) bool {
	if i.Status != StatusInProgress {
		return false
	}
	if strings.TrimSpace(i.LeaseUntil) == "" {
		return false
	}
	t, err := ParseTimeFlexible(i.LeaseUntil)
	if err != nil {
		return false
	}
	return !now.Before(t)
}

// IsDeferredFuture returns true if defer_until is set and strictly in the future relative to now.
func (i *Issue) IsDeferredFuture(now time.Time) bool {
	if strings.TrimSpace(i.DeferUntil) == "" {
		return false
	}
	t, err := ParseTimeFlexible(i.DeferUntil)
	if err != nil {
		return false
	}
	return now.Before(t)
}

// ExtractSection returns the content under a level-2 Markdown heading (e.g. "## Decision").
func ExtractSection(body, heading string) string {
	target := "## " + strings.ToLower(strings.TrimSpace(heading))
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	start := -1
	end := len(lines)
	for i, l := range lines {
		if strings.ToLower(strings.TrimSpace(l)) == target {
			start = i + 1
			for j := start; j < len(lines); j++ {
				if strings.HasPrefix(strings.TrimSpace(lines[j]), "## ") {
					end = j
					break
				}
			}
			break
		}
	}
	if start < 0 || start >= len(lines) {
		return ""
	}
	return strings.TrimSpace(strings.Join(lines[start:end], "\n"))
}

// DecisionSummary returns the concise Decision summary for an ADR:
// prefers frontmatter `summary`, falls back to the `## Decision` section, then first paragraph.
func (a *ADR) DecisionSummary() string {
	if s := strings.TrimSpace(a.Summary); s != "" {
		return s
	}
	if d := ExtractSection(a.Body, "Decision"); d != "" {
		return d
	}
	body := strings.TrimSpace(strings.ReplaceAll(a.Body, "\r\n", "\n"))
	if body == "" {
		return ""
	}
	if idx := strings.Index(body, "\n\n"); idx > 0 {
		return strings.TrimSpace(body[:idx])
	}
	return body
}

