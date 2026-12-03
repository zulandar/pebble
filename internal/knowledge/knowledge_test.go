package knowledge_test

import (
	"testing"

	"github.com/zulandar/pebble/internal/knowledge"
	"github.com/zulandar/pebble/internal/model"
)

func TestScopedKnowledgeMatchingAndRanking(t *testing.T) {
	adrs := []*model.ADR{
		{
			ID:      "ADR-0001",
			Title:   "Broad Assets Policy",
			Status:  model.ADRAccepted,
			Globs:   []string{"Assets/**"},
			Tags:    []string{"assets"},
			Summary: "Broad assets rule.",
		},
		{
			ID:      "ADR-0002",
			Title:   "Specific UI Modal Policy",
			Status:  model.ADRAccepted,
			Globs:   []string{"Assets/Systems/UI/**"},
			Tags:    []string{"ui"},
			Summary: "Specific UI rule.",
		},
		{
			ID:      "ADR-0003",
			Title:   "Explicitly Linked Policy",
			Status:  model.ADRAccepted,
			Globs:   []string{"Other/**"},
			Summary: "Always hydrate when explicitly linked.",
		},
		{
			ID:      "ADR-0004",
			Title:   "Proposed Draft",
			Status:  model.ADRProposed,
			Globs:   []string{"Assets/Systems/UI/**"},
			Summary: "Should be excluded by default.",
		},
		{
			ID:      "ADR-0005",
			Title:   "Superseded Policy",
			Status:  model.ADRSuperseded,
			Globs:   []string{"Assets/Systems/UI/**"},
			Summary: "Should be excluded by default.",
		},
	}

	rules := []*model.Rule{
		{
			Key:    "ui-windows-glob",
			Title:  "UI Windows Glob Rule",
			Status: model.RuleActive,
			Globs:  []string{`Assets\Systems\UI\*.cs`},
			Tags:   []string{"ui"},
			Body:   "Use UXML resources safely.",
		},
		{
			Key:    "tag-only-rule",
			Title:  "Tag Only Rule",
			Status: model.RuleActive,
			Tags:   []string{"ui", "standalone-build"},
			Body:   "Verify standalone builds.",
		},
		{
			Key:    "superseded-rule",
			Title:  "Old Rule",
			Status: model.RuleSuperseded,
			Globs:  []string{"Assets/Systems/UI/**"},
			Body:   "Excluded.",
		},
	}

	// Pass Windows-style path with backslashes
	items := knowledge.Retrieve(adrs, rules, nil, nil, knowledge.QueryOptions{
		ExplicitADRs: []string{"adr-3"},
		Files:        []string{`Assets\Systems\UI\WorkingLoadHudPresenter.cs`},
		Tags:         []string{"ui", "standalone-build"},
		RequireMatch: true,
	})

	// Expected order:
	// 1. ADR-0003 (explicit link always first)
	// 2. ui-windows-glob (Assets/Systems/UI/*.cs: 3 literal + 1 partial wildcard > Assets/Systems/UI/**)
	// 3. ADR-0002 (Assets/Systems/UI/**)
	// 4. ADR-0001 (Assets/**)
	// 5. tag-only-rule (tag overlap=2, no glob match)
	wantIDs := []string{"ADR-0003", "ui-windows-glob", "ADR-0002", "ADR-0001", "tag-only-rule"}
	if len(items) != len(wantIDs) {
		t.Fatalf("expected %d matched items, got %d: %+v", len(wantIDs), len(items), items)
	}
	for i, w := range wantIDs {
		if items[i].ID != w {
			t.Fatalf("items[%d]: want %s, got %s (reason=%s spec=%d tags=%d)", i, w, items[i].ID, items[i].MatchReason, items[i].GlobSpecificity, items[i].TagOverlap)
		}
	}

	// Verify ADR items include Decision-only summary + hint when Full=false
	if items[0].Hint != "pb adr show ADR-0003" || items[0].Body != "" {
		t.Fatalf("expected Decision-only mode with hint for ADR-0003, got hint=%q body=%q", items[0].Hint, items[0].Body)
	}
}
