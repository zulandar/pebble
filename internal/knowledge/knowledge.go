package knowledge

import (
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/zulandar/pebble/internal/model"
)

// Item represents a unified ADR or Rule retrieved by the knowledge engine.
type Item struct {
	Kind            string   `json:"kind"` // "adr" | "rule"
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	Status          string   `json:"status"`
	Summary         string   `json:"summary"`
	Body            string   `json:"body,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	Globs           []string `json:"globs,omitempty"`
	Hint            string   `json:"hint,omitempty"`
	MatchReason     string   `json:"match_reason,omitempty"`
	Explicit        bool     `json:"-"`
	GlobSpecificity int      `json:"-"`
	TagOverlap      int      `json:"-"`
	QueryScore      float64  `json:"-"`
}

// QueryOptions controls scoped retrieval across ADRs and Rules.
type QueryOptions struct {
	ExplicitADRs    []string
	Files           []string
	Tags            []string
	Query           string
	IncludeInactive bool
	Full            bool
	RequireMatch    bool
}

// GlobSpecificity scores a glob pattern so deeper, more concrete patterns rank higher.
func GlobSpecificity(glob string) int {
	g := model.NormalizePath(glob)
	if g == "" {
		return 0
	}
	segs := strings.Split(g, "/")
	score := 0
	literalChars := 0
	for _, seg := range segs {
		switch {
		case seg == "**":
			score += 1
		case seg == "*":
			score += 10
		case strings.ContainsAny(seg, "*?[{"):
			score += 30
			for _, r := range seg {
				if r != '*' && r != '?' && r != '[' && r != ']' && r != '{' && r != '}' {
					literalChars++
				}
			}
		default:
			score += 100
			literalChars += len(seg)
		}
	}
	if literalChars > 50 {
		literalChars = 50
	}
	return score + literalChars
}

// MatchGlobs returns the highest specificity among all (glob, file) pairs that match.
func MatchGlobs(globs, files []string) int {
	if len(globs) == 0 || len(files) == 0 {
		return 0
	}
	best := 0
	for _, rawGlob := range globs {
		g := model.NormalizePath(rawGlob)
		if g == "" {
			continue
		}
		for _, rawFile := range files {
			f := model.NormalizePath(rawFile)
			if f == "" {
				continue
			}
			ok, err := doublestar.Match(g, f)
			if err != nil || !ok {
				continue
			}
			spec := GlobSpecificity(g)
			if spec > best {
				best = spec
			}
		}
	}
	return best
}

func countTagOverlap(itemTags []string, queryTags map[string]struct{}) int {
	if len(itemTags) == 0 || len(queryTags) == 0 {
		return 0
	}
	cnt := 0
	seen := make(map[string]struct{}, len(itemTags))
	for _, t := range itemTags {
		lt := strings.ToLower(strings.TrimSpace(t))
		if lt == "" {
			continue
		}
		if _, dup := seen[lt]; dup {
			continue
		}
		seen[lt] = struct{}{}
		if _, ok := queryTags[lt]; ok {
			cnt++
		}
	}
	return cnt
}

func buildMatchReason(explicit bool, globSpec, tagOverlap int, queryScore float64) string {
	var parts []string
	if explicit {
		parts = append(parts, "explicit")
	}
	if globSpec > 0 {
		parts = append(parts, "glob")
	}
	if tagOverlap > 0 {
		parts = append(parts, "tag")
	}
	if queryScore > 0 {
		parts = append(parts, "query")
	}
	if len(parts) == 0 {
		return "active"
	}
	return strings.Join(parts, "+")
}

// Retrieve runs unified scoped retrieval and ranking over ADRs and Rules.
// Ranking order: explicit issue adrs: link > glob match specificity > tag overlap count > FTS5 query rank.
func Retrieve(
	adrs []*model.ADR,
	rules []*model.Rule,
	ftsADRs map[string]float64,
	ftsRules map[string]float64,
	opts QueryOptions,
) []Item {
	explicitSet := make(map[string]struct{}, len(opts.ExplicitADRs))
	for _, id := range opts.ExplicitADRs {
		if norm, err := model.NormalizeADRID(id); err == nil {
			explicitSet[norm] = struct{}{}
		}
	}

	normFiles := model.NormalizePaths(opts.Files)

	tagSet := make(map[string]struct{}, len(opts.Tags))
	for _, t := range opts.Tags {
		lt := strings.ToLower(strings.TrimSpace(t))
		if lt != "" {
			tagSet[lt] = struct{}{}
		}
	}

	hasFilters := len(explicitSet) > 0 || len(normFiles) > 0 || len(tagSet) > 0 || strings.TrimSpace(opts.Query) != ""

	var items []Item

	for _, adr := range adrs {
		if !opts.IncludeInactive && !model.IsActiveADRStatus(adr.Status) {
			continue
		}
		_, isExplicit := explicitSet[adr.ID]
		globSpec := MatchGlobs(adr.Globs, normFiles)
		tagOverlap := countTagOverlap(adr.Tags, tagSet)
		qScore := ftsADRs[adr.ID]

		matched := isExplicit || globSpec > 0 || tagOverlap > 0 || qScore > 0
		if hasFilters || opts.RequireMatch {
			if !matched {
				continue
			}
		}

		item := Item{
			Kind:            "adr",
			ID:              adr.ID,
			Title:           adr.Title,
			Status:          adr.Status,
			Summary:         adr.DecisionSummary(),
			Tags:            adr.Tags,
			Globs:           adr.Globs,
			MatchReason:     buildMatchReason(isExplicit, globSpec, tagOverlap, qScore),
			Explicit:        isExplicit,
			GlobSpecificity: globSpec,
			TagOverlap:      tagOverlap,
			QueryScore:      qScore,
		}
		if opts.Full {
			item.Body = adr.Body
		} else {
			item.Hint = "pb adr show " + adr.ID
		}
		items = append(items, item)
	}

	for _, rule := range rules {
		if !opts.IncludeInactive && rule.Status != model.RuleActive {
			continue
		}
		globSpec := MatchGlobs(rule.Globs, normFiles)
		tagOverlap := countTagOverlap(rule.Tags, tagSet)
		qScore := ftsRules[rule.Key]

		matched := globSpec > 0 || tagOverlap > 0 || qScore > 0
		if hasFilters || opts.RequireMatch {
			if !matched {
				continue
			}
		}

		item := Item{
			Kind:            "rule",
			ID:              rule.Key,
			Title:           rule.Title,
			Status:          rule.Status,
			Summary:         rule.Body,
			Tags:            rule.Tags,
			Globs:           rule.Globs,
			MatchReason:     buildMatchReason(false, globSpec, tagOverlap, qScore),
			Explicit:        false,
			GlobSpecificity: globSpec,
			TagOverlap:      tagOverlap,
			QueryScore:      qScore,
		}
		if opts.Full {
			item.Body = rule.Body
		}
		items = append(items, item)
	}

	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Explicit != b.Explicit {
			return a.Explicit
		}
		if a.GlobSpecificity != b.GlobSpecificity {
			return a.GlobSpecificity > b.GlobSpecificity
		}
		if a.TagOverlap != b.TagOverlap {
			return a.TagOverlap > b.TagOverlap
		}
		if a.QueryScore != b.QueryScore {
			return a.QueryScore > b.QueryScore
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind // "adr" before "rule"
		}
		return a.ID < b.ID
	})

	return items
}
