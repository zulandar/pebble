package graph

import (
	"sort"
	"strings"
	"time"

	"github.com/zulandar/pebble/internal/model"
)

// Graph provides dependency analysis, transitive readiness, cycle detection, and scoring.
type Graph struct {
	Issues   map[string]*model.Issue
	Blocks   map[string][]string // blocker -> sorted direct dependents
	Children map[string][]string // parent -> sorted direct children
}

// ReadyFilter constrains ready/claimable issue queries.
type ReadyFilter struct {
	Type   string
	Label  string
	Parent string
}

// RankedIssue pairs an issue with its computed unblocks count.
type RankedIssue struct {
	Issue         *model.Issue
	UnblocksCount int
}

// Build constructs an in-memory DAG from a slice of issues.
func Build(issues []*model.Issue) *Graph {
	g := &Graph{
		Issues:   make(map[string]*model.Issue, len(issues)),
		Blocks:   make(map[string][]string),
		Children: make(map[string][]string),
	}
	for _, iss := range issues {
		g.Issues[iss.ID] = iss
	}
	for _, iss := range issues {
		for _, b := range iss.BlockedBy {
			g.Blocks[b] = append(g.Blocks[b], iss.ID)
		}
		if iss.Parent != "" {
			g.Children[iss.Parent] = append(g.Children[iss.Parent], iss.ID)
		}
	}
	for k := range g.Blocks {
		sort.Strings(g.Blocks[k])
	}
	for k := range g.Children {
		sort.Strings(g.Children[k])
	}
	return g
}

// DirectBlockers returns the issues directly listed in id's blocked_by.
func (g *Graph) DirectBlockers(id string) []*model.Issue {
	iss := g.Issues[id]
	if iss == nil {
		return nil
	}
	out := make([]*model.Issue, 0, len(iss.BlockedBy))
	for _, bid := range iss.BlockedBy {
		if b, ok := g.Issues[bid]; ok {
			out = append(out, b)
		}
	}
	return out
}

// DirectBlocks returns the issues directly blocked by id.
func (g *Graph) DirectBlocks(id string) []*model.Issue {
	ids := g.Blocks[id]
	out := make([]*model.Issue, 0, len(ids))
	for _, depID := range ids {
		if dep, ok := g.Issues[depID]; ok {
			out = append(out, dep)
		}
	}
	return out
}

// OpenTransitiveBlockers returns all non-closed transitive blockers of id
// (following blocked_by edges and inherited blocked_by edges on parent epics).
func (g *Graph) OpenTransitiveBlockers(id string) []*model.Issue {
	iss := g.Issues[id]
	if iss == nil {
		return nil
	}

	visited := make(map[string]bool)
	var queue []string

	enqueueParentBlockers := func(node *model.Issue) {
		pVisited := make(map[string]bool)
		cur := node
		for cur != nil && cur.Parent != "" && !pVisited[cur.Parent] {
			pVisited[cur.Parent] = true
			parent := g.Issues[cur.Parent]
			if parent == nil {
				break
			}
			for _, b := range parent.BlockedBy {
				if !visited[b] {
					visited[b] = true
					queue = append(queue, b)
				}
			}
			cur = parent
		}
	}

	for _, b := range iss.BlockedBy {
		if !visited[b] {
			visited[b] = true
			queue = append(queue, b)
		}
	}
	enqueueParentBlockers(iss)

	var openBlockers []*model.Issue
	for len(queue) > 0 {
		currID := queue[0]
		queue = queue[1:]
		b := g.Issues[currID]
		if b == nil {
			continue
		}
		if !model.IsTerminalIssueStatus(b.Status) {
			openBlockers = append(openBlockers, b)
		}
		for _, nextB := range b.BlockedBy {
			if !visited[nextB] {
				visited[nextB] = true
				queue = append(queue, nextB)
			}
		}
		enqueueParentBlockers(b)
	}

	sort.Slice(openBlockers, func(i, j int) bool {
		return openBlockers[i].ID < openBlockers[j].ID
	})
	return openBlockers
}

func (g *Graph) isParentDeferredFuture(iss *model.Issue, now time.Time) bool {
	visited := make(map[string]bool)
	cur := iss
	for cur != nil && cur.Parent != "" && !visited[cur.Parent] {
		visited[cur.Parent] = true
		p := g.Issues[cur.Parent]
		if p == nil {
			break
		}
		if p.IsDeferredFuture(now) {
			return true
		}
		cur = p
	}
	return false
}

// IsBlocked returns true if id has at least one non-closed transitive blocker.
func (g *Graph) IsBlocked(id string) bool {
	return len(g.OpenTransitiveBlockers(id)) > 0
}

// IsReady checks transitive readiness:
// status == open (not deferred into the future) OR status == deferred whose defer_until has passed,
// no ancestor parent deferred into the future, and zero non-closed transitive blockers.
func (g *Graph) IsReady(id string, now time.Time) bool {
	iss := g.Issues[id]
	if iss == nil {
		return false
	}
	switch iss.Status {
	case model.StatusOpen:
		if iss.IsDeferredFuture(now) {
			return false
		}
	case model.StatusDeferred:
		if strings.TrimSpace(iss.DeferUntil) == "" || iss.IsDeferredFuture(now) {
			return false
		}
	default:
		return false
	}
	if g.isParentDeferredFuture(iss, now) {
		return false
	}
	return len(g.OpenTransitiveBlockers(id)) == 0
}

