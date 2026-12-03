package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zulandar/pebble/internal/cli"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/render"
	"github.com/zulandar/pebble/internal/store"
)

func runPB(dir string, stdin string, nowFn func() time.Time, args ...string) (string, string, error) {
	var outBuf, errBuf bytes.Buffer
	app := &cli.App{
		WorkDir: dir,
		In:      strings.NewReader(stdin),
		Out:     &outBuf,
		Err:     &errBuf,
		Now:     nowFn,
	}
	cmd := cli.NewRootCmd(app)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return outBuf.String(), errBuf.String(), err
}

func TestConcurrencyAndLeases(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := runPB(dir, "", nil, "init", "--prefix", "con"); err != nil {
		t.Fatalf("init failed: %v", err)
	}

	// Create 5 ready issues
	const numIssues = 5
	for i := 0; i < numIssues; i++ {
		if _, _, err := runPB(dir, "", nil, "new", fmt.Sprintf("Task %d", i), "--priority", "1"); err != nil {
			t.Fatalf("new issue %d failed: %v", i, err)
		}
	}

	// 16 parallel goroutines racing to call `next --claim`
	const workers = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	claimed := make(map[string]int)
	successCount := 0

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			out, _, err := runPB(dir, "", nil, "next", "--claim", "--owner", fmt.Sprintf("agent-%d", workerID), "--ttl", "1h", "--json")
			if err != nil {
				return
			}
			var payload render.ShowPayload
			if uErr := json.Unmarshal([]byte(out), &payload); uErr != nil {
				t.Errorf("invalid JSON from worker %d: %v", workerID, uErr)
				return
			}
			mu.Lock()
			claimed[payload.Issue.ID]++
			successCount++
			mu.Unlock()
		}(w)
	}
	wg.Wait()

	if successCount != numIssues {
		t.Fatalf("expected exactly %d successful claims, got %d", numIssues, successCount)
	}
	if len(claimed) != numIssues {
		t.Fatalf("expected %d unique claimed issues, got %d: %v", numIssues, len(claimed), claimed)
	}
	for id, cnt := range claimed {
		if cnt != 1 {
			t.Fatalf("issue %s was double-claimed %d times", id, cnt)
		}
	}

	// Attempt to claim an already-leased issue via `pb update --claim` -> must fail with exit code 2
	var anyID string
	for id := range claimed {
		anyID = id
		break
	}
	_, _, err := runPB(dir, "", nil, "update", anyID, "--claim", "--owner", "intruder")
	if model.ExitCode(err) != model.ExitConflict {
		t.Fatalf("expected exit code 2 for active lease conflict, got code=%d err=%v", model.ExitCode(err), err)
	}

	// Advance clock past lease expiry (2 hours later) -> expired leases become reclaimable!
	futureNow := func() time.Time { return time.Now().UTC().Add(3 * time.Hour) }

	// Verify `pb prime` flags expired leases
	primeOut, _, err := runPB(dir, "", futureNow, "prime")
	if err != nil {
		t.Fatalf("prime failed: %v", err)
	}
	if !strings.Contains(primeOut, "[EXPIRED LEASE]") {
		t.Fatalf("expected prime output to flag [EXPIRED LEASE], got:\n%s", primeOut)
	}

	// Reclaim via `pb update --claim`
	if _, _, err := runPB(dir, "", futureNow, "update", anyID, "--claim", "--owner", "reclaimer-1", "--ttl", "1h"); err != nil {
		t.Fatalf("expected expired lease to be reclaimable via update --claim, got: %v", err)
	}

	// Reclaim another expired issue via `pb next --claim`
	out, _, err := runPB(dir, "", futureNow, "next", "--claim", "--owner", "reclaimer-2", "--ttl", "1h", "--json")
	if err != nil {
		t.Fatalf("expected expired lease to be reclaimable via next --claim, got: %v", err)
	}
	var reclaimed render.ShowPayload
	if err := json.Unmarshal([]byte(out), &reclaimed); err != nil {
		t.Fatalf("unmarshal reclaimed: %v", err)
	}
	if reclaimed.Issue.Owner != "reclaimer-2" {
		t.Fatalf("expected owner reclaimer-2, got %q", reclaimed.Issue.Owner)
	}
}

