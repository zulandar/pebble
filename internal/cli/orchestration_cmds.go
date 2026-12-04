package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/render"
)

func newIssueCmd(app *App) *cobra.Command {
	issueCmd := &cobra.Command{
		Use:   "issue",
		Short: "Orchestration issue lifecycle commands (claim, recover, signoff)",
	}

	issueCmd.AddCommand(
		newIssueClaimCmd(app),
		newIssueRecoverCmd(app),
		newIssueSignoffCmd(app),
	)
	return issueCmd
}

func newIssueClaimCmd(app *App) *cobra.Command {
	var (
		role      string
		owner     string
		ttlStr    string
		issueType string
		label     string
	)

	cmd := &cobra.Command{
		Use:   "claim",
		Short: "Atomically claim the next ready issue (SKIP LOCKED on PostgreSQL)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			var ttl time.Duration
			if ttlStr != "" {
				ttl, err = time.ParseDuration(ttlStr)
				if err != nil || ttl <= 0 {
					return model.ErrValidation("invalid --ttl %q (expected Go duration like 2h or 30m)", ttlStr)
				}
			} else {
				ttl = st.Config().LeaseTTL()
			}

			claimOwner := strings.TrimSpace(owner)
			if claimOwner == "" && strings.TrimSpace(role) != "" {
				claimOwner = strings.TrimSpace(role)
			}
			if claimOwner == "" {
				claimOwner = defaultOwner("")
			}

			claimed, err := st.ClaimNextIssue(ctx, backend.ClaimOptions{
				Role:  strings.TrimSpace(role),
				Owner: claimOwner,
				Type:  strings.TrimSpace(issueType),
				Label: strings.TrimSpace(label),
				TTL:   ttl,
				Now:   app.now(),
			})
			if err != nil {
				if model.IsNotFound(err) {
					if app.JSON {
						return render.WriteJSON(app.Out, model.ClaimIssueResult{
							Claimed: false,
							Issue:   nil,
						})
					}
					fmt.Fprintln(app.Out, "No claimable ready issues.")
					return nil
				}
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, model.ClaimIssueResult{
					Claimed: true,
					Issue:   claimed,
				})
			}
			fmt.Fprintf(app.Out, "Claimed %s [%s]: %s\n", claimed.ID, claimed.Status, claimed.Title)
			return nil
		},
	}

	cmd.Flags().StringVar(&role, "role", "", "Agent role eligibility filter (e.g. svc-builder)")
	cmd.Flags().StringVar(&owner, "owner", "", "Owner identifier (defaults to --role or OS user)")
	cmd.Flags().StringVar(&ttlStr, "ttl", "", "Lease duration (default from config.yaml)")
	cmd.Flags().StringVar(&issueType, "type", "", "Filter by issue type")
	cmd.Flags().StringVar(&label, "label", "", "Filter by label")
	return cmd
}

func newIssueRecoverCmd(app *App) *cobra.Command {
	var (
		reason  string
		outcome string
		logPath string
	)

	cmd := &cobra.Command{
		Use:   "recover <issue-key>",
		Short: "Atomically recover a stuck in_progress issue (pre-turn orphaned claim or mid-turn crashed/OOM worker)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			res, err := st.RecoverIssue(ctx, model.RecoverIssueRequest{
				IssueKey: strings.TrimSpace(args[0]),
				Reason:   strings.TrimSpace(reason),
				Outcome:  strings.TrimSpace(outcome),
				LogPath:  strings.TrimSpace(logPath),
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, res)
			}
			fmt.Fprintf(app.Out, "Recovered %s (%s): %s -> %s (%s)\n",
				res.Issue.ID, res.Mode, res.PreviousStatus, res.NewStatus, res.Reason)
			return nil
		},
	}

	cmd.Flags().StringVar(&reason, "reason", "", "Reason for recovery (required)")
	cmd.Flags().StringVar(&outcome, "outcome", model.OutcomeAborted, "Turn outcome when closing an unfinished mid-turn crash (aborted|timed_out|failed)")
	cmd.Flags().StringVar(&logPath, "log-path", "", "Optional external crash/unit log path")
	return cmd
}

