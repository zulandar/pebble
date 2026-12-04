package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/cli"
	"github.com/zulandar/pebble/internal/model"
)

// memoryOrchStore is an in-memory implementation of backend.Store (simulating Postgres mode)
// for fast offline CLI unit testing of all headless orchestration commands and exit codes.
type memoryOrchStore struct {
	mu      sync.Mutex
	project *model.Project
	issues  map[string]*model.Issue
	rules   map[string]*model.Rule
	adrs    map[string]*model.ADR
	turns   map[string][]*model.IssueTurn
	reviews map[string][]*model.IssueReview
	cfg     model.Config
	root    string
}

func newMemoryOrchStore(projectSlug, root string) *memoryOrchStore {
	return &memoryOrchStore{
		project: &model.Project{
			ID:                1,
			Slug:              projectSlug,
			DefaultBranch:     "main",
			RequiredReviewers: append([]string(nil), model.DefaultRequiredReviewers...),
		},
		issues:  make(map[string]*model.Issue),
		rules:   make(map[string]*model.Rule),
		adrs:    make(map[string]*model.ADR),
		turns:   make(map[string][]*model.IssueTurn),
		reviews: make(map[string][]*model.IssueReview),
		cfg:     model.DefaultConfig(projectSlug, "docs/adr"),
		root:    root,
	}
}

func (m *memoryOrchStore) BackendName() string  { return model.BackendPostgres }
func (m *memoryOrchStore) Config() model.Config { return m.cfg }
func (m *memoryOrchStore) WorkRoot() string     { return m.root }
func (m *memoryOrchStore) ProjectSlug() string  { return m.project.Slug }
func (m *memoryOrchStore) Close() error         { return nil }
func (m *memoryOrchStore) WithTx(_ context.Context, fn func(tx backend.Store) error) error {
	return fn(m)
}

func (m *memoryOrchStore) AllIssues(_ context.Context) ([]*model.Issue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*model.Issue, 0, len(m.issues))
	for _, iss := range m.issues {
		cp := *iss
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *memoryOrchStore) GetIssue(_ context.Context, id string) (*model.Issue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	iss, ok := m.issues[id]
	if !ok {
		return nil, nil
	}
	cp := *iss
	return &cp, nil
}

func (m *memoryOrchStore) CreateIssue(_ context.Context, iss *model.Issue) (*model.Issue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *iss
	if cp.MaxTurns <= 0 {
		cp.MaxTurns = model.DefaultMaxTurns
	}
	nowStr := model.FormatTimeUTC(time.Now().UTC())
	if cp.CreatedAt == "" {
		cp.CreatedAt = nowStr
	}
	if cp.UpdatedAt == "" {
		cp.UpdatedAt = nowStr
	}
	m.issues[cp.ID] = &cp
	return &cp, nil
}

func (m *memoryOrchStore) UpdateIssue(_ context.Context, iss *model.Issue) (*model.Issue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *iss
	if cp.MaxTurns <= 0 {
		cp.MaxTurns = model.DefaultMaxTurns
	}
	cp.UpdatedAt = model.FormatTimeUTC(time.Now().UTC())
	m.issues[cp.ID] = &cp
	return &cp, nil
}

func (m *memoryOrchStore) SearchIssues(_ context.Context, _ string) (map[string]float64, error) {
	return map[string]float64{}, nil
}

func (m *memoryOrchStore) GenerateIssueID(_ context.Context, existing map[string]struct{}, _, _ string) (string, error) {
	for i := 1; ; i++ {
		cand := fmt.Sprintf("PROJ-%d", i)
		if _, ok := existing[cand]; !ok {
			return cand, nil
		}
	}
}

func (m *memoryOrchStore) ClaimNextIssue(_ context.Context, opts backend.ClaimOptions) (*model.Issue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var cands []*model.Issue
	for _, iss := range m.issues {
		if iss.TurnCount >= iss.MaxTurns {
			continue
		}
		if opts.Role == "svc-builder" {
			if iss.Status != model.StatusTriaged && iss.Status != model.StatusChangesRequested {
				continue
			}
		} else if iss.Status != model.StatusTriaged && iss.Status != model.StatusChangesRequested && iss.Status != model.StatusOpen {
			continue
		}
		if opts.Role != "" && iss.AssignedRole != "" && iss.AssignedRole != opts.Role {
			continue
		}
		blocked := false
		for _, b := range iss.BlockedBy {
			if bi, ok := m.issues[b]; ok && !model.IsTerminalIssueStatus(bi.Status) {
				blocked = true
				break
			}
		}
		if blocked {
			continue
		}
		cands = append(cands, iss)
	}
	if len(cands) == 0 {
		return nil, model.ErrNotFound("no claimable issues")
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].Priority != cands[j].Priority {
			return cands[i].Priority < cands[j].Priority
		}
		return cands[i].ID < cands[j].ID
	})
	sel := cands[0]
	sel.Status = model.StatusInProgress
	if opts.Role != "" {
		sel.AssignedRole = opts.Role
	}
	sel.Owner = opts.Owner
	cp := *sel
	return &cp, nil
}

