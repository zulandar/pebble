package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zulandar/pebble/internal/backend/markdown"
	"github.com/zulandar/pebble/internal/model"
)

func runTestPB(t *testing.T, workDir string, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	app := &App{
		WorkDir: workDir,
		Backend: model.BackendMarkdown,
		In:      strings.NewReader(""),
		Out:     &stdout,
		Err:     &stderr,
		Getenv:  func(string) string { return "" },
	}
	err := Execute(app, args)
	return stdout.String(), stderr.String(), err
}

func TestDraftNewPublishDAGAndUpdateExtensions(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := runTestPB(t, dir, "init", "--prefix", "can"); err != nil {
		t.Fatalf("pb init failed: %v (%s)", err, stderr)
	}

	// 1. Create two draft issues where B is blocked by A, with --forgejo-issue.
	outA, stderr, err := runTestPB(t, dir, "--json", "new", "Foundation API",
		"--status", "draft", "--forgejo-issue", "9", "--desc", "Base schema")
	if err != nil {
		t.Fatalf("pb new draft A failed: %v (%s)", err, stderr)
	}
	var issA model.Issue
	if err := json.Unmarshal([]byte(outA), &issA); err != nil {
		t.Fatalf("decode A: %v (raw=%s)", err, outA)
	}
	if issA.Status != model.StatusDraft || issA.ForgejoIssueNumber != 9 {
		t.Fatalf("unexpected draft A: %+v", issA)
	}

	outB, stderr, err := runTestPB(t, dir, "--json", "new", "Consumer endpoint",
		"--status", "draft", "--blocked-by", issA.ID, "--forgejo-issue", "10")
	if err != nil {
		t.Fatalf("pb new draft B failed: %v (%s)", err, stderr)
	}
	var issB model.Issue
	if err := json.Unmarshal([]byte(outB), &issB); err != nil {
		t.Fatalf("decode B: %v (raw=%s)", err, outB)
	}
	if issB.Status != model.StatusDraft || len(issB.BlockedBy) != 1 || issB.BlockedBy[0] != issA.ID || issB.ForgejoIssueNumber != 10 {
		t.Fatalf("unexpected draft B: %+v", issB)
	}

	// Draft issues must never appear in `pb ready`.
	readyOut, stderr, err := runTestPB(t, dir, "--json", "ready")
	if err != nil {
		t.Fatalf("pb ready failed: %v (%s)", err, stderr)
	}
	if strings.Contains(readyOut, issA.ID) || strings.Contains(readyOut, issB.ID) {
		t.Fatalf("draft issues must not appear in pb ready: %s", readyOut)
	}

	// 2. Test pb update extensions: --acceptance, --verify, --max-turns, --add-turns, --forgejo-issue, --comment-watermark.
	updOut, stderr, err := runTestPB(t, dir, "--json", "update", issA.ID,
		"--acceptance", "All endpoints pass tests",
		"--verify", "go test ./...",
		"--max-turns", "6",
		"--forgejo-issue", "19",
		"--comment-watermark", "420")
	if err != nil {
		t.Fatalf("pb update failed: %v (%s)", err, stderr)
	}
	var updA model.Issue
	if err := json.Unmarshal([]byte(updOut), &updA); err != nil {
		t.Fatalf("decode updA: %v", err)
	}
	if updA.MaxTurns != 6 || updA.ForgejoIssueNumber != 19 || updA.ForgejoCommentWatermark != 420 {
		t.Fatalf("unexpected updated fields: %+v", updA)
	}
	if len(updA.Verify) != 1 || updA.Verify[0] != "go test ./..." {
		t.Fatalf("expected verify replaced with [go test ./...], got %v", updA.Verify)
	}
	if !strings.Contains(updA.Body, "All endpoints pass tests") {
		t.Fatalf("expected acceptance criteria in body, got:\n%s", updA.Body)
	}

	// --add-turns increments max_turns cleanly.
	updOut2, stderr, err := runTestPB(t, dir, "--json", "update", issA.ID, "--add-turns", "3")
	if err != nil {
		t.Fatalf("pb update --add-turns failed: %v (%s)", err, stderr)
	}
	var updA2 model.Issue
	if err := json.Unmarshal([]byte(updOut2), &updA2); err != nil {
		t.Fatalf("decode updA2: %v", err)
	}
	if updA2.MaxTurns != 9 {
		t.Fatalf("expected max_turns=9 after --add-turns 3, got %d", updA2.MaxTurns)
	}

	// --max-turns and --add-turns together must fail validation.
	if _, _, err := runTestPB(t, dir, "--json", "update", issA.ID, "--max-turns", "7", "--add-turns", "2"); err == nil {
		t.Fatal("expected error when both --max-turns and --add-turns are set")
	}

	// 3. Publish both draft issues atomically -> triaged + assigned_role=svc-builder.
	pubOut, stderr, err := runTestPB(t, dir, "--json", "publish", issA.ID, issB.ID)
	if err != nil {
		t.Fatalf("pb publish failed: %v (%s)", err, stderr)
	}
	var pubResp struct {
		Published []*model.Issue `json:"published"`
	}
	if err := json.Unmarshal([]byte(pubOut), &pubResp); err != nil {
		t.Fatalf("decode publish response: %v (raw=%s)", err, pubOut)
	}
	if len(pubResp.Published) != 2 {
		t.Fatalf("expected 2 published issues, got %d", len(pubResp.Published))
	}
	for _, iss := range pubResp.Published {
		if iss.Status != model.StatusTriaged || iss.AssignedRole != "svc-builder" {
			t.Fatalf("expected published issue %s to be triaged/svc-builder, got status=%q role=%q", iss.ID, iss.Status, iss.AssignedRole)
		}
	}

	// Re-publishing an already triaged issue must fail validation.
	if _, _, err := runTestPB(t, dir, "--json", "publish", issA.ID); err == nil {
		t.Fatal("expected error publishing already-triaged issue")
	}
}