func newIssueSignoffCmd(app *App) *cobra.Command {
	var (
		mergeSHA string
		reason   string
	)

	cmd := &cobra.Command{
		Use:   "signoff <issue-key>",
		Short: "Atomically sign off an approved issue and promote its staged proposed rules/ADRs to active",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			res, err := st.SignoffIssue(ctx, model.SignoffRequest{
				IssueKey: strings.TrimSpace(args[0]),
				MergeSHA: strings.TrimSpace(mergeSHA),
				Reason:   strings.TrimSpace(reason),
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, res)
			}
			fmt.Fprintf(app.Out, "Signed off %s [%s]", res.Issue.ID, res.Issue.Status)
			if res.Issue.VerifiedCommit != "" {
				fmt.Fprintf(app.Out, " merge_sha=%s", res.Issue.VerifiedCommit)
			}
			fmt.Fprintln(app.Out)
			if len(res.PromotedRules) > 0 {
				fmt.Fprintf(app.Out, "  Promoted rules: %s\n", strings.Join(res.PromotedRules, ", "))
			}
			if len(res.PromotedADRs) > 0 {
				fmt.Fprintf(app.Out, "  Promoted ADRs: %s\n", strings.Join(res.PromotedADRs, ", "))
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&mergeSHA, "merge-sha", "", "Merged commit SHA on default branch")
	cmd.Flags().StringVar(&reason, "reason", "", "Optional sign-off note")
	return cmd
}

func newTurnCmd(app *App) *cobra.Command {
	turnCmd := &cobra.Command{
		Use:   "turn",
		Short: "Track autonomous agent execution turns with 5-turn hard ceiling",
	}

	turnCmd.AddCommand(
		newTurnStartCmd(app),
		newTurnCompleteCmd(app),
	)
	return turnCmd
}

func newTurnStartCmd(app *App) *cobra.Command {
	var (
		role         string
		linuxUser    string
		runner       string
		modelID      string
		effort       string
		decisionJSON string
		sessionID    string
		logPath      string
		baseSHA      string
		prNumber     int
		prBranch     string
		baseBranch   string
	)

	cmd := &cobra.Command{
		Use:   "start <issue-key>",
		Short: "Start a new turn on an issue, validating and incrementing the 5-turn cap",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			decPayload, err := loadJSONArg(decisionJSON, `{}`)
			if err != nil {
				return model.ErrValidation("invalid --decision-json: %v", err)
			}

			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			turn, iss, err := st.StartTurn(ctx, model.StartTurnRequest{
				IssueKey:        strings.TrimSpace(args[0]),
				AgentRole:       strings.TrimSpace(role),
				LinuxUser:       strings.TrimSpace(linuxUser),
				CLIRunner:       strings.TrimSpace(runner),
				ModelID:         strings.TrimSpace(modelID),
				EffortLevel:     strings.TrimSpace(effort),
				DecisionPayload: decPayload,
				SessionID:       strings.TrimSpace(sessionID),
				LogPath:         strings.TrimSpace(logPath),
				BaseSHA:         strings.TrimSpace(baseSHA),
				PRNumber:        prNumber,
				PRBranch:        strings.TrimSpace(prBranch),
				BaseBranch:      strings.TrimSpace(baseBranch),
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, map[string]any{
					"turn":  turn,
					"issue": iss,
				})
			}
			fmt.Fprintf(app.Out, "Started turn %d/%d for %s (runner=%s effort=%s)\n",
				turn.TurnNumber, iss.MaxTurns, iss.ID, turn.CLIRunner, turn.EffortLevel)
			return nil
		},
	}

	cmd.Flags().StringVar(&role, "role", "", "Agent role executing the turn (e.g. svc-builder)")
	cmd.Flags().StringVar(&linuxUser, "linux-user", "", "Linux user override (defaults to PostgreSQL current_user)")
	cmd.Flags().StringVar(&runner, "runner", model.RunnerClaude, "CLI runner (claude|codex|gemini)")
	cmd.Flags().StringVar(&modelID, "model", "", "Model identifier")
	cmd.Flags().StringVar(&effort, "effort", model.EffortMedium, "Effort level (low|medium|high|max)")
	cmd.Flags().StringVar(&decisionJSON, "decision-json", "", "Gemini Decisions API JSON payload or @path/to/file.json")
	cmd.Flags().StringVar(&sessionID, "session-id", "", "Runner session identifier")
	cmd.Flags().StringVar(&logPath, "log-path", "", "External execution log path")
	cmd.Flags().StringVar(&baseSHA, "base-sha", "", "Base commit SHA")
	cmd.Flags().IntVar(&prNumber, "pr-number", 0, "Forgejo pull request number")
	cmd.Flags().StringVar(&prBranch, "pr-branch", "", "Pull request branch name")
	cmd.Flags().StringVar(&baseBranch, "base-branch", "", "Target base branch name")
	return cmd
}