func TestADRLifecycleGovernanceAndRuleGraduation(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := runPB(dir, "", nil, "init", "--prefix", "gov", "--adr-dir", "architecture/decisions"); err != nil {
		t.Fatalf("init failed: %v", err)
	}

	// Drop a non-ADR README.md in configured adr_dir
	readmePath := filepath.Join(dir, "architecture", "decisions", "README.md")
	if err := os.WriteFile(readmePath, []byte("# Decisions\n\nHuman overview.\n"), 0o644); err != nil {
		t.Fatalf("write README failed: %v", err)
	}

	// 1. Draft ADR-0001 as proposed (default)
	out, _, err := runPB(dir, "", nil, "adr", "new", "Scene Transition Reconstruction",
		"--summary", "Flush joints via limbo scene and reconstruct kinematic for 1 frame.",
		"--context", "LONG_CONTEXT_ESSAY_MARKER dragging joints causes NaN spikes.",
		"--decision", "Quiesce solver and reconstruct.",
		"--alternatives", "LONG_ALTERNATIVES_MARKER DontDestroyOnLoad rejected.",
		"--consequences", "LONG_CONSEQUENCES_MARKER 1-frame curtain.",
		"--tags", "physics,scenes",
		"--globs", "Assets/Systems/Physics/**",
		"--json",
	)
	if err != nil {
		t.Fatalf("adr new failed: %v", err)
	}
	var adr1 model.ADR
	if err := json.Unmarshal([]byte(out), &adr1); err != nil {
		t.Fatalf("unmarshal adr1: %v", err)
	}
	if adr1.ID != "ADR-0001" || adr1.Status != model.ADRProposed {
		t.Fatalf("expected ADR-0001 [proposed], got %+v", adr1)
	}
	expectedADRPath := filepath.Join(dir, "architecture", "decisions", "0001-scene-transition-reconstruction.md")
	if _, err := os.Stat(expectedADRPath); err != nil {
		t.Fatalf("expected ADR file at %s: %v", expectedADRPath, err)
	}

	// Create issue matching ADR-0001 glob
	issOut, _, err := runPB(dir, "", nil, "new", "Fix vehicle joint explosion",
		"--file", "Assets/Systems/Physics/RigCoupler.cs",
		"--label", "physics",
		"--json",
	)
	if err != nil {
		t.Fatalf("new issue failed: %v", err)
	}
	var iss model.Issue
	_ = json.Unmarshal([]byte(issOut), &iss)

	// Proposed ADR must be EXCLUDED from `pb context` and `pb show`, but APPEAR in `pb prime`
	ctxOut, _, err := runPB(dir, "", nil, "context", "--file", "Assets/Systems/Physics/RigCoupler.cs")
	if err != nil {
		t.Fatalf("context failed: %v", err)
	}
	if strings.Contains(ctxOut, "ADR-0001") {
		t.Fatalf("proposed ADR-0001 must NOT appear in pb context:\n%s", ctxOut)
	}

	showOut, _, err := runPB(dir, "", nil, "show", iss.ID)
	if err != nil {
		t.Fatalf("show failed: %v", err)
	}
	if strings.Contains(showOut, "ADR-0001") {
		t.Fatalf("proposed ADR-0001 must NOT appear in pb show:\n%s", showOut)
	}

	primeOut, _, err := runPB(dir, "", nil, "prime")
	if err != nil {
		t.Fatalf("prime failed: %v", err)
	}
	if !strings.Contains(primeOut, "ADR-0001 [proposed] Scene Transition Reconstruction") {
		t.Fatalf("expected proposed ADR-0001 in pb prime output:\n%s", primeOut)
	}
	if strings.Contains(primeOut, "LONG_CONTEXT_ESSAY_MARKER") {
		t.Fatalf("pb prime must never dump ADR bodies:\n%s", primeOut)
	}

	// 2. Accept ADR-0001 (using shorthand "1") -> appears in context & show as Decision-only!
	if _, _, err := runPB(dir, "", nil, "adr", "accept", "1"); err != nil {
		t.Fatalf("adr accept 1 failed: %v", err)
	}

	showOut, _, err = runPB(dir, "", nil, "show", iss.ID)
	if err != nil {
		t.Fatalf("show after accept failed: %v", err)
	}
	if !strings.Contains(showOut, "ADR-0001") || !strings.Contains(showOut, "Flush joints via limbo scene") {
		t.Fatalf("expected accepted ADR-0001 summary in pb show:\n%s", showOut)
	}
	if !strings.Contains(showOut, "pb adr show ADR-0001") {
		t.Fatalf("expected hint 'pb adr show ADR-0001' in pb show:\n%s", showOut)
	}
	if strings.Contains(showOut, "LONG_CONTEXT_ESSAY_MARKER") || strings.Contains(showOut, "LONG_ALTERNATIVES_MARKER") {
		t.Fatalf("pb show default must NOT dump Context/Alternatives essays:\n%s", showOut)
	}

	// With --full-context, full essay IS emitted
	showFull, _, err := runPB(dir, "", nil, "show", iss.ID, "--full-context")
	if err != nil {
		t.Fatalf("show --full-context failed: %v", err)
	}
	if !strings.Contains(showFull, "LONG_CONTEXT_ESSAY_MARKER") {
		t.Fatalf("expected full context to contain Context essay:\n%s", showFull)
	}

	// 3. Create ADR-0002 and supersede 0001 --by 0002
	if _, _, err := runPB(dir, "", nil, "adr", "new", "Scene Transition Reconstruction v2",
		"--summary", "Use deterministic physics world reset pool.",
		"--tags", "physics",
		"--globs", "Assets/Systems/Physics/**",
	); err != nil {
		t.Fatalf("adr new 2 failed: %v", err)
	}

	if _, _, err := runPB(dir, "", nil, "adr", "supersede", "0001", "--by", "0002"); err != nil {
		t.Fatalf("adr supersede failed: %v", err)
	}

	// Verify ADR-0001 disappeared from default context and ADR-0002 appeared
	ctxOut, _, err = runPB(dir, "", nil, "context", "--file", "Assets/Systems/Physics/RigCoupler.cs")
	if err != nil {
		t.Fatalf("context after supersede failed: %v", err)
	}
	if strings.Contains(ctxOut, "ADR-0001") {
		t.Fatalf("superseded ADR-0001 should not appear in default context:\n%s", ctxOut)
	}
	if !strings.Contains(ctxOut, "ADR-0002") {
		t.Fatalf("new ADR-0002 should appear in default context:\n%s", ctxOut)
	}

	// Verify both ADR files have reciprocal links
	adr1Show, _, _ := runPB(dir, "", nil, "adr", "show", "adr-1", "--json")
	var adr1After model.ADR
	_ = json.Unmarshal([]byte(adr1Show), &adr1After)
	if adr1After.Status != model.ADRSuperseded || adr1After.SupersededBy != "ADR-0002" {
		t.Fatalf("expected ADR-0001 superseded by ADR-0002, got %+v", adr1After)
	}
	adr2Show, _, _ := runPB(dir, "", nil, "adr", "show", "2", "--json")
	var adr2After model.ADR
	_ = json.Unmarshal([]byte(adr2Show), &adr2After)
	if adr2After.Status != model.ADRAccepted || adr2After.Supersedes != "ADR-0001" {
		t.Fatalf("expected ADR-0002 accepted superseding ADR-0001, got %+v", adr2After)
	}

	// Superseding non-existent ADR returns helpful hint with `pb adr list`
	_, _, err = runPB(dir, "", nil, "adr", "supersede", "0001", "--by", "9999")
	if err == nil || !strings.Contains(err.Error(), "pb adr list") {
		t.Fatalf("expected helpful hint with 'pb adr list', got: %v", err)
	}

	// 4. Rule lifecycle & graduating a rule into ADR-0002
	if _, _, err := runPB(dir, "", nil, "rule", "set", "physics-joint-gotcha",
		"--title", "Physics Joint Gotcha",
		"--tags", "physics",
		"--globs", "Assets/Systems/Physics/**",
		"--body", "Always reset solver before scene unload.",
	); err != nil {
		t.Fatalf("rule set failed: %v", err)
	}

	ctxOut, _, _ = runPB(dir, "", nil, "context", "--file", "Assets/Systems/Physics/RigCoupler.cs")
	if !strings.Contains(ctxOut, "physics-joint-gotcha") {
		t.Fatalf("expected active rule in context:\n%s", ctxOut)
	}

	if _, _, err := runPB(dir, "", nil, "rule", "supersede", "physics-joint-gotcha", "--by", "ADR-0002"); err != nil {
		t.Fatalf("rule supersede by ADR failed: %v", err)
	}

	ruleJSON, _, _ := runPB(dir, "", nil, "rule", "get", "physics-joint-gotcha", "--json")
	var rAfter model.Rule
	_ = json.Unmarshal([]byte(ruleJSON), &rAfter)
	if rAfter.Status != model.RuleSuperseded || rAfter.SupersededBy != "ADR-0002" {
		t.Fatalf("expected rule superseded by ADR-0002, got %+v", rAfter)
	}

	ctxOut, _, _ = runPB(dir, "", nil, "context", "--file", "Assets/Systems/Physics/RigCoupler.cs")
	if strings.Contains(ctxOut, "physics-joint-gotcha") {
		t.Fatalf("superseded rule must not appear in default context:\n%s", ctxOut)
	}

	// 5. ADR reject & rule rm checks
	if _, _, err := runPB(dir, "", nil, "adr", "new", "Rejected Experiment", "--summary", "Do not use", "--globs", "Assets/Systems/Physics/**"); err != nil {
		t.Fatalf("adr new 3 failed: %v", err)
	}
	if _, _, err := runPB(dir, "", nil, "adr", "reject", "ADR-0003", "--reason", "too complex"); err != nil {
		t.Fatalf("adr reject failed: %v", err)
	}
	ctxOut, _, _ = runPB(dir, "", nil, "context", "--file", "Assets/Systems/Physics/RigCoupler.cs")
	if strings.Contains(ctxOut, "ADR-0003") {
		t.Fatalf("rejected ADR-0003 must not appear in default context:\n%s", ctxOut)
	}

	if _, _, err := runPB(dir, "", nil, "rule", "set", "temp-rule", "--title", "Temp", "--body", "Short-lived rule"); err != nil {
		t.Fatalf("rule set temp-rule failed: %v", err)
	}
	if _, _, err := runPB(dir, "", nil, "rule", "rm", "temp-rule"); err != nil {
		t.Fatalf("rule rm temp-rule failed: %v", err)
	}
	if _, _, err := runPB(dir, "", nil, "rule", "get", "temp-rule"); err == nil {
		t.Fatalf("expected error getting deleted rule")
	}
}

