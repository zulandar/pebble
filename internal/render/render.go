package render

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/zulandar/pebble/internal/graph"
	"github.com/zulandar/pebble/internal/knowledge"
	"github.com/zulandar/pebble/internal/model"
)

// EstimateTokens estimates token count as bytes/4.
func EstimateTokens(s string) int {
	return (len(s) + 3) / 4
}

// TruncateToTokens guarantees len(result) <= maxTokens*4 when maxTokens > 0.
func TruncateToTokens(s string, maxTokens int) string {
	if maxTokens <= 0 {
		return s
	}
	maxBytes := maxTokens * 4
	if len(s) <= maxBytes {
		return s
	}
	suffix := "\n... (truncated)\n"
	if maxBytes <= len(suffix) {
		return s[:maxBytes]
	}
	cut := maxBytes - len(suffix)
	// Prefer cutting at a newline boundary.
	if nl := strings.LastIndexByte(s[:cut], '\n'); nl > 0 {
		return s[:nl] + suffix
	}
	return s[:cut] + suffix
}

// WriteJSON writes strict formatted JSON to w with a trailing newline.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// CompactIssue is the progressive-disclosure JSON representation of an issue.
type CompactIssue struct {
	ID            string   `json:"id"`
	Priority      int      `json:"priority"`
	Type          string   `json:"type"`
	Status        string   `json:"status"`
	Title         string   `json:"title"`
	Parent        string   `json:"parent,omitempty"`
	Labels        []string `json:"labels,omitempty"`
	UnblocksCount int      `json:"unblocks_count"`
}

func ToCompactIssue(iss *model.Issue, unblocks int) CompactIssue {
	return CompactIssue{
		ID:            iss.ID,
		Priority:      iss.Priority,
		Type:          iss.Type,
		Status:        iss.Status,
		Title:         iss.Title,
		Parent:        iss.Parent,
		Labels:        iss.Labels,
		UnblocksCount: unblocks,
	}
}

// CompactIssueLine renders a ~30-40 token single-line summary.
func CompactIssueLine(iss *model.Issue, unblocks int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-12s P%d  %-7s", iss.ID, iss.Priority, iss.Type)
	if unblocks > 0 {
		fmt.Fprintf(&b, " [unblocks:%d]", unblocks)
	}
	b.WriteString("  ")
	b.WriteString(iss.Title)
	if len(iss.Labels) > 0 {
		b.WriteString("  (")
		b.WriteString(strings.Join(iss.Labels, ", "))
		b.WriteByte(')')
	}
	return b.String()
}

// SelectIssueFields projects issues onto requested field names for --fields.
func SelectIssueFields(ranked []graph.RankedIssue, fields []string) []map[string]any {
	out := make([]map[string]any, 0, len(ranked))
	for _, r := range ranked {
		iss := r.Issue
		m := make(map[string]any, len(fields))
		for _, f := range fields {
			key := strings.ToLower(strings.TrimSpace(f))
			switch key {
			case "id":
				m["id"] = iss.ID
			case "title":
				m["title"] = iss.Title
			case "status":
				m["status"] = iss.Status
			case "type":
				m["type"] = iss.Type
			case "priority":
				m["priority"] = iss.Priority
			case "parent":
				m["parent"] = iss.Parent
			case "blocked_by":
				m["blocked_by"] = iss.BlockedBy
			case "discovered_from":
				m["discovered_from"] = iss.DiscoveredFrom
			case "adrs":
				m["adrs"] = iss.ADRs
			case "labels":
				m["labels"] = iss.Labels
			case "files":
				m["files"] = iss.Files
			case "verify":
				m["verify"] = iss.Verify
			case "owner":
				m["owner"] = iss.Owner
			case "lease_until":
				m["lease_until"] = iss.LeaseUntil
			case "defer_until":
				m["defer_until"] = iss.DeferUntil
			case "created_at":
				m["created_at"] = iss.CreatedAt
			case "updated_at":
				m["updated_at"] = iss.UpdatedAt
			case "closed_at":
				m["closed_at"] = iss.ClosedAt
			case "close_reason":
				m["close_reason"] = iss.CloseReason
			case "verified_commit":
				m["verified_commit"] = iss.VerifiedCommit
			case "body":
				m["body"] = iss.Body
			case "unblocks_count":
				m["unblocks_count"] = r.UnblocksCount
			}
		}
		out = append(out, m)
	}
	return out
}

