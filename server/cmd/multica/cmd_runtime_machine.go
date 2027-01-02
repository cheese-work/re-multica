package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

var runtimePauseCmd = &cobra.Command{
	Use:   "pause <runtime-id>",
	Short: "Stop a runtime's whole machine from taking new runs",
	Long: "Stop every runtime you may manage on this runtime's machine from taking new runs.\n\n" +
		"Runs in progress finish and new runs wait in the queue until 'multica runtime resume'.\n" +
		"To move the runs in progress to other machines too, use 'multica runtime drain'.",
	Args: exactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error { return runRuntimeSetPaused(cmd, args[0], true) },
}

var runtimeResumeCmd = &cobra.Command{
	Use:   "resume <runtime-id>",
	Short: "Let a paused or drained machine take runs again",
	Long:  "Let every runtime you may manage on this runtime's machine take runs again, after a pause or a drain.",
	Args:  exactArgs(1),
	RunE:  func(cmd *cobra.Command, args []string) error { return runRuntimeSetPaused(cmd, args[0], false) },
}

var runtimeDrainCmd = &cobra.Command{
	Use:   "drain <runtime-id>",
	Short: "Pause a machine and move its runs to backup machines, to shut it down",
	Long: "Pause this runtime's whole machine and move its runs to their backup machines.\n\n" +
		"Nothing is cancelled: each run that can move is asked to save its work and finish, and a\n" +
		"new run continues on the backup. A run that cannot move finishes where it is. The command\n" +
		"lists the runs, says whether the machine is safe to shut down now, and does not wait. Run\n" +
		"it again to check progress; that asks only the runs that were not moved yet.\n" +
		"'multica runtime resume' puts the machine back to work.\n\n" +
		"This is not 'multica daemon drain'. That command runs on the machine itself and hands over\n" +
		"to a new daemon on the same machine, for example after an update. This one works from\n" +
		"anywhere and empties the machine.\n\n" +
		"Only a person signed in to Multica can drain a machine; an agent run is refused.",
	Args: exactArgs(1),
	RunE: runRuntimeDrain,
}

func init() {
	runtimePauseCmd.Flags().String("reason", "", "Note shown while the machine is paused")
	for _, cmd := range []*cobra.Command{runtimePauseCmd, runtimeResumeCmd} {
		cmd.Flags().String("request", "", "File a passkey approval card with this justification")
	}
	for _, cmd := range []*cobra.Command{runtimePauseCmd, runtimeResumeCmd, runtimeDrainCmd} {
		cmd.Flags().String("output", "table", "Output format: table or json")
		runtimeCmd.AddCommand(cmd)
	}
}