// IsClaimableByNext returns true if the issue is ready OR in_progress with an expired lease and unblocked.
func (g *Graph) IsClaimableByNext(id string, now time.Time) bool {
	if g.IsReady(id, now) {
		return true
	}
	iss := g.Issues[id]
	if iss == nil {
		return false
	}
	if iss.Status == model.StatusInProgress && iss.IsLeaseExpired(now) {
		if g.isParentDeferredFuture(iss, now) {
			return false
		}
		return len(g.OpenTransitiveBlockers(id)) == 0
	}
	return false
}

// UnblocksCount counts distinct non-closed downstream issues transitively blocked by id.
func (g *Graph) UnblocksCount(id string) int {
	visited := map[string]bool{id: true}
	queue := make([]string, 0, len(g.Blocks[id]))
	for _, dep := range g.Blocks[id] {
		if !visited[dep] {
			visited[dep] = true
			queue = append(queue, dep)
		}
	}

	count := 0
	for len(queue) > 0 {
		currID := queue[0]
		queue = queue[1:]
		iss := g.Issues[currID]
		if iss == nil {
			continue
		}
		if !model.IsTerminalIssueStatus(iss.Status) {
			count++
		}
		for _, dep := range g.Blocks[currID] {
			if !visited[dep] {
				visited[dep] = true
				queue = append(queue, dep)
			}
		}
		// Children of a blocked parent also inherit the block.
		for _, child := range g.Children[currID] {
			if !visited[child] {
				visited[child] = true
				queue = append(queue, child)
			}
		}
	}
	return count
}

func matchesReadyFilter(iss *model.Issue, f ReadyFilter) bool {
	if f.Type != "" && !strings.EqualFold(iss.Type, f.Type) {
		return false
	}
	if f.Parent != "" && iss.Parent != f.Parent {
		return false
	}
	if f.Label != "" {
		found := false
		for _, l := range iss.Labels {
			if strings.EqualFold(l, f.Label) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func sortRanked(items []RankedIssue) {
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Issue.Priority != b.Issue.Priority {
			return a.Issue.Priority < b.Issue.Priority
		}
		if a.UnblocksCount != b.UnblocksCount {
			return a.UnblocksCount > b.UnblocksCount
		}
		if a.Issue.CreatedAt != b.Issue.CreatedAt {
			return a.Issue.CreatedAt < b.Issue.CreatedAt
		}
		return a.Issue.ID < b.Issue.ID
	})
}

// ReadyIssues returns sorted transitively ready issues matching filter.
func (g *Graph) ReadyIssues(now time.Time, filter ReadyFilter) []RankedIssue {
	var out []RankedIssue
	for id, iss := range g.Issues {
		if !g.IsReady(id, now) {
			continue
		}
		if !matchesReadyFilter(iss, filter) {
			continue
		}
		out = append(out, RankedIssue{
			Issue:         iss,
			UnblocksCount: g.UnblocksCount(id),
		})
	}
	sortRanked(out)
	return out
}

// ClaimableIssues returns sorted ready + expired-lease unblocked issues matching filter.
func (g *Graph) ClaimableIssues(now time.Time, filter ReadyFilter) []RankedIssue {
	var out []RankedIssue
	for id, iss := range g.Issues {
		if !g.IsClaimableByNext(id, now) {
			continue
		}
		if !matchesReadyFilter(iss, filter) {
			continue
		}
		out = append(out, RankedIssue{
			Issue:         iss,
			UnblocksCount: g.UnblocksCount(id),
		})
	}
	sortRanked(out)
	return out
}

// DetectCycle inspects all blocked_by (and parent) dependency edges and returns
// the first cycle path [a, b, ..., a], or nil if acyclic.
func (g *Graph) DetectCycle() []string {
	ids := make([]string, 0, len(g.Issues))
	for id := range g.Issues {
		ids = append(ids, id)
	}
	return g.DetectCycleFrom(ids...)
}

// DetectCycleFrom inspects blocked_by (and parent) dependency edges reachable
// from startIDs and returns the first cycle path [a, b, ..., a], or nil if acyclic.
// Unrelated cycles in disconnected components are ignored.
func (g *Graph) DetectCycleFrom(startIDs ...string) []string {
	if len(startIDs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(startIDs))
	for _, id := range startIDs {
		if _, exists := g.Issues[id]; exists {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	// 0 = unvisited, 1 = visiting (on stack), 2 = done
	state := make(map[string]int, len(g.Issues))
	var stack []string
	stackPos := make(map[string]int, len(g.Issues))

	var dfs func(u string) []string
	dfs = func(u string) []string {
		state[u] = 1
		stackPos[u] = len(stack)
		stack = append(stack, u)

		iss := g.Issues[u]
		if iss != nil {
			neighbors := make([]string, 0, len(iss.BlockedBy)+1)
			neighbors = append(neighbors, iss.BlockedBy...)
			if iss.Parent != "" {
				neighbors = append(neighbors, iss.Parent)
			}
			for _, v := range neighbors {
				if _, exists := g.Issues[v]; !exists {
					continue
				}
				if state[v] == 1 {
					idx := stackPos[v]
					cycle := make([]string, 0, len(stack)-idx+1)
					cycle = append(cycle, stack[idx:]...)
					cycle = append(cycle, v)
					return cycle
				}
				if state[v] == 0 {
					if cycle := dfs(v); cycle != nil {
						return cycle
					}
				}
			}
		}

		stack = stack[:len(stack)-1]
		delete(stackPos, u)
		state[u] = 2
		return nil
	}

	for _, id := range ids {
		if state[id] == 0 {
			if cycle := dfs(id); cycle != nil {
				return cycle
			}
		}
	}
	return nil
}

// FormatCycle formats a cycle slice as "a -> b -> c -> a".
func FormatCycle(cycle []string) string {
	return strings.Join(cycle, " -> ")
}