// RenderReadyList renders ready issues in compact text (or full text) within maxTokens.
func RenderReadyList(ranked []graph.RankedIssue, full bool, fields []string, maxTokens int) string {
	if len(ranked) == 0 {
		return "No ready issues.\n"
	}
	var b strings.Builder
	for i, r := range ranked {
		if len(fields) > 0 {
			projected := SelectIssueFields([]graph.RankedIssue{r}, fields)[0]
			parts := make([]string, 0, len(fields))
			for _, f := range fields {
				k := strings.ToLower(strings.TrimSpace(f))
				if v, ok := projected[k]; ok {
					parts = append(parts, fmt.Sprintf("%s=%v", k, v))
				}
			}
			b.WriteString(strings.Join(parts, "  "))
			b.WriteByte('\n')
			continue
		}
		b.WriteString(CompactIssueLine(r.Issue, r.UnblocksCount))
		b.WriteByte('\n')
		if full {
			if r.Issue.Parent != "" {
				fmt.Fprintf(&b, "  parent: %s\n", r.Issue.Parent)
			}
			if len(r.Issue.Files) > 0 {
				fmt.Fprintf(&b, "  files: %s\n", strings.Join(r.Issue.Files, ", "))
			}
			if r.Issue.Body != "" {
				for _, line := range strings.Split(r.Issue.Body, "\n") {
					fmt.Fprintf(&b, "  %s\n", line)
				}
			}
			if i < len(ranked)-1 {
				b.WriteByte('\n')
			}
		}
	}
	return TruncateToTokens(b.String(), maxTokens)
}