func TestIncrementalIndexRecoveryAndExternalEdits(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := runPB(dir, "", nil, "init", "--prefix", "idx"); err != nil {
		t.Fatalf("init failed: %v", err)
	}

	out, _, err := runPB(dir, "", nil, "new", "Initial Title", "--label", "alpha", "--json")
	if err != nil {
		t.Fatalf("new failed: %v", err)
	}
	var iss model.Issue
	_ = json.Unmarshal([]byte(out), &iss)

	dbPath := filepath.Join(dir, ".pebble", ".cache", "index.db")

	// 1. Delete index.db -> transparent rebuild
	if err := os.Remove(dbPath); err != nil {
		t.Fatalf("remove index.db: %v", err)
	}
	ready1, _, err := runPB(dir, "", nil, "ready", "--json")
	if err != nil {
		t.Fatalf("ready after delete failed: %v", err)
	}
	if !strings.Contains(ready1, iss.ID) {
		t.Fatalf("expected issue %s after rebuild, got: %s", iss.ID, ready1)
	}

	// 2. Corrupt index.db with garbage bytes -> transparent rebuild
	if err := os.WriteFile(dbPath, []byte("THIS IS CORRUPTED GARBAGE NOT SQLITE!!!"), 0o644); err != nil {
		t.Fatalf("corrupt index.db: %v", err)
	}
	ready2, _, err := runPB(dir, "", nil, "ready", "--json")
	if err != nil {
		t.Fatalf("ready after corruption failed: %v", err)
	}
	if ready1 != ready2 {
		t.Fatalf("expected identical query results after corruption rebuild:\n%s\nvs\n%s", ready1, ready2)
	}

	// 3. Manual external edit to markdown file is reflected immediately
	issPath := filepath.Join(dir, ".pebble", "issues", iss.ID+".md")
	raw, err := os.ReadFile(issPath)
	if err != nil {
		t.Fatalf("read issue file: %v", err)
	}
	modified := strings.Replace(string(raw), "Initial Title", "Manually Edited External Title", 1)
	if err := os.WriteFile(issPath, []byte(modified), 0o644); err != nil {
		t.Fatalf("write external edit: %v", err)
	}
	// Ensure mtime differs even on coarse filesystems
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(issPath, future, future)

	listOut, _, err := runPB(dir, "", nil, "list", "--query", "Manually Edited External")
	if err != nil {
		t.Fatalf("list after external edit failed: %v", err)
	}
	if !strings.Contains(listOut, "Manually Edited External Title") {
		t.Fatalf("expected external edit reflected immediately in FTS5 search, got:\n%s", listOut)
	}
}

