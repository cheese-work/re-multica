package main

import (
	"encoding/json"
	"net/url"
	"os"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

func newRoleCommand() *cobra.Command {
	root := &cobra.Command{Use: "role", GroupID: groupCore, Short: "Look up or edit workspace job roles (JSON output)"}
	root.AddCommand(
		&cobra.Command{Use: "list", Short: "List job roles and their holders", Args: cobra.NoArgs, RunE: runRole},
		&cobra.Command{Use: "resolve <key> <ask|notify|handover|approve>", Short: "Resolve recipients for an action", Args: cobra.ExactArgs(2), RunE: runRole},
		&cobra.Command{Use: "set <key> <file>", Short: "Save a role from JSON with name, holder_ids and optional backup_id", Args: cobra.ExactArgs(2), RunE: runRole},
	)
	return root
}

func runRole(cmd *cobra.Command, args []string) error {
	ws, err := requireWorkspaceID(cmd)
	if err != nil {
		return err
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(cmd.Context())
	defer cancel()
	path := "/api/workspaces/" + url.PathEscape(ws) + "/roles"
	var result json.RawMessage
	if cmd.Name() == "set" {
		body, readErr := os.ReadFile(args[1])
		if readErr != nil {
			return readErr
		}
		err = client.PutJSON(ctx, path+"/"+url.PathEscape(args[0]), json.RawMessage(body), &result)
	} else {
		if cmd.Name() == "resolve" {
			path += "/" + url.PathEscape(args[0]) + "?action=" + url.QueryEscape(args[1])
		}
		err = client.GetJSON(ctx, path, &result)
	}
	if err != nil {
		return err
	}
	return cli.PrintJSON(cmd.OutOrStdout(), result)
}
