package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/runpreset"
)

// The two workspace settings that turn on run presets for workflow steps.
const (
	runPresetStepsKey = "run_preset_steps"
	runPresetsKey     = "run_presets"
)

var workspaceRunPresetCmd = &cobra.Command{
	Use:   "run-preset",
	Short: "Turn on run presets for workflow steps and manage agent policies",
	Long: `A workflow step with a preset ('multica workflow handoff set --preset')
runs on that tier only when the workspace enables run_preset_steps and the
step's agent has a run_presets policy. An agent's policy must offer every tier
its steps ask for, or those runs are refused.

The workspace comes from --workspace-id or MULTICA_WORKSPACE_ID. Writes need a
signed-in owner or admin: the server refuses them from an agent run.`,
}

var workspaceRunPresetGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Show run_preset_steps and every agent's policy",
	Args:  cobra.NoArgs,
	RunE:  runRunPresetGet,
}

var workspaceRunPresetStepsCmd = &cobra.Command{
	Use:   "steps <on|off>",
	Short: "Turn workflow step presets on or off (policies are kept)",
	Args:  exactArgs(1),
	RunE:  runRunPresetSteps,
}

var workspaceRunPresetSetCmd = &cobra.Command{
	Use:   "set <agent-name|id>",
	Short: "Store or replace one agent's preset policy",
	Args:  exactArgs(1),
	RunE:  runRunPresetSet,
}

var workspaceRunPresetRemoveCmd = &cobra.Command{
	Use:   "remove <agent-name|id>",
	Short: "Delete one agent's preset policy",
	Args:  exactArgs(1),
	RunE:  runRunPresetRemove,
}

func init() {
	workspaceCmd.AddCommand(workspaceRunPresetCmd)
	workspaceRunPresetCmd.AddCommand(workspaceRunPresetGetCmd, workspaceRunPresetStepsCmd,
		workspaceRunPresetSetCmd, workspaceRunPresetRemoveCmd)
	workspaceRunPresetSetCmd.Flags().String("policy-file", "", "Read the policy JSON from this file (required)")
}

// runPresetSession reads the workspace settings. The server replaces the whole
// object on write, so every other key is carried through as stored.
type runPresetSession struct {
	ctx      context.Context
	client   *cli.APIClient
	path     string
	settings map[string]json.RawMessage
}

func openRunPresets(ctx context.Context, cmd *cobra.Command) (*runPresetSession, error) {
	client, err := newAPIClient(cmd)
	if err != nil {
		return nil, err
	}
	if client.WorkspaceID == "" {
		return nil, fmt.Errorf("workspace ID is required: use --workspace-id or set MULTICA_WORKSPACE_ID")
	}
	s := &runPresetSession{ctx: ctx, client: client, path: "/api/workspaces/" + client.WorkspaceID}
	var ws struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := client.GetJSON(ctx, s.path, &ws); err != nil {
		return nil, fmt.Errorf("get workspace: %w", err)
	}
	// A response without settings must not be written back as an empty object.
	if ws.Settings == nil {
		return nil, fmt.Errorf("get workspace: response has no settings")
	}
	s.settings = ws.Settings
	return s, nil
}

func (s *runPresetSession) policies() (map[string]json.RawMessage, error) {
	policies := map[string]json.RawMessage{}
	if raw, ok := s.settings[runPresetsKey]; ok {
		if err := json.Unmarshal(raw, &policies); err != nil {
			return nil, fmt.Errorf("stored %s is not an object: %w", runPresetsKey, err)
		}
	}
	if policies == nil { // a stored null
		policies = map[string]json.RawMessage{}
	}
	return policies, nil
}

func (s *runPresetSession) save() error {
	var ws struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := s.client.PatchJSON(s.ctx, s.path, map[string]any{"settings": s.settings}, &ws); err != nil {
		return fmt.Errorf("update workspace settings: %w", err)
	}
	s.settings = ws.Settings
	return s.print()
}

func (s *runPresetSession) print() error {
	policies, err := s.policies()
	if err != nil {
		return err
	}
	return cli.PrintJSON(os.Stdout, map[string]any{
		runPresetStepsKey: string(s.settings[runPresetStepsKey]) == "true",
		runPresetsKey:     policies,
	})
}

func runRunPresetGet(cmd *cobra.Command, _ []string) error {
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	s, err := openRunPresets(ctx, cmd)
	if err != nil {
		return err
	}
	return s.print()
}

func runRunPresetSteps(cmd *cobra.Command, args []string) error {
	if args[0] != "on" && args[0] != "off" {
		return fmt.Errorf("steps takes on or off, not %q", args[0])
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	s, err := openRunPresets(ctx, cmd)
	if err != nil {
		return err
	}
	if args[0] == "on" {
		s.settings[runPresetStepsKey] = json.RawMessage("true")
	} else {
		delete(s.settings, runPresetStepsKey)
	}
	return s.save()
}

// readRunPresetPolicy returns the file's policy once it passes the same
// decoding and tier checks the server applies before a run.
func readRunPresetPolicy(path string) (json.RawMessage, error) {
	if path == "" {
		return nil, fmt.Errorf("--policy-file is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read policy: %w", err)
	}
	d, err := runpreset.DecodeDocument(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := runpreset.Compare(d, "", "", d.Runtime, runpreset.Standard, nil,
		func(string, string) string { return "" }); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return data, nil
}

func runRunPresetSet(cmd *cobra.Command, args []string) error {
	path, _ := cmd.Flags().GetString("policy-file")
	policy, err := readRunPresetPolicy(path)
	if err != nil {
		return err
	}
	return editRunPreset(cmd, args[0], func(policies map[string]json.RawMessage, id string) error {
		policies[id] = policy
		return nil
	})
}

func runRunPresetRemove(cmd *cobra.Command, args []string) error {
	return editRunPreset(cmd, args[0], func(policies map[string]json.RawMessage, id string) error {
		if _, ok := policies[id]; !ok {
			return fmt.Errorf("agent %s has no run preset policy", id)
		}
		delete(policies, id)
		return nil
	})
}

func editRunPreset(cmd *cobra.Command, agent string, edit func(map[string]json.RawMessage, string) error) error {
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	s, err := openRunPresets(ctx, cmd)
	if err != nil {
		return err
	}
	id, err := resolveAgent(ctx, s.client, agent)
	if err != nil {
		return err
	}
	policies, err := s.policies()
	if err != nil {
		return err
	}
	if err := edit(policies, id); err != nil {
		return err
	}
	if len(policies) == 0 {
		delete(s.settings, runPresetsKey)
	} else if s.settings[runPresetsKey], err = json.Marshal(policies); err != nil {
		return err
	}
	return s.save()
}
