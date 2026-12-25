package main

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// Warns when a saved agent model is one its runtime does not list. It never
// fails the command: no runtime promises a complete list. The web agent page
// applies the same rule: packages/core/agents/health.ts.

const modelListPollInterval = 500 * time.Millisecond

// customModelProviderRe takes the `custom:<name>` head of `custom:<name>:<model>`.
var customModelProviderRe = regexp.MustCompile(`(?i)^(custom:[^:]+):.`)

type runtimeModelList struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  string `json:"error"`
	Models []struct {
		ID string `json:"id"`
	} `json:"models"`
	Supported *bool `json:"supported"`
	Cached    bool  `json:"cached"`
}

// warnUnservableModel checks the agent the server just saved.
func warnUnservableModel(cmd *cobra.Command, client *cli.APIClient, saved map[string]any) {
	model, runtimeID := strVal(saved, "model"), strVal(saved, "runtime_id")
	if model == "" || runtimeID == "" {
		return
	}
	// Covers the server's 30s pickup and 60s discovery windows.
	ctx, cancel := context.WithTimeout(context.Background(), cli.AtLeastAPITimeout(100*time.Second))
	defer cancel()
	customArgs, _ := saved["custom_args"].([]any)

	list, err := listRuntimeModels(ctx, client, runtimeID, false)
	warning := modelWarning(model, customArgs, list, err)
	// Only a live list may accuse a model: a cached one can predate a change
	// to the runtime's configuration.
	if warning != "" && err == nil && list.Cached {
		list, err = listRuntimeModels(ctx, client, runtimeID, true)
		warning = modelWarning(model, customArgs, list, err)
	}
	if warning != "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %s The agent was saved.\n", warning)
	}
}

func modelWarning(model string, customArgs []any, list runtimeModelList, err error) string {
	// The list is read without the agent's arguments, so it says nothing about
	// an agent that selects its own CLI profile.
	if slices.ContainsFunc(customArgs, func(v any) bool {
		arg, _ := v.(string)
		return arg == "-p" || arg == "--profile" || strings.HasPrefix(arg, "--profile=")
	}) {
		return fmt.Sprintf("Could not check model %q: the agent selects its own CLI profile.", model)
	}
	if err != nil {
		return fmt.Sprintf("Could not check model %q against the runtime's model list: %v.", model, err)
	}
	if list.Supported != nil && !*list.Supported {
		return fmt.Sprintf("This runtime ignores the agent model, so %q has no effect.", model)
	}
	if len(list.Models) == 0 {
		return fmt.Sprintf("Could not check model %q: the runtime reported no models.", model)
	}
	for _, m := range list.Models {
		if m.ID == model || strings.HasSuffix(m.ID, ":"+model) || strings.HasSuffix(m.ID, "/"+model) {
			return ""
		}
	}
	// Hermes sends an unknown provider name to its default custom endpoint,
	// which rejects the model.
	if match := customModelProviderRe.FindStringSubmatch(model); match != nil {
		prefix := strings.ToLower(match[1]) + ":"
		known := false
		for _, m := range list.Models {
			known = known || strings.HasPrefix(strings.ToLower(m.ID), prefix)
		}
		if !known {
			return fmt.Sprintf("The runtime's model list has no provider %q, so runs with %q are likely to fail.", match[1], model)
		}
	}
	return fmt.Sprintf("Model %q is not in the runtime's model list. Runs may fail.", model)
}

// listRuntimeModels asks the server for a runtime's models and waits for the
// daemon when the server has no cached answer (or force is set).
func listRuntimeModels(ctx context.Context, client *cli.APIClient, runtimeID string, force bool) (runtimeModelList, error) {
	var list runtimeModelList
	base := "/api/runtimes/" + runtimeID + "/models"
	path := base
	if force {
		path += "?force=true"
	}
	if err := client.PostJSON(ctx, path, nil, &list); err != nil {
		return list, err
	}
	requestID := list.ID
	for list.Status == "pending" || list.Status == "running" {
		select {
		case <-ctx.Done():
			return list, ctx.Err()
		case <-time.After(modelListPollInterval):
		}
		list = runtimeModelList{}
		if err := client.GetJSON(ctx, base+"/"+requestID, &list); err != nil {
			return list, err
		}
	}
	if list.Status != "completed" {
		if list.Error != "" {
			return list, fmt.Errorf("model discovery failed: %s", list.Error)
		}
		return list, fmt.Errorf("model discovery failed (status %q)", list.Status)
	}
	return list, nil
}