func runRuntimeSetPaused(cmd *cobra.Command, runtimeID string, paused bool) error {
	if cmd.Flags().Changed("request") {
		return runMachinePauseProposal(cmd, runtimeID, paused)
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	body := map[string]any{"paused": paused, "apply_to_machine": true}
	if cmd.Flags().Changed("reason") {
		body["pause_reason"], _ = cmd.Flags().GetString("reason")
	}
	var rt map[string]any
	if err := client.PatchJSON(ctx, "/api/runtimes/"+runtimeID, body, &rt); err != nil {
		if cli.ServerErrorCode(err) == "unsupported_confirmation_operation" {
			command := "multica runtime " + cmd.Name() + " " + runtimeID
			if paused {
				command += " --reason '<exact pause reason>'"
			}
			return cli.WithUserMessage("File a machine approval card with: "+command+" --request '<why>'", err)
		}
		return refusalMessage(fmt.Errorf("%s machine: %w", cmd.Name(), err))
	}
	// An older server ignores the unknown field and answers 200.
	if pausedAt, ok := rt["paused_at"]; !ok || (pausedAt != nil) != paused {
		return fmt.Errorf("the server did not %s the machine; it may not support this yet", cmd.Name())
	}

	if output, _ := cmd.Flags().GetString("output"); output == "json" {
		return cli.PrintJSON(os.Stdout, rt)
	}
	what := "The machine"
	if strVal(rt, "daemon_id") == "" {
		what = "This runtime has no machine, so only the runtime itself"
	}
	if paused {
		fmt.Fprintln(os.Stderr, what+" is paused. Runs in progress finish; new runs wait until 'multica runtime resume'.")
	} else {
		fmt.Fprintln(os.Stderr, what+" takes runs again.")
	}
	return nil
}

func runMachinePauseProposal(cmd *cobra.Command, runtimeID string, paused bool) error {
	client, workspaceID, err := repoCommandClient(cmd)
	if err != nil {
		return err
	}
	reason, _ := cmd.Flags().GetString("request")
	body := map[string]any{"runtime_id": runtimeID, "paused": paused, "reason": reason}
	if paused {
		body["pause_reason"], _ = cmd.Flags().GetString("reason")
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var proposal json.RawMessage
	if err := client.PostJSON(ctx, "/api/workspaces/"+workspaceID+"/machine-pause-proposals", body, &proposal); err != nil {
		return refusalMessage(fmt.Errorf("file machine approval card: %w", err))
	}
	return cli.PrintJSON(cmd.OutOrStdout(), proposal)
}

// machineShutdownState mirrors GET /api/runtimes/{id}/shutdown-state. Pointers,
// so that a missing field never reads as "safe".
type machineShutdownState struct {
	Running    *int64 `json:"running"`
	TakingWork *bool  `json:"taking_work"`
	Elsewhere  *bool  `json:"elsewhere"`
	Safe       bool   `json:"safe_to_shut_down"`
}

func runRuntimeDrain(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var drained struct {
		Runs []map[string]any `json:"runs"`
	}
	path := "/api/runtimes/" + args[0]
	if err := client.PostJSON(ctx, path+"/drain", map[string]any{}, &drained); err != nil {
		var httpErr *cli.HTTPError
		if !errors.As(err, &httpErr) || httpErr.StatusCode >= http.StatusInternalServerError {
			fmt.Fprintln(os.Stderr, "The machine may be paused already. Run the drain again, or 'multica runtime resume' to undo it.")
		}
		return refusalMessage(fmt.Errorf("drain machine: %w", err))
	}
	if drained.Runs == nil {
		return errors.New("the server did not list the machine's runs, so the drain is not confirmed")
	}

	output, _ := cmd.Flags().GetString("output")
	if output != "json" {
		printDrainedRuns(ctx, client, drained.Runs)
	}
	// The last request, so that the verdict is not older than the table. The
	// drain is done by now, so its result is printed even if this fails.
	state, stateErr := machineShutdown(ctx, client, path)
	if output == "json" {
		if err := cli.PrintJSON(os.Stdout, map[string]any{"runs": drained.Runs, "shutdown": state}); err != nil {
			return err
		}
	} else if state != nil {
		fmt.Fprintln(os.Stdout, state.verdict())
	}
	if stateErr != nil {
		return fmt.Errorf("the machine is drained, but it is unknown whether it is safe to shut down: %s", cli.UserMessage(stateErr))
	}
	return nil
}

func machineShutdown(ctx context.Context, client *cli.APIClient, path string) (*machineShutdownState, error) {
	var s machineShutdownState
	if err := client.GetJSON(ctx, path+"/shutdown-state", &s); err != nil {
		return nil, err
	}
	if s.Running == nil || s.TakingWork == nil || s.Elsewhere == nil {
		return nil, errors.New("the server's answer is incomplete")
	}
	s.Safe = *s.Running == 0 && !*s.TakingWork && !*s.Elsewhere
	return &s, nil
}

func (s *machineShutdownState) verdict() string {
	if s.Safe {
		return "Safe to shut down: yes."
	}
	var why []string
	if *s.Running > 0 {
		why = append(why, fmt.Sprintf("runs still on it: %d", *s.Running))
	}
	if *s.TakingWork {
		why = append(why, "another runtime on it still takes new runs")
	}
	if *s.Elsewhere {
		why = append(why, "another workspace uses it")
	}
	return "Safe to shut down: not yet (" + strings.Join(why, "; ") + ")."
}

func printDrainedRuns(ctx context.Context, client *cli.APIClient, runs []map[string]any) {
	if len(runs) == 0 {
		fmt.Fprintln(os.Stdout, "The machine is paused. It has no runs you can see.")
		return
	}
	// Names are a convenience: without them the table shows runtime IDs.
	names := map[string]string{}
	var runtimes []map[string]any
	if err := client.GetJSON(ctx, "/api/runtimes", &runtimes); err == nil {
		for _, rt := range runtimes {
			name := strVal(rt, "custom_name")
			if name == "" {
				name = strVal(rt, "name")
			}
			names[strVal(rt, "id")] = name
		}
	}
	rows := make([][]string, 0, len(runs))
	for _, run := range runs {
		issue := "-"
		if number := strVal(run, "issue_number"); number != "" {
			issue = "#" + number + " " + strVal(run, "issue_title")
		}
		target := strVal(run, "backup_runtime_id")
		if name := names[target]; name != "" {
			target = name + " (" + target + ")"
		}
		row := []string{strVal(run, "task_id"), issue, strVal(run, "state"), drainedRunGoesTo(run, target)}
		for i := range row {
			row[i] = printableCell(row[i])
		}
		rows = append(rows, row)
	}
	cli.PrintTable(os.Stdout, []string{"RUN", "ISSUE", "STATE", "GOES TO"}, rows)
}

// printableCell keeps text written by other people, such as an issue title, on
// one line and free of characters that a terminal would act on.
func printableCell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
}

// drainStayReasons explains the server's stays_reason codes.
var drainStayReasons = map[string]string{
	"not_an_issue":   "not on an issue, so it cannot move",
	"cannot_steer":   "it cannot be asked to stop early",
	"follow_up":      "its next run on this issue is already waiting",
	"no_backup":      "no backup machine is ready for its agent",
	"no_access":      "you cannot start runs for this agent",
	"project_folder": "it works in a project folder on this machine",
}

func drainedRunGoesTo(run map[string]any, target string) string {
	switch strVal(run, "state") {
	case "moving", "moved":
		if target == "" {
			return "waits in the queue: no backup machine is ready"
		}
		return target
	case "finished":
		return "finished here"
	}
	reason := strVal(run, "stays_reason")
	if reason == "" {
		return "finishes here: not moved, run the drain again to retry"
	}
	if text := drainStayReasons[reason]; text != "" {
		reason = text
	}
	return "finishes here: " + reason
}

// refusalMessage shows the server's own sentence for a 403, which says who may
// do this. The generic copy only says that permission is missing.
func refusalMessage(err error) error {
	var httpErr *cli.HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusForbidden {
		if msg := cli.ServerMessage(err); msg != "" {
			return cli.WithUserMessage(msg, err)
		}
	}
	return err
}
