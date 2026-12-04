package model

import (
	"encoding/json"
	"strings"
)

// DefaultMaxTurns is the hard per-issue turn ceiling enforced by PostgreSQL orchestration.
const DefaultMaxTurns = 5

// CLI runner values for issue_turns.
const (
	RunnerClaude = "claude"
	RunnerCodex  = "codex"
	RunnerGemini = "gemini"
)

// Effort level values for issue_turns.
const (
	EffortLow    = "low"
	EffortMedium = "medium"
	EffortHigh   = "high"
	EffortMax    = "max"
)

// Turn outcome values.
const (
	OutcomeInReview  = "in_review"
	OutcomeCompleted = "completed"
	OutcomeFailed    = "failed"
	OutcomeAborted   = "aborted"
	OutcomeTimedOut  = "timed_out"
	OutcomeBlocked   = "blocked"
	OutcomeNeedsHuman = "needs_human"
)

// Review verdict values for issue_reviews.
const (
	VerdictApproved         = "approved"
	VerdictChangesRequested = "changes_requested"
	VerdictComment          = "comment"
)

// DefaultRequiredReviewers are the default parallel review roles required for sign-off.
var DefaultRequiredReviewers = []string{"svc-security", "svc-qa"}

func ValidCLIRunner(r string) bool {
	switch r {
	case RunnerClaude, RunnerCodex, RunnerGemini:
		return true
	}
	return false
}

func ValidEffortLevel(e string) bool {
	switch e {
	case EffortLow, EffortMedium, EffortHigh, EffortMax:
		return true
	}
	return false
}

func ValidReviewVerdict(v string) bool {
	switch v {
	case VerdictApproved, VerdictChangesRequested, VerdictComment:
		return true
	}
	return false
}

// Project represents a multi-project namespace in the PostgreSQL backend.
type Project struct {
	ID                int64    `json:"id"`
	Slug              string   `json:"slug"`
	RepoURL           string   `json:"repo_url,omitempty"`
	DefaultBranch     string   `json:"default_branch"`
	RequiredReviewers []string `json:"required_reviewers"`
	CreatedAt         string   `json:"created_at"`
	UpdatedAt         string   `json:"updated_at"`
}

// IssueTurn records a single autonomous agent execution turn against an issue.
type IssueTurn struct {
	ID              int64           `json:"id"`
	IssueID         int64           `json:"issue_id,omitempty"`
	IssueKey        string          `json:"issue_key"`
	TurnNumber      int             `json:"turn_number"`
	AgentRole       string          `json:"agent_role"`
	LinuxUser       string          `json:"linux_user"`
	CLIRunner       string          `json:"cli_runner"`
	ModelID         string          `json:"model_id,omitempty"`
	EffortLevel     string          `json:"effort_level"`
	DecisionPayload json.RawMessage `json:"decision_payload,omitempty"`
	SessionID       string          `json:"session_id,omitempty"`
	LogPath         string          `json:"log_path,omitempty"`
	CostUSD         float64         `json:"cost_usd,omitempty"`
	BaseSHA         string          `json:"base_sha,omitempty"`
	HeadSHA         *string         `json:"head_sha"`
	Outcome         string          `json:"outcome,omitempty"`
	StartedAt       string          `json:"started_at"`
	CompletedAt     *string         `json:"completed_at"`
}

// IssueReview records a reviewer verdict for a specific (issue, turn, head_sha, reviewer_role).
type IssueReview struct {
	ID           int64           `json:"id"`
	IssueID      int64           `json:"issue_id,omitempty"`
	IssueKey     string          `json:"issue_key"`
	TurnNumber   int             `json:"turn_number"`
	PRNumber     int             `json:"pr_number,omitempty"`
	HeadSHA      string          `json:"head_sha"`
	ReviewerRole string          `json:"reviewer_role"`
	LinuxUser    string          `json:"linux_user"`
	Verdict      string          `json:"verdict"`
	Summary      string          `json:"summary,omitempty"`
	Findings     json.RawMessage `json:"findings,omitempty"`
	SessionID    string          `json:"session_id,omitempty"`
	LogPath      string          `json:"log_path,omitempty"`
	CostUSD      float64         `json:"cost_usd,omitempty"`
	CreatedAt    string          `json:"created_at"`
}

