package markdown

import (
	"context"
	"strings"
	"time"

	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/graph"
	"github.com/zulandar/pebble/internal/index"
	"github.com/zulandar/pebble/internal/knowledge"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/store"
)

// Store wraps the on-disk Markdown store and its disposable SQLite FTS5 cache
// to implement backend.Store with 100% backward compatibility.
type Store struct {
	fs    *store.Store
	idx   *index.Index
	inTx  bool
	dirty bool
}

// Open opens a Markdown+SQLite backend from startDir.
func Open(startDir string) (*Store, error) {
	fs, err := store.Open(startDir)
	if err != nil {
		return nil, err
	}
	return New(fs), nil
}

// New wraps an already-opened *store.Store.
func New(fs *store.Store) *Store {
	return &Store{fs: fs}
}

// Underlying returns the wrapped filesystem *store.Store (used by Markdown-specific tooling like init/import).
func (s *Store) Underlying() *store.Store {
	return s.fs
}

func (s *Store) ensureIndex() (*index.Index, error) {
	if s.idx == nil {
		idx, err := index.OpenAndSync(s.fs)
		if err != nil {
			return nil, err
		}
		s.idx = idx
		s.dirty = false
		return idx, nil
	}
	if s.dirty {
		if err := s.idx.Sync(); err != nil {
			return nil, err
		}
		s.dirty = false
	}
	return s.idx, nil
}

func (s *Store) syncIfOpen() error {
	if s.idx == nil {
		return nil
	}
	return s.idx.Sync()
}

func (s *Store) BackendName() string {
	return model.BackendMarkdown
}

func (s *Store) Config() model.Config {
	return s.fs.Config
}

func (s *Store) WorkRoot() string {
	return s.fs.Root
}

func (s *Store) ProjectSlug() string {
	if s.fs.Config.Project != "" {
		return s.fs.Config.Project
	}
	return s.fs.Config.Prefix
}

func (s *Store) Close() error {
	if s.idx != nil {
		err := s.idx.Close()
		s.idx = nil
		return err
	}
	return nil
}

// WithTx executes fn under the cross-process .pebble/.cache/write.lock,
// keeping the SQLite FTS5 index synchronized before and after mutations.
func (s *Store) WithTx(_ context.Context, fn func(tx backend.Store) error) error {
	if s.inTx {
		return fn(s)
	}
	return s.fs.WithWriteLock(func() error {
		// Re-open/sync index under lock so reads inside the transaction see fresh state.
		if s.idx != nil {
			if err := s.idx.Sync(); err != nil {
				return err
			}
		} else {
			idx, err := index.OpenAndSync(s.fs)
			if err != nil {
				return err
			}
			s.idx = idx
		}

		txStore := &Store{
			fs:   s.fs,
			idx:  s.idx,
			inTx: true,
		}
		if err := fn(txStore); err != nil {
			return err
		}
		if txStore.dirty {
			return s.idx.Sync()
		}
		return nil
	})
}

// --- IssueStore ---

func (s *Store) AllIssues(_ context.Context) ([]*model.Issue, error) {
	idx, err := s.ensureIndex()
	if err != nil {
		return nil, err
	}
	return idx.AllIssues()
}

func (s *Store) GetIssue(_ context.Context, id string) (*model.Issue, error) {
	idx, err := s.ensureIndex()
	if err != nil {
		return nil, err
	}
	return idx.GetIssue(id)
}

func (s *Store) CreateIssue(_ context.Context, issue *model.Issue) (*model.Issue, error) {
	if err := s.fs.WriteIssue(issue); err != nil {
		return nil, err
	}
	s.dirty = true
	if !s.inTx {
		if err := s.syncIfOpen(); err != nil {
			return nil, err
		}
	}
	return issue, nil
}

func (s *Store) UpdateIssue(_ context.Context, issue *model.Issue) (*model.Issue, error) {
	if err := s.fs.WriteIssue(issue); err != nil {
		return nil, err
	}
	s.dirty = true
	if !s.inTx {
		if err := s.syncIfOpen(); err != nil {
			return nil, err
		}
	}
	return issue, nil
}

func (s *Store) SearchIssues(_ context.Context, query string) (map[string]float64, error) {
	idx, err := s.ensureIndex()
	if err != nil {
		return nil, err
	}
	return idx.SearchIssuesFTS(query)
}

func (s *Store) GenerateIssueID(_ context.Context, existing map[string]struct{}, title, parent string) (string, error) {
	return s.fs.GenerateIssueID(existing, title, parent)
}

