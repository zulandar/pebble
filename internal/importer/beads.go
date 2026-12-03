package importer

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/store"
)

type beadsDependency struct {
	IssueID     string `json:"issue_id"`
	DependsOnID string `json:"depends_on_id"`
	Type        string `json:"type"`
}

type beadsRecord struct {
	ID                 string            `json:"id"`
	Title              string            `json:"title"`
	Description        string            `json:"description"`
	Body               string            `json:"body"`
	AcceptanceCriteria string            `json:"acceptance_criteria"`
	Notes              string            `json:"notes"`
	Status             string            `json:"status"`
	IssueType          string            `json:"issue_type"`
	Type               string            `json:"type"`
	Priority           int               `json:"priority"`
	Parent             string            `json:"parent"`
	Assignee           string            `json:"assignee"`
	Owner              string            `json:"owner"`
	Labels             []string          `json:"labels"`
	Files              []string          `json:"files"`
	BlockedBy          []string          `json:"blocked_by"`
	DiscoveredFrom     string            `json:"discovered_from"`
	Dependencies       []beadsDependency `json:"dependencies"`
	DeferUntil         string            `json:"defer_until"`
	CreatedAt          string            `json:"created_at"`
	UpdatedAt          string            `json:"updated_at"`
	ClosedAt           string            `json:"closed_at"`
	CloseReason        string            `json:"close_reason"`
}

// ImportResult summarizes a Beads JSONL import.
type ImportResult struct {
	Imported int      `json:"imported"`
	Skipped  int      `json:"skipped"`
	IDs      []string `json:"ids"`
	Warnings []string `json:"warnings,omitempty"`
}

// ImportBeadsJSONL converts a `bd export` JSONL file into `.pebble/issues/*.md`.
func ImportBeadsJSONL(s *store.Store, jsonlPath string) (*ImportResult, error) {
	f, err := os.Open(jsonlPath)
	if err != nil {
		return nil, model.ErrNotFound("cannot open beads JSONL file %q: %v", jsonlPath, err)
	}
	defer f.Close()

	res := &ImportResult{}
	nowStr := model.FormatTimeUTC(time.Now())

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	lineNo := 0

	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec beadsRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			res.Skipped++
			res.Warnings = append(res.Warnings, fmt.Sprintf("line %d: invalid JSON: %v", lineNo, err))
			continue
		}
		if strings.TrimSpace(rec.ID) == "" || strings.TrimSpace(rec.Title) == "" {
			res.Skipped++
			res.Warnings = append(res.Warnings, fmt.Sprintf("line %d: missing id or title", lineNo))
			continue
		}

		status := mapBeadsStatus(rec.Status)
		issueType := mapBeadsType(rec.IssueType, rec.Type)
		priority := rec.Priority
		if priority < 0 {
			priority = 0
		}
		if priority > 4 {
			priority = 4
		}

		recID := strings.TrimSpace(rec.ID)
		parent := strings.TrimSpace(rec.Parent)
		if parent == recID {
			parent = ""
		}
		discoveredFrom := strings.TrimSpace(rec.DiscoveredFrom)
		if discoveredFrom == recID {
			discoveredFrom = ""
		}
		var blockedBy []string
		for _, b := range rec.BlockedBy {
			bt := strings.TrimSpace(b)
			if bt != "" && bt != recID {
				blockedBy = append(blockedBy, bt)
			}
		}

		for _, dep := range rec.Dependencies {
			depTarget := strings.TrimSpace(dep.DependsOnID)
			if depTarget == "" || depTarget == recID {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(dep.Type)) {
			case "blocks", "":
				blockedBy = append(blockedBy, depTarget)
			case "parent-child", "parent":
				if parent == "" {
					parent = depTarget
				}
			case "discovered-from", "discovered_from":
				if discoveredFrom == "" {
					discoveredFrom = depTarget
				}
			default:
				// Ignore non-blocking link types (related, relates-to, duplicates, supersedes, replies-to, etc.).
			}
		}

		owner := strings.TrimSpace(rec.Owner)
		if owner == "" {
			owner = strings.TrimSpace(rec.Assignee)
		}

		createdAt := normalizeTimestampOrDefault(rec.CreatedAt, nowStr)
		updatedAt := normalizeTimestampOrDefault(rec.UpdatedAt, createdAt)
		closedAt := normalizeTimestampOrEmpty(rec.ClosedAt)

		desc := strings.TrimSpace(rec.Description)
		if desc == "" {
			desc = strings.TrimSpace(rec.Body)
		}
		body := store.BuildIssueBody(desc, rec.AcceptanceCriteria)
		if notes := strings.TrimSpace(rec.Notes); notes != "" {
			if body != "" {
				body += "\n\n"
			}
			body += "## Notes\n" + notes
		}

		issue := &model.Issue{
			ID:             strings.TrimSpace(rec.ID),
			Title:          strings.TrimSpace(rec.Title),
			Status:         status,
			Type:           issueType,
			Priority:       priority,
			Parent:         parent,
			BlockedBy:      model.DedupeStrings(blockedBy),
			DiscoveredFrom: discoveredFrom,
			Labels:         model.DedupeStrings(rec.Labels),
			Files:          model.NormalizePaths(rec.Files),
			Owner:          owner,
			DeferUntil:     strings.TrimSpace(rec.DeferUntil),
			CreatedAt:      createdAt,
			UpdatedAt:      updatedAt,
			ClosedAt:       closedAt,
			CloseReason:    strings.TrimSpace(rec.CloseReason),
			Body:           body,
		}

		if err := s.WriteIssue(issue); err != nil {
			res.Skipped++
			res.Warnings = append(res.Warnings, fmt.Sprintf("line %d (%s): %v", lineNo, rec.ID, err))
			continue
		}
		res.Imported++
		res.IDs = append(res.IDs, issue.ID)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", jsonlPath, err)
	}

	return res, nil
}

func mapBeadsStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "open", "blocked", "":
		return model.StatusOpen
	case "in_progress", "in-progress", "hooked":
		return model.StatusInProgress
	case "closed", "done", "tombstone":
		return model.StatusClosed
	case "deferred":
		return model.StatusDeferred
	default:
		return model.StatusOpen
	}
}

func mapBeadsType(t1, t2 string) string {
	t := strings.ToLower(strings.TrimSpace(t1))
	if t == "" {
		t = strings.ToLower(strings.TrimSpace(t2))
	}
	if model.ValidIssueType(t) {
		return t
	}
	return model.TypeTask
}

func normalizeTimestampOrDefault(raw, fallback string) string {
	if t, err := model.ParseTimeFlexible(raw); err == nil && !t.IsZero() {
		return model.FormatTimeUTC(t)
	}
	return fallback
}

func normalizeTimestampOrEmpty(raw string) string {
	if t, err := model.ParseTimeFlexible(raw); err == nil && !t.IsZero() {
		return model.FormatTimeUTC(t)
	}
	return ""
}
