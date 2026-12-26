//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/daemon/releasechannel"
	"github.com/multica-ai/multica/server/internal/daemon/updatetx"
	"github.com/multica-ai/multica/server/internal/selfexec"
)

var approvalTimeout = 10 * time.Second // the daemon is stopped while this runs; a variable only for tests

// helperConfig is the administrator's file. See updatetx/OPERATIONS.md.
type helperConfig struct {
	JournalDir     string `json:"journal_dir"`
	StateDir       string `json:"state_dir"`
	Live           string `json:"live"`
	DaemonConfig   string `json:"daemon_config"`
	Unit           string `json:"unit"`
	HealthURL      string `json:"health_url"`
	Host           string `json:"host"`
	ServerURL      string `json:"server_url"`
	CollectorURL   string `json:"collector_url"`
	Enabled        bool   `json:"enabled"`
	Frozen         bool   `json:"frozen"`
	PolicyURL      string `json:"policy_url"`
	ArtifactOrigin string `json:"artifact_origin"`
	Channel        string `json:"channel"`
	VersionPin     string `json:"version_pin"`
	PublicKey      []byte `json:"public_key"` // base64
}

// Tests replace the service manager and the release channel's transport.
var (
	helperTransport  http.RoundTripper
	helperSupervisor = func(c helperConfig, self string) updatetx.Supervisor {
		return updatetx.Systemd{Unit: c.Unit, Health: c.HealthURL, Journal: c.JournalDir, Live: c.Live, Guard: self}
	}
)

func init() {
	helper := &cobra.Command{
		Use: "update-helper", Hidden: true,
		Short: "Install approved releases of a managed daemon from outside its service",
	}
	var config string
	helper.PersistentFlags().StringVar(&config, "config", "", "helper configuration file")
	_ = helper.MarkPersistentFlagRequired("config")
	for _, sub := range []struct {
		use, short string
		install    bool
	}{
		{"run", "Recover, then install the release the channel approves", true},
		{"recover", "Finish an interrupted attempt and resend alerts", false},
	} {
		helper.AddCommand(&cobra.Command{
			Use: sub.use, Short: sub.short, Args: cobra.NoArgs, SilenceUsage: true,
			RunE: func(cmd *cobra.Command, _ []string) error {
				if err := requireHumanLocalCommand("daemon update-helper"); err != nil {
					return err
				}
				return runUpdateHelper(cmd.Context(), config, sub.install)
			},
		})
	}
	daemonCmd.AddCommand(helper)
}

// loadHelperConfig refuses a file others can change and any key it does not
// know, so that a mistyped "frozen" cannot leave updates on.
func loadHelperConfig(path string) (c helperConfig, err error) {
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return c, err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() || info.Mode().Perm()&0o022 != 0 {
		return c, fmt.Errorf("%s must be owned by this user and writable by no one else", path)
	}
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if c.JournalDir == "" || c.Live == "" || c.DaemonConfig == "" || c.Unit == "" || c.HealthURL == "" || c.Host == "" || c.CollectorURL == "" {
		return c, fmt.Errorf("%s: journal_dir, live, daemon_config, unit, health_url, host and collector_url are required", path)
	}
	return c, nil
}

func (c helperConfig) channel(current, server string) releasechannel.Config {
	return releasechannel.Config{
		Enabled: c.Enabled, Frozen: c.Frozen, PolicyURL: c.PolicyURL, ArtifactOrigin: c.ArtifactOrigin,
		Channel: c.Channel, VersionPin: c.VersionPin, PublicKey: c.PublicKey, CurrentVersion: current,
		ServerVersion: server, StateDir: c.StateDir, LiveExecutable: c.Live, Transport: helperTransport,
	}
}

// postIncident reports success only when the collector itself answers 2xx.
func postIncident(url string) func(context.Context, updatetx.Incident) error {
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context, in updatetx.Incident) error {
		body, _ := json.Marshal(in)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
		if res.StatusCode < 200 || res.StatusCode > 299 {
			return fmt.Errorf("collector answered HTTP %d", res.StatusCode)
		}
		return nil
	}
}

// runUpdateHelper always recovers first. Turning updates off or freezing them
// stops new installs only.
func runUpdateHelper(ctx context.Context, path string, install bool) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	c, err := loadHelperConfig(path)
	if err != nil {
		return err
	}
	self, err := selfexec.Resolve()
	if err != nil {
		return err
	}
	var approve func() error
	tx := updatetx.Config{
		Dir: c.JournalDir, Live: c.Live, ConfigFile: c.DaemonConfig, Host: c.Host,
		Supervisor: helperSupervisor(c, self), Alert: postIncident(c.CollectorURL),
		Approve: func() error {
			if approve == nil {
				return errors.New("no release was staged")
			}
			return approve()
		},
		Quarantine: func(sha string) error { return releasechannel.Quarantine(c.StateDir, sha) },
	}
	if err := updatetx.Recover(ctx, tx); err != nil || !install {
		return err
	}
	if !c.Enabled {
		return releasechannel.ErrDisabled
	}
	if c.Frozen {
		return releasechannel.ErrFrozen
	}
	out, err := exec.CommandContext(ctx, c.Live, "--version").Output()
	fields := strings.Fields(string(out))
	if err != nil || len(fields) < 2 {
		return fmt.Errorf("cannot read the installed version: %q: %w", out, err)
	}
	current := fields[1]
	server, err := cli.NewAPIClient(c.ServerURL, "", "").FetchServerVersion(ctx)
	if err != nil {
		return fmt.Errorf("cannot read the server version: %w", err)
	}
	staged, p, err := releasechannel.Stage(ctx, c.channel(current, server))
	if err != nil {
		return err
	}
	defer os.Remove(staged) // already renamed after a swap
	approve = func() error {
		fresh, err := loadHelperConfig(path) // a freeze or pin set since staging counts
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, approvalTimeout)
		defer cancel()
		return releasechannel.Recheck(ctx, fresh.channel(current, server), staged, p)
	}
	return updatetx.Run(ctx, tx, updatetx.Attempt{ID: uuid.NewString(), Staged: staged, SHA256: p.BinarySHA256, From: current, To: p.Version})
}
