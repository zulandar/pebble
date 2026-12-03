package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zulandar/pebble/internal/cli"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/skill"
	"github.com/zulandar/pebble/internal/version"
)

func runPBWithHome(dir, home string, args ...string) (string, string, error) {
	var outBuf, errBuf bytes.Buffer
	app := &cli.App{
		WorkDir: dir,
		HomeDir: home,
		In:      strings.NewReader(""),
		Out:     &outBuf,
		Err:     &errBuf,
	}
	cmd := cli.NewRootCmd(app)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return outBuf.String(), errBuf.String(), err
}

func TestVersionCommand(t *testing.T) {
	dir := t.TempDir()

	out, _, err := runPB(dir, "", nil, "version")
	if err != nil {
		t.Fatalf("pb version failed: %v", err)
	}
	wantPlatform := runtime.GOOS + "/" + runtime.GOARCH
	if !strings.Contains(out, "pb "+version.Version) || !strings.Contains(out, wantPlatform) {
		t.Fatalf("unexpected pb version output: %q", out)
	}

	jsonOut, _, err := runPB(dir, "", nil, "version", "--json")
	if err != nil {
		t.Fatalf("pb version --json failed: %v", err)
	}
	var info version.Info
	if err := json.Unmarshal([]byte(jsonOut), &info); err != nil {
		t.Fatalf("invalid version JSON: %v\n%s", err, jsonOut)
	}
	if info.Version != version.Version || info.OS != runtime.GOOS || info.Arch != runtime.GOARCH {
		t.Fatalf("unexpected version JSON info: %+v", info)
	}
}