func TestBatchAtomicityAndRefs(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := runPB(dir, "", nil, "init", "--prefix", "bat"); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if _, _, err := runPB(dir, "", nil, "adr", "new", "UI Modal Policy", "--summary", "Load via UXML", "--accept"); err != nil {
		t.Fatalf("adr new failed: %v", err)
	}

	// 1. Failing batch (introduces cycle) must write ZERO files
	cyclicYAML := `
create:
  - ref: $a
    title: Task A
    blocked_by: [$b]
  - ref: $b
    title: Task B
    blocked_by: [$a]
`
	if _, _, err := runPB(dir, cyclicYAML, nil, "batch"); err == nil || !strings.Contains(err.Error(), "cycle detected") {
		t.Fatalf("expected cycle error in batch, got: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, ".pebble", "issues"))
	if len(entries) != 0 {
		t.Fatalf("expected zero issue files after failed cyclic batch, found %d", len(entries))
	}

	// 2. Failing batch (broken ADR reference) must write ZERO files
	brokenADRYAML := `
create:
  - ref: $ok
    title: Valid Task
  - ref: $bad
    title: Bad ADR Task
    adrs: [ADR-9999]
`
	if _, _, err := runPB(dir, brokenADRYAML, nil, "batch"); err == nil {
		t.Fatalf("expected error for missing ADR in batch")
	}
	entries, _ = os.ReadDir(filepath.Join(dir, ".pebble", "issues"))
	if len(entries) != 0 {
		t.Fatalf("expected zero issue files after failed ADR batch, found %d", len(entries))
	}

	// 3. Valid batch with parent + blocked_by + adrs + files
	validYAML := `
create:
  - ref: $epic
    title: Phase 3 Stabilization
    type: epic
    priority: 0
  - ref: $ui
    title: Fix modal UXML loading
    type: bug
    priority: 0
    parent: $epic
    adrs: [ADR-0001]
    files: [Assets/Systems/UI/WorkingLoadHudPresenter.cs]
  - ref: $build
    title: Verify Windows standalone build
    type: task
    priority: 0
    parent: $epic
    blocked_by: [$ui]
`
	out, _, err := runPB(dir, validYAML, nil, "batch", "--json")
	if err != nil {
		t.Fatalf("valid batch failed: %v", err)
	}
	var res struct {
		Refs    map[string]string `json:"refs"`
		Created []string          `json:"created"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("unmarshal batch result: %v", err)
	}
	epicID := res.Refs["$epic"]
	uiID := res.Refs["$ui"]
	buildID := res.Refs["$build"]
	if uiID != epicID+".1" || buildID != epicID+".2" {
		t.Fatalf("expected sequential child IDs %s.1 and %s.2, got ui=%s build=%s", epicID, epicID, uiID, buildID)
	}

	// $ui should be ready, $build should be blocked by $ui
	readyOut, _, err := runPB(dir, "", nil, "ready", "--parent", epicID, "--json")
	if err != nil {
		t.Fatalf("ready failed: %v", err)
	}
	if !strings.Contains(readyOut, uiID) || strings.Contains(readyOut, buildID) {
		t.Fatalf("expected only %s ready under epic, got:\n%s", uiID, readyOut)
	}
}

func TestCloseVerifyCommitAutoAndBeadsImport(t *testing.T) {
	dir := t.TempDir()
	// Init git repo so --commit auto works
	for _, gitArgs := range [][]string{
		{"init"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
	} {
		cmd := exec.Command("git", gitArgs...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", gitArgs, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, gitArgs := range [][]string{{"add", "."}, {"commit", "-m", "init"}} {
		cmd := exec.Command("git", gitArgs...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", gitArgs, err, out)
		}
	}

	if _, _, err := runPB(dir, "", nil, "init", "--prefix", "ver"); err != nil {
		t.Fatalf("init failed: %v", err)
	}

	// Issue with failing verify command
	failOut, _, err := runPB(dir, "", nil, "new", "Failing verify", "--verify", "exit 1", "--json")
	if err != nil {
		t.Fatalf("new failing issue: %v", err)
	}
	var failIss model.Issue
	_ = json.Unmarshal([]byte(failOut), &failIss)

	_, _, err = runPB(dir, "", nil, "close", failIss.ID, "--run-verify")
	if model.ExitCode(err) != model.ExitVerifyFailed {
		t.Fatalf("expected exit code 3 on failed verify, got code=%d err=%v", model.ExitCode(err), err)
	}

	// Issue with passing verify + dependent issue to test --suggest-next
	passOut, _, err := runPB(dir, "", nil, "new", "Passing verify", "--verify", "echo ok", "--json")
	if err != nil {
		t.Fatalf("new passing issue: %v", err)
	}
	var passIss model.Issue
	_ = json.Unmarshal([]byte(passOut), &passIss)

	depOut, _, err := runPB(dir, "", nil, "new", "Downstream work", "--blocked-by", passIss.ID, "--json")
	if err != nil {
		t.Fatalf("new downstream issue: %v", err)
	}
	var depIss model.Issue
	_ = json.Unmarshal([]byte(depOut), &depIss)

	// Blocked claim must fail with exit code 2 and helpful hint
	_, _, err = runPB(dir, "", nil, "update", depIss.ID, "--claim")
	if model.ExitCode(err) != model.ExitConflict || !strings.Contains(err.Error(), "pb show "+passIss.ID) {
		t.Fatalf("expected blocked claim exit code 2 with 'pb show' hint, got code=%d err=%v", model.ExitCode(err), err)
	}

	closeOut, _, err := runPB(dir, "", nil, "close", passIss.ID, "--run-verify", "--commit", "auto", "--reason", "done", "--suggest-next", "--json")
	if err != nil {
		t.Fatalf("close failed: %v", err)
	}
	var closeRes struct {
		Closed         []model.Issue         `json:"closed"`
		NewlyUnblocked []render.CompactIssue `json:"newly_unblocked"`
	}
	if err := json.Unmarshal([]byte(closeOut), &closeRes); err != nil {
		t.Fatalf("unmarshal close result: %v", err)
	}
	if len(closeRes.Closed) != 1 || closeRes.Closed[0].VerifiedCommit == "" {
		t.Fatalf("expected verified_commit populated via --commit auto, got %+v", closeRes.Closed)
	}
	if len(closeRes.NewlyUnblocked) != 1 || closeRes.NewlyUnblocked[0].ID != depIss.ID {
		t.Fatalf("expected %s in newly_unblocked, got %+v", depIss.ID, closeRes.NewlyUnblocked)
	}

	// Typo suggestion test (Levenshtein <= 2)
	typoID := passIss.ID[:len(passIss.ID)-1] + "z"
	if typoID == passIss.ID {
		typoID = passIss.ID[:len(passIss.ID)-1] + "0"
	}
	_, _, err = runPB(dir, "", nil, "show", typoID)
	if err == nil || !strings.Contains(err.Error(), "Did you mean") {
		t.Fatalf("expected typo suggestion for %s, got: %v", typoID, err)
	}

	// Beads JSONL importer test
	jsonlPath := filepath.Join(dir, "beads.jsonl")
	jsonlContent := `{"id":"bd-001","title":"Epic from beads","status":"open","issue_type":"epic","priority":1,"description":"Root epic"}
{"id":"bd-002","title":"Child from beads","status":"open","issue_type":"bug","priority":0,"labels":["imported"],"dependencies":[{"issue_id":"bd-002","depends_on_id":"bd-001","type":"parent-child"},{"issue_id":"bd-002","depends_on_id":"bd-003","type":"blocks"}]}
{"id":"bd-003","title":"Blocker from beads","status":"closed","issue_type":"task","priority":2,"closed_at":"2026-12-01T10:00:00Z","close_reason":"shipped"}
`
	if err := os.WriteFile(jsonlPath, []byte(jsonlContent), 0o644); err != nil {
		t.Fatal(err)
	}
	impOut, _, err := runPB(dir, "", nil, "import", "beads", jsonlPath, "--json")
	if err != nil {
		t.Fatalf("import beads failed: %v", err)
	}
	if !strings.Contains(impOut, `"imported": 3`) {
		t.Fatalf("expected 3 imported beads issues, got:\n%s", impOut)
	}
	showImported, _, err := runPB(dir, "", nil, "show", "bd-002", "--json")
	if err != nil {
		t.Fatalf("show imported issue failed: %v", err)
	}
	var impShow render.ShowPayload
	_ = json.Unmarshal([]byte(showImported), &impShow)
	if impShow.Issue.Parent != "bd-001" || len(impShow.Issue.BlockedBy) != 1 || impShow.Issue.BlockedBy[0] != "bd-003" {
		t.Fatalf("unexpected imported issue links: %+v", impShow.Issue)
	}
}

func TestTokenBudgetAndLatencyBenchmark(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Init(dir, "bmk", "docs/adr")
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	nowStr := model.FormatTimeUTC(time.Now())
	longEssay := strings.Repeat("Detailed architectural rationale paragraph explaining tradeoffs, benchmarks, and alternatives considered across multiple iterations. ", 18)

	// Seed 30 ADRs with multi-paragraph rationales (25 accepted, 5 proposed)
	for i := 1; i <= 30; i++ {
		status := model.ADRAccepted
		decided := nowStr
		if i > 25 {
			status = model.ADRProposed
			decided = ""
		}
		globs := []string{fmt.Sprintf("src/module%02d/**", i)}
		if i <= 3 {
			// Make first 3 ADRs match our target issue file
			globs = []string{"src/core/engine/**"}
		}
		adr := &model.ADR{
			ID:        fmt.Sprintf("ADR-%04d", i),
			Title:     fmt.Sprintf("Architectural Decision %02d", i),
			Status:    status,
			Tags:      []string{fmt.Sprintf("mod%02d", i), "architecture"},
			Globs:     globs,
			Summary:   fmt.Sprintf("Enforce invariant #%02d cleanly without cross-module coupling.", i),
			CreatedAt: nowStr,
			UpdatedAt: nowStr,
			DecidedAt: decided,
			Body: fmt.Sprintf("## Context\n%s\n\n## Decision\nEnforce invariant #%02d.\n\n## Alternatives Considered\n%s\n\n## Consequences\n%s",
				longEssay, i, longEssay, longEssay),
		}
		if err := s.WriteADR(adr); err != nil {
			t.Fatalf("WriteADR %d: %v", i, err)
		}
	}

	// Seed 30 Rules
	for i := 1; i <= 30; i++ {
		rule := &model.Rule{
			Key:       fmt.Sprintf("rule-invariant-%02d", i),
			Title:     fmt.Sprintf("Empirical Gotcha %02d", i),
			Status:    model.RuleActive,
			Tags:      []string{fmt.Sprintf("mod%02d", i)},
			Globs:     []string{fmt.Sprintf("src/module%02d/**", i)},
			UpdatedAt: nowStr,
			Body:      fmt.Sprintf("Always flush state before invoking hook %02d in headless mode.", i),
		}
		if err := s.WriteRule(rule); err != nil {
			t.Fatalf("WriteRule %d: %v", i, err)
		}
	}

	// Seed 200 Issues (mix of open ready, blocked chains, in_progress, closed)
	targetIssueID := "bmk-0001"
	for i := 1; i <= 200; i++ {
		id := fmt.Sprintf("bmk-%04d", i)
		status := model.StatusOpen
		var blockers []string
		var files []string
		var adrs []string
		if i == 1 {
			files = []string{"src/core/engine/runner.go"}
			adrs = []string{"ADR-0001"}
		} else if i <= 30 {
			status = model.StatusOpen
		} else if i <= 100 {
			status = model.StatusOpen
			blockers = []string{fmt.Sprintf("bmk-%04d", (i%25)+1)}
		} else if i <= 110 {
			status = model.StatusInProgress
		} else {
			status = model.StatusClosed
		}

		iss := &model.Issue{
			ID:        id,
			Title:     fmt.Sprintf("Implement subsystem task %03d", i),
			Status:    status,
			Type:      model.TypeTask,
			Priority:  i % 5,
			BlockedBy: blockers,
			ADRs:      adrs,
			Labels:    []string{fmt.Sprintf("area-%d", i%8)},
			Files:     files,
			CreatedAt: nowStr,
			UpdatedAt: nowStr,
			Body:      "## Description\nDetailed implementation notes for benchmark task.",
		}
		if status == model.StatusInProgress {
			iss.Owner = "agent-1"
			iss.LeaseUntil = model.FormatTimeUTC(time.Now().Add(1 * time.Hour))
		}
		if status == model.StatusClosed {
			iss.ClosedAt = nowStr
		}
		if err := s.WriteIssue(iss); err != nil {
			t.Fatalf("WriteIssue %d: %v", i, err)
		}
	}

	// Warm the SQLite index once
	if _, _, err := runPB(dir, "", nil, "prime"); err != nil {
		t.Fatalf("warmup prime failed: %v", err)
	}

	// 1. Assert `pb prime --max-tokens 600` strictly <= 2400 bytes
	primeOut, _, err := runPB(dir, "", nil, "prime", "--max-tokens", "600")
	if err != nil {
		t.Fatalf("prime failed: %v", err)
	}
	if len(primeOut) > 600*4 {
		t.Fatalf("pb prime exceeded --max-tokens 600: got %d bytes (limit 2400)\n%s", len(primeOut), primeOut)
	}
	t.Logf("pb prime size: %d bytes (~%d tokens)", len(primeOut), render.EstimateTokens(primeOut))

	// 2. Assert `pb ready --limit 10 --json` stays under 2.5 KB & warm latency < 50ms
	startReady := time.Now()
	readyJSON, _, err := runPB(dir, "", nil, "ready", "--limit", "10", "--json")
	readyDur := time.Since(startReady)
	if err != nil {
		t.Fatalf("ready --json failed: %v", err)
	}
	if len(readyJSON) >= 2560 {
		t.Fatalf("pb ready --json (10 items) exceeded 2.5 KB: got %d bytes", len(readyJSON))
	}
	t.Logf("pb ready --limit 10 --json: %d bytes in %v", len(readyJSON), readyDur)
	if readyDur >= 50*time.Millisecond {
		t.Fatalf("warm pb ready took %v (expected < 50ms)", readyDur)
	}

	// 3. Assert `pb show <id>` with 3 matched ADRs emits Decision-only knowledge section well under 1.5 KB
	showOut, _, err := runPB(dir, "", nil, "show", targetIssueID)
	if err != nil {
		t.Fatalf("show failed: %v", err)
	}
	marker := "Relevant Active Knowledge:\n"
	idxPos := strings.Index(showOut, marker)
	if idxPos < 0 {
		t.Fatalf("expected Relevant Active Knowledge section in show output:\n%s", showOut)
	}
	knowledgeSection := showOut[idxPos:]
	for _, wantADR := range []string{"ADR-0001", "ADR-0002", "ADR-0003"} {
		if !strings.Contains(knowledgeSection, wantADR) {
			t.Fatalf("expected %s in knowledge section:\n%s", wantADR, knowledgeSection)
		}
	}
	if len(knowledgeSection) >= 1536 {
		t.Fatalf("knowledge section with 3 matched ADRs exceeded 1.5 KB: got %d bytes\n%s", len(knowledgeSection), knowledgeSection)
	}
	t.Logf("pb show knowledge section (3 ADRs): %d bytes", len(knowledgeSection))

	// 4. Assert warm `pb context` completes in < 50ms
	startCtx := time.Now()
	ctxOut, _, err := runPB(dir, "", nil, "context", "--file", "src/core/engine/runner.go")
	ctxDur := time.Since(startCtx)
	if err != nil {
		t.Fatalf("context failed: %v", err)
	}
	if !strings.Contains(ctxOut, "ADR-0001") {
		t.Fatalf("expected ADR-0001 in context output")
	}
	t.Logf("warm pb context: %d bytes in %v", len(ctxOut), ctxDur)
	if ctxDur >= 50*time.Millisecond {
		t.Fatalf("warm pb context took %v (expected < 50ms)", ctxDur)
	}
}

func TestUpdateCycleRejectionReadyFieldsAndContextFTS(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := runPB(dir, "", nil, "init", "--prefix", "cyc"); err != nil {
		t.Fatalf("init failed: %v", err)
	}

	makeIssue := func(title string) string {
		out, _, err := runPB(dir, "", nil, "new", title, "--json")
		if err != nil {
			t.Fatalf("new %q failed: %v", title, err)
		}
		var iss model.Issue
		_ = json.Unmarshal([]byte(out), &iss)
		return iss.ID
	}

	a := makeIssue("Node A")
	b := makeIssue("Node B")
	c := makeIssue("Node C")

	// a blocked_by b, b blocked_by c
	if _, _, err := runPB(dir, "", nil, "update", a, "--add-blocker", b); err != nil {
		t.Fatalf("add-blocker a<-b failed: %v", err)
	}
	if _, _, err := runPB(dir, "", nil, "update", b, "--add-blocker", c); err != nil {
		t.Fatalf("add-blocker b<-c failed: %v", err)
	}
	// Adding c blocked_by a creates 3-hop cycle -> must be rejected with exact cycle path
	_, _, err := runPB(dir, "", nil, "update", c, "--add-blocker", a)
	if err == nil || !strings.Contains(err.Error(), "cycle detected:") {
		t.Fatalf("expected 3-hop cycle error, got: %v", err)
	}

	// Test `pb ready --fields=id,title --json`
	fieldsOut, _, err := runPB(dir, "", nil, "ready", "--fields", "id,title", "--json")
	if err != nil {
		t.Fatalf("ready --fields failed: %v", err)
	}
	var projected []map[string]any
	if err := json.Unmarshal([]byte(fieldsOut), &projected); err != nil {
		t.Fatalf("unmarshal projected ready: %v", err)
	}
	if len(projected) != 1 || projected[0]["id"] != c || len(projected[0]) != 2 {
		t.Fatalf("unexpected --fields output: %+v", projected)
	}

	// Test `pb context --query` with FTS5 across accepted ADR and active Rule
	if _, _, err := runPB(dir, "", nil, "adr", "new", "Shader Compilation Pipeline",
		"--summary", "Prewarm HDRP variants during build.",
		"--accept",
	); err != nil {
		t.Fatalf("adr new failed: %v", err)
	}
	if _, _, err := runPB(dir, "", nil, "rule", "set", "hdrp-lcd-shader",
		"--title", "HDRP In-Cab LCD Shader",
		"--body", "Enable emissive exposure compensation for HDRP cab displays.",
	); err != nil {
		t.Fatalf("rule set failed: %v", err)
	}

	ftsOut, _, err := runPB(dir, "", nil, "context", "--query", "HDRP", "--json")
	if err != nil {
		t.Fatalf("context --query failed: %v", err)
	}
	if !strings.Contains(ftsOut, "ADR-0001") || !strings.Contains(ftsOut, "hdrp-lcd-shader") {
		t.Fatalf("expected both ADR-0001 and hdrp-lcd-shader from FTS5 query, got:\n%s", ftsOut)
	}
}

