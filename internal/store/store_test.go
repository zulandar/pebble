package store_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/store"
)

func TestFrontmatterRoundTripDeterminism(t *testing.T) {
	tmp := t.TempDir()
	s, err := store.Init(tmp, "wol", "docs/adr")
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	// 1. Issue round-trip determinism
	issue := &model.Issue{
		ID:             "wol-a7f2.1",
		Title:          "Fix standalone modal UXML loading",
		Status:         model.StatusOpen,
		Type:           model.TypeBug,
		Priority:       0,
		Parent:         "wol-a7f2",
		BlockedBy:      []string{"wol-c3d1"},
		DiscoveredFrom: "wol-b910",
		ADRs:           []string{"ADR-0002"},
		Labels:         []string{"ui", "standalone-build"},
		Files:          []string{`Assets\Systems\UI\WorkingLoadHudPresenter.cs`},
		Verify:         []string{"dotnet test Tests/UI.csproj"},
		CreatedAt:      "2026-12-03T08:30:00Z",
		UpdatedAt:      "2026-12-03T08:30:00Z",
		Body:           "## Description\nRoot cause and fix scope.\n\n## Acceptance Criteria\n- All 4 UI modals render identically.\n\n## Notes\n- 2026-12-03: Initial triage complete.",
	}
	if err := s.WriteIssue(issue); err != nil {
		t.Fatalf("WriteIssue failed: %v", err)
	}
	firstIssueBytes, err := os.ReadFile(issue.Path)
	if err != nil {
		t.Fatalf("ReadFile issue failed: %v", err)
	}
	if bytes.Contains(firstIssueBytes, []byte("\r\n")) {
		t.Fatalf("issue file contains CRLF line endings")
	}
	if bytes.Contains(firstIssueBytes, []byte(`Assets\Systems`)) {
		t.Fatalf("issue file did not normalize Windows file paths to forward slashes")
	}

	parsedIssue, err := store.ReadIssue(issue.Path)
	if err != nil {
		t.Fatalf("ReadIssue failed: %v", err)
	}
	if err := s.WriteIssue(parsedIssue); err != nil {
		t.Fatalf("second WriteIssue failed: %v", err)
	}
	secondIssueBytes, err := os.ReadFile(issue.Path)
	if err != nil {
		t.Fatalf("ReadFile issue second time failed: %v", err)
	}
	if !bytes.Equal(firstIssueBytes, secondIssueBytes) {
		t.Fatalf("Issue round-trip not byte-identical:\n--- first ---\n%s\n--- second ---\n%s", firstIssueBytes, secondIssueBytes)
	}

	// 2. ADR round-trip determinism
	adr := &model.ADR{
		ID:          "ADR-0001",
		Title:       "Scene Transition Vehicle & Cargo Reconstruction",
		Status:      model.ADRAccepted,
		Tags:        []string{"physics", "scenes"},
		Globs:       []string{`Assets\Systems\SceneTransition\**`, "Assets/Systems/Physics/**"},
		SourceIssue: "wol-a7f2",
		Summary:     "Never carry joints across scenes; reconstruct kinematic for 1 frame.",
		CreatedAt:   "2026-12-03T08:30:00Z",
		UpdatedAt:   "2026-12-03T08:30:00Z",
		DecidedAt:   "2026-12-03T08:40:00Z",
		Body:        "## Context\nDragging active joints causes explosions.\n\n## Decision\nFlush via limbo scene.\n\n## Alternatives Considered\n- DontDestroyOnLoad (rejected).\n\n## Consequences\n- 1-frame curtain required.",
	}
	if err := s.WriteADR(adr); err != nil {
		t.Fatalf("WriteADR failed: %v", err)
	}
	firstADRBytes, err := os.ReadFile(adr.Path)
	if err != nil {
		t.Fatalf("ReadFile ADR failed: %v", err)
	}
	parsedADR, ok, err := store.ReadADR(adr.Path)
	if err != nil || !ok {
		t.Fatalf("ReadADR failed: ok=%v err=%v", ok, err)
	}
	if err := s.WriteADR(parsedADR); err != nil {
		t.Fatalf("second WriteADR failed: %v", err)
	}
	secondADRBytes, err := os.ReadFile(adr.Path)
	if err != nil {
		t.Fatalf("ReadFile ADR second time failed: %v", err)
	}
	if !bytes.Equal(firstADRBytes, secondADRBytes) {
		t.Fatalf("ADR round-trip not byte-identical:\n--- first ---\n%s\n--- second ---\n%s", firstADRBytes, secondADRBytes)
	}

	// 3. Rule round-trip determinism
	rule := &model.Rule{
		Key:         "blender-gltf-parenting",
		Title:       "Headless Blender glTF Parenting Rule",
		Status:      model.RuleActive,
		Tags:        []string{"blender", "gltf"},
		Globs:       []string{`Tools\Blender\**`, "Assets/Vehicles/**/*.glb"},
		SourceIssue: "wol-c3d1",
		UpdatedAt:   "2026-12-03T08:30:00Z",
		Body:        "In headless Blender Python, setting empty.location does NOT update matrix_world until view_layer.update() runs.",
	}
	if err := s.WriteRule(rule); err != nil {
		t.Fatalf("WriteRule failed: %v", err)
	}
	firstRuleBytes, err := os.ReadFile(rule.Path)
	if err != nil {
		t.Fatalf("ReadFile Rule failed: %v", err)
	}
	parsedRule, err := store.ReadRule(rule.Path)
	if err != nil {
		t.Fatalf("ReadRule failed: %v", err)
	}
	if err := s.WriteRule(parsedRule); err != nil {
		t.Fatalf("second WriteRule failed: %v", err)
	}
	secondRuleBytes, err := os.ReadFile(rule.Path)
	if err != nil {
		t.Fatalf("ReadFile Rule second time failed: %v", err)
	}
	if !bytes.Equal(firstRuleBytes, secondRuleBytes) {
		t.Fatalf("Rule round-trip not byte-identical:\n--- first ---\n%s\n--- second ---\n%s", firstRuleBytes, secondRuleBytes)
	}

	// 4. Non-ADR markdown file in docs/adr/ is ignored gracefully
	readmePath := filepath.Join(s.ADRDir(), "README.md")
	if err := os.WriteFile(readmePath, []byte("# Architecture Decision Records\n\nIndex of decisions.\n"), 0o644); err != nil {
		t.Fatalf("write README failed: %v", err)
	}
	if _, ok, err := store.ReadADR(readmePath); err != nil || ok {
		t.Fatalf("expected README.md to be ignored cleanly, got ok=%v err=%v", ok, err)
	}
}
