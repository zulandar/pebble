package skill

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/store"
	"github.com/zulandar/pebble/internal/version"
)

//go:embed templates/SKILL.md
var embeddedSkillMD []byte

const (
	TargetAgents = "agents"
	TargetClaude = "claude"
	TargetAll    = "all"

	StatusMissing            = "missing"
	StatusUpToDate           = "up_to_date"
	StatusOutdatedOrModified = "outdated_or_modified"

	AgentsMDStartMarker = "<!-- pebble:start -->"
	AgentsMDEndMarker   = "<!-- pebble:end -->"
)

// TemplateBytes returns a copy of the embedded SKILL.md template.
func TemplateBytes() []byte {
	out := make([]byte, len(embeddedSkillMD))
	copy(out, embeddedSkillMD)
	return out
}

// TemplateSHA256 returns the lowercase hex SHA256 digest of the embedded SKILL.md.
func TemplateSHA256() string {
	sum := sha256.Sum256(embeddedSkillMD)
	return hex.EncodeToString(sum[:])
}

func fileSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ResolveRepoRoot finds the nearest enclosing directory containing `.pebble` or `.git`
// (supporting both a `.git` directory and a `.git` worktree file).
// Falls back to the absolute path of startDir if not inside a repo.
func ResolveRepoRoot(startDir string) (string, error) {
	if strings.TrimSpace(startDir) == "" {
		var err error
		startDir, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	absDir, err := filepath.Abs(startDir)
	if err != nil {
		return "", err
	}

	cur := absDir
	for {
		if _, err := os.Stat(filepath.Join(cur, ".pebble")); err == nil {
			return cur, nil
		}
		// os.Stat succeeds for both a .git directory and a .git worktree file.
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return cur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return absDir, nil
}

// TargetPath pairs a logical target label with its resolved SKILL.md file path.
type TargetPath struct {
	Target string `json:"target"`
	Path   string `json:"path"`
}

// ResolveTargets computes destination SKILL.md path(s) from CLI flags.
func ResolveTargets(workDir, homeDir, target, customDir string, global bool) ([]TargetPath, string, error) {
	repoRoot, err := ResolveRepoRoot(workDir)
	if err != nil {
		return nil, "", err
	}

	if strings.TrimSpace(customDir) != "" {
		dirPath := customDir
		if !filepath.IsAbs(dirPath) {
			absWork, err := filepath.Abs(workDir)
			if err != nil {
				return nil, "", err
			}
			dirPath = filepath.Join(absWork, dirPath)
		}
		return []TargetPath{{
			Target: "custom",
			Path:   filepath.Join(dirPath, "SKILL.md"),
		}}, repoRoot, nil
	}

	baseDir := repoRoot
	if global {
		if strings.TrimSpace(homeDir) == "" {
			homeDir, err = os.UserHomeDir()
			if err != nil {
				return nil, "", fmt.Errorf("resolve user home directory: %w", err)
			}
		}
		baseDir = homeDir
	}

	switch strings.ToLower(strings.TrimSpace(target)) {
	case "", TargetAgents:
		return []TargetPath{{
			Target: TargetAgents,
			Path:   filepath.Join(baseDir, ".agents", "skills", "pebble", "SKILL.md"),
		}}, repoRoot, nil
	case TargetClaude:
		return []TargetPath{{
			Target: TargetClaude,
			Path:   filepath.Join(baseDir, ".claude", "skills", "pebble", "SKILL.md"),
		}}, repoRoot, nil
	case TargetAll:
		return []TargetPath{
			{
				Target: TargetAgents,
				Path:   filepath.Join(baseDir, ".agents", "skills", "pebble", "SKILL.md"),
			},
			{
				Target: TargetClaude,
				Path:   filepath.Join(baseDir, ".claude", "skills", "pebble", "SKILL.md"),
			},
		}, repoRoot, nil
	default:
		return nil, "", model.ErrValidation("invalid --target %q (must be agents, claude, or all)", target)
	}
}

// StatusEntry describes the installation state of one SKILL.md target.
type StatusEntry struct {
	Target string `json:"target"`
	Path   string `json:"path"`
	Status string `json:"status"` // missing | up_to_date | outdated_or_modified
	SHA256 string `json:"sha256,omitempty"`
}

// StatusReport summarizes `pb skill status`.
type StatusReport struct {
	Version        string        `json:"version"`
	EmbeddedSHA256 string        `json:"embedded_sha256"`
	Targets        []StatusEntry `json:"targets"`
}

// CheckStatus compares target SKILL.md file(s) against the embedded template SHA256.
func CheckStatus(targets []TargetPath) (StatusReport, error) {
	wantHash := TemplateSHA256()
	report := StatusReport{
		Version:        version.Version,
		EmbeddedSHA256: wantHash,
		Targets:        make([]StatusEntry, 0, len(targets)),
	}

	for _, t := range targets {
		raw, err := os.ReadFile(t.Path)
		if err != nil {
			if os.IsNotExist(err) {
				report.Targets = append(report.Targets, StatusEntry{
					Target: t.Target,
					Path:   t.Path,
					Status: StatusMissing,
				})
				continue
			}
			return report, fmt.Errorf("read %s: %w", t.Path, err)
		}
		gotHash := fileSHA256(raw)
		st := StatusOutdatedOrModified
		if gotHash == wantHash {
			st = StatusUpToDate
		}
		report.Targets = append(report.Targets, StatusEntry{
			Target: t.Target,
			Path:   t.Path,
			Status: st,
			SHA256: gotHash,
		})
	}

	return report, nil
}

// InstallOptions controls `pb skill install`.
type InstallOptions struct {
	WorkDir  string
	HomeDir  string
	Target   string
	Dir      string
	Global   bool
	AgentsMD bool
	Force    bool
	DryRun   bool
}

// AgentsMDResult describes what happened to AGENTS.md when --agents-md is passed.
type AgentsMDResult struct {
	Path   string `json:"path"`
	Action string `json:"action"` // created | updated | unchanged
}

// InstallResult is the structured output of `pb skill install`.
type InstallResult struct {
	Installed []string        `json:"installed"`
	Unchanged []string        `json:"unchanged"`
	Paths     []string        `json:"paths"`
	Version   string          `json:"version"`
	DryRun    bool            `json:"dry_run,omitempty"`
	AgentsMD  *AgentsMDResult `json:"agents_md,omitempty"`
}

// Install writes the embedded SKILL.md safely to resolved target(s) and optionally updates AGENTS.md.
func Install(opts InstallOptions) (*InstallResult, error) {
	targets, repoRoot, err := ResolveTargets(opts.WorkDir, opts.HomeDir, opts.Target, opts.Dir, opts.Global)
	if err != nil {
		return nil, err
	}

	statusReport, err := CheckStatus(targets)
	if err != nil {
		return nil, err
	}

	// Pre-flight check: refuse to overwrite modified files unless --force is set.
	if !opts.Force {
		for _, entry := range statusReport.Targets {
			if entry.Status == StatusOutdatedOrModified {
				return nil, model.ErrValidation(
					"existing skill at %s differs from embedded template; use --force to overwrite or 'pb skill status' to inspect",
					entry.Path,
				)
			}
		}
	}

	res := &InstallResult{
		Installed: []string{},
		Unchanged: []string{},
		Paths:     make([]string, 0, len(targets)),
		Version:   version.Version,
		DryRun:    opts.DryRun,
	}

	tpl := TemplateBytes()
	for _, entry := range statusReport.Targets {
		res.Paths = append(res.Paths, entry.Path)
		if entry.Status == StatusUpToDate {
			res.Unchanged = append(res.Unchanged, entry.Path)
			continue
		}
		if !opts.DryRun {
			if err := store.AtomicWriteFile(entry.Path, tpl, 0o644); err != nil {
				return nil, fmt.Errorf("write %s: %w", entry.Path, err)
			}
		}
		res.Installed = append(res.Installed, entry.Path)
	}

	if opts.AgentsMD {
		agentsRes, err := syncAgentsMD(repoRoot, targets, opts.DryRun)
		if err != nil {
			return nil, err
		}
		res.AgentsMD = agentsRes
	}

	return res, nil
}

func buildAgentsMDBlock(repoRoot string, targets []TargetPath) string {
	skillRef := ".agents/skills/pebble/SKILL.md"
	if len(targets) > 0 {
		if rel, err := filepath.Rel(repoRoot, targets[0].Path); err == nil && !strings.HasPrefix(rel, "..") {
			skillRef = filepath.ToSlash(rel)
		} else {
			skillRef = filepath.ToSlash(targets[0].Path)
		}
	}
	lines := []string{
		AgentsMDStartMarker,
		"## Pebble Issue & Knowledge Tracker (`pb`)",
		"- Start sessions and recover after compaction with `pb prime`.",
		"- Claim ready work with `pb next --claim`; inspect scoped constraints with `pb context --file <path>`.",
		"- Close verified tasks with `pb close <id> --run-verify --commit auto --suggest-next`.",
		fmt.Sprintf("- Full workflow and guardrails: `%s`", skillRef),
		AgentsMDEndMarker,
	}
	return strings.Join(lines, "\n")
}

func syncAgentsMD(repoRoot string, targets []TargetPath, dryRun bool) (*AgentsMDResult, error) {
	agentsPath := filepath.Join(repoRoot, "AGENTS.md")
	block := buildAgentsMDBlock(repoRoot, targets)

	raw, err := os.ReadFile(agentsPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("read %s: %w", agentsPath, err)
		}
		content := block + "\n"
		if !dryRun {
			if err := store.AtomicWriteFile(agentsPath, []byte(content), 0o644); err != nil {
				return nil, fmt.Errorf("write %s: %w", agentsPath, err)
			}
		}
		return &AgentsMDResult{Path: agentsPath, Action: "created"}, nil
	}

	existing := strings.ReplaceAll(string(raw), "\r\n", "\n")
	startIdx := strings.Index(existing, AgentsMDStartMarker)
	endIdx := strings.Index(existing, AgentsMDEndMarker)

	var updated string
	if startIdx >= 0 && endIdx > startIdx {
		afterEnd := endIdx + len(AgentsMDEndMarker)
		updated = existing[:startIdx] + block + existing[afterEnd:]
	} else {
		trimmed := strings.TrimRight(existing, "\n")
		if trimmed == "" {
			updated = block + "\n"
		} else {
			updated = trimmed + "\n\n" + block + "\n"
		}
	}

	if updated == existing {
		return &AgentsMDResult{Path: agentsPath, Action: "unchanged"}, nil
	}
	if !dryRun {
		if err := store.AtomicWriteFile(agentsPath, []byte(updated), 0o644); err != nil {
			return nil, fmt.Errorf("write %s: %w", agentsPath, err)
		}
	}
	return &AgentsMDResult{Path: agentsPath, Action: "updated"}, nil
}