func (m *memoryOrchStore) AllRules(_ context.Context, opts backend.RuleListOptions) ([]*model.Rule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*model.Rule
	for _, r := range m.rules {
		if opts.IncludeInactive || r.Status == model.RuleActive ||
			(opts.IncludeProposedForKey != "" && r.Status == model.RuleProposed && r.SourceIssue == opts.IncludeProposedForKey) {
			cp := *r
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (m *memoryOrchStore) GetRule(_ context.Context, key string) (*model.Rule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.rules[key]; ok {
		cp := *r
		return &cp, nil
	}
	return nil, nil
}

func (m *memoryOrchStore) SaveRule(_ context.Context, r *model.Rule) (*model.Rule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *r
	m.rules[cp.Key] = &cp
	return &cp, nil
}

func (m *memoryOrchStore) DeleteRule(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rules, key)
	return nil
}

func (m *memoryOrchStore) SearchRules(_ context.Context, _ string) (map[string]float64, error) {
	return map[string]float64{}, nil
}

func (m *memoryOrchStore) AllADRs(_ context.Context, opts backend.ADRListOptions) ([]*model.ADR, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*model.ADR
	for _, a := range m.adrs {
		if opts.IncludeInactive || model.IsActiveADRStatus(a.Status) ||
			(opts.IncludeProposedForKey != "" && a.Status == model.ADRProposed && a.SourceIssue == opts.IncludeProposedForKey) {
			cp := *a
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *memoryOrchStore) GetADR(_ context.Context, id string) (*model.ADR, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a, ok := m.adrs[id]; ok {
		cp := *a
		return &cp, nil
	}
	return nil, nil
}

func (m *memoryOrchStore) NextADRNumber(_ context.Context) (int, error) {
	return len(m.adrs) + 1, nil
}

func (m *memoryOrchStore) SaveADR(_ context.Context, a *model.ADR) (*model.ADR, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *a
	if cp.Status == model.ADRAccepted {
		cp.Status = model.ADRActive
	}
	m.adrs[cp.ID] = &cp
	return &cp, nil
}

func (m *memoryOrchStore) SearchADRs(_ context.Context, _ string) (map[string]float64, error) {
	return map[string]float64{}, nil
}

func (m *memoryOrchStore) EnsureProject(_ context.Context, slug, repoURL, defaultBranch string, req []string) (*model.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if slug != "" {
		m.project.Slug = slug
	}
	if repoURL != "" {
		m.project.RepoURL = repoURL
	}
	if defaultBranch != "" {
		m.project.DefaultBranch = defaultBranch
	}
	if len(req) > 0 {
		m.project.RequiredReviewers = req
	}
	cp := *m.project
	return &cp, nil
}

func (m *memoryOrchStore) GetProject(_ context.Context, _ string) (*model.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *m.project
	return &cp, nil
}

func (m *memoryOrchStore) StartTurn(_ context.Context, req model.StartTurnRequest) (*model.IssueTurn, *model.Issue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	iss, ok := m.issues[req.IssueKey]
	if !ok {
		return nil, nil, model.ErrNotFound("issue %q not found", req.IssueKey)
	}
	if !model.ValidCLIRunner(req.CLIRunner) {
		return nil, nil, model.ErrValidation("invalid runner %q", req.CLIRunner)
	}
	if iss.TurnCount >= iss.MaxTurns {
		return nil, nil, model.ErrConflict("max_turns (%d) reached for %s", iss.MaxTurns, iss.ID)
	}
	iss.TurnCount++
	iss.Status = model.StatusInProgress
	if req.PRNumber > 0 {
		iss.ForgejoPRNumber = req.PRNumber
	}
	if req.PRBranch != "" {
		iss.PRBranch = req.PRBranch
	}
	t := &model.IssueTurn{
		ID:              int64(iss.TurnCount),
		IssueKey:        iss.ID,
		TurnNumber:      iss.TurnCount,
		AgentRole:       req.AgentRole,
		LinuxUser:       req.LinuxUser,
		CLIRunner:       req.CLIRunner,
		ModelID:         req.ModelID,
		EffortLevel:     req.EffortLevel,
		DecisionPayload: req.DecisionPayload,
		SessionID:       req.SessionID,
		LogPath:         req.LogPath,
		BaseSHA:         req.BaseSHA,
		StartedAt:       model.FormatTimeUTC(time.Now().UTC()),
	}
	m.turns[iss.ID] = append(m.turns[iss.ID], t)
	issCp := *iss
	tCp := *t
	return &tCp, &issCp, nil
}

func (m *memoryOrchStore) CompleteTurn(_ context.Context, req model.CompleteTurnRequest) (*model.IssueTurn, *model.Issue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	iss, ok := m.issues[req.IssueKey]
	if !ok {
		return nil, nil, model.ErrNotFound("issue %q not found", req.IssueKey)
	}
	turnNum := req.TurnNumber
	if turnNum <= 0 {
		turnNum = iss.TurnCount
	}
	var target *model.IssueTurn
	for _, t := range m.turns[iss.ID] {
		if t.TurnNumber == turnNum {
			target = t
			break
		}
	}
	if target == nil {
		return nil, nil, model.ErrNotFound("turn %d not found", turnNum)
	}
	outcome := req.Outcome
	if outcome == "" {
		outcome = model.OutcomeInReview
	}
	requireSHA := outcome == model.OutcomeInReview || outcome == model.OutcomeCompleted || outcome == "success" || outcome == "succeeded"
	if requireSHA && req.HeadSHA == "" {
		return nil, nil, model.ErrValidation("--head-sha is required for outcome %q", outcome)
	}
	if req.HeadSHA != "" {
		s := req.HeadSHA
		target.HeadSHA = &s
	} else {
		target.HeadSHA = nil
	}
	target.Outcome = outcome
	target.CostUSD = req.CostUSD
	doneAt := model.FormatTimeUTC(time.Now().UTC())
	target.CompletedAt = &doneAt
	iss.UpdatedAt = doneAt
	if requireSHA {
		iss.ActiveHeadSHA = req.HeadSHA
		iss.Status = model.StatusInReview
	} else if outcome == model.OutcomeFailed || outcome == model.OutcomeAborted || outcome == model.OutcomeTimedOut {
		if turnNum >= iss.MaxTurns {
			iss.Status = model.StatusNeedsHuman
		} else if iss.ForgejoPRNumber > 0 || len(m.reviews[iss.ID]) > 0 {
			iss.Status = model.StatusChangesRequested
		} else {
			iss.Status = model.StatusTriaged
		}
	} else {
		iss.Status = outcome
	}
	issCp := *iss
	tCp := *target
	return &tCp, &issCp, nil
}

func (m *memoryOrchStore) ListTurns(_ context.Context, issueKey string) ([]*model.IssueTurn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.turns[issueKey], nil
}

func (m *memoryOrchStore) SubmitReview(_ context.Context, req model.SubmitReviewRequest) (*model.IssueReview, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	iss, ok := m.issues[req.IssueKey]
	if !ok {
		return nil, model.ErrNotFound("issue %q not found", req.IssueKey)
	}
	if req.HeadSHA == "" {
		return nil, model.ErrValidation("--sha required")
	}
	if !model.ValidReviewVerdict(req.Verdict) {
		return nil, model.ErrValidation("invalid verdict %q", req.Verdict)
	}
	turnNum := req.TurnNumber
	if turnNum <= 0 {
		turnNum = iss.TurnCount
		if turnNum <= 0 {
			turnNum = 1
		}
	}
	for _, existing := range m.reviews[iss.ID] {
		if existing.TurnNumber == turnNum && existing.HeadSHA == req.HeadSHA && existing.ReviewerRole == req.ReviewerRole {
			return nil, model.ErrConflict("duplicate review for (%s, turn=%d, sha=%s, role=%s)", iss.ID, turnNum, req.HeadSHA, req.ReviewerRole)
		}
	}
	rev := &model.IssueReview{
		ID:           int64(len(m.reviews[iss.ID]) + 1),
		IssueKey:     iss.ID,
		TurnNumber:   turnNum,
		PRNumber:     req.PRNumber,
		HeadSHA:      req.HeadSHA,
		ReviewerRole: req.ReviewerRole,
		LinuxUser:    req.LinuxUser,
		Verdict:      req.Verdict,
		Summary:      req.Summary,
		Findings:     req.Findings,
		CreatedAt:    model.FormatTimeUTC(time.Now().UTC()),
	}
	m.reviews[iss.ID] = append(m.reviews[iss.ID], rev)

	// Simulate DB review barrier trigger.
	if iss.Status == model.StatusInReview && req.Verdict != model.VerdictComment {
		verdicts := map[string]string{}
		for _, r := range m.reviews[iss.ID] {
			if r.TurnNumber == turnNum && r.HeadSHA == req.HeadSHA && r.Verdict != model.VerdictComment {
				verdicts[r.ReviewerRole] = r.Verdict
			}
		}
		allPresent := true
		anyReject := false
		for _, reqRole := range m.project.RequiredReviewers {
			v, ok := verdicts[reqRole]
			if !ok {
				allPresent = false
				break
			}
			if v == model.VerdictChangesRequested {
				anyReject = true
			}
		}
		if allPresent {
			if anyReject {
				iss.Status = model.StatusChangesRequested
			} else {
				iss.Status = model.StatusApproved
			}
		}
	}

	cp := *rev
	return &cp, nil
}

func (m *memoryOrchStore) ListReviews(_ context.Context, issueKey string, turnNumber int, headSHA string) ([]*model.IssueReview, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*model.IssueReview
	for _, r := range m.reviews[issueKey] {
		if turnNumber > 0 && r.TurnNumber != turnNumber {
			continue
		}
		if headSHA != "" && r.HeadSHA != headSHA {
			continue
		}
		cp := *r
		out = append(out, &cp)
	}
	return out, nil
}

func (m *memoryOrchStore) CheckReviewBarrier(ctx context.Context, issueKey, headSHA string, turnNumber int) (*model.ReviewBarrierResult, error) {
	iss, err := m.GetIssue(ctx, issueKey)
	if err != nil || iss == nil {
		return nil, model.ErrNotFound("issue %q not found", issueKey)
	}
	if headSHA == "" {
		headSHA = iss.ActiveHeadSHA
	}
	if turnNumber <= 0 {
		turnNumber = iss.TurnCount
	}
	revs, _ := m.ListReviews(ctx, issueKey, turnNumber, headSHA)
	verdictByRole := map[string]string{}
	for _, r := range revs {
		if r.Verdict != model.VerdictComment {
			verdictByRole[r.ReviewerRole] = r.Verdict
		}
	}
	var submitted, missing []string
	anyReject := false
	for _, reqRole := range m.project.RequiredReviewers {
		v, ok := verdictByRole[reqRole]
		if !ok {
			missing = append(missing, reqRole)
			continue
		}
		submitted = append(submitted, reqRole)
		if v == model.VerdictChangesRequested {
			anyReject = true
		}
	}
	complete := len(missing) == 0
	outcome := "pending"
	if complete {
		if anyReject {
			outcome = model.VerdictChangesRequested
		} else {
			outcome = model.VerdictApproved
		}
	}
	return &model.ReviewBarrierResult{
		IssueKey:           iss.ID,
		TurnNumber:         turnNumber,
		HeadSHA:            headSHA,
		ActiveHeadSHA:      iss.ActiveHeadSHA,
		IsActiveSHA:        iss.ActiveHeadSHA != "" && headSHA == iss.ActiveHeadSHA,
		RequiredReviewers:  m.project.RequiredReviewers,
		SubmittedReviewers: submitted,
		MissingReviewers:   missing,
		Complete:           complete,
		Outcome:            outcome,
		Reviews:            revs,
		Findings:           model.ConsolidateFindings(revs),
	}, nil
}

func (m *memoryOrchStore) RecoverIssue(_ context.Context, req model.RecoverIssueRequest) (*model.RecoverIssueResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(req.Reason) == "" {
		return nil, model.ErrValidation("--reason is required")
	}
	iss, ok := m.issues[req.IssueKey]
	if !ok {
		return nil, model.ErrNotFound("issue %q not found", req.IssueKey)
	}
	if iss.Status != model.StatusInProgress {
		return nil, model.ErrConflict("issue %s status is %q (must be in_progress)", iss.ID, iss.Status)
	}
	outcome := req.Outcome
	if outcome == "" {
		outcome = model.OutcomeAborted
	}
	var openTurn *model.IssueTurn
	for i := len(m.turns[iss.ID]) - 1; i >= 0; i-- {
		if m.turns[iss.ID][i].CompletedAt == nil {
			openTurn = m.turns[iss.ID][i]
			break
		}
	}
	hasFeedback := iss.ForgejoPRNumber > 0 || len(m.reviews[iss.ID]) > 0
	nowStr := model.FormatTimeUTC(time.Now().UTC())
	mode := "pre_turn"
	var recTurn *model.IssueTurn
	if openTurn != nil {
		mode = "mid_turn"
		openTurn.Outcome = outcome
		openTurn.CompletedAt = &nowStr
		if req.LogPath != "" {
			openTurn.LogPath = req.LogPath
		}
		cp := *openTurn
		recTurn = &cp
		if iss.TurnCount >= iss.MaxTurns {
			iss.Status = model.StatusNeedsHuman
		} else if hasFeedback {
			iss.Status = model.StatusChangesRequested
		} else {
			iss.Status = model.StatusTriaged
		}
	} else {
		if iss.TurnCount > 0 || hasFeedback {
			iss.Status = model.StatusChangesRequested
		} else {
			iss.Status = model.StatusTriaged
		}
	}
	iss.Owner = ""
	iss.LeaseUntil = ""
	iss.UpdatedAt = nowStr
	issCp := *iss
	return &model.RecoverIssueResult{
		Issue:          &issCp,
		RecoveredTurn:  recTurn,
		Mode:           mode,
		PreviousStatus: model.StatusInProgress,
		NewStatus:      iss.Status,
		Reason:         req.Reason,
	}, nil
}

func (m *memoryOrchStore) SignoffIssue(_ context.Context, req model.SignoffRequest) (*model.SignoffResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	iss, ok := m.issues[req.IssueKey]
	if !ok {
		return nil, model.ErrNotFound("issue %q not found", req.IssueKey)
	}
	if iss.Status != model.StatusApproved {
		return nil, model.ErrConflict("issue %s status is %q (must be approved)", iss.ID, iss.Status)
	}
	iss.Status = model.StatusSignedOff
	iss.VerifiedCommit = req.MergeSHA
	iss.CloseReason = req.Reason

	var promotedRules, promotedADRs []string
	for _, r := range m.rules {
		if r.SourceIssue == iss.ID && r.Status == model.RuleProposed {
			r.Status = model.RuleActive
			promotedRules = append(promotedRules, r.Key)
		}
	}
	for _, a := range m.adrs {
		if a.SourceIssue == iss.ID && a.Status == model.ADRProposed {
			a.Status = model.ADRActive
			promotedADRs = append(promotedADRs, a.ID)
		}
	}
	sort.Strings(promotedRules)
	sort.Strings(promotedADRs)
	cp := *iss
	return &model.SignoffResult{
		Issue:         &cp,
		PromotedRules: promotedRules,
		PromotedADRs:  promotedADRs,
	}, nil
}

func (m *memoryOrchStore) GetIssueContext(ctx context.Context, issueKey string, _ backend.ContextBundleOptions) (*model.IssueContextBundle, error) {
	iss, err := m.GetIssue(ctx, issueKey)
	if err != nil || iss == nil {
		return nil, model.ErrNotFound("issue %q not found", issueKey)
	}
	rules, _ := m.AllRules(ctx, backend.RuleListOptions{IncludeProposedForKey: iss.ID, IncludeGlobal: true})
	var activeRules, proposedRules []*model.Rule
	for _, r := range rules {
		if r.Status == model.RuleProposed && r.SourceIssue == iss.ID {
			proposedRules = append(proposedRules, r)
		} else if r.Status == model.RuleActive {
			activeRules = append(activeRules, r)
		}
	}
	adrs, _ := m.AllADRs(ctx, backend.ADRListOptions{IncludeProposedForKey: iss.ID, IncludeGlobal: true})
	var activeADRs, proposedADRs []*model.ADR
	for _, a := range adrs {
		if a.Status == model.ADRProposed && a.SourceIssue == iss.ID {
			proposedADRs = append(proposedADRs, a)
		} else if model.IsActiveADRStatus(a.Status) {
			activeADRs = append(activeADRs, a)
		}
	}
	turns := m.turns[iss.ID]
	var latestTurn *model.IssueTurn
	var latestReviews []*model.IssueReview
	var findings []model.ReviewFinding
	if len(turns) > 0 {
		latestTurn = turns[len(turns)-1]
		latestReviews, _ = m.ListReviews(ctx, iss.ID, latestTurn.TurnNumber, "")
		findings = model.ConsolidateFindings(latestReviews)
	}
	return &model.IssueContextBundle{
		Issue:          iss,
		Rules:          activeRules,
		ADRs:           activeADRs,
		ProposedRules:  proposedRules,
		ProposedADRs:   proposedADRs,
		LatestTurn:     latestTurn,
		LatestReviews:  latestReviews,
		ReviewFindings: findings,
	}, nil
}

func runOrchPB(t *testing.T, mem *memoryOrchStore, workDir string, args ...string) (string, error) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	app := &cli.App{
		WorkDir: workDir,
		In:      strings.NewReader(""),
		Out:     &outBuf,
		Err:     &errBuf,
		Getenv: func(k string) string {
			switch k {
			case backend.EnvBackend:
				return model.BackendPostgres
			case backend.EnvDatabaseURL:
				return "host=/var/run/postgresql dbname=pebble"
			case backend.EnvProject:
				return mem.project.Slug
			}
			return ""
		},
		PostgresOpener: func(_ context.Context, _ *backend.ResolvedConfig) (backend.Store, error) {
			return mem, nil
		},
	}
	err := cli.Execute(app, args)
	return outBuf.String(), err
}

func TestHeadlessOrchestrationLifecycleCLI(t *testing.T) {
	// Ephemeral clone directory with NO .pebble/ directory!
	ephemeralDir := t.TempDir()
	mem := newMemoryOrchStore("payments", ephemeralDir)

	// Seed a triaged issue, a global active rule, a staged proposed rule, and a staged proposed ADR.
	_, _ = mem.CreateIssue(context.Background(), &model.Issue{
		ID:           "PAY-1",
		Title:        "Harden JWT verification",
		Status:       model.StatusTriaged,
		Type:         model.TypeTask,
		Priority:     0,
		AssignedRole: "svc-builder",
		MaxTurns:     5,
	})
	_, _ = mem.SaveRule(context.Background(), &model.Rule{
		Key:    "global-no-secrets",
		Title:  "Never commit secrets",
		Status: model.RuleActive,
		Global: true,
		Body:   "Use OS peer auth.",
	})
	_, _ = mem.SaveRule(context.Background(), &model.Rule{
		Key:         "jwt-alg-whitelist",
		Title:       "Whitelist JWT alg",
		Status:      model.RuleProposed,
		SourceIssue: "PAY-1",
		Body:        "Pin EdDSA/RS256 only.",
	})
	_, _ = mem.SaveADR(context.Background(), &model.ADR{
		ID:          "ADR-0001",
		Title:       "Use Ed25519 JWTs",
		Status:      model.ADRProposed,
		SourceIssue: "PAY-1",
		Summary:     "Sign all tokens with Ed25519.",
	})

	// 1. Claim next issue via `pb issue claim --role svc-builder --json`.
	out, err := runOrchPB(t, mem, ephemeralDir, "issue", "claim", "--role", "svc-builder", "--json")
	if err != nil {
		t.Fatalf("issue claim: %v", err)
	}
	var claimRes model.ClaimIssueResult
	if err := json.Unmarshal([]byte(out), &claimRes); err != nil {
		t.Fatalf("decode claim json: %v\n%s", err, out)
	}
	if !claimRes.Claimed || claimRes.Issue == nil || claimRes.Issue.ID != "PAY-1" || claimRes.Issue.Status != model.StatusInProgress {
		t.Fatalf("unexpected claim result: %+v", claimRes)
	}
	if claimRes.Issue.UpdatedAt == "" {
		t.Fatalf("expected updated_at timestamp on claimed issue JSON")
	}

	// 2. Start turn 1 with Gemini Decisions JSON payload.
	decJSON := `{"effort_score":0.82,"choice_probs":{"claude":0.7,"gemini":0.3},"guardrail_ok":true}`
	out, err = runOrchPB(t, mem, ephemeralDir,
		"turn", "start", "PAY-1",
		"--role", "svc-builder",
		"--runner", "claude",
		"--model", "claude-sonnet-4-6",
		"--effort", "high",
		"--decision-json", decJSON,
		"--base-sha", "aaa111",
		"--pr-number", "17",
		"--pr-branch", "feat/pay-1",
		"--json",
	)
	if err != nil {
		t.Fatalf("turn start: %v", err)
	}
	if !strings.Contains(out, `"turn_number": 1`) {
		t.Fatalf("expected turn_number 1, got:\n%s", out)
	}

	// 3. Complete turn 1 -> moves issue to in_review with active_head_sha.
	out, err = runOrchPB(t, mem, ephemeralDir,
		"turn", "complete", "PAY-1",
		"--head-sha", "bbb222",
		"--outcome", "in_review",
		"--cost-usd", "0.42",
		"--json",
	)
	if err != nil {
		t.Fatalf("turn complete: %v", err)
	}
	if !strings.Contains(out, `"status": "in_review"`) {
		t.Fatalf("expected in_review status, got:\n%s", out)
	}

	// 4. First reviewer (svc-security) requests changes; barrier is NOT complete yet!
	secFindings := `[{"severity":"high","file":"auth/jwt.go","line":21,"message":"Missing exp claim check"}]`
	if _, err := runOrchPB(t, mem, ephemeralDir,
		"review", "submit", "PAY-1",
		"--sha", "bbb222",
		"--role", "svc-security",
		"--verdict", "changes_requested",
		"--summary", "Check exp claim",
		"--findings", secFindings,
		"--json",
	); err != nil {
		t.Fatalf("review submit security: %v", err)
	}

	out, err = runOrchPB(t, mem, ephemeralDir, "review", "barrier", "PAY-1", "--sha", "bbb222", "--json")
	if err != nil {
		t.Fatalf("review barrier pending: %v", err)
	}
	var barrier model.ReviewBarrierResult
	if err := json.Unmarshal([]byte(out), &barrier); err != nil {
		t.Fatalf("decode barrier: %v", err)
	}
	if barrier.Complete || barrier.Outcome != "pending" || !barrier.IsActiveSHA || len(barrier.MissingReviewers) != 1 || barrier.MissingReviewers[0] != "svc-qa" {
		t.Fatalf("expected pending active-SHA barrier waiting for svc-qa, got: %+v", barrier)
	}

	// 5. Second reviewer (svc-qa) also flags the same finding + a test gap -> barrier completes as changes_requested.
	qaFindings := `[
		{"severity":"high","file":"./auth/jwt.go","line":21,"message":"Missing exp claim check","suggestion":"Validate exp with leeway"},
		{"severity":"medium","file":"auth/jwt_test.go","line":10,"message":"Add expired token test"}
	]`
	if _, err := runOrchPB(t, mem, ephemeralDir,
		"review", "submit", "PAY-1",
		"--sha", "bbb222",
		"--role", "svc-qa",
		"--verdict", "changes_requested",
		"--findings", qaFindings,
		"--json",
	); err != nil {
		t.Fatalf("review submit qa: %v", err)
	}

	out, err = runOrchPB(t, mem, ephemeralDir, "review", "barrier", "PAY-1", "--sha", "bbb222", "--json")
	if err != nil {
		t.Fatalf("review barrier complete: %v", err)
	}
	if err := json.Unmarshal([]byte(out), &barrier); err != nil {
		t.Fatalf("decode barrier: %v", err)
	}
	if !barrier.Complete || barrier.Outcome != "changes_requested" {
		t.Fatalf("expected complete changes_requested barrier, got: %+v", barrier)
	}

	// 6. Single-call context bundle (`pb context PAY-1 --json`) includes active rules, staged proposed rule+ADR, and deduplicated findings!
	out, err = runOrchPB(t, mem, ephemeralDir, "context", "PAY-1", "--json")
	if err != nil {
		t.Fatalf("context PAY-1: %v", err)
	}
	var bundle model.IssueContextBundle
	if err := json.Unmarshal([]byte(out), &bundle); err != nil {
		t.Fatalf("decode context bundle: %v", err)
	}
	if len(bundle.Rules) != 1 || bundle.Rules[0].Key != "global-no-secrets" {
		t.Fatalf("expected 1 active global rule, got %+v", bundle.Rules)
	}
	if len(bundle.ProposedRules) != 1 || bundle.ProposedRules[0].Key != "jwt-alg-whitelist" {
		t.Fatalf("expected 1 staged proposed rule, got %+v", bundle.ProposedRules)
	}
	if len(bundle.ProposedADRs) != 1 || bundle.ProposedADRs[0].ID != "ADR-0001" {
		t.Fatalf("expected 1 staged proposed ADR, got %+v", bundle.ProposedADRs)
	}
	if len(bundle.ReviewFindings) != 2 {
		t.Fatalf("expected 2 deduplicated findings from latest turn, got %d: %+v", len(bundle.ReviewFindings), bundle.ReviewFindings)
	}
	if len(bundle.ReviewFindings[0].Reviewers) != 2 {
		t.Fatalf("expected shared finding attributed to both reviewers, got %+v", bundle.ReviewFindings[0])
	}

	// 7. Turn 2 fixes issues -> both reviewers approve -> signoff promotes proposed rules & ADRs atomically!
	if _, err := runOrchPB(t, mem, ephemeralDir, "turn", "start", "PAY-1", "--runner", "codex", "--effort", "medium", "--json"); err != nil {
		t.Fatalf("turn 2 start: %v", err)
	}
	if _, err := runOrchPB(t, mem, ephemeralDir, "turn", "complete", "PAY-1", "--head-sha", "ccc333", "--json"); err != nil {
		t.Fatalf("turn 2 complete: %v", err)
	}
	if _, err := runOrchPB(t, mem, ephemeralDir, "review", "submit", "PAY-1", "--sha", "ccc333", "--role", "svc-security", "--verdict", "approved", "--json"); err != nil {
		t.Fatalf("review approve security: %v", err)
	}
	if _, err := runOrchPB(t, mem, ephemeralDir, "review", "submit", "PAY-1", "--sha", "ccc333", "--role", "svc-qa", "--verdict", "approved", "--json"); err != nil {
		t.Fatalf("review approve qa: %v", err)
	}

	out, err = runOrchPB(t, mem, ephemeralDir, "issue", "signoff", "PAY-1", "--merge-sha", "ddd444", "--reason", "merged", "--json")
	if err != nil {
		t.Fatalf("issue signoff: %v", err)
	}
	var signoff model.SignoffResult
	if err := json.Unmarshal([]byte(out), &signoff); err != nil {
		t.Fatalf("decode signoff: %v", err)
	}
	if signoff.Issue.Status != model.StatusSignedOff || signoff.Issue.VerifiedCommit != "ddd444" {
		t.Fatalf("unexpected signoff issue: %+v", signoff.Issue)
	}
	if len(signoff.PromotedRules) != 1 || signoff.PromotedRules[0] != "jwt-alg-whitelist" {
		t.Fatalf("expected jwt-alg-whitelist promoted, got %+v", signoff.PromotedRules)
	}
	if len(signoff.PromotedADRs) != 1 || signoff.PromotedADRs[0] != "ADR-0001" {
		t.Fatalf("expected ADR-0001 promoted, got %+v", signoff.PromotedADRs)
	}
}

func TestImportMarkdownIdempotentCLI(t *testing.T) {
	// Build a standalone Markdown Pebble repo first.
	srcDir := t.TempDir()
	if _, _, err := runPB(srcDir, "", nil, "init", "--prefix", "mig"); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, _, err := runPB(srcDir, "", nil, "adr", "new", "Use Postgres", "--summary", "Use PG.", "--accept"); err != nil {
		t.Fatalf("adr new: %v", err)
	}
	if _, _, err := runPB(srcDir, "", nil, "rule", "set", "no-cgo", "--title", "No CGO", "--body", "Keep CGO_ENABLED=0."); err != nil {
		t.Fatalf("rule set: %v", err)
	}
	out1, _, err := runPB(srcDir, "", nil, "new", "First issue", "--priority", "1", "--json")
	if err != nil {
		t.Fatalf("new issue 1: %v", err)
	}
	var iss1 model.Issue
	_ = json.Unmarshal([]byte(out1), &iss1)
	if _, _, err := runPB(srcDir, "", nil, "new", "Blocked issue", "--blocked-by", iss1.ID, "--adr", "ADR-0001"); err != nil {
		t.Fatalf("new issue 2: %v", err)
	}

	mem := newMemoryOrchStore("migrated-proj", srcDir)

	// Run 1: creates 2 issues, 1 ADR, 1 rule.
	out, err := runOrchPB(t, mem, srcDir, "import", "markdown", "--project", "migrated-proj", "--dir", srcDir, "--json")
	if err != nil {
		t.Fatalf("import markdown run 1: %v", err)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode import json: %v\n%s", err, out)
	}
	if res["issues_created"].(float64) != 2 || res["adrs_imported"].(float64) != 1 || res["rules_imported"].(float64) != 1 {
		t.Fatalf("unexpected run 1 result: %+v", res)
	}

	// Run 2 (idempotency): updates 2 issues, creates 0 new duplicates!
	out, err = runOrchPB(t, mem, srcDir, "import", "markdown", "--project", "migrated-proj", "--dir", srcDir, "--json")
	if err != nil {
		t.Fatalf("import markdown run 2: %v", err)
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode import json run 2: %v", err)
	}
	if res["issues_created"].(float64) != 0 || res["issues_updated"].(float64) != 2 {
		t.Fatalf("expected idempotent update on run 2, got: %+v", res)
	}

	// Verify @file JSON loading for --findings and --decision-json.
	fPath := filepath.Join(t.TempDir(), "decision.json")
	if err := os.WriteFile(fPath, []byte(`{"confidence":0.95}`), 0o644); err != nil {
		t.Fatalf("write decision file: %v", err)
	}
	if _, err := runOrchPB(t, mem, srcDir, "turn", "start", iss1.ID, "--runner", "gemini", "--decision-json", "@"+fPath, "--json"); err != nil {
		t.Fatalf("turn start with @file decision-json: %v", err)
	}
}

func TestSubprocessJSONContractAndRecoveryCLI(t *testing.T) {
	dir := t.TempDir()
	mem := newMemoryOrchStore("orchd-test", dir)

	// 1. Empty-queue `pb issue claim --json` exits 0 with {"claimed": false, "issue": null}.
	out, err := runOrchPB(t, mem, dir, "issue", "claim", "--role", "svc-builder", "--json")
	if err != nil {
		t.Fatalf("empty-queue claim should exit 0, got err=%v out=%s", err, out)
	}
	var emptyClaim model.ClaimIssueResult
	if err := json.Unmarshal([]byte(out), &emptyClaim); err != nil {
		t.Fatalf("decode empty claim JSON: %v\n%s", err, out)
	}
	if emptyClaim.Claimed || emptyClaim.Issue != nil {
		t.Fatalf("expected {claimed:false, issue:null}, got %+v", emptyClaim)
	}

	// 2. Structured JSON error envelope on error with `--json` + non-zero exit code.
	out, err = runOrchPB(t, mem, dir, "context", "NOPE-999", "--json")
	if err == nil || model.ExitCode(err) == 0 {
		t.Fatalf("expected non-zero error for missing issue")
	}
	var errEnv model.JSONErrorEnvelope
	if uErr := json.Unmarshal([]byte(out), &errEnv); uErr != nil {
		t.Fatalf("expected valid JSON error envelope on stdout, got parse err=%v raw=%q", uErr, out)
	}
	if errEnv.Code != model.ErrCodeNotFound || errEnv.Error == "" {
		t.Fatalf("unexpected error envelope: %+v", errEnv)
	}

	// 3. Pre-turn orphaned claim recovery (died between claim and turn start): no turn burned!
	_, _ = mem.CreateIssue(context.Background(), &model.Issue{
		ID:           "REC-1",
		Title:        "Crash recovery test",
		Status:       model.StatusTriaged,
		Type:         model.TypeTask,
		Priority:     1,
		AssignedRole: "svc-builder",
		MaxTurns:     5,
	})
	if _, err := runOrchPB(t, mem, dir, "issue", "claim", "--role", "svc-builder", "--json"); err != nil {
		t.Fatalf("claim REC-1: %v", err)
	}
	out, err = runOrchPB(t, mem, dir, "issue", "recover", "REC-1", "--reason", "systemd unit died pre-turn", "--json")
	if err != nil {
		t.Fatalf("recover pre-turn: %v", err)
	}
	var rec model.RecoverIssueResult
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		t.Fatalf("decode recover json: %v\n%s", err, out)
	}
	if rec.Mode != "pre_turn" || rec.NewStatus != model.StatusTriaged || rec.Issue.TurnCount != 0 || rec.RecoveredTurn != nil {
		t.Fatalf("unexpected pre-turn recovery result: %+v", rec)
	}

	// 4. Reviewable `turn complete --outcome completed` REQUIRES --head-sha.
	if _, err := runOrchPB(t, mem, dir, "issue", "claim", "--role", "svc-builder", "--json"); err != nil {
		t.Fatalf("re-claim REC-1: %v", err)
	}
	if _, err := runOrchPB(t, mem, dir, "turn", "start", "REC-1", "--runner", "claude", "--json"); err != nil {
		t.Fatalf("turn start 1: %v", err)
	}
	out, err = runOrchPB(t, mem, dir, "turn", "complete", "REC-1", "--outcome", "completed", "--json")
	if err == nil {
		t.Fatalf("expected validation error when --head-sha omitted for completed turn")
	}
	if uErr := json.Unmarshal([]byte(out), &errEnv); uErr != nil || errEnv.Code != model.ErrCodeValidation {
		t.Fatalf("expected validation_error JSON envelope, got %q (%v)", out, uErr)
	}

	// 5. Failed/timed_out `turn complete` succeeds WITHOUT --head-sha (head_sha=null, returns to triaged).
	out, err = runOrchPB(t, mem, dir, "turn", "complete", "REC-1", "--outcome", "timed_out", "--log-path", "/var/log/pb/t1.log", "--json")
	if err != nil {
		t.Fatalf("turn complete timed_out without head_sha: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"head_sha": null`) || !strings.Contains(out, `"status": "triaged"`) {
		t.Fatalf("expected head_sha=null and status=triaged, got:\n%s", out)
	}

	// 6. Mid-turn SIGKILL recovery via `pb issue recover` closes unfinished turn and returns to triaged.
	if _, err := runOrchPB(t, mem, dir, "issue", "claim", "--role", "svc-builder", "--json"); err != nil {
		t.Fatalf("claim turn 2: %v", err)
	}
	if _, err := runOrchPB(t, mem, dir, "turn", "start", "REC-1", "--runner", "gemini", "--json"); err != nil {
		t.Fatalf("turn start 2: %v", err)
	}
	out, err = runOrchPB(t, mem, dir, "issue", "recover", "REC-1", "--reason", "OOMKilled (exit 137)", "--outcome", "aborted", "--log-path", "/var/log/pb/t2.log", "--json")
	if err != nil {
		t.Fatalf("recover mid-turn: %v\n%s", err, out)
	}
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		t.Fatalf("decode mid-turn recover: %v\n%s", err, out)
	}
	if rec.Mode != "mid_turn" || rec.NewStatus != model.StatusTriaged || rec.Issue.TurnCount != 2 || rec.RecoveredTurn == nil || rec.RecoveredTurn.CompletedAt == nil {
		t.Fatalf("unexpected mid-turn recovery result: %+v", rec)
	}
}
