package render

import (
	"fmt"
	"strings"

	"github.com/zulandar/pebble/internal/model"
)

// RenderIssueContextBundle renders a single-call issue context bundle for human/agent reading.
func RenderIssueContextBundle(b *model.IssueContextBundle, full bool, maxTokens int) string {
	if b == nil || b.Issue == nil {
		return "No issue context.\n"
	}
	var sb strings.Builder
	iss := b.Issue
	fmt.Fprintf(&sb, "%s  [%s]  P%d  %s", iss.ID, iss.Status, iss.Priority, iss.Type)
	if iss.AssignedRole != "" {
		fmt.Fprintf(&sb, "  role=%s", iss.AssignedRole)
	}
	if iss.MaxTurns > 0 {
		fmt.Fprintf(&sb, "  turns=%d/%d", iss.TurnCount, iss.MaxTurns)
	}
	sb.WriteByte('\n')
	fmt.Fprintf(&sb, "Title: %s\n", iss.Title)
	if iss.ActiveHeadSHA != "" {
		fmt.Fprintf(&sb, "Active HEAD SHA: %s\n", iss.ActiveHeadSHA)
	}
	if iss.PRBranch != "" {
		fmt.Fprintf(&sb, "PR Branch: %s", iss.PRBranch)
		if iss.ForgejoPRNumber > 0 {
			fmt.Fprintf(&sb, " (#%d)", iss.ForgejoPRNumber)
		}
		sb.WriteByte('\n')
	}
	if iss.Body != "" {
		sb.WriteByte('\n')
		sb.WriteString(iss.Body)
		sb.WriteByte('\n')
	}

	if len(b.ADRs) > 0 {
		sb.WriteString("\nActive ADRs:\n")
		for _, a := range b.ADRs {
			scope := ""
			if a.Global {
				scope = " [global]"
			}
			fmt.Fprintf(&sb, "- %s [%s]%s: %s\n", a.ID, a.Status, scope, a.Title)
			if full && a.Body != "" {
				for _, line := range strings.Split(a.Body, "\n") {
					fmt.Fprintf(&sb, "  %s\n", line)
				}
			} else if sum := a.DecisionSummary(); sum != "" {
				fmt.Fprintf(&sb, "  Decision: %s\n", sum)
			}
		}
	}

	if len(b.Rules) > 0 {
		sb.WriteString("\nActive Rules:\n")
		for _, r := range b.Rules {
			scope := ""
			if r.Global {
				scope = " [global]"
			}
			fmt.Fprintf(&sb, "- %s%s: %s\n", r.Key, scope, r.Title)
			if r.Body != "" {
				for _, line := range strings.Split(r.Body, "\n") {
					fmt.Fprintf(&sb, "  %s\n", line)
				}
			}
		}
	}

	if len(b.ProposedADRs) > 0 || len(b.ProposedRules) > 0 {
		sb.WriteString("\nPR-Staged Proposed Knowledge (this issue):\n")
		for _, a := range b.ProposedADRs {
			fmt.Fprintf(&sb, "- [proposed ADR] %s: %s\n", a.ID, a.Title)
			if sum := a.DecisionSummary(); sum != "" {
				fmt.Fprintf(&sb, "  Decision: %s\n", sum)
			}
		}
		for _, r := range b.ProposedRules {
			fmt.Fprintf(&sb, "- [proposed rule] %s: %s\n", r.Key, r.Title)
			if r.Body != "" {
				for _, line := range strings.Split(r.Body, "\n") {
					fmt.Fprintf(&sb, "  %s\n", line)
				}
			}
		}
	}

	if b.LatestTurn != nil {
		t := b.LatestTurn
		fmt.Fprintf(&sb, "\nLatest Turn: #%d (%s / %s / %s)", t.TurnNumber, t.AgentRole, t.CLIRunner, t.EffortLevel)
		if t.Outcome != "" {
			fmt.Fprintf(&sb, " outcome=%s", t.Outcome)
		}
		if t.HeadSHA != nil && *t.HeadSHA != "" {
			fmt.Fprintf(&sb, " sha=%s", *t.HeadSHA)
		}
		sb.WriteByte('\n')
	}

	if len(b.ReviewFindings) > 0 {
		sb.WriteString("\nConsolidated Review Findings (latest turn):\n")
		for _, f := range b.ReviewFindings {
			loc := f.File
			if loc != "" && f.Line > 0 {
				loc = fmt.Sprintf("%s:%d", loc, f.Line)
			}
			sev := f.Severity
			if sev == "" {
				sev = "info"
			}
			fmt.Fprintf(&sb, "- [%s]", sev)
			if loc != "" {
				fmt.Fprintf(&sb, " %s:", loc)
			}
			fmt.Fprintf(&sb, " %s", f.Message)
			if len(f.Reviewers) > 0 {
				fmt.Fprintf(&sb, " (reviewers: %s)", strings.Join(f.Reviewers, ", "))
			}
			sb.WriteByte('\n')
			if f.Suggestion != "" {
				fmt.Fprintf(&sb, "  Suggestion: %s\n", f.Suggestion)
			}
		}
	}

	return TruncateToTokens(sb.String(), maxTokens)
}
