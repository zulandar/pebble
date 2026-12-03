package skill_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zulandar/pebble/internal/skill"
)

func TestResolveRepoRootHandlesGitDirWorktreeFilePebbleAndFallback(t *testing.T) {
	// 1. Standard .git directory
	repo1 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo1, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub1 := filepath.Join(repo1, "a", "b")
	if err := os.MkdirAll(sub1, 0o755); err != nil {
		t.Fatal(err)
	}
	got1, err := skill.ResolveRepoRoot(sub1)
	if err != nil {
		t.Fatalf("ResolveRepoRoot(.git dir): %v", err)
	}
	if got1 != repo1 {
		t.Fatalf("expected %s, got %s", repo1, got1)
	}

	// 2. Worktree `.git` file (regular file pointing to gitdir)
	repo2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo2, ".git"), []byte("gitdir: /some/main/.git/worktrees/wt1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub2 := filepath.Join(repo2, "nested", "pkg")
	if err := os.MkdirAll(sub2, 0o755); err != nil {
		t.Fatal(err)
	}
	got2, err := skill.ResolveRepoRoot(sub2)
	if err != nil {
		t.Fatalf("ResolveRepoRoot(.git worktree file): %v", err)
	}
	if got2 != repo2 {
		t.Fatalf("expected worktree root %s, got %s", repo2, got2)
	}

	// 3. .pebble directory without .git
	repo3 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo3, ".pebble"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub3 := filepath.Join(repo3, "cmd")
	if err := os.MkdirAll(sub3, 0o755); err != nil {
		t.Fatal(err)
	}
	got3, err := skill.ResolveRepoRoot(sub3)
	if err != nil {
		t.Fatalf("ResolveRepoRoot(.pebble dir): %v", err)
	}
	if got3 != repo3 {
		t.Fatalf("expected .pebble root %s, got %s", repo3, got3)
	}

	// 4. Embedded SKILL.md sanity check (valid frontmatter & crisp size)
	tpl := string(skill.TemplateBytes())
	if !strings.HasPrefix(tpl, "---\nname: pebble\n") {
		t.Fatalf("embedded SKILL.md missing valid YAML frontmatter")
	}
	lineCount := len(strings.Split(strings.TrimSpace(tpl), "\n"))
	if lineCount < 45 || lineCount > 100 {
		t.Fatalf("expected embedded SKILL.md to be concise (~60-90 lines), got %d lines", lineCount)
	}
}
