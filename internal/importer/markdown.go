package importer

import (
	"context"
	"fmt"
	"sort"

	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/store"
)

// MarkdownImportOptions controls importing a local Markdown Pebble repo into a target backend (e.g. Postgres).
type MarkdownImportOptions struct {
	ProjectSlug       string
	RepoURL           string
	DefaultBranch     string
	RequiredReviewers []string
}

// MarkdownImportResult summarizes an idempotent Markdown-to-backend import run.
type MarkdownImportResult struct {
	Project       string   `json:"project"`
	SourceRoot    string   `json:"source_root"`
	IssuesCreated int      `json:"issues_created"`
	IssuesUpdated int      `json:"issues_updated"`
	ADRsImported  int      `json:"adrs_imported"`
	RulesImported int      `json:"rules_imported"`
	Warnings      []string `json:"warnings,omitempty"`
}

// ImportMarkdownToStore reads .pebble/issues/*.md, .pebble/rules/*.md, and <adr_dir>/*.md from
// srcDir and upserts them idempotently into dst (typically the PostgreSQL backend).
func ImportMarkdownToStore(ctx context.Context, srcDir string, dst backend.Store, opts MarkdownImportOptions) (*MarkdownImportResult, error) {
	src, err := store.Open(srcDir)
	if err != nil {
		return nil, err
	}

	projSlug := opts.ProjectSlug
	if projSlug == "" {
		projSlug = dst.ProjectSlug()
	}
	if projSlug == "" {
		projSlug = src.Config.Prefix
	}

	res := &MarkdownImportResult{
		Project:    projSlug,
		SourceRoot: src.Root,
	}

	issuePaths, err := src.ListIssuePaths()
	if err != nil {
		return nil, err
	}
	adrPaths, err := src.ListADRPaths()
	if err != nil {
		return nil, err
	}
	rulePaths, err := src.ListRulePaths()
	if err != nil {
		return nil, err
	}

	var issues []*model.Issue
	for _, p := range issuePaths {
		iss, err := store.ReadIssue(p)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("skipped issue %s: %v", p, err))
			continue
		}
		issues = append(issues, iss)
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].ID < issues[j].ID })

	var adrs []*model.ADR
	for _, p := range adrPaths {
		adr, ok, err := store.ReadADR(p)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("skipped ADR %s: %v", p, err))
			continue
		}
		if !ok || adr == nil {
			continue
		}
		adrs = append(adrs, adr)
	}
	sort.Slice(adrs, func(i, j int) bool { return adrs[i].ID < adrs[j].ID })

	var rules []*model.Rule
	for _, p := range rulePaths {
		r, err := store.ReadRule(p)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("skipped rule %s: %v", p, err))
			continue
		}
		rules = append(rules, r)
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].Key < rules[j].Key })

	err = dst.WithTx(ctx, func(tx backend.Store) error {
		if tx.BackendName() == model.BackendPostgres {
			if _, err := tx.EnsureProject(ctx, projSlug, opts.RepoURL, opts.DefaultBranch, opts.RequiredReviewers); err != nil {
				return err
			}
		}

		// Pass 1: upsert all issues (without dependency edges failing on forward references).
		var withBlockers []*model.Issue
		for _, iss := range issues {
			existing, err := tx.GetIssue(ctx, iss.ID)
			if err != nil {
				return err
			}
			if len(iss.BlockedBy) > 0 {
				withBlockers = append(withBlockers, iss)
			}
			if existing == nil {
				cp := *iss
				cp.BlockedBy = nil // Wired in Pass 2 once all target issues exist.
				if _, err := tx.CreateIssue(ctx, &cp); err != nil {
					return err
				}
				res.IssuesCreated++
			} else {
				cp := *iss
				cp.BlockedBy = nil
				if _, err := tx.UpdateIssue(ctx, &cp); err != nil {
					return err
				}
				res.IssuesUpdated++
			}
		}

		// Pass 2: wire blocked_by dependency edges now that every issue row exists.
		for _, iss := range withBlockers {
			if _, err := tx.UpdateIssue(ctx, iss); err != nil {
				return err
			}
		}

		// Pass 3: idempotently upsert ADRs.
		for _, adr := range adrs {
			if _, err := tx.SaveADR(ctx, adr); err != nil {
				return err
			}
			res.ADRsImported++
		}

		// Pass 4: idempotently upsert Rules.
		for _, r := range rules {
			if _, err := tx.SaveRule(ctx, r); err != nil {
				return err
			}
			res.RulesImported++
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return res, nil
}