// ReviewFinding represents a normalized review finding for deduplication in context bundles.
type ReviewFinding struct {
	Severity     string   `json:"severity,omitempty"`
	Category     string   `json:"category,omitempty"`
	File         string   `json:"file,omitempty"`
	Line         int      `json:"line,omitempty"`
	Message      string   `json:"message"`
	Suggestion   string   `json:"suggestion,omitempty"`
	Reviewers    []string `json:"reviewers,omitempty"`
	ReviewerRole string   `json:"reviewer_role,omitempty"`
}

// StartTurnRequest carries inputs for starting a new turn on an issue.
type StartTurnRequest struct {
	IssueKey        string
	AgentRole       string
	LinuxUser       string
	CLIRunner       string
	ModelID         string
	EffortLevel     string
	DecisionPayload json.RawMessage
	SessionID       string
	LogPath         string
	BaseSHA         string
	PRNumber        int
	PRBranch        string
	BaseBranch      string
}

// CompleteTurnRequest carries inputs for completing an in-progress turn.
type CompleteTurnRequest struct {
	IssueKey        string
	TurnNumber      int
	HeadSHA         string
	Outcome         string
	CostUSD         float64
	SessionID       string
	LogPath         string
	DecisionPayload json.RawMessage
	PRNumber        int
	PRBranch        string
}

// SubmitReviewRequest carries inputs for submitting a reviewer verdict.
type SubmitReviewRequest struct {
	IssueKey     string
	TurnNumber   int
	PRNumber     int
	HeadSHA      string
	ReviewerRole string
	LinuxUser    string
	Verdict      string
	Summary      string
	Findings     json.RawMessage
	SessionID    string
	LogPath      string
	CostUSD      float64
}

// ReviewBarrierResult reports parallel fan-in barrier status for an issue commit SHA.
type ReviewBarrierResult struct {
	IssueKey           string          `json:"issue_key"`
	TurnNumber         int             `json:"turn_number"`
	HeadSHA            string          `json:"head_sha"`
	ActiveHeadSHA      string          `json:"active_head_sha,omitempty"`
	IsActiveSHA        bool            `json:"is_active_sha"`
	RequiredReviewers  []string        `json:"required_reviewers"`
	SubmittedReviewers []string        `json:"submitted_reviewers"`
	MissingReviewers   []string        `json:"missing_reviewers"`
	Complete           bool            `json:"complete"`
	Outcome            string          `json:"outcome"` // "pending" | "approved" | "changes_requested"
	Reviews            []*IssueReview  `json:"reviews,omitempty"`
	Findings           []ReviewFinding `json:"findings,omitempty"`
}

// ClaimIssueResult is the frozen `--json` envelope for `pb issue claim --json`.
// On an empty queue, exits 0 with {"claimed": false, "issue": null}.
type ClaimIssueResult struct {
	Claimed bool   `json:"claimed"`
	Issue   *Issue `json:"issue"`
}

// RecoverIssueRequest carries inputs for recovering an orphaned claim or mid-turn crashed issue.
type RecoverIssueRequest struct {
	IssueKey string
	Reason   string
	Outcome  string // "aborted" (default) | "timed_out" | "failed"
	LogPath  string
}

// RecoverIssueResult reports the outcome of `pb issue recover`.
type RecoverIssueResult struct {
	Issue          *Issue     `json:"issue"`
	RecoveredTurn  *IssueTurn `json:"recovered_turn"`
	Mode           string     `json:"mode"` // "pre_turn" | "mid_turn"
	PreviousStatus string     `json:"previous_status"`
	NewStatus      string     `json:"new_status"`
	Reason         string     `json:"reason"`
}

