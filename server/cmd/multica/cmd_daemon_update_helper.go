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
	"os/signal"
	"path/filepath"
	"runtime"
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

// Variables only for tests.
var (
	approvalTimeout = 10 * time.Second // the daemon is stopped while this runs
	stageTimeout    = 15 * time.Minute // a slow download must not eat into the install
	installTimeout  = 5 * time.Minute
)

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
		return platformSupervisor(runtime.GOOS, c, self)
	}
)

// platformSupervisor is launchd on macOS, where "unit" names the job, and a
// systemd user unit everywhere else.
func platformSupervisor(goos string, c helperConfig, self string) updatetx.Supervisor {
	if goos != "darwin" {
		return updatetx.Systemd{Unit: c.Unit, Health: c.HealthURL, Journal: c.JournalDir, ControlDir: filepath.Dir(c.DaemonConfig), Live: c.Live, Guard: self}
	}
	home, _ := os.UserHomeDir() // without one the plist is not found, which refuses
	plist := filepath.Join(home, "Library", "LaunchAgents", c.Unit+".plist")
	return updatetx.Launchd{Label: c.Unit, Plist: plist, Health: c.HealthURL, Journal: c.JournalDir, ControlDir: filepath.Dir(c.DaemonConfig), Live: c.Live, Guard: self}
}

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
				// A stop signal rolls the install back instead of leaving the daemon stopped.
				ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
				defer stop()
				err := runUpdateHelper(ctx, config, sub.install)
				if nothingToDo(err) {
					fmt.Fprintln(cmd.ErrOrStderr(), "nothing to do:", err)
					return nil
				}
				return err
			},
		})
	}
	daemonCmd.AddCommand(helper)
}

// nothingToDo separates the outcomes a timer can expect from real failures:
// those exit 0 and every other error exits non-zero.
func nothingToDo(err error) bool {
	for _, expected := range []error{releasechannel.ErrDisabled, releasechannel.ErrFrozen, releasechannel.ErrNoUpdate, updatetx.ErrBusy, updatetx.ErrNotIdle} {
		if errors.Is(err, expected) {
			return true
		}
	}
	return false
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
	if _, err := dec.Token(); err != io.EOF {
		return c, fmt.Errorf("%s: trailing data after the configuration", path)
	}
	if c.JournalDir == "" || c.StateDir == "" || c.Live == "" || c.DaemonConfig == "" || c.Unit == "" || c.HealthURL == "" || c.Host == "" || c.CollectorURL == "" {
		return c, fmt.Errorf("%s: journal_dir, state_dir, live, daemon_config, unit, health_url, host and collector_url are required", path)
	}
	if !filepath.IsAbs(c.JournalDir) || !filepath.IsAbs(c.StateDir) || !filepath.IsAbs(c.Live) || !filepath.IsAbs(c.DaemonConfig) {
		return c, fmt.Errorf("%s: journal_dir, state_dir, live and daemon_config must be absolute paths", path)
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

// postIncident reports success only when the collector itself answers 2xx. A
// Multica webhook also answers 200 to an event it drops, and says so in status.
func postIncident(target string) func(context.Context, updatetx.Incident) error {
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context, in updatetx.Incident) error {
		body, _ := json.Marshal(in)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
		// These errors reach the journal, so they are fixed text: the URL can be a
		// credential, and a cause or an answer can repeat it.
		if err != nil {
			return errors.New("collector_url is not a valid URL")
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return errors.New("collector not reached, or its answer is not valid HTTP")
		}
		defer res.Body.Close()
		const maxAnswer = 64 << 10
		answer, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1)) // one more tells a full answer from a cut one
		if res.StatusCode < 200 || res.StatusCode > 299 {
			return fmt.Errorf("collector answered HTTP %d", res.StatusCode)
		}
		if len(answer) > maxAnswer {
			return fmt.Errorf("collector answer exceeds %d bytes", maxAnswer)
		}
		var ack map[string]any
		if err == nil && bytes.HasPrefix(bytes.TrimSpace(answer), []byte("{")) {
			err = json.Unmarshal(answer, &ack)
		}
		if err != nil {
			return errors.New("collector answer is incomplete or not valid JSON")
		}
		if status, ok := ack["status"]; ok && status != "accepted" {
			return errors.New("collector did not accept the incident")
		}
		return nil
	}
}

// runUpdateHelper runs one helper at a time. It always recovers first: turning
// updates off or freezing them stops new installs only.
func runUpdateHelper(ctx context.Context, path string, install bool) error {
	c, err := loadHelperConfig(path)
	if err != nil {
		return err
	}
	return updatetx.HelperLock(c.JournalDir, func() error { return recoverAndInstall(ctx, path, c, install) })
}

func recoverAndInstall(ctx context.Context, path string, c helperConfig, install bool) error {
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
	// Refuse an unsupported or unready installation before anything is fetched.
	if err := tx.Supervisor.Preflight(ctx); err != nil {
		return fmt.Errorf("update: installation not ready: %w", err)
	}
	stageCtx, cancel := context.WithTimeout(ctx, stageTimeout)
	defer cancel()
	out, err := exec.CommandContext(stageCtx, c.Live, "--version").Output()
	fields := strings.Fields(string(out))
	if err != nil || len(fields) < 2 {
		return fmt.Errorf("cannot read the installed version: %q: %w", out, err)
	}
	current := fields[1]
	server, err := cli.NewAPIClient(c.ServerURL, "", "").FetchServerVersion(stageCtx)
	if err != nil {
		return fmt.Errorf("cannot read the server version: %w", err)
	}
	staged, p, err := releasechannel.Stage(stageCtx, c.channel(current, server))
	if err != nil {
		return err
	}
	defer os.Remove(staged) // already renamed after a swap
	ctx, cancelInstall := context.WithTimeout(ctx, installTimeout)
	defer cancelInstall()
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
