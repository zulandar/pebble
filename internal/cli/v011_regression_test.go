package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/render"
	"github.com/zulandar/pebble/internal/store"
)

func TestBeadsImportDependencyFiltering(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := runPB(dir, "", nil, "init", "--prefix", "wol"); err != nil {
		t.Fatalf("init failed: %v", err)
	}

	jsonlPath := filepath.Join(dir, "export.jsonl")
	fixture := strings.Join([]string{
		`{"id":"wol-epic","title":"Root Epic","status":"open","issue_type":"epic","priority":1}`,
		`{"id":"wol-origin","title":"Origin Issue","status":"closed","issue_type":"task","priority":2}`,
		`{"id":"wol-a","title":"Issue A","status":"open","issue_type":"task","priority":1,"dependencies":[{"issue_id":"wol-a","depends_on_id":"wol-epic","type":"parent-child"},{"issue_id":"wol-a","depends_on_id":"wol-origin","type":"discovered-from"},{"issue_id":"wol-a","depends_on_id":"wol-b","type":"relates-to"},{"issue_id":"wol-a","depends_on_id":"wol-c","type":"related"},{"issue_id":"wol-a","depends_on_id":"wol-a","type":"blocks"},{"issue_id":"wol-a","depends_on_id":"wol-origin","type":"duplicates"},{"issue_id":"wol-a","depends_on_id":"wol-origin","type":"supersedes"},{"issue_id":"wol-a","depends_on_id":"wol-origin","type":"replies-to"}]}`,
		`{"id":"wol-b","title":"Issue B","status":"open","issue_type":"task","priority":1,"dependencies":[{"issue_id":"wol-b","depends_on_id":"wol-a","type":"relates-to"},{"issue_id":"wol-b","depends_on_id":"wol-c","type":"related"}]}`,
		`{"id":"wol-c","title":"Issue C","status":"open","issue_type":"task","priority":2,"dependencies":[{"issue_id":"wol-c","depends_on_id":"wol-a","type":"blocks"},{"issue_id":"wol-c","depends_on_id":"wol-a","type":"blocks"},{"issue_id":"wol-c","depends_on_id":"wol-b","type":"relates-to"}]}`,
	}, "\n") + "\n"

	if err := os.WriteFile(jsonlPath, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, _, err := runPB(dir, "", nil, "import", "beads", jsonlPath); err != nil {
		t.Fatalf("import beads failed: %v", err)
	}

	// Verify wol-a: parent=wol-epic, discovered_from=wol-origin, blocked_by is empty (self-edge & non-blocking types ignored)
	outA, _, err := runPB(dir, "", nil, "show", "wol-a", "--json")
	if err != nil {
		t.Fatalf("show wol-a failed: %v", err)
	}
	var showA render.ShowPayload
	_ = json.Unmarshal([]byte(outA), &showA)
	if showA.Issue.Parent != "wol-epic" || showA.Issue.DiscoveredFrom != "wol-origin" {
		t.Fatalf("unexpected parent/discovered_from on wol-a: %+v", showA.Issue)
	}
	if len(showA.Issue.BlockedBy) != 0 {
		t.Fatalf("expected wol-a blocked_by to be empty, got %v", showA.Issue.BlockedBy)
	}

	// Verify wol-b: blocked_by is empty (bidirectional relates-to ignored)
	outB, _, err := runPB(dir, "", nil, "show", "wol-b", "--json")
	if err != nil {
		t.Fatalf("show wol-b failed: %v", err)
	}
	var showB render.ShowPayload
	_ = json.Unmarshal([]byte(outB), &showB)
	if len(showB.Issue.BlockedBy) != 0 {
		t.Fatalf("expected wol-b blocked_by to be empty, got %v", showB.Issue.BlockedBy)
	}

	// Verify wol-c: blocked_by == [wol-a] (deduplicated, relates-to wol-b ignored)
	outC, _, err := runPB(dir, "", nil, "show", "wol-c", "--json")
	if err != nil {
		t.Fatalf("show wol-c failed: %v", err)
	}
	var showC render.ShowPayload
	_ = json.Unmarshal([]byte(outC), &showC)
	if len(showC.Issue.BlockedBy) != 1 || showC.Issue.BlockedBy[0] != "wol-a" {
		t.Fatalf("expected wol-c blocked_by=[wol-a], got %v", showC.Issue.BlockedBy)
	}

	// Both wol-a and wol-b must be ready; wol-c must be blocked by wol-a
	readyOut, _, err := runPB(dir, "", nil, "ready", "--json")
	if err != nil {
		t.Fatalf("ready failed: %v", err)
	}
	if !strings.Contains(readyOut, `"wol-a"`) || !strings.Contains(readyOut, `"wol-b"`) {
		t.Fatalf("expected wol-a and wol-b to be ready, got:\n%s", readyOut)
	}
	if strings.Contains(readyOut, `"wol-c"`) {
		t.Fatalf("expected wol-c to remain blocked by wol-a, got:\n%s", readyOut)
	}

	// Subsequent pb update on wol-a and wol-b must succeed cleanly (no phantom cycle)
	if _, _, err := runPB(dir, "", nil, "update", "wol-a", "--note", "triaged"); err != nil {
		t.Fatalf("update wol-a failed: %v", err)
	}
	if _, _, err := runPB(dir, "", nil, "update", "wol-b", "--add-label", "verified"); err != nil {
		t.Fatalf("update wol-b failed: %v", err)
	}
}

func TestUpdateWithPreExistingUnrelatedCycle(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Init(dir, "cyc", "docs/adr")
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	nowStr := model.FormatTimeUTC(time.Now())

	// Manually inject a pre-existing 2-node cycle on two closed issues (c1 <-> c2)
	seedIssues := []*model.Issue{
		{ID: "c1", Title: "Closed Cycle 1", Status: model.StatusClosed, Type: model.TypeTask, Priority: 2, BlockedBy: []string{"c2"}, CreatedAt: nowStr, UpdatedAt: nowStr, ClosedAt: nowStr},
		{ID: "c2", Title: "Closed Cycle 2", Status: model.StatusClosed, Type: model.TypeTask, Priority: 2, BlockedBy: []string{"c1"}, CreatedAt: nowStr, UpdatedAt: nowStr, ClosedAt: nowStr},
		{ID: "open-1", Title: "Open 1", Status: model.StatusOpen, Type: model.TypeTask, Priority: 1, BlockedBy: []string{"open-2"}, CreatedAt: nowStr, UpdatedAt: nowStr},
		{ID: "open-2", Title: "Open 2", Status: model.StatusOpen, Type: model.TypeTask, Priority: 1, BlockedBy: []string{"open-3"}, CreatedAt: nowStr, UpdatedAt: nowStr},
		{ID: "open-3", Title: "Open 3", Status: model.StatusOpen, Type: model.TypeTask, Priority: 1, CreatedAt: nowStr, UpdatedAt: nowStr},
	}
	for _, iss := range seedIssues {
		if err := s.WriteIssue(iss); err != nil {
			t.Fatalf("WriteIssue %s: %v", iss.ID, err)
		}
	}

	// 1. Editing non-graph fields on an unrelated open issue succeeds
	if _, _, err := runPB(dir, "", nil, "update", "open-1", "--note", "hi"); err != nil {
		t.Fatalf("update open-1 --note failed with unrelated closed cycle: %v", err)
	}

	// 2. Removing a blocker on open-1 succeeds
	if _, _, err := runPB(dir, "", nil, "update", "open-1", "--rm-blocker", "open-2"); err != nil {
		t.Fatalf("update open-1 --rm-blocker failed with unrelated closed cycle: %v", err)
	}

	// 3. Adding a cycle-introducing blocker on open-3 STILL fails with exit code 1 and exact cycle path
	_, _, err = runPB(dir, "", nil, "update", "open-3", "--add-blocker", "open-2")
	if model.ExitCode(err) != model.ExitError || err == nil || !strings.Contains(err.Error(), "cycle detected:") {
		t.Fatalf("expected cycle error (exit 1) when adding open-3 -> open-2, got code=%d err=%v", model.ExitCode(err), err)
	}
	if !strings.Contains(err.Error(), "open-3 -> open-2 -> open-3") && !strings.Contains(err.Error(), "open-2 -> open-3 -> open-2") {
		t.Fatalf("expected exact cycle path in error, got: %v", err)
	}

	// 4. Repairing the closed cycle itself via `pb update c1 --rm-blocker c2` succeeds!
	if _, _, err := runPB(dir, "", nil, "update", "c1", "--rm-blocker", "c2"); err != nil {
		t.Fatalf("expected repair via 'pb update c1 --rm-blocker c2' to succeed, got: %v", err)
	}
	outC1, _, err := runPB(dir, "", nil, "show", "c1", "--json")
	if err != nil {
		t.Fatalf("show c1 failed: %v", err)
	}
	var showC1 render.ShowPayload
	_ = json.Unmarshal([]byte(outC1), &showC1)
	if len(showC1.Issue.BlockedBy) != 0 {
		t.Fatalf("expected c1 blocked_by to be empty after repair, got %v", showC1.Issue.BlockedBy)
	}
}

func TestShowAndNextDefaultKnowledgeTokenCap(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Init(dir, "cap", "docs/adr")
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	nowStr := model.FormatTimeUTC(time.Now())

	// 1. Explicit governing ADR
	explicitADR := &model.ADR{
		ID:        "ADR-0001",
		Title:     "Explicit Governing Architecture",
		Status:    model.ADRAccepted,
		Summary:   "EXPLICIT_ADR_MARKER Always use deterministic reconstruction.",
		CreatedAt: nowStr,
		UpdatedAt: nowStr,
		DecidedAt: nowStr,
		Body:      "## Context\nFULL_CONTEXT_ESSAY_MARKER detailed background.\n\n## Decision\nAlways use deterministic reconstruction.",
	}
	if err := s.WriteADR(explicitADR); err != nil {
		t.Fatal(err)
	}

	// 2. Glob-matched rule
	globRule := &model.Rule{
		Key:       "exact-glob-rule",
		Title:     "Exact Glob Rule",
		Status:    model.RuleActive,
		Globs:     []string{"Assets/Systems/UI/ModalPresenter.cs"},
		UpdatedAt: nowStr,
		Body:      "EXACT_GLOB_MARKER Never mutate layout during OnEnable.",
	}
	if err := s.WriteRule(globRule); err != nil {
		t.Fatal(err)
	}

	// 3. 10 broad tag-matched ADRs and rules (~10 KB total)
	bigPara := strings.Repeat("Broad physics subsystem constraint explaining solver stability, contact offsets, and sleeping thresholds. ", 9)
	for i := 2; i <= 6; i++ {
		adr := &model.ADR{
			ID:        fmt.Sprintf("ADR-%04d", i),
			Title:     fmt.Sprintf("Broad Tag ADR %02d", i),
			Status:    model.ADRAccepted,
			Tags:      []string{"physics"},
			Summary:   fmt.Sprintf("Tag ADR %02d: %s", i, bigPara),
			CreatedAt: nowStr,
			UpdatedAt: nowStr,
			DecidedAt: nowStr,
			Body:      fmt.Sprintf("## Decision\nTag ADR %02d: %s", i, bigPara),
		}
		if err := s.WriteADR(adr); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 5; i++ {
		rule := &model.Rule{
			Key:       fmt.Sprintf("broad-tag-rule-%02d", i),
			Title:     fmt.Sprintf("Broad Tag Rule %02d", i),
			Status:    model.RuleActive,
			Tags:      []string{"physics"},
			UpdatedAt: nowStr,
			Body:      fmt.Sprintf("Tag Rule %02d: %s", i, bigPara),
		}
		if err := s.WriteRule(rule); err != nil {
			t.Fatal(err)
		}
	}

	// Seed issue with large description + acceptance criteria + explicit ADR + file + broad label
	issueBodyMarkerDesc := "UNIQUE_ISSUE_DESCRIPTION_END_MARKER"
	issueBodyMarkerAC := "UNIQUE_ACCEPTANCE_CRITERIA_END_MARKER"
	iss := &model.Issue{
		ID:        "cap-0001",
		Title:     "Fix modal presenter physics HUD",
		Status:    model.StatusOpen,
		Type:      model.TypeBug,
		Priority:  0,
		ADRs:      []string{"ADR-0001"},
		Labels:    []string{"physics", "ui"},
		Files:     []string{"Assets/Systems/UI/ModalPresenter.cs"},
		CreatedAt: nowStr,
		UpdatedAt: nowStr,
		Body: fmt.Sprintf("## Description\n%s\n%s\n\n## Acceptance Criteria\n- %s",
			strings.Repeat("Detailed root cause analysis paragraph. ", 40),
			issueBodyMarkerDesc,
			issueBodyMarkerAC),
	}
	if err := s.WriteIssue(iss); err != nil {
		t.Fatal(err)
	}

	// Test 1: Default `pb show cap-0001` keeps full issue body intact, ranks explicit/glob first,
	// caps Relevant Active Knowledge within default budget (800 tokens = 3200 bytes), and emits (+N more...) footer.
	showOut, _, err := runPB(dir, "", nil, "show", "cap-0001")
	if err != nil {
		t.Fatalf("show failed: %v", err)
	}
	if !strings.Contains(showOut, issueBodyMarkerDesc) || !strings.Contains(showOut, issueBodyMarkerAC) {
		t.Fatalf("default pb show truncated the issue's own Description or Acceptance Criteria")
	}
	idxPos := strings.Index(showOut, "\nRelevant Active Knowledge:\n")
	if idxPos < 0 {
		t.Fatalf("missing Relevant Active Knowledge section:\n%s", showOut)
	}
	knowledgeSec := showOut[idxPos:]
	if len(knowledgeSec) > model.DefaultShowContextTokens*4 {
		t.Fatalf("knowledge section exceeded default %d-token budget (%d bytes): got %d bytes\n%s",
			model.DefaultShowContextTokens, model.DefaultShowContextTokens*4, len(knowledgeSec), knowledgeSec)
	}
	posExplicit := strings.Index(knowledgeSec, "ADR-0001")
	posGlob := strings.Index(knowledgeSec, "exact-glob-rule")
	if posExplicit < 0 || posGlob < 0 || posExplicit > posGlob {
		t.Fatalf("expected ADR-0001 before exact-glob-rule in knowledge section:\n%s", knowledgeSec)
	}
	if !strings.Contains(knowledgeSec, "more matched items; run 'pb context --issue cap-0001' or 'pb show cap-0001 --full-context'") {
		t.Fatalf("expected (+N more matched items...) truncation footer:\n%s", knowledgeSec)
	}

	// Test 2: Default `pb show cap-0001 --json` respects the same cap & reports knowledge_omitted
	showJSON, _, err := runPB(dir, "", nil, "show", "cap-0001", "--json")
	if err != nil {
		t.Fatalf("show --json failed: %v", err)
	}
	var payload render.ShowPayload
	if err := json.Unmarshal([]byte(showJSON), &payload); err != nil {
		t.Fatalf("unmarshal show --json: %v", err)
	}
	if payload.KnowledgeOmitted <= 0 || len(payload.Knowledge)+payload.KnowledgeOmitted != 12 {
		t.Fatalf("expected capped JSON knowledge summing to 12, got kept=%d omitted=%d", len(payload.Knowledge), payload.KnowledgeOmitted)
	}
	if payload.Knowledge[0].ID != "ADR-0001" || payload.Knowledge[1].ID != "exact-glob-rule" {
		t.Fatalf("expected explicit ADR-0001 and exact-glob-rule first in JSON, got %s, %s", payload.Knowledge[0].ID, payload.Knowledge[1].ID)
	}

	// Test 3: Default `pb next` also caps knowledge section and emits footer
	nextOut, _, err := runPB(dir, "", nil, "next")
	if err != nil {
		t.Fatalf("next failed: %v", err)
	}
	if !strings.Contains(nextOut, "more matched items; run 'pb context --issue cap-0001'") {
		t.Fatalf("expected pb next to also apply default knowledge cap:\n%s", nextOut)
	}

	// Test 4: `pb show cap-0001 --full-context` returns ALL 12 matched items without truncation
	fullOut, _, err := runPB(dir, "", nil, "show", "cap-0001", "--full-context")
	if err != nil {
		t.Fatalf("show --full-context failed: %v", err)
	}
	if strings.Contains(fullOut, "more matched items") {
		t.Fatalf("show --full-context should not truncate knowledge")
	}
	if !strings.Contains(fullOut, "FULL_CONTEXT_ESSAY_MARKER") {
		t.Fatalf("show --full-context should include full ADR rationale")
	}

	fullJSON, _, err := runPB(dir, "", nil, "show", "cap-0001", "--full-context", "--json")
	if err != nil {
		t.Fatalf("show --full-context --json failed: %v", err)
	}
	var fullPayload render.ShowPayload
	if err := json.Unmarshal([]byte(fullJSON), &fullPayload); err != nil {
		t.Fatalf("unmarshal full --json: %v", err)
	}
	if len(fullPayload.Knowledge) != 12 || fullPayload.KnowledgeOmitted != 0 {
		t.Fatalf("expected all 12 items and 0 omitted for --full-context, got len=%d omitted=%d", len(fullPayload.Knowledge), fullPayload.KnowledgeOmitted)
	}
}
