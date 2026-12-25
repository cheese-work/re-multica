package main

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/util"
)

// reportAskGuardNotice prints what the server's ask guard says about the
// comment or question just posted.
func reportAskGuardNotice(w io.Writer, result map[string]any) {
	if notice, _ := result["ask_guard_notice"].(string); notice != "" {
		fmt.Fprintf(w, "Warning: %s\n", notice)
	}
}

func init() {
	workspaceUpdateCmd.Flags().String("ask-guard-mode", "", "Set the ask guard (settings.ask_guard_mode): off, warn or block. In block mode an agent reaches people only with a question card that names a gate")
}

// addAskGuardMode puts --ask-guard-mode in the update body. The server replaces
// settings as a whole, so the stored ones are read and sent back.
func addAskGuardMode(ctx context.Context, cmd *cobra.Command, client *cli.APIClient, wsID string, body map[string]any) error {
	if !cmd.Flags().Changed("ask-guard-mode") {
		return nil
	}
	mode, _ := cmd.Flags().GetString("ask-guard-mode")
	var ws struct {
		Settings map[string]any `json:"settings"`
	}
	if err := client.GetJSON(ctx, "/api/workspaces/"+wsID, &ws); err != nil {
		return fmt.Errorf("read workspace settings: %w", err)
	}
	if ws.Settings == nil {
		ws.Settings = map[string]any{}
	}
	ws.Settings[util.AskGuardSettingKey] = mode
	body["settings"] = ws.Settings
	return nil
}
