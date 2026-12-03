package graph_test

import (
	"testing"
	"time"

	"github.com/zulandar/pebble/internal/graph"
	"github.com/zulandar/pebble/internal/model"
)

func TestDAGTransitiveReadinessEpicsDeferredAndSorting(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	issues := []*model.Issue{
		// Multi-hop chain: A blocks B blocks C
		{ID: "pb-a", Title: "A root", Status: model.StatusOpen, Type: model.TypeTask, Priority: 1, CreatedAt: "2026-12-01T00:00:00Z"},
		{ID: "pb-b", Title: "B mid", Status: model.StatusOpen, Type: model.TypeTask, Priority: 0, BlockedBy: []string{"pb-a"}, CreatedAt: "2026-12-01T01:00:00Z"},
		{ID: "pb-c", Title: "C leaf", Status: model.StatusOpen, Type: model.TypeTask, Priority: 0, BlockedBy: []string{"pb-b"}, CreatedAt: "2026-12-01T02:00:00Z"},

		// High-impact P1 blocker that unblocks 3 issues
		{ID: "pb-x", Title: "X high impact", Status: model.StatusOpen, Type: model.TypeTask, Priority: 1, CreatedAt: "2026-12-02T00:00:00Z"},
		{ID: "pb-x1", Title: "X1", Status: model.StatusOpen, Type: model.TypeTask, Priority: 2, BlockedBy: []string{"pb-x"}, CreatedAt: "2026-12-02T01:00:00Z"},
		{ID: "pb-x2", Title: "X2", Status: model.StatusOpen, Type: model.TypeTask, Priority: 2, BlockedBy: []string{"pb-x"}, CreatedAt: "2026-12-02T02:00:00Z"},
		{ID: "pb-x3", Title: "X3", Status: model.StatusOpen, Type: model.TypeTask, Priority: 2, BlockedBy: []string{"pb-x"}, CreatedAt: "2026-12-02T03:00:00Z"},

		// Epic blocked by pb-a -> child pb-epic.1 must inherit blocker transitively
		{ID: "pb-epic", Title: "Epic", Status: model.StatusOpen, Type: model.TypeEpic, Priority: 1, BlockedBy: []string{"pb-a"}, CreatedAt: "2026-12-01T03:00:00Z"},
		{ID: "pb-epic.1", Title: "Epic child", Status: model.StatusOpen, Type: model.TypeTask, Priority: 0, Parent: "pb-epic", CreatedAt: "2026-12-01T04:00:00Z"},

		// Deferred into the future (not ready)
		{ID: "pb-def-future", Title: "Future", Status: model.StatusDeferred, Type: model.TypeTask, Priority: 0, DeferUntil: "2026-12-10T00:00:00Z", CreatedAt: "2026-12-01T00:00:00Z"},
		// Deferred in the past (becomes ready!)
		{ID: "pb-def-past", Title: "Past defer", Status: model.StatusDeferred, Type: model.TypeTask, Priority: 2, DeferUntil: "2026-12-01T00:00:00Z", CreatedAt: "2026-12-01T00:00:00Z"},
		// Open with future defer_until (not ready)
		{ID: "pb-open-future", Title: "Open future", Status: model.StatusOpen, Type: model.TypeTask, Priority: 0, DeferUntil: "2026-12-10", CreatedAt: "2026-12-01T00:00:00Z"},
	}

	g := graph.Build(issues)
	if cycle := g.DetectCycle(); cycle != nil {
		t.Fatalf("unexpected cycle: %v", cycle)
	}

	// Check transitive blocking
	if g.IsReady("pb-b", now) || g.IsReady("pb-c", now) {
		t.Fatalf("expected pb-b and pb-c to be blocked transitively")
	}
	if g.IsReady("pb-epic.1", now) {
		t.Fatalf("expected pb-epic.1 to inherit blocker from parent epic")
	}
	if g.IsReady("pb-def-future", now) || g.IsReady("pb-open-future", now) {
		t.Fatalf("expected future-deferred issues to not be ready")
	}
	if !g.IsReady("pb-def-past", now) {
		t.Fatalf("expected past-deferred issue to be ready")
	}

	// pb-a unblocks pb-b, pb-c, pb-epic, pb-epic.1 = 4 issues!
	// pb-x unblocks pb-x1, pb-x2, pb-x3 = 3 issues!
	if got := g.UnblocksCount("pb-a"); got != 4 {
		t.Fatalf("expected pb-a unblocks_count=4, got %d", got)
	}
	if got := g.UnblocksCount("pb-x"); got != 3 {
		t.Fatalf("expected pb-x unblocks_count=3, got %d", got)
	}

	ready := g.ReadyIssues(now, graph.ReadyFilter{})
	// Both pb-a and pb-x are P1; pb-a unblocks 4 > pb-x unblocks 3, then pb-def-past (P2)
	wantOrder := []string{"pb-a", "pb-x", "pb-def-past"}
	if len(ready) != len(wantOrder) {
		t.Fatalf("expected %d ready issues, got %d", len(wantOrder), len(ready))
	}
	for i, w := range wantOrder {
		if ready[i].Issue.ID != w {
			t.Fatalf("ready[%d]: want %s, got %s", i, w, ready[i].Issue.ID)
		}
	}

	// Close pb-a -> pb-b, pb-epic, pb-epic.1 become ready; pb-c remains blocked by pb-b!
	g.Issues["pb-a"].Status = model.StatusClosed
	if !g.IsReady("pb-b", now) {
		t.Fatalf("expected pb-b ready after closing pb-a")
	}
	if g.IsReady("pb-c", now) {
		t.Fatalf("expected pb-c still blocked by pb-b")
	}
	if !g.IsReady("pb-epic.1", now) {
		t.Fatalf("expected pb-epic.1 ready after closing pb-a")
	}
}

func TestCycleDetectionDirectAnd3Hop(t *testing.T) {
	// Direct 2-hop cycle: a -> b -> a
	direct := []*model.Issue{
		{ID: "wol-a", Title: "A", Status: model.StatusOpen, Type: model.TypeTask, BlockedBy: []string{"wol-b"}},
		{ID: "wol-b", Title: "B", Status: model.StatusOpen, Type: model.TypeTask, BlockedBy: []string{"wol-a"}},
	}
	c1 := graph.Build(direct).DetectCycle()
	if c1 == nil {
		t.Fatalf("expected direct cycle to be detected")
	}
	if got := graph.FormatCycle(c1); got != "wol-a -> wol-b -> wol-a" {
		t.Fatalf("unexpected direct cycle path: %q", got)
	}

	// 3-hop cycle: a -> b -> c -> a
	threeHop := []*model.Issue{
		{ID: "a", Title: "A", Status: model.StatusOpen, Type: model.TypeTask, BlockedBy: []string{"b"}},
		{ID: "b", Title: "B", Status: model.StatusOpen, Type: model.TypeTask, BlockedBy: []string{"c"}},
		{ID: "c", Title: "C", Status: model.StatusOpen, Type: model.TypeTask, BlockedBy: []string{"a"}},
	}
	c3 := graph.Build(threeHop).DetectCycle()
	if c3 == nil {
		t.Fatalf("expected 3-hop cycle to be detected")
	}
	if got := graph.FormatCycle(c3); got != "a -> b -> c -> a" {
		t.Fatalf("unexpected 3-hop cycle path: %q", got)
	}
}