// SignoffRequest carries inputs for transactional merger sign-off.
type SignoffRequest struct {
	IssueKey string
	MergeSHA string
	Reason   string
}

// SignoffResult reports the signed-off issue and any atomically promoted proposed rules/ADRs.
type SignoffResult struct {
	Issue         *Issue   `json:"issue"`
	PromotedRules []string `json:"promoted_rules,omitempty"`
	PromotedADRs  []string `json:"promoted_adrs,omitempty"`
}

// IssueContextBundle is the single-call context payload for stateless headless agents (`pb context <issue-key>`).
type IssueContextBundle struct {
	Issue          *Issue          `json:"issue"`
	Rules          []*Rule         `json:"rules,omitempty"`
	ADRs           []*ADR          `json:"adrs,omitempty"`
	ProposedRules  []*Rule         `json:"proposed_rules,omitempty"`
	ProposedADRs   []*ADR          `json:"proposed_adrs,omitempty"`
	LatestTurn     *IssueTurn      `json:"latest_turn,omitempty"`
	LatestReviews  []*IssueReview  `json:"latest_reviews,omitempty"`
	ReviewFindings []ReviewFinding `json:"review_findings,omitempty"`
}

// Event represents a lightweight state-change notification emitted via pg_notify('pebble_events', ...).
type Event struct {
	Type       string `json:"type"`
	Project    string `json:"project,omitempty"`
	IssueKey   string `json:"issue_key,omitempty"`
	Status     string `json:"status,omitempty"`
	TurnNumber int    `json:"turn_number,omitempty"`
	HeadSHA    string `json:"head_sha,omitempty"`
	Actor      string `json:"actor,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
	Timestamp  string `json:"timestamp"`
}

// ConsolidateFindings parses findings JSON arrays across multiple reviews and deduplicates identical findings,
// merging reviewer attribution so stateless fix agents receive clean, non-redundant feedback.
func ConsolidateFindings(reviews []*IssueReview) []ReviewFinding {
	type dedupeKey struct {
		file    string
		line    int
		message string
	}
	index := make(map[dedupeKey]int)
	var out []ReviewFinding

	for _, rev := range reviews {
		if len(rev.Findings) == 0 {
			continue
		}
		var parsed []ReviewFinding
		if err := json.Unmarshal(rev.Findings, &parsed); err != nil {
			// Also support string array fallback.
			var msgs []string
			if err2 := json.Unmarshal(rev.Findings, &msgs); err2 == nil {
				for _, m := range msgs {
					m = strings.TrimSpace(m)
					if m != "" {
						parsed = append(parsed, ReviewFinding{Message: m})
					}
				}
			}
		}
		for _, f := range parsed {
			f.File = NormalizePath(f.File)
			f.Message = strings.TrimSpace(f.Message)
			if f.Message == "" {
				continue
			}
			role := strings.TrimSpace(rev.ReviewerRole)
			if role == "" {
				role = strings.TrimSpace(f.ReviewerRole)
			}
			key := dedupeKey{
				file:    strings.ToLower(f.File),
				line:    f.Line,
				message: strings.ToLower(f.Message),
			}
			if idx, ok := index[key]; ok {
				if role != "" {
					out[idx].Reviewers = DedupeStrings(append(out[idx].Reviewers, role))
				}
				if out[idx].Severity == "" && f.Severity != "" {
					out[idx].Severity = f.Severity
				}
				if out[idx].Suggestion == "" && f.Suggestion != "" {
					out[idx].Suggestion = f.Suggestion
				}
				continue
			}
			if role != "" {
				f.Reviewers = []string{role}
			}
			f.ReviewerRole = ""
			index[key] = len(out)
			out = append(out, f)
		}
	}
	return out
}
