package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/daemon/updatetx"
)

var updateDownloadTimeout time.Duration = cli.DefaultUpdateDownloadTimeout

var updateCmd = &cobra.Command{
	Use:   "update",
	Short: "Update multica to the latest version",
	RunE:  runUpdate,
}

// daemonUpdateCmd is the same update under the name operators look for. A
// running daemon picks the new binary up once it is idle.
var daemonUpdateCmd = &cobra.Command{Use: "update", Short: updateCmd.Short, Args: cobra.NoArgs, RunE: runUpdate}

func init() {
	for _, c := range []*cobra.Command{updateCmd, daemonUpdateCmd} {
		c.Flags().DurationVar(&updateDownloadTimeout, "download-timeout", cli.DefaultUpdateDownloadTimeout, "Maximum time to wait for the release archive download")
	}
	daemonCmd.AddCommand(daemonUpdateCmd)
}

var errUpToDate = errors.New("already up to date") // nothing was installed

// updateFromServer installs the build the server's release mirror pins,
// verifying its SHA-256. It never falls back to a public release.
func updateFromServer(cmd *cobra.Command) error {
	serverURL, token := tryResolveServerURL(cmd), resolveToken(cmd)
	m, err := cli.FetchMirrorManifest(cmd.Context(), serverURL, token)
	if err != nil {
		return fmt.Errorf("update from this server failed (public releases are not used): %w", err)
	}
	if m.Version == strings.TrimPrefix(version, "v") || cli.IsNewerMirrorVersion(version, m.Version) {
		fmt.Fprintf(os.Stderr, "Already up to date (%s has %s).\n", serverURL, m.Version)
		return errUpToDate
	}
	fmt.Fprintf(os.Stderr, "Downloading %s from %s...\n", m.Version, serverURL)
	output, err := cli.UpdateViaMirror(cmd.Context(), serverURL, token, m.Version, updateDownloadTimeout)
	if err != nil {
		return fmt.Errorf("update failed: %w", err)
	}
	fmt.Fprintf(os.Stderr, "%s\nUpdate complete.\n", output)
	return nil
}

func runUpdate(cmd *cobra.Command, _ []string) error {
	if updateDownloadTimeout <= 0 {
		return fmt.Errorf("download timeout must be greater than zero")
	}

	fmt.Fprintf(os.Stderr, "Current version: %s (commit: %s, built: %s)\n", version, commit, date)

	// A managed install shares one lock with the update helper.
	managed, err := updatetx.ExclusiveSelf(func() error { return installUpdate(cmd) })
	if errors.Is(err, errUpToDate) {
		return nil
	}
	if managed && err == nil {
		fmt.Fprintln(os.Stderr, "This install is managed: restart the daemon's service unit to run the installed binary.")
	}
	return err
}

func installUpdate(cmd *cobra.Command) error {
	forkRelease := cli.UsesForkCLIRelease()
	if strings.EqualFold(strings.TrimSpace(os.Getenv("MULTICA_DAEMON_UPDATE_SOURCE")), "server") ||
		(!forkRelease && cli.IsMirrorVersion(version)) {
		return updateFromServer(cmd)
	}

	// Check the configured release source.
	latest, err := cli.FetchLatestRelease()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not check latest version: %v\n", err)
	} else {
		latestVer := strings.TrimPrefix(latest.TagName, "v")
		currentVer := strings.TrimPrefix(version, "v")
		if currentVer == latestVer || (forkRelease && !cli.IsNewerMirrorVersion(latestVer, currentVer)) {
			fmt.Fprintln(os.Stderr, "Already up to date.")
			return errUpToDate
		}
		fmt.Fprintf(os.Stderr, "Latest version:  %s\n\n", latest.TagName)
	}

	// Detect installation method and update accordingly.
	if !forkRelease && cli.IsBrewInstall() {
		fmt.Fprintln(os.Stderr, "Updating via Homebrew...")
		output, err := cli.UpdateViaBrew()
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", output)
			return fmt.Errorf("brew upgrade failed: %w\nYou can try manually: brew upgrade multica-ai/tap/multica", err)
		}
		fmt.Fprintln(os.Stderr, "Update complete.")
		return nil
	}

	// Not installed via brew — download the binary from the configured release source.
	if latest == nil {
		return fmt.Errorf("could not determine latest version; check the configured release source")
	}
	targetVersion := latest.TagName
	fmt.Fprintf(os.Stderr, "Downloading %s from the configured release source...\n", targetVersion)
	output, err := cli.UpdateViaDownloadWithTimeout(targetVersion, updateDownloadTimeout)
	if err != nil {
		return fmt.Errorf("update failed: %w", err)
	}
	fmt.Fprintf(os.Stderr, "%s\nUpdate complete.\n", output)
	return nil
}
