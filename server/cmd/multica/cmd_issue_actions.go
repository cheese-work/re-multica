package main

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func init() { addIssueActions(issueCmd) }

func addIssueActions(issue *cobra.Command) {
	for _, verb := range []string{"read", "unread"} {
		addAction(issue, verb+" <id>", "Mark an issue "+verb+" for you", 1,
			func(cmd *cobra.Command, args []string) error {
				return issueAction(cmd, args[0], func(s issueSession) error {
					return sendAndPrint(s.ctx, cmd, s.client, http.MethodPost, apiPath("/api/issues/%s/"+verb, s.issueID), nil, "Marked "+verb+".")
				})
			})
	}

	reassign := addAction(issue, "reassign-task <task-id>", "Move a queued run to another agent", 1, runIssueReassignTask)
	reassign.Flags().String("to", "", "Agent name or ID that takes the run (required)")
	reassign.Flags().String("issue", "", "Issue the run belongs to; needed for a short task ID")
	usage := addAction(issue, "task-usage <task-id>", "Show the token usage of one run", 1, runIssueTaskUsage)
	usage.Flags().String("issue", "", "Issue the run belongs to; needed for a short task ID")

	env := &cobra.Command{Use: "environment", Short: "See and control an issue's environments"}
	issue.AddCommand(env)
	addAction(env, "list <issue-id>", "List an issue's environments", 1,
		func(cmd *cobra.Command, args []string) error {
			return issueAction(cmd, args[0], func(s issueSession) error {
				return sendAndPrint(s.ctx, cmd, s.client, http.MethodGet, apiPath("/api/issues/%s/environments", s.issueID), nil, "")
			})
		})
	addAction(env, "restart <issue-id> <environment-id>", "Restart an environment", 2,
		func(cmd *cobra.Command, args []string) error {
			return issueAction(cmd, args[0], func(s issueSession) error {
				return sendAndPrint(s.ctx, cmd, s.client, http.MethodPost, apiPath("/api/issues/%s/environments/%s/restart", s.issueID, args[1]), nil, "")
			})
		})
	addAction(env, "logs <issue-id> <environment-id>", "Read an environment's log", 2, runIssueEnvironmentLogs)
}

type issueSession struct {
	apiRun
	issueID string
}

// issueAction resolves an issue key or UUID before running the command.
func issueAction(cmd *cobra.Command, ref string, run func(issueSession) error) error {
	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	issue, err := resolveIssueRef(ctx, client, ref)
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}
	return run(issueSession{apiRun{client, ctx}, issue.ID})
}

// taskRef resolves the run ID argument, using --issue for a short one.
func taskRef(cmd *cobra.Command, s apiRun, input string) (string, error) {
	issueID := ""
	if ref, _ := cmd.Flags().GetString("issue"); ref != "" {
		issue, err := resolveIssueRef(s.ctx, s.client, ref)
		if err != nil {
			return "", fmt.Errorf("resolve issue: %w", err)
		}
		issueID = issue.ID
	}
	task, err := resolveTaskRunID(s.ctx, s.client, issueID, input)
	if err != nil {
		return "", fmt.Errorf("resolve task run: %w", err)
	}
	return task.ID, nil
}

func runIssueReassignTask(cmd *cobra.Command, args []string) error {
	to, _ := cmd.Flags().GetString("to")
	if strings.TrimSpace(to) == "" {
		return fmt.Errorf("--to is required")
	}
	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	taskID, err := taskRef(cmd, apiRun{client, ctx}, args[0])
	if err != nil {
		return err
	}
	_, agentID, err := resolveAssignee(ctx, client, to, agentOnlyKinds)
	if err != nil {
		return fmt.Errorf("resolve agent: %w", err)
	}
	return sendAndPrint(ctx, cmd, client, http.MethodPost, apiPath("/api/tasks/%s/reassign", taskID), map[string]string{"agent_id": agentID}, "")
}

func runIssueTaskUsage(cmd *cobra.Command, args []string) error {
	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	taskID, err := taskRef(cmd, apiRun{client, ctx}, args[0])
	if err != nil {
		return err
	}
	return sendAndPrint(ctx, cmd, client, http.MethodGet, apiPath("/api/tasks/%s/usage", taskID), nil, "")
}

var environmentLogPoll = time.Second

// The server only queues a log read; the machine answers it later.
func runIssueEnvironmentLogs(cmd *cobra.Command, args []string) error {
	return issueAction(cmd, args[0], func(s issueSession) error {
		var command struct {
			ID     string  `json:"id"`
			Status string  `json:"status"`
			Error  string  `json:"error"`
			Output *string `json:"output"`
		}
		if err := s.client.PostJSON(s.ctx, apiPath("/api/issues/%s/environments/%s/logs", s.issueID, args[1]), nil, &command); err != nil {
			return fmt.Errorf("request log: %w", err)
		}
		id := command.ID
		for command.Status == "pending" {
			select {
			case <-s.ctx.Done():
				return fmt.Errorf("the machine has not sent the log yet: %w", s.ctx.Err())
			case <-time.After(environmentLogPoll):
			}
			if err := s.client.GetJSON(s.ctx, apiPath("/api/issues/%s/environment-commands/%s", s.issueID, id), &command); err != nil {
				return fmt.Errorf("read log: %w", err)
			}
		}
		if command.Status != "succeeded" {
			return fmt.Errorf("reading the log %s: %s", command.Status, command.Error)
		}
		if command.Output != nil {
			fmt.Fprint(cmd.OutOrStdout(), *command.Output)
		}
		return nil
	})
}
