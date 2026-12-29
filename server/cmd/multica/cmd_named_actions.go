package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// addAction registers one named command that maps onto an existing endpoint.
func addAction(parent *cobra.Command, use, short string, args int, run func(*cobra.Command, []string) error) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, Args: exactArgs(args), RunE: run}
	cmd.Flags().String("output", "json", "Output format: json")
	parent.AddCommand(cmd)
	return cmd
}

// addRemovalAction is addAction for a command that removes something.
func addRemovalAction(parent *cobra.Command, use, short string, args int, run func(*cobra.Command, []string) error) *cobra.Command {
	cmd := addAction(parent, use, short, args, run)
	cmd.Flags().BoolP("yes", "y", false, "Skip the confirmation prompt")
	return cmd
}

// confirmRemoval asks before a removal. A run that cannot answer fails
// without sending anything.
func confirmRemoval(cmd *cobra.Command, prompt string) error {
	if yes, _ := cmd.Flags().GetBool("yes"); yes {
		return nil
	}
	fmt.Fprint(cmd.ErrOrStderr(), prompt+" [y/N] ")
	answer, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	if answer = strings.ToLower(strings.TrimSpace(answer)); answer == "y" || answer == "yes" {
		return nil
	}
	return fmt.Errorf("canceled; pass --yes to skip the prompt")
}

// apiPath escapes each argument into one segment of format.
func apiPath(format string, segments ...string) string {
	escaped := make([]any, len(segments))
	for i, s := range segments {
		escaped[i] = url.PathEscape(strings.TrimSpace(s))
	}
	return fmt.Sprintf(format, escaped...)
}

func apiSession(cmd *cobra.Command) (*cli.APIClient, context.Context, context.CancelFunc, error) {
	client, err := newAPIClient(cmd)
	if err != nil {
		return nil, nil, nil, err
	}
	ctx, cancel := cli.APIContext(context.Background())
	return client, ctx, cancel, nil
}

type apiRun struct {
	client *cli.APIClient
	ctx    context.Context
}

// sendAndPrint performs one request and prints the JSON answer, or done when
// the server answers with no body.
func sendAndPrint(ctx context.Context, cmd *cobra.Command, client *cli.APIClient, method, path string, body any, done string) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	data, err := client.Raw(ctx, method, path, payload)
	if err != nil {
		return fmt.Errorf("%s: %w", strings.ToLower(cmd.Short), err)
	}
	if len(data) == 0 {
		if done != "" {
			fmt.Fprintln(os.Stderr, done)
		}
		return nil
	}
	return writeAPIResponse(cmd.OutOrStdout(), data)
}

// oneRequest is the RunE body for a command that is a single request.
func oneRequest(cmd *cobra.Command, method, path string, body any, done string) error {
	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	return sendAndPrint(ctx, cmd, client, method, path, body, done)
}

func requestAction(method, format, done string) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		return oneRequest(cmd, method, apiPath(format, args...), nil, done)
	}
}

type actionResolver func(context.Context, *cli.APIClient, string) (resolvedID, error)

// resolveAction opens one session for resolving the first argument and sending
// the request that uses it, including commands with follow-up reads or writes.
func resolveAction(cmd *cobra.Command, ref, kind string, resolve actionResolver, run func(apiRun, string) error) error {
	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	id, err := resolve(ctx, client, ref)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", kind, err)
	}
	return run(apiRun{client, ctx}, id.ID)
}

func resolvedRequest(kind string, resolve actionResolver, method, format, done string) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		return resolveAction(cmd, args[0], kind, resolve, func(s apiRun, id string) error {
			return sendAndPrint(s.ctx, cmd, s.client, method, apiPath(format, append([]string{id}, args[1:]...)...), nil, done)
		})
	}
}