func newTurnCompleteCmd(app *App) *cobra.Command {
	var (
		turnNumber   int
		headSHA      string
		outcome      string
		costUSD      float64
		sessionID    string
		logPath      string
		decisionJSON string
		prNumber     int
		prBranch     string
	)

	cmd := &cobra.Command{
		Use:   "complete <issue-key>",
		Short: "Complete a turn, recording pushed head_sha and moving issue to in_review (or needs_human on Turn 5 failure)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var decPayload json.RawMessage
			if strings.TrimSpace(decisionJSON) != "" {
				var err error
				decPayload, err = loadJSONArg(decisionJSON, `{}`)
				if err != nil {
					return model.ErrValidation("invalid --decision-json: %v", err)
				}
			}

			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			turn, iss, err := st.CompleteTurn(ctx, model.CompleteTurnRequest{
				IssueKey:        strings.TrimSpace(args[0]),
				TurnNumber:      turnNumber,
				HeadSHA:         strings.TrimSpace(headSHA),
				Outcome:         strings.TrimSpace(outcome),
				CostUSD:         costUSD,
				SessionID:       strings.TrimSpace(sessionID),
				LogPath:         strings.TrimSpace(logPath),
				DecisionPayload: decPayload,
				PRNumber:        prNumber,
				PRBranch:        strings.TrimSpace(prBranch),
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, map[string]any{
					"turn":  turn,
					"issue": iss,
				})
			}
			fmt.Fprintf(app.Out, "Completed turn %d for %s -> status=%s", turn.TurnNumber, iss.ID, iss.Status)
			if iss.ActiveHeadSHA != "" {
				fmt.Fprintf(app.Out, " sha=%s", iss.ActiveHeadSHA)
			}
			fmt.Fprintln(app.Out)
			return nil
		},
	}

	cmd.Flags().IntVar(&turnNumber, "turn", 0, "Turn number to complete (defaults to issue's latest turn)")
	cmd.Flags().StringVar(&headSHA, "head-sha", "", "Pushed commit HEAD SHA (required for in_review/completed; optional/NULL for failed/aborted/timed_out)")
	cmd.Flags().StringVar(&outcome, "outcome", model.OutcomeInReview, "Turn outcome (in_review|completed|failed|aborted|timed_out|blocked|needs_human)")
	cmd.Flags().Float64Var(&costUSD, "cost-usd", 0, "Execution cost in USD")
	cmd.Flags().StringVar(&sessionID, "session-id", "", "Runner session identifier")
	cmd.Flags().StringVar(&logPath, "log-path", "", "External execution log path")
	cmd.Flags().StringVar(&decisionJSON, "decision-json", "", "Optional Gemini Decisions JSON payload or @path/to/file.json")
	cmd.Flags().IntVar(&prNumber, "pr-number", 0, "Forgejo pull request number")
	cmd.Flags().StringVar(&prBranch, "pr-branch", "", "Pull request branch name")
	return cmd
}

func newReviewCmd(app *App) *cobra.Command {
	reviewCmd := &cobra.Command{
		Use:   "review",
		Short: "Submit parallel review verdicts and evaluate fan-in barriers per commit SHA",
	}

	reviewCmd.AddCommand(
		newReviewSubmitCmd(app),
		newReviewBarrierCmd(app),
	)
	return reviewCmd
}

