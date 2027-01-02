package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
)

func init() {
	repoCmd.AddCommand(&cobra.Command{
		Use: "report-commit <sha> [source-sha]...", Hidden: true, Args: cobra.RangeArgs(1, 513),
		RunE: func(cmd *cobra.Command, args []string) error {
			port, token := os.Getenv("MULTICA_DAEMON_PORT"), os.Getenv("MULTICA_TOKEN")
			if port == "" || token == "" {
				return fmt.Errorf("reporting a commit requires an active daemon task")
			}
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			path, err := filepath.EvalSymlinks(cwd)
			if err != nil {
				return err
			}
			body, err := json.Marshal(map[string]any{"path": path, "sha": args[0], "sources": args[1:]})
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 8*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+port+"/repo/commit-receipt", bytes.NewReader(body))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := (&http.Client{}).Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				message, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
				return fmt.Errorf("report commit: %s", message)
			}
			return nil
		},
	})
}