// RenderIssueList renders `pb list` output.
func RenderIssueList(issues []*model.Issue, unblocks map[string]int, full bool) string {
	if len(issues) == 0 {
		return "No matching issues.\n"
	}
	var b strings.Builder
	for i, iss := range issues {
		fmt.Fprintf(&b, "%-12s %-11s P%d  %-7s", iss.ID, "["+iss.Status+"]", iss.Priority, iss.Type)
		if u := unblocks[iss.ID]; u > 0 {
			fmt.Fprintf(&b, " [unblocks:%d]", u)
		}
		b.WriteString("  ")
		b.WriteString(iss.Title)
		if len(iss.Labels) > 0 {
			b.WriteString("  (")
			b.WriteString(strings.Join(iss.Labels, ", "))
			b.WriteByte(')')
		}
		b.WriteByte('\n')
		if full && iss.Body != "" {
			for _, line := range strings.Split(iss.Body, "\n") {
				fmt.Fprintf(&b, "  %s\n", line)
			}
			if i < len(issues)-1 {
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

// PrimeCounts holds summary statistics for `pb prime`.
type PrimeCounts struct {
	Open         int `json:"open"`
	InProgress   int `json:"in_progress"`
	Ready        int `json:"ready"`
	Blocked      int `json:"blocked"`
	Closed       int `json:"closed"`
	Deferred     int `json:"deferred"`
	ADRsAccepted int `json:"adrs_accepted"`
	ADRsProposed int `json:"adrs_proposed"`
	RulesActive  int `json:"rules_active"`
}

// PrimeProposedADR is a compact entry for a proposed ADR in `pb prime`.
type PrimeProposedADR struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// PrimeInProgressIssue is a compact entry for an active in_progress issue.
type PrimeInProgressIssue struct {
	ID           string `json:"id"`
	Priority     int    `json:"priority"`
	Title        string `json:"title"`
	Owner        string `json:"owner,omitempty"`
	LeaseUntil   string `json:"lease_until,omitempty"`
	LeaseExpired bool   `json:"lease_expired"`
}

// PrimePayload is the structured output of `pb prime`.
type PrimePayload struct {
	Counts       PrimeCounts            `json:"counts"`
	ProposedADRs []PrimeProposedADR     `json:"proposed_adrs,omitempty"`
	InProgress   []PrimeInProgressIssue `json:"in_progress,omitempty"`
	Ready        []CompactIssue         `json:"ready,omitempty"`
	CheatSheet   []string               `json:"cheat_sheet"`
}

// DefaultCheatSheet is the 6-line CLI cheat-sheet included in `pb prime`.
var DefaultCheatSheet = []string{
	"pb next --claim [--owner <me>]   # Claim #1 ready issue + scoped context",
	"pb show <id>                     # Full issue + matched ADRs/rules",
	"pb update <id> --note \"...\"      # Record progress or add blockers",
	"pb close <id> --run-verify       # Verify and close issue",
	"pb context --file <path>         # Query active ADRs & rules for files",
	"pb adr new \"<title>\" --summary … # Draft ADR for human ratification",
}

// RenderPrime formats `pb prime` strictly capped to maxTokens (estimated as bytes/4).
func RenderPrime(p PrimePayload, maxTokens int) string {
	if maxTokens <= 0 {
		maxTokens = 600
	}
	maxBytes := maxTokens * 4

	build := func(maxProposed, maxInProg, maxReady int, includeCheat bool) string {
		var b strings.Builder
		fmt.Fprintf(&b, "Pebble Status: open=%d in_progress=%d ready=%d blocked=%d closed=%d | adrs: %d accepted / %d proposed | rules: %d active\n",
			p.Counts.Open, p.Counts.InProgress, p.Counts.Ready, p.Counts.Blocked, p.Counts.Closed,
			p.Counts.ADRsAccepted, p.Counts.ADRsProposed, p.Counts.RulesActive,
		)

		if len(p.ProposedADRs) > 0 && maxProposed > 0 {
			b.WriteString("\nProposed ADRs (awaiting ratification):\n")
			n := minInt(len(p.ProposedADRs), maxProposed)
			for i := 0; i < n; i++ {
				fmt.Fprintf(&b, "  %s [proposed] %s\n", p.ProposedADRs[i].ID, p.ProposedADRs[i].Title)
			}
			if len(p.ProposedADRs) > n {
				fmt.Fprintf(&b, "  ... (+%d more proposed)\n", len(p.ProposedADRs)-n)
			}
		}

		if len(p.InProgress) > 0 && maxInProg > 0 {
			b.WriteString("\nIn Progress:\n")
			n := minInt(len(p.InProgress), maxInProg)
			for i := 0; i < n; i++ {
				ip := p.InProgress[i]
				flag := ""
				if ip.LeaseExpired {
					flag = " [EXPIRED LEASE]"
				}
				owner := ""
				if ip.Owner != "" {
					owner = " @" + ip.Owner
				}
				fmt.Fprintf(&b, "  %-12s P%d  %s%s%s\n", ip.ID, ip.Priority, ip.Title, owner, flag)
			}
			if len(p.InProgress) > n {
				fmt.Fprintf(&b, "  ... (+%d more in_progress)\n", len(p.InProgress)-n)
			}
		}

		if len(p.Ready) > 0 && maxReady > 0 {
			b.WriteString("\nTop Ready:\n")
			n := minInt(len(p.Ready), maxReady)
			for i := 0; i < n; i++ {
				r := p.Ready[i]
				iss := &model.Issue{
					ID:       r.ID,
					Priority: r.Priority,
					Type:     r.Type,
					Title:    r.Title,
					Labels:   r.Labels,
				}
				fmt.Fprintf(&b, "  %s\n", CompactIssueLine(iss, r.UnblocksCount))
			}
			if len(p.Ready) > n {
				fmt.Fprintf(&b, "  ... (+%d more ready)\n", len(p.Ready)-n)
			}
		}

		if includeCheat && len(p.CheatSheet) > 0 {
			b.WriteString("\nCommands:\n")
			for _, line := range p.CheatSheet {
				fmt.Fprintf(&b, "  %s\n", line)
			}
		}
		return b.String()
	}

	// Start with full sections (up to 5 ready items).
	maxProp := len(p.ProposedADRs)
	if maxProp > 10 {
		maxProp = 10
	}
	maxIP := len(p.InProgress)
	if maxIP > 10 {
		maxIP = 10
	}
	maxR := minInt(len(p.Ready), 5)

	out := build(maxProp, maxIP, maxR, true)
	if len(out) <= maxBytes {
		return out
	}

	// Progressively trim lists to fit cleanly inside budget.
	for maxProp > 2 || maxIP > 2 || maxR > 2 {
		if maxProp > 2 {
			maxProp--
		}
		if maxIP > 2 {
			maxIP--
		}
		if maxR > 2 {
			maxR--
		}
		out = build(maxProp, maxIP, maxR, true)
		if len(out) <= maxBytes {
			return out
		}
	}

	out = build(maxProp, maxIP, maxR, false)
	if len(out) <= maxBytes {
		return out
	}

	return TruncateToTokens(out, maxTokens)
}

// IssueLinkSummary is a 1-line summary of a parent, blocker, or dependent issue.
type IssueLinkSummary struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Title  string `json:"title"`
}

// ShowPayload is the structured output for `pb show` and `pb next`.
type ShowPayload struct {
	Issue            *model.Issue       `json:"issue"`
	Parent           *IssueLinkSummary  `json:"parent,omitempty"`
	BlockedBy        []IssueLinkSummary `json:"blocked_by,omitempty"`
	Blocks           []IssueLinkSummary `json:"blocks,omitempty"`
	Knowledge        []knowledge.Item   `json:"knowledge,omitempty"`
	KnowledgeOmitted int                `json:"knowledge_omitted,omitempty"`
}

// KnowledgeTruncationFooter builds the standard footer line when matched knowledge items are capped.
func KnowledgeTruncationFooter(omitted int, issueID string) string {
	return fmt.Sprintf("... (+%d more matched items; run 'pb context --issue %s' or 'pb show %s --full-context')\n", omitted, issueID, issueID)
}

// CapKnowledgeItems trims ranked knowledge items at clean item boundaries so the
// rendered "Relevant Active Knowledge" section stays within maxTokens (bytes/4).
func CapKnowledgeItems(items []knowledge.Item, issueID string, full bool, maxTokens int) ([]knowledge.Item, int) {
	if maxTokens <= 0 || len(items) == 0 {
		return items, 0
	}
	maxBytes := maxTokens * 4
	const headerBytes = len("\nRelevant Active Knowledge:\n")

	itemLens := make([]int, len(items))
	totalBytes := headerBytes
	for i, item := range items {
		l := len(RenderKnowledgeItems([]knowledge.Item{item}, full))
		itemLens[i] = l
		totalBytes += l
	}
	if totalBytes <= maxBytes {
		return items, 0
	}

	used := headerBytes
	kept := make([]knowledge.Item, 0, len(items))
	for i, item := range items {
		remAfter := len(items) - 1 - i
		footerLen := 0
		if remAfter > 0 {
			footerLen = len(KnowledgeTruncationFooter(remAfter, issueID))
		}
		if used+itemLens[i]+footerLen <= maxBytes {
			kept = append(kept, item)
			used += itemLens[i]
			continue
		}
		break
	}

	// If even the #1 highest-ranked item exceeded maxBytes on its own, include it
	// with a cleanly trimmed summary so explicit/top matches are never completely dropped.
	if len(kept) == 0 && len(items) > 0 {
		first := items[0]
		remAfter := len(items) - 1
		footerLen := 0
		if remAfter > 0 {
			footerLen = len(KnowledgeTruncationFooter(remAfter, issueID))
		}
		avail := maxBytes - headerBytes - footerLen - 80
		if avail > 20 && len(first.Summary) > avail {
			first.Summary = strings.TrimSpace(first.Summary[:avail]) + "..."
		}
		kept = append(kept, first)
	}

	omitted := len(items) - len(kept)
	return kept, omitted
}

// RenderShow formats a full issue with optional parent/dependency/knowledge context.
// explicitMaxTokens only truncates the overall output (including issue body) when > 0.
func RenderShow(p ShowPayload, includeContext, fullContext bool, explicitMaxTokens int) string {
	var b strings.Builder
	iss := p.Issue

	fmt.Fprintf(&b, "%s  [%s]  P%d  %s\n", iss.ID, iss.Status, iss.Priority, iss.Type)
	fmt.Fprintf(&b, "Title: %s\n", iss.Title)
	if iss.Owner != "" {
		if iss.LeaseUntil != "" {
			fmt.Fprintf(&b, "Owner: %s (lease until %s)\n", iss.Owner, iss.LeaseUntil)
		} else {
			fmt.Fprintf(&b, "Owner: %s\n", iss.Owner)
		}
	}
	if iss.DeferUntil != "" {
		fmt.Fprintf(&b, "Defer until: %s\n", iss.DeferUntil)
	}
	if iss.DiscoveredFrom != "" {
		fmt.Fprintf(&b, "Discovered from: %s\n", iss.DiscoveredFrom)
	}
	if len(iss.Labels) > 0 {
		fmt.Fprintf(&b, "Labels: %s\n", strings.Join(iss.Labels, ", "))
	}
	if len(iss.ADRs) > 0 {
		fmt.Fprintf(&b, "ADRs: %s\n", strings.Join(iss.ADRs, ", "))
	}
	if len(iss.Files) > 0 {
		fmt.Fprintf(&b, "Files: %s\n", strings.Join(iss.Files, ", "))
	}
	if len(iss.Verify) > 0 {
		fmt.Fprintf(&b, "Verify:\n")
		for _, v := range iss.Verify {
			fmt.Fprintf(&b, "  - %s\n", v)
		}
	}
	if iss.ClosedAt != "" {
		fmt.Fprintf(&b, "Closed at: %s", iss.ClosedAt)
		if iss.CloseReason != "" {
			fmt.Fprintf(&b, " (%s)", iss.CloseReason)
		}
		if iss.VerifiedCommit != "" {
			fmt.Fprintf(&b, " commit=%s", iss.VerifiedCommit)
		}
		b.WriteByte('\n')
	}

	if iss.Body != "" {
		b.WriteByte('\n')
		b.WriteString(iss.Body)
		b.WriteByte('\n')
	}

	if includeContext {
		if p.Parent != nil {
			fmt.Fprintf(&b, "\nParent: %s [%s] %s\n", p.Parent.ID, p.Parent.Status, p.Parent.Title)
		}
		if len(p.BlockedBy) > 0 {
			b.WriteString("\nBlocked by:\n")
			for _, bl := range p.BlockedBy {
				fmt.Fprintf(&b, "  - %s [%s] %s\n", bl.ID, bl.Status, bl.Title)
			}
		}
		if len(p.Blocks) > 0 {
			b.WriteString("\nBlocks:\n")
			for _, bl := range p.Blocks {
				fmt.Fprintf(&b, "  - %s [%s] %s\n", bl.ID, bl.Status, bl.Title)
			}
		}
		if len(p.Knowledge) > 0 {
			b.WriteString("\nRelevant Active Knowledge:\n")
			b.WriteString(RenderKnowledgeItems(p.Knowledge, fullContext))
			if p.KnowledgeOmitted > 0 {
				b.WriteString(KnowledgeTruncationFooter(p.KnowledgeOmitted, iss.ID))
			}
		}
	}

	return TruncateToTokens(b.String(), explicitMaxTokens)
}

// RenderKnowledgeItems renders matched ADRs (Decision-only unless full) and Rules.
func RenderKnowledgeItems(items []knowledge.Item, full bool) string {
	var b strings.Builder
	for _, item := range items {
		if item.Kind == "adr" {
			fmt.Fprintf(&b, "- %s [%s]: %s", item.ID, item.Status, item.Title)
			if item.MatchReason != "" {
				fmt.Fprintf(&b, " (%s)", item.MatchReason)
			}
			b.WriteByte('\n')
			if full && item.Body != "" {
				for _, line := range strings.Split(item.Body, "\n") {
					fmt.Fprintf(&b, "  %s\n", line)
				}
			} else {
				if item.Summary != "" {
					fmt.Fprintf(&b, "  Decision: %s\n", item.Summary)
				}
				if item.Hint != "" {
					fmt.Fprintf(&b, "  Full rationale: %s\n", item.Hint)
				}
			}
		} else {
			fmt.Fprintf(&b, "- [rule] %s: %s", item.ID, item.Title)
			if item.MatchReason != "" {
				fmt.Fprintf(&b, " (%s)", item.MatchReason)
			}
			b.WriteByte('\n')
			if item.Summary != "" {
				for _, line := range strings.Split(item.Summary, "\n") {
					fmt.Fprintf(&b, "  %s\n", line)
				}
			}
		}
	}
	return b.String()
}

// RenderContext renders `pb context` output within maxTokens.
func RenderContext(items []knowledge.Item, full bool, maxTokens int) string {
	if len(items) == 0 {
		return "No matching active knowledge.\n"
	}
	return TruncateToTokens(RenderKnowledgeItems(items, full), maxTokens)
}

// RenderADRList renders a compact table of ADRs.
func RenderADRList(adrs []*model.ADR) string {
	if len(adrs) == 0 {
		return "No ADRs found.\n"
	}
	var b strings.Builder
	for _, a := range adrs {
		fmt.Fprintf(&b, "%-9s %-11s %s", a.ID, "["+a.Status+"]", a.Title)
		if len(a.Tags) > 0 {
			fmt.Fprintf(&b, "  tags:%s", strings.Join(a.Tags, ","))
		}
		if len(a.Globs) > 0 {
			fmt.Fprintf(&b, "  globs:%s", strings.Join(a.Globs, ","))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// RenderADRShow renders a full ADR including all sections.
func RenderADRShow(a *model.ADR) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s  [%s]\n", a.ID, a.Status)
	fmt.Fprintf(&b, "Title: %s\n", a.Title)
	if len(a.Tags) > 0 {
		fmt.Fprintf(&b, "Tags: %s\n", strings.Join(a.Tags, ", "))
	}
	if len(a.Globs) > 0 {
		fmt.Fprintf(&b, "Globs: %s\n", strings.Join(a.Globs, ", "))
	}
	if a.Supersedes != "" {
		fmt.Fprintf(&b, "Supersedes: %s\n", a.Supersedes)
	}
	if a.SupersededBy != "" {
		fmt.Fprintf(&b, "Superseded by: %s\n", a.SupersededBy)
	}
	if a.SourceIssue != "" {
		fmt.Fprintf(&b, "Source issue: %s\n", a.SourceIssue)
	}
	if a.Summary != "" {
		fmt.Fprintf(&b, "Summary: %s\n", a.Summary)
	}
	if a.RejectReason != "" {
		fmt.Fprintf(&b, "Reject reason: %s\n", a.RejectReason)
	}
	if a.DecidedAt != "" {
		fmt.Fprintf(&b, "Decided at: %s\n", a.DecidedAt)
	}
	if a.Body != "" {
		b.WriteByte('\n')
		b.WriteString(a.Body)
		b.WriteByte('\n')
	}
	return b.String()
}

// RenderRuleList renders a compact table of rules.
func RenderRuleList(rules []*model.Rule) string {
	if len(rules) == 0 {
		return "No rules found.\n"
	}
	var b strings.Builder
	for _, r := range rules {
		fmt.Fprintf(&b, "%-28s %-11s %dB", r.Key, "["+r.Status+"]", r.ByteSize)
		if len(r.Tags) > 0 {
			fmt.Fprintf(&b, "  tags:%s", strings.Join(r.Tags, ","))
		}
		if len(r.Globs) > 0 {
			fmt.Fprintf(&b, "  globs:%s", strings.Join(r.Globs, ","))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// RenderRuleGet renders a full rule.
func RenderRuleGet(r *model.Rule) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s  [%s]\n", r.Key, r.Status)
	fmt.Fprintf(&b, "Title: %s\n", r.Title)
	if len(r.Tags) > 0 {
		fmt.Fprintf(&b, "Tags: %s\n", strings.Join(r.Tags, ", "))
	}
	if len(r.Globs) > 0 {
		fmt.Fprintf(&b, "Globs: %s\n", strings.Join(r.Globs, ", "))
	}
	if r.SupersededBy != "" {
		fmt.Fprintf(&b, "Superseded by: %s\n", r.SupersededBy)
	}
	if r.SourceIssue != "" {
		fmt.Fprintf(&b, "Source issue: %s\n", r.SourceIssue)
	}
	if r.Body != "" {
		b.WriteByte('\n')
		b.WriteString(r.Body)
		b.WriteByte('\n')
	}
	return b.String()
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