func TestSkillInstallTargetsIdempotencyProtectionAndStatus(t *testing.T) {
	repo := t.TempDir()
	// Simulate git worktree (.git as a regular file!)
	if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: /tmp/main/.git/worktrees/wt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(repo, "pkg", "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	agentsSkill := filepath.Join(repo, ".agents", "skills", "pebble", "SKILL.md")
	claudeSkill := filepath.Join(repo, ".claude", "skills", "pebble", "SKILL.md")

	// 1. Initial status must report missing
	stOut, _, err := runPB(subDir, "", nil, "skill", "status", "--target", "all", "--json")
	if err != nil {
		t.Fatalf("skill status failed: %v", err)
	}
	var stReport skill.StatusReport
	if err := json.Unmarshal([]byte(stOut), &stReport); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if len(stReport.Targets) != 2 || stReport.Targets[0].Status != skill.StatusMissing || stReport.Targets[1].Status != skill.StatusMissing {
		t.Fatalf("expected both targets missing, got %+v", stReport)
	}

	// 2. --dry-run previews path without creating file
	dryOut, _, err := runPB(subDir, "", nil, "skill", "install", "--dry-run", "--json")
	if err != nil {
		t.Fatalf("skill install --dry-run failed: %v", err)
	}
	var dryRes skill.InstallResult
	if err := json.Unmarshal([]byte(dryOut), &dryRes); err != nil {
		t.Fatalf("unmarshal dry-run: %v", err)
	}
	if !dryRes.DryRun || len(dryRes.Installed) != 1 || dryRes.Installed[0] != agentsSkill {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	if _, err := os.Stat(agentsSkill); !os.IsNotExist(err) {
		t.Fatalf("--dry-run should not write %s", agentsSkill)
	}

	// 3. Default install targets <repo-root>/.agents/skills/pebble/SKILL.md (resolved from nested worktree subdir)
	instOut, _, err := runPB(subDir, "", nil, "skill", "install", "--json")
	if err != nil {
		t.Fatalf("skill install failed: %v", err)
	}
	var instRes skill.InstallResult
	if err := json.Unmarshal([]byte(instOut), &instRes); err != nil {
		t.Fatalf("unmarshal install: %v", err)
	}
	if len(instRes.Installed) != 1 || instRes.Installed[0] != agentsSkill || len(instRes.Unchanged) != 0 {
		t.Fatalf("unexpected install result: %+v", instRes)
	}

	// 4. Second run is idempotent -> exit 0, unchanged, "already up to date"
	againText, _, err := runPB(subDir, "", nil, "skill", "install")
	if err != nil {
		t.Fatalf("second skill install failed: %v", err)
	}
	if !strings.Contains(againText, "already up to date") {
		t.Fatalf("expected 'already up to date', got: %q", againText)
	}
	againJSON, _, err := runPB(subDir, "", nil, "skill", "install", "--json")
	if err != nil {
		t.Fatalf("second skill install --json failed: %v", err)
	}
	var againRes skill.InstallResult
	_ = json.Unmarshal([]byte(againJSON), &againRes)
	if len(againRes.Installed) != 0 || len(againRes.Unchanged) != 1 {
		t.Fatalf("expected unchanged on second run, got %+v", againRes)
	}

	// 5. Status reports up_to_date for agents, missing for claude
	stOut, _, err = runPB(subDir, "", nil, "skill", "status", "--target", "all", "--json")
	if err != nil {
		t.Fatalf("status after install: %v", err)
	}
	_ = json.Unmarshal([]byte(stOut), &stReport)
	if stReport.Targets[0].Status != skill.StatusUpToDate || stReport.Targets[1].Status != skill.StatusMissing {
		t.Fatalf("expected agents=up_to_date claude=missing, got %+v", stReport.Targets)
	}

	// 6. Modify SKILL.md -> status reports outdated_or_modified; install without --force fails (exit 1)
	if err := os.WriteFile(agentsSkill, []byte("# user customized skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stOut, _, err = runPB(subDir, "", nil, "skill", "status", "--json")
	if err != nil {
		t.Fatalf("status modified: %v", err)
	}
	_ = json.Unmarshal([]byte(stOut), &stReport)
	if stReport.Targets[0].Status != skill.StatusOutdatedOrModified {
		t.Fatalf("expected outdated_or_modified, got %+v", stReport.Targets)
	}

	_, _, err = runPB(subDir, "", nil, "skill", "install")
	if model.ExitCode(err) != model.ExitError || !strings.Contains(err.Error(), "--force") || !strings.Contains(err.Error(), "pb skill status") {
		t.Fatalf("expected exit code 1 with --force and pb skill status hint, got code=%d err=%v", model.ExitCode(err), err)
	}

	// 7. Install with --force succeeds and restores embedded template
	if _, _, err := runPB(subDir, "", nil, "skill", "install", "--force"); err != nil {
		t.Fatalf("skill install --force failed: %v", err)
	}
	rawRestored, _ := os.ReadFile(agentsSkill)
	if !bytes.Equal(rawRestored, skill.TemplateBytes()) {
		t.Fatalf("expected restored SKILL.md to match embedded template")
	}

	// 8. --target claude & --target all
	if _, _, err := runPB(subDir, "", nil, "skill", "install", "--target", "claude"); err != nil {
		t.Fatalf("skill install --target claude failed: %v", err)
	}
	if _, err := os.Stat(claudeSkill); err != nil {
		t.Fatalf("expected claude skill at %s: %v", claudeSkill, err)
	}

	allOut, _, err := runPB(subDir, "", nil, "skill", "install", "--target", "all", "--json")
	if err != nil {
		t.Fatalf("skill install --target all failed: %v", err)
	}
	var allRes skill.InstallResult
	_ = json.Unmarshal([]byte(allOut), &allRes)
	if len(allRes.Unchanged) != 2 || len(allRes.Paths) != 2 {
		t.Fatalf("expected both paths unchanged for --target all, got %+v", allRes)
	}

	// 9. --dir overrides --target
	customDir := filepath.Join(t.TempDir(), "my-custom-skill")
	if _, _, err := runPB(subDir, "", nil, "skill", "install", "--dir", customDir); err != nil {
		t.Fatalf("skill install --dir failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(customDir, "SKILL.md")); err != nil {
		t.Fatalf("expected custom SKILL.md: %v", err)
	}

	// 10. --global installs into user home skill dir cleanly
	fakeHome := t.TempDir()
	if _, _, err := runPBWithHome(subDir, fakeHome, "skill", "install", "--global", "--target", "claude"); err != nil {
		t.Fatalf("skill install --global failed: %v", err)
	}
	globalClaude := filepath.Join(fakeHome, ".claude", "skills", "pebble", "SKILL.md")
	if _, err := os.Stat(globalClaude); err != nil {
		t.Fatalf("expected global claude skill at %s: %v", globalClaude, err)
	}

	// 11. `pb skill print` writes exact embedded template to stdout
	printOut, _, err := runPB(subDir, "", nil, "skill", "print")
	if err != nil {
		t.Fatalf("skill print failed: %v", err)
	}
	if printOut != string(skill.TemplateBytes()) {
		t.Fatalf("pb skill print output did not match embedded template byte-for-byte")
	}
}

func TestSkillInstallAgentsMDMarkersAndPreservation(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	agentsMDPath := filepath.Join(repo, "AGENTS.md")

	// Pre-populate AGENTS.md with existing user instructions above and below
	initialContent := "# Project Guidelines\n\nKeep code clean.\n"
	if err := os.WriteFile(agentsMDPath, []byte(initialContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// First --agents-md run appends fenced marker block without disturbing existing text
	if _, _, err := runPB(repo, "", nil, "skill", "install", "--agents-md"); err != nil {
		t.Fatalf("skill install --agents-md failed: %v", err)
	}
	afterFirst, err := os.ReadFile(agentsMDPath)
	if err != nil {
		t.Fatal(err)
	}
	sFirst := string(afterFirst)
	if !strings.HasPrefix(sFirst, initialContent) {
		t.Fatalf("existing AGENTS.md header was altered:\n%s", sFirst)
	}
	if !strings.Contains(sFirst, skill.AgentsMDStartMarker) || !strings.Contains(sFirst, skill.AgentsMDEndMarker) || !strings.Contains(sFirst, "pb prime") {
		t.Fatalf("expected fenced marker block with pb prime in AGENTS.md:\n%s", sFirst)
	}

	// Add user footer after marker block, and modify inside marker block to simulate an older version
	modified := strings.Replace(sFirst, "pb prime", "pb prime OLD", 1) + "\n## Footer\nDo not touch this footer.\n"
	if err := os.WriteFile(agentsMDPath, []byte(modified), 0o644); err != nil {
		t.Fatal(err)
	}

	// Re-run --agents-md -> updates ONLY inside markers, preserving header AND footer verbatim
	out, _, err := runPB(repo, "", nil, "skill", "install", "--agents-md", "--json")
	if err != nil {
		t.Fatalf("second skill install --agents-md failed: %v", err)
	}
	var res skill.InstallResult
	_ = json.Unmarshal([]byte(out), &res)
	if res.AgentsMD == nil || res.AgentsMD.Action != "updated" {
		t.Fatalf("expected agents_md action=updated, got %+v", res.AgentsMD)
	}
	afterUpdate, _ := os.ReadFile(agentsMDPath)
	sUpdate := string(afterUpdate)
	if !strings.HasPrefix(sUpdate, initialContent) {
		t.Fatalf("header not preserved:\n%s", sUpdate)
	}
	if !strings.HasSuffix(sUpdate, "\n## Footer\nDo not touch this footer.\n") {
		t.Fatalf("footer not preserved:\n%s", sUpdate)
	}
	if strings.Contains(sUpdate, "pb prime OLD") || !strings.Contains(sUpdate, "pb prime") {
		t.Fatalf("marker block was not updated:\n%s", sUpdate)
	}

	// Third run is completely idempotent (unchanged)
	out3, _, err := runPB(repo, "", nil, "skill", "install", "--agents-md", "--json")
	if err != nil {
		t.Fatalf("third skill install --agents-md failed: %v", err)
	}
	var res3 skill.InstallResult
	_ = json.Unmarshal([]byte(out3), &res3)
	if res3.AgentsMD == nil || res3.AgentsMD.Action != "unchanged" {
		t.Fatalf("expected agents_md action=unchanged on idempotent re-run, got %+v", res3.AgentsMD)
	}
}