func newReviewSubmitCmd(app *App) *cobra.Command {
	var (
		headSHA      string
		verdict      string
		turnNumber   int
		reviewerRole string
		linuxUser    string
		prNumber     int
		summary      string
		findingsJSON string
		sessionID    string
		logPath      string
		costUSD      float64
	)

	cmd := &cobra.Command{
		Use:   "submit <issue-key>",
		Short: "Submit a reviewer verdict for a specific commit SHA",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			findings, err := loadJSONArg(findingsJSON, `[]`)
			if err != nil {
				return model.ErrValidation("invalid --findings JSON: %v", err)
			}

			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			rev, err := st.SubmitReview(ctx, model.SubmitReviewRequest{
				IssueKey:     strings.TrimSpace(args[0]),
				TurnNumber:   turnNumber,
				PRNumber:     prNumber,
				HeadSHA:      strings.TrimSpace(headSHA),
				ReviewerRole: strings.TrimSpace(reviewerRole),
				LinuxUser:    strings.TrimSpace(linuxUser),
				Verdict:      strings.TrimSpace(verdict),
				Summary:      strings.TrimSpace(summary),
				Findings:     findings,
				SessionID:    strings.TrimSpace(sessionID),
				LogPath:      strings.TrimSpace(logPath),
				CostUSD:      costUSD,
			})
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, rev)
			}
			fmt.Fprintf(app.Out, "Submitted review for %s turn=%d sha=%s role=%s verdict=%s\n",
				rev.IssueKey, rev.TurnNumber, rev.HeadSHA, rev.ReviewerRole, rev.Verdict)
			return nil
		},
	}

	cmd.Flags().StringVar(&headSHA, "sha", "", "Commit HEAD SHA being reviewed (required)")
	cmd.Flags().StringVar(&verdict, "verdict", "", "Review verdict (approved|changes_requested|comment) (required)")
	cmd.Flags().IntVar(&turnNumber, "turn", 0, "Turn number (defaults to issue's current turn_count)")
	cmd.Flags().StringVar(&reviewerRole, "role", "", "Reviewer role (defaults to PostgreSQL current_user)")
	cmd.Flags().StringVar(&linuxUser, "linux-user", "", "Linux user override (defaults to PostgreSQL current_user)")
	cmd.Flags().IntVar(&prNumber, "pr-number", 0, "Pull request number")
	cmd.Flags().StringVar(&summary, "summary", "", "Concise review summary")
	cmd.Flags().StringVar(&findingsJSON, "findings", "", "Findings JSON array or @path/to/findings.json")
	cmd.Flags().StringVar(&sessionID, "session-id", "", "Runner session identifier")
	cmd.Flags().StringVar(&logPath, "log-path", "", "External execution log path")
	cmd.Flags().Float64Var(&costUSD, "cost-usd", 0, "Execution cost in USD")
	return cmd
}

func newReviewBarrierCmd(app *App) *cobra.Command {
	var (
		headSHA    string
		turnNumber int
	)

	cmd := &cobra.Command{
		Use:   "barrier <issue-key>",
		Short: "Check whether all required reviewers have submitted verdicts for head_sha",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st, err := app.openBackend(ctx)
			if err != nil {
				return err
			}
			defer st.Close()

			res, err := st.CheckReviewBarrier(ctx, strings.TrimSpace(args[0]), strings.TrimSpace(headSHA), turnNumber)
			if err != nil {
				return err
			}

			if app.JSON {
				return render.WriteJSON(app.Out, res)
			}
			fmt.Fprintf(app.Out, "Barrier %s turn=%d sha=%s is_active_sha=%v complete=%v outcome=%s\n",
				res.IssueKey, res.TurnNumber, res.HeadSHA, res.IsActiveSHA, res.Complete, res.Outcome)
			if len(res.SubmittedReviewers) > 0 {
				fmt.Fprintf(app.Out, "  Submitted: %s\n", strings.Join(res.SubmittedReviewers, ", "))
			}
			if len(res.MissingReviewers) > 0 {
				fmt.Fprintf(app.Out, "  Missing:   %s\n", strings.Join(res.MissingReviewers, ", "))
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&headSHA, "sha", "", "Commit HEAD SHA (defaults to issue's active_head_sha)")
	cmd.Flags().IntVar(&turnNumber, "turn", 0, "Turn number (defaults to issue's current turn_count)")
	return cmd
}

func loadJSONArg(val, defaultVal string) (json.RawMessage, error) {
	s := strings.TrimSpace(val)
	if s == "" {
		return json.RawMessage(defaultVal), nil
	}
	var raw []byte
	if strings.HasPrefix(s, "@") {
		path := strings.TrimSpace(strings.TrimPrefix(s, "@"))
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		raw = b
	} else {
		raw = []byte(s)
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("malformed JSON payload")
	}
	return json.RawMessage(raw), nil
}