func TestPublishRejectsMissingAndCyclicDependencies(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := runTestPB(t, dir, "init", "--prefix", "dag"); err != nil {
		t.Fatalf("pb init failed: %v (%s)", err, stderr)
	}

	out1, _, err := runTestPB(t, dir, "--json", "new", "Node 1", "--status", "draft")
	if err != nil {
		t.Fatalf("create node 1: %v", err)
	}
	var n1 model.Issue
	_ = json.Unmarshal([]byte(out1), &n1)

	out2, _, err := runTestPB(t, dir, "--json", "new", "Node 2", "--status", "draft", "--blocked-by", n1.ID)
	if err != nil {
		t.Fatalf("create node 2: %v", err)
	}
	var n2 model.Issue
	_ = json.Unmarshal([]byte(out2), &n2)

	// Inject a cycle directly on disk (n1 blocked_by n2) and verify pb publish rejects both atomically.
	st, err := markdown.Open(dir)
	if err != nil {
		t.Fatalf("open markdown store: %v", err)
	}
	got1, err := st.GetIssue(context.Background(), n1.ID)
	if err != nil || got1 == nil {
		t.Fatalf("get n1: %v", err)
	}
	got1.BlockedBy = []string{n2.ID}
	if _, err := st.UpdateIssue(context.Background(), got1); err != nil {
		t.Fatalf("inject cycle: %v", err)
	}
	_ = st.Close()

	if out, _, err := runTestPB(t, dir, "--json", "publish", n1.ID, n2.ID); err == nil {
		t.Fatalf("expected cycle error on pb publish, got success: %s", out)
	} else if !strings.Contains(out, "cycle") && !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error message, got err=%v out=%s", err, out)
	}

	// Verify neither n1 nor n2 transitioned out of draft.
	st, _ = markdown.Open(dir)
	after1, _ := st.GetIssue(context.Background(), n1.ID)
	after2, _ := st.GetIssue(context.Background(), n2.ID)
	if after1.Status != model.StatusDraft || after2.Status != model.StatusDraft {
		t.Fatalf("expected atomic rollback leaving both draft, got n1=%s n2=%s", after1.Status, after2.Status)
	}

	// Inject a missing blocker dependency and verify pb publish rejects it.
	after1.BlockedBy = []string{"dag-missing"}
	_, _ = st.UpdateIssue(context.Background(), after1)
	_ = st.Close()

	// Ensure issue file still exists cleanly and missing blocker fails publish.
	if _, err := os.Stat(filepath.Join(dir, ".pebble", "issues", n1.ID+".md")); err != nil {
		t.Fatalf("expected issue file: %v", err)
	}
	if out, _, err := runTestPB(t, dir, "--json", "publish", n1.ID); err == nil {
		t.Fatalf("expected missing blocker error on pb publish, got success: %s", out)
	} else if !strings.Contains(out, "missing blocker") && !strings.Contains(err.Error(), "missing blocker") {
		t.Fatalf("expected missing blocker message, got err=%v out=%s", err, out)
	}
}