func (s *Store) ClaimNextIssue(ctx context.Context, opts backend.ClaimOptions) (*model.Issue, error) {
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = s.fs.Config.LeaseTTL()
	}
	owner := strings.TrimSpace(opts.Owner)
	if owner == "" {
		owner = strings.TrimSpace(opts.Role)
	}
	if owner == "" {
		owner = "agent"
	}

	var claimed *model.Issue
	err := s.WithTx(ctx, func(tx backend.Store) error {
		issues, err := tx.AllIssues(ctx)
		if err != nil {
			return err
		}
		g := graph.Build(issues)
		candidates := g.ClaimableIssues(now, graph.ReadyFilter{
			Type:  opts.Type,
			Label: opts.Label,
		})
		if len(candidates) == 0 {
			return model.ErrNotFound("no ready issues found matching filters. Run 'pb list' to inspect all issues.")
		}
		var selected *model.Issue
		for _, cand := range candidates {
			overlaps := false
			if len(cand.Issue.Files) > 0 {
				for _, other := range issues {
					if other.ID == cand.Issue.ID || !model.IsActiveFileLockStatus(other.Status) {
						continue
					}
					if other.Status == model.StatusInProgress && other.IsLeaseExpired(now) {
						continue
					}
					if model.FilesOverlap(cand.Issue.Files, other.Files) {
						overlaps = true
						break
					}
				}
			}
			if !overlaps {
				selected = cand.Issue
				break
			}
		}
		if selected == nil {
			return model.ErrNotFound("no ready issues found matching filters (remaining ready issues overlap files with active issues).")
		}
		selected.Status = model.StatusInProgress
		selected.Owner = owner
		if opts.Role != "" {
			selected.AssignedRole = opts.Role
		}
		selected.LeaseUntil = model.FormatTimeUTC(now.Add(ttl))
		selected.UpdatedAt = model.FormatTimeUTC(now)
		updated, err := tx.UpdateIssue(ctx, selected)
		if err != nil {
			return err
		}
		claimed = updated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// --- RuleStore ---

func (s *Store) AllRules(_ context.Context, opts backend.RuleListOptions) ([]*model.Rule, error) {
	idx, err := s.ensureIndex()
	if err != nil {
		return nil, err
	}
	all, err := idx.AllRules()
	if err != nil {
		return nil, err
	}
	if opts.IncludeInactive {
		return all, nil
	}
	out := make([]*model.Rule, 0, len(all))
	for _, r := range all {
		if r.Status == model.RuleActive {
			out = append(out, r)
			continue
		}
		if opts.IncludeProposedForKey != "" && r.Status == model.RuleProposed && r.SourceIssue == opts.IncludeProposedForKey {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *Store) GetRule(_ context.Context, key string) (*model.Rule, error) {
	idx, err := s.ensureIndex()
	if err != nil {
		return nil, err
	}
	return idx.GetRule(key)
}

func (s *Store) SaveRule(_ context.Context, rule *model.Rule) (*model.Rule, error) {
	if err := s.fs.WriteRule(rule); err != nil {
		return nil, err
	}
	s.dirty = true
	if !s.inTx {
		if err := s.syncIfOpen(); err != nil {
			return nil, err
		}
	}
	return rule, nil
}

func (s *Store) DeleteRule(_ context.Context, key string) error {
	if err := s.fs.DeleteRule(key); err != nil {
		return err
	}
	s.dirty = true
	if !s.inTx {
		return s.syncIfOpen()
	}
	return nil
}

func (s *Store) SearchRules(_ context.Context, query string) (map[string]float64, error) {
	idx, err := s.ensureIndex()
	if err != nil {
		return nil, err
	}
	return idx.SearchRulesFTS(query)
}

// --- ADRStore ---

func (s *Store) AllADRs(_ context.Context, opts backend.ADRListOptions) ([]*model.ADR, error) {
	idx, err := s.ensureIndex()
	if err != nil {
		return nil, err
	}
	all, err := idx.AllADRs()
	if err != nil {
		return nil, err
	}
	if opts.IncludeInactive {
		return all, nil
	}
	out := make([]*model.ADR, 0, len(all))
	for _, a := range all {
		if model.IsActiveADRStatus(a.Status) {
			out = append(out, a)
			continue
		}
		if opts.IncludeProposedForKey != "" && a.Status == model.ADRProposed && a.SourceIssue == opts.IncludeProposedForKey {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *Store) GetADR(_ context.Context, id string) (*model.ADR, error) {
	idx, err := s.ensureIndex()
	if err != nil {
		return nil, err
	}
	return idx.GetADR(id)
}

func (s *Store) NextADRNumber(_ context.Context) (int, error) {
	return s.fs.NextADRNumber()
}

func (s *Store) SaveADR(_ context.Context, adr *model.ADR) (*model.ADR, error) {
	if err := s.fs.WriteADR(adr); err != nil {
		return nil, err
	}
	s.dirty = true
	if !s.inTx {
		if err := s.syncIfOpen(); err != nil {
			return nil, err
		}
	}
	return adr, nil
}

func (s *Store) SearchADRs(_ context.Context, query string) (map[string]float64, error) {
	idx, err := s.ensureIndex()
	if err != nil {
		return nil, err
	}
	return idx.SearchADRsFTS(query)
}

// --- OrchestrationStore ---

func (s *Store) EnsureProject(_ context.Context, _, _, _ string, _ []string) (*model.Project, error) {
	return nil, backend.ErrUnsupportedOperation("project management", model.BackendMarkdown)
}

func (s *Store) GetProject(_ context.Context, _ string) (*model.Project, error) {
	return nil, backend.ErrUnsupportedOperation("project lookup", model.BackendMarkdown)
}

func (s *Store) StartTurn(_ context.Context, _ model.StartTurnRequest) (*model.IssueTurn, *model.Issue, error) {
	return nil, nil, backend.ErrUnsupportedOperation("turn start", model.BackendMarkdown)
}

func (s *Store) CompleteTurn(_ context.Context, _ model.CompleteTurnRequest) (*model.IssueTurn, *model.Issue, error) {
	return nil, nil, backend.ErrUnsupportedOperation("turn complete", model.BackendMarkdown)
}

func (s *Store) ListTurns(_ context.Context, _ string) ([]*model.IssueTurn, error) {
	return nil, nil
}

func (s *Store) SubmitReview(_ context.Context, _ model.SubmitReviewRequest) (*model.IssueReview, error) {
	return nil, backend.ErrUnsupportedOperation("review submit", model.BackendMarkdown)
}

func (s *Store) ListReviews(_ context.Context, _ string, _ int, _ string) ([]*model.IssueReview, error) {
	return nil, nil
}

func (s *Store) CheckReviewBarrier(_ context.Context, _, _ string, _ int) (*model.ReviewBarrierResult, error) {
	return nil, backend.ErrUnsupportedOperation("review barrier", model.BackendMarkdown)
}

func (s *Store) SignoffIssue(_ context.Context, _ model.SignoffRequest) (*model.SignoffResult, error) {
	return nil, backend.ErrUnsupportedOperation("issue signoff", model.BackendMarkdown)
}

func (s *Store) RecoverIssue(_ context.Context, _ model.RecoverIssueRequest) (*model.RecoverIssueResult, error) {
	return nil, backend.ErrUnsupportedOperation("issue recover", model.BackendMarkdown)
}

// GetIssueContext builds a single-call context bundle for a local Markdown issue.
func (s *Store) GetIssueContext(ctx context.Context, issueKey string, opts backend.ContextBundleOptions) (*model.IssueContextBundle, error) {
	iss, err := s.GetIssue(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	if iss == nil {
		return nil, model.ErrNotFound("issue %q not found. Run 'pb list' to see all issues.", issueKey)
	}

	allADRs, err := s.AllADRs(ctx, backend.ADRListOptions{IncludeInactive: true})
	if err != nil {
		return nil, err
	}
	allRules, err := s.AllRules(ctx, backend.RuleListOptions{IncludeInactive: true})
	if err != nil {
		return nil, err
	}

	// Separate active matched items vs proposed items staged on this issue.
	var activeADRs, proposedADRs []*model.ADR
	for _, a := range allADRs {
		if a.Status == model.ADRProposed && a.SourceIssue == iss.ID {
			proposedADRs = append(proposedADRs, a)
		} else if model.IsActiveADRStatus(a.Status) {
			activeADRs = append(activeADRs, a)
		}
	}
	var activeRules, proposedRules []*model.Rule
	for _, r := range allRules {
		if r.Status == model.RuleProposed && r.SourceIssue == iss.ID {
			proposedRules = append(proposedRules, r)
		} else if r.Status == model.RuleActive {
			activeRules = append(activeRules, r)
		}
	}

	// Filter active ADRs & rules using the knowledge engine if issue has scope filters;
	// if issue has no files/labels/adrs, return all active rules and ADRs.
	if len(iss.ADRs) > 0 || len(iss.Files) > 0 || len(iss.Labels) > 0 {
		matched := knowledge.Retrieve(activeADRs, activeRules, nil, nil, knowledge.QueryOptions{
			ExplicitADRs: iss.ADRs,
			Files:        iss.Files,
			Tags:         iss.Labels,
			Full:         opts.Full,
			RequireMatch: true,
		})
		adrByID := make(map[string]*model.ADR, len(activeADRs))
		for _, a := range activeADRs {
			adrByID[a.ID] = a
		}
		ruleByKey := make(map[string]*model.Rule, len(activeRules))
		for _, r := range activeRules {
			ruleByKey[r.Key] = r
		}
		activeADRs = nil
		activeRules = nil
		for _, it := range matched {
			if it.Kind == "adr" {
				if a := adrByID[it.ID]; a != nil {
					activeADRs = append(activeADRs, a)
				}
			} else if r := ruleByKey[it.ID]; r != nil {
				activeRules = append(activeRules, r)
			}
		}
	}

	return &model.IssueContextBundle{
		Issue:         iss,
		Rules:         activeRules,
		ADRs:          activeADRs,
		ProposedRules: proposedRules,
		ProposedADRs:  proposedADRs,
	}, nil
}

// Compile-time check that *Store implements backend.Store.
var _ backend.Store = (*Store)(nil)
